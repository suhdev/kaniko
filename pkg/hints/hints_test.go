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

package hints

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/suhdev/kaniko/pkg/dockerfile"
)

// registryError is the error go-containerregistry returns for a registry
// answer with status and body.
func registryError(t *testing.T, status int, body string) error {
	t.Helper()
	err := transport.CheckError(&http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    httptest.NewRequest(http.MethodGet, "https://registry.example/v2/app/manifests/latest", nil),
	}, http.StatusOK)
	if err == nil {
		t.Fatal("CheckError returned nil")
	}
	return fmt.Errorf("pushing image: %w", err)
}

func runError(t *testing.T, script string) error {
	t.Helper()
	err := exec.Command("sh", "-c", script).Run()
	if err == nil {
		t.Fatalf("%q did not fail", script)
	}
	return fmt.Errorf("failed to execute command: %w", err)
}

func tlsError(t *testing.T) error {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	// The default client does not trust the test server's certificate.
	_, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{}}}).Get(srv.URL)
	if err == nil {
		t.Fatal("request to an untrusted server succeeded")
	}
	return err
}

func connRefused(t *testing.T) error {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	_, err = (&http.Client{Transport: &http.Transport{Proxy: nil}}).Get("http://" + addr + "/v2/")
	if err == nil {
		t.Fatal("request to a closed port succeeded")
	}
	return err
}

func permissionError(t *testing.T) error {
	t.Helper()
	if os.Geteuid() == 0 {
		return &fs.PathError{Op: "open", Path: "/kaniko/0/file", Err: syscall.EACCES}
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := os.Create(filepath.Join(dir, "f"))
	if err == nil {
		t.Fatal("create in a read-only directory succeeded")
	}
	return err
}

func TestFor(t *testing.T) {
	unsupported := dockerfile.ReportUnsupportedFeatures([]dockerfile.UnsupportedFeature{{
		Line: 3, Instruction: "RUN --device=/dev/fuse true", Feature: "RUN --device", Severity: dockerfile.SeverityError,
	}}, false)
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"unsupported Dockerfile feature", fmt.Errorf("parsing: %w", unsupported), UnsupportedFeatures},
		{"401 from the registry", registryError(t, http.StatusUnauthorized,
			`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`), RegistryUnauthorized},
		{"403 from the registry", registryError(t, http.StatusForbidden,
			`{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`), RegistryDenied},
		{"unknown manifest", registryError(t, http.StatusNotFound,
			`{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}`), ImageNotFound},
		{"unknown repository", registryError(t, http.StatusNotFound,
			`{"errors":[{"code":"NAME_UNKNOWN","message":"repository name not known to registry"}]}`), ImageNotFound},
		{"rate limited", registryError(t, http.StatusTooManyRequests,
			`{"errors":[{"code":"TOOMANYREQUESTS","message":"You have reached your pull rate limit."}]}`), RateLimited},
		{"untrusted certificate", tlsError(t), TLSFailure},
		{"connection refused", connRefused(t), NetworkFailure},
		{"unknown host", fmt.Errorf("GET: %w", &net.DNSError{Err: "no such host", Name: "registry.invalid", IsNotFound: true}), NetworkFailure},
		{"disk full", fmt.Errorf("extracting layer: %w", &fs.PathError{Op: "write", Path: "/usr/lib/x.so", Err: syscall.ENOSPC}), DiskFull},
		{"foreign binary", fmt.Errorf("starting command: %w", &fs.PathError{Op: "fork/exec", Path: "/bin/sh", Err: syscall.ENOEXEC}), ExecFormat},
		{"permission denied", permissionError(t), PermissionDenied},
		{"command not found", runError(t, "exit 127"), CommandNotFound},
		{"killed", runError(t, "kill -9 $$"), OutOfMemory},
		{"command failed", runError(t, "exit 3"), RunFailed},
		{"missing file", fmt.Errorf("COPY: %w", &fs.PathError{Op: "stat", Path: "/workspace/app.jar", Err: syscall.ENOENT}), FileNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, ok := For(tt.err)
			if !ok {
				t.Fatalf("no hint for %v", tt.err)
			}
			if h.ID != tt.want {
				t.Errorf("hint for %v is %s, want %s", tt.err, h.ID, tt.want)
			}
			if h.Text == "" {
				t.Error("hint has no text")
			}
		})
	}
}

func TestForUnknownError(t *testing.T) {
	if h, ok := For(fmt.Errorf("something odd")); ok {
		t.Errorf("got hint %s for an unknown error", h.ID)
	}
	if _, ok := For(nil); ok {
		t.Error("got a hint for nil")
	}
}

// TestTroubleshootingGuide checks that every hint has a section in the
// guide that its URL points to.
func TestTroubleshootingGuide(t *testing.T) {
	guide, err := os.ReadFile("../../docs/troubleshooting.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range IDs() {
		if !bytes.Contains(guide, []byte(`<a id="`+id+`"></a>`)) {
			t.Errorf("docs/troubleshooting.md has no section anchored %q", id)
		}
	}
}
