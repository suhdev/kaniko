/*
Copyright 2026 Google LLC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package acr

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/docker/docker-credential-helpers/credentials"
)

type fakeCredential struct {
	token  string
	err    error
	scopes []string
}

func (f *fakeCredential) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	f.scopes = opts.Scopes
	if f.err != nil {
		return azcore.AccessToken{}, f.err
	}
	return azcore.AccessToken{Token: f.token, ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func env(vals map[string]string) func(string) string {
	return func(k string) string { return vals[k] }
}

func TestRegistryHost(t *testing.T) {
	tests := []struct {
		in   string
		host string
		ok   bool
	}{
		{"myregistry.azurecr.io", "myregistry.azurecr.io", true},
		{"https://MyRegistry.azurecr.io/v2/", "myregistry.azurecr.io", true},
		{"myregistry.azurecr.cn", "myregistry.azurecr.cn", true},
		{"myregistry.azurecr.us:443", "myregistry.azurecr.us", true},
		{"azurecr.io", "", false},
		{"myregistry.azurecr.io.evil.com", "", false},
		{"gcr.io", "", false},
		{"mcr.microsoft.com", "", false},
		{"index.docker.io", "", false},
	}
	for _, tt := range tests {
		host, ok := registryHost(tt.in)
		if host != tt.host || ok != tt.ok {
			t.Errorf("registryHost(%q) = %q, %v; want %q, %v", tt.in, host, ok, tt.host, tt.ok)
		}
	}
}

func TestCloudFor(t *testing.T) {
	tests := []struct {
		host  string
		env   string
		scope string
	}{
		{"r.azurecr.io", "", publicCloud.armScope},
		{"r.azurecr.cn", "", chinaCloud.armScope},
		{"r.azurecr.us", "", govCloud.armScope},
		{"r.azurecr.io", "AzureChinaCloud", chinaCloud.armScope},
		{"r.azurecr.io", "AzureUSGovernmentCloud", govCloud.armScope},
		{"r.azurecr.cn", "AzurePublicCloud", publicCloud.armScope},
	}
	for _, tt := range tests {
		h := &Helper{getenv: env(map[string]string{"AZURE_ENVIRONMENT": tt.env})}
		if got := h.cloudFor(tt.host).armScope; got != tt.scope {
			t.Errorf("cloudFor(%q) with AZURE_ENVIRONMENT=%q = %q; want %q", tt.host, tt.env, got, tt.scope)
		}
	}
}

func TestGetNonACRRegistry(t *testing.T) {
	h := NewHelper()
	h.newCredential = func(azureCloud) (azcore.TokenCredential, error) {
		t.Fatal("credential should not be requested for non-ACR registries")
		return nil, nil
	}
	_, _, err := h.Get("gcr.io")
	if !credentials.IsErrCredentialsNotFound(err) {
		t.Fatalf("expected credentials-not-found error, got %v", err)
	}
}

// newTestHelper returns a helper whose exchange endpoint is the test server,
// reached through a transport that rewrites the ACR host to the server.
func newTestHelper(t *testing.T, srv *httptest.Server, cred *fakeCredential, vals map[string]string) *Helper {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, u.Host)
		},
	}
	return &Helper{
		newCredential: func(azureCloud) (azcore.TokenCredential, error) { return cred, nil },
		client:        &http.Client{Transport: transport},
		scheme:        "http",
		getenv:        env(vals),
	}
}

func TestGetExchangesToken(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/oauth2/exchange" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotForm = r.PostForm
		_ = json.NewEncoder(w).Encode(map[string]string{"refresh_token": "acr-refresh"})
	}))
	defer srv.Close()

	cred := &fakeCredential{token: "entra-access"}
	h := newTestHelper(t, srv, cred, map[string]string{"AZURE_TENANT_ID": "tenant-1"})

	user, secret, err := h.Get("myregistry.azurecr.io")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if user != TokenUsername || secret != "acr-refresh" {
		t.Errorf("Get = %q, %q; want %q, %q", user, secret, TokenUsername, "acr-refresh")
	}
	want := url.Values{
		"grant_type":   {"access_token"},
		"service":      {"myregistry.azurecr.io"},
		"access_token": {"entra-access"},
		"tenant":       {"tenant-1"},
	}
	for k, v := range want {
		if gotForm.Get(k) != v[0] {
			t.Errorf("form %s = %q; want %q", k, gotForm.Get(k), v[0])
		}
	}
	if len(cred.scopes) != 1 || cred.scopes[0] != publicCloud.armScope {
		t.Errorf("token scopes = %v; want [%s]", cred.scopes, publicCloud.armScope)
	}
}

func TestGetErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer srv.Close()

	t.Run("token error", func(t *testing.T) {
		boom := errors.New("no identity")
		h := newTestHelper(t, srv, &fakeCredential{err: boom}, nil)
		if _, _, err := h.Get("r.azurecr.io"); !errors.Is(err, boom) {
			t.Fatalf("expected wrapped token error, got %v", err)
		}
	})
	t.Run("exchange rejected", func(t *testing.T) {
		h := newTestHelper(t, srv, &fakeCredential{token: "t"}, nil)
		if _, _, err := h.Get("r.azurecr.io"); err == nil {
			t.Fatal("expected error when the exchange is rejected")
		}
	})
}

func TestInlineFederatedTokenRequiresIDs(t *testing.T) {
	h := &Helper{getenv: env(map[string]string{"AZURE_FEDERATED_TOKEN": "jwt"})}
	if _, err := h.defaultCredential(publicCloud); err == nil {
		t.Fatal("expected error without AZURE_TENANT_ID and AZURE_CLIENT_ID")
	}
	h.getenv = env(map[string]string{"AZURE_FEDERATED_TOKEN": "jwt", "AZURE_TENANT_ID": "t", "AZURE_CLIENT_ID": "c"})
	if _, err := h.defaultCredential(publicCloud); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
