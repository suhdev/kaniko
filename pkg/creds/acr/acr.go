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

// Package acr implements a Docker credential helper for Azure Container
// Registry that authenticates with Microsoft Entra ID through azidentity.
//
// It replaces the unmaintained github.com/chrismellard/docker-credential-acr-env
// helper, which relied on the deprecated go-autorest libraries, and keeps its
// behavior: an Entra ID access token is exchanged at the registry's
// /oauth2/exchange endpoint for an ACR refresh token, which is returned as an
// identity token.
//
// Credentials are discovered the same way as azidentity's
// DefaultAzureCredential: AZURE_CLIENT_ID/AZURE_CLIENT_SECRET/AZURE_TENANT_ID
// (or a client certificate), workload identity (AZURE_FEDERATED_TOKEN_FILE),
// managed identity and the Azure CLI. For compatibility with acr-env an inline
// AZURE_FEDERATED_TOKEN is also accepted. AZURE_ENVIRONMENT selects a sovereign
// cloud (AzureChinaCloud, AzureUSGovernmentCloud); when it is unset the cloud is
// inferred from the registry's domain.
package acr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/docker/docker-credential-helpers/credentials"
)

// TokenUsername is the username Docker clients use to signal that the secret is
// an identity (refresh) token rather than a password.
const TokenUsername = "<token>"

const defaultTimeout = 30 * time.Second

// azureCloud describes the endpoints of one Azure cloud.
type azureCloud struct {
	config cloud.Configuration
	// armScope is the OAuth scope for Azure Resource Manager, which ACR
	// accepts when exchanging an Entra ID token for a refresh token.
	armScope string
}

var (
	publicCloud = azureCloud{config: cloud.AzurePublic, armScope: "https://management.azure.com/.default"}
	chinaCloud  = azureCloud{config: cloud.AzureChina, armScope: "https://management.chinacloudapi.cn/.default"}
	govCloud    = azureCloud{config: cloud.AzureGovernment, armScope: "https://management.usgovcloudapi.net/.default"}
)

// registrySuffixes maps ACR login server domains to the cloud that hosts them.
var registrySuffixes = map[string]azureCloud{
	".azurecr.io": publicCloud,
	".azurecr.cn": chinaCloud,
	".azurecr.us": govCloud,
	// Azure Germany has been retired, but the suffix is kept so that its
	// registries are still recognized.
	".azurecr.de": publicCloud,
}

// Helper is a credentials.Helper for Azure Container Registry.
type Helper struct {
	// newCredential builds the Entra ID credential for a cloud. It is a field
	// so tests can substitute a fake.
	newCredential func(azureCloud) (azcore.TokenCredential, error)
	// client is used for the token exchange.
	client *http.Client
	// scheme is the URL scheme of the exchange endpoint ("https" except in tests).
	scheme string
	// getenv reads the environment; replaced in tests.
	getenv func(string) string
}

var _ credentials.Helper = (*Helper)(nil)

// NewHelper returns an ACR credential helper that discovers Entra ID
// credentials from the environment.
func NewHelper() *Helper {
	h := &Helper{
		client: &http.Client{Timeout: defaultTimeout},
		scheme: "https",
		getenv: os.Getenv,
	}
	h.newCredential = h.defaultCredential
	return h
}

// Add is not supported.
func (h *Helper) Add(*credentials.Credentials) error {
	return errors.New("add is unimplemented")
}

// Delete is not supported.
func (h *Helper) Delete(string) error {
	return errors.New("delete is unimplemented")
}

// List is not supported.
func (h *Helper) List() (map[string]string, error) {
	return nil, errors.New("list is unimplemented")
}

// Get returns an ACR refresh token for serverURL.
func (h *Helper) Get(serverURL string) (string, string, error) {
	host, ok := registryHost(serverURL)
	if !ok {
		return "", "", credentials.NewErrCredentialsNotFound()
	}
	ac := h.cloudFor(host)

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	cred, err := h.newCredential(ac)
	if err != nil {
		return "", "", fmt.Errorf("creating Azure credential: %w", err)
	}
	tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{ac.armScope}})
	if err != nil {
		return "", "", fmt.Errorf("acquiring Microsoft Entra ID token: %w", err)
	}
	refresh, err := h.exchange(ctx, host, tok.Token)
	if err != nil {
		return "", "", fmt.Errorf("acquiring refresh token for %s: %w", host, err)
	}
	return TokenUsername, refresh, nil
}

// registryHost returns the host name of serverURL if it is an ACR login server.
func registryHost(serverURL string) (string, bool) {
	s := serverURL
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	for suffix := range registrySuffixes {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return host, true
		}
	}
	return "", false
}

func (h *Helper) cloudFor(host string) azureCloud {
	switch strings.ToLower(h.getenv("AZURE_ENVIRONMENT")) {
	case "azurechinacloud":
		return chinaCloud
	case "azureusgovernmentcloud", "azureusgovernment":
		return govCloud
	case "azurepubliccloud", "azurecloud":
		return publicCloud
	}
	for suffix, c := range registrySuffixes {
		if strings.HasSuffix(host, suffix) {
			return c
		}
	}
	return publicCloud
}

func (h *Helper) defaultCredential(ac azureCloud) (azcore.TokenCredential, error) {
	opts := azcore.ClientOptions{Cloud: ac.config}
	// acr-env accepted an inline federated token; azidentity only reads it
	// from a file, so handle the inline form explicitly.
	if assertion := h.getenv("AZURE_FEDERATED_TOKEN"); assertion != "" {
		tenant, client := h.getenv("AZURE_TENANT_ID"), h.getenv("AZURE_CLIENT_ID")
		if tenant == "" || client == "" {
			return nil, errors.New("AZURE_FEDERATED_TOKEN requires AZURE_TENANT_ID and AZURE_CLIENT_ID")
		}
		return azidentity.NewClientAssertionCredential(tenant, client,
			func(context.Context) (string, error) { return assertion, nil },
			&azidentity.ClientAssertionCredentialOptions{ClientOptions: opts})
	}
	return azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{
		ClientOptions: opts,
		TenantID:      h.getenv("AZURE_TENANT_ID"),
	})
}

// exchange trades an Entra ID access token for an ACR refresh token.
// See https://github.com/Azure/acr/blob/main/docs/AAD-OAuth.md.
func (h *Helper) exchange(ctx context.Context, host, accessToken string) (string, error) {
	form := url.Values{
		"grant_type":   {"access_token"},
		"service":      {host},
		"access_token": {accessToken},
	}
	if tenant := h.getenv("AZURE_TENANT_ID"); tenant != "" {
		form.Set("tenant", tenant)
	}
	endpoint := (&url.URL{Scheme: h.scheme, Host: host, Path: "/oauth2/exchange"}).String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token exchange returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var out struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("decoding token exchange response: %w", err)
	}
	if out.RefreshToken == "" {
		return "", errors.New("token exchange response has no refresh_token")
	}
	return out.RefreshToken, nil
}
