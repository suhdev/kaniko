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

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/suhdev/kaniko/pkg/config"
)

// basicAuthRegistry is an in-process registry that requires user:secret.
func basicAuthRegistry(t *testing.T) string {
	t.Helper()
	inner := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "secret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`))
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestLoginWritesDockerConfig(t *testing.T) {
	host := basicAuthRegistry(t)
	dir := filepath.Join(t.TempDir(), "docker")
	ro := &config.RegistryOptions{}
	var out bytes.Buffer

	err := login(context.Background(), host, loginOptions{username: "user", password: "wrong", configDir: dir, verify: true}, ro, &out)
	if err == nil {
		t.Fatal("login with a wrong password succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("config.json written after a failed login: %v", err)
	}

	if err := login(context.Background(), host, loginOptions{username: "user", password: "secret", configDir: dir, verify: true}, ro, &out); err != nil {
		t.Fatalf("login: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Auths map[string]struct{ Auth string } `json:"auths"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Auths[host].Auth == "" {
		t.Fatalf("no auth saved for %s: %s", host, b)
	}

	// The saved credentials are what builds use: push and pull through the
	// default keychain.
	t.Setenv("DOCKER_CONFIG", dir)
	ref, err := name.ParseReference(host + "/app:1")
	if err != nil {
		t.Fatal(err)
	}
	img, _ := random.Image(64, 1)
	if err := remote.Write(ref, img, remote.WithAuthFromKeychain(authn.DefaultKeychain)); err != nil {
		t.Fatalf("push with saved credentials: %v", err)
	}
	if err := remote.Write(ref, img); err == nil {
		t.Fatal("anonymous push succeeded; the registry does not check auth")
	}

	out.Reset()
	if err := logout(host, dir, &out); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "config.json"))
	if strings.Contains(string(b), host) {
		t.Errorf("credentials still present after logout: %s", b)
	}
}

func TestLoginWithoutVerify(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := login(context.Background(), "docker.io", loginOptions{username: "u", password: "p", configDir: dir}, &config.RegistryOptions{}, &out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if !strings.Contains(string(b), dockerHubAuthKey) {
		t.Errorf("Docker Hub credentials not saved under %s: %s", dockerHubAuthKey, b)
	}
}

func TestAuthKey(t *testing.T) {
	for in, want := range map[string]string{
		"docker.io":                   dockerHubAuthKey,
		"index.docker.io":             dockerHubAuthKey,
		"https://index.docker.io/v1/": dockerHubAuthKey,
		"registry.example.com":        "registry.example.com",
		"https://ghcr.io":             "ghcr.io",
		"localhost:5000/":             "localhost:5000",
	} {
		got, _, err := authKey(in)
		if err != nil || got != want {
			t.Errorf("authKey(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, _, err := authKey("ghcr.io/org/repo"); err == nil {
		t.Error("a repository path must be rejected")
	}
}
