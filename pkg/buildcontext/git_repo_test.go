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

package buildcontext

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	kConfig "github.com/suhdev/kaniko/pkg/config"
	"golang.org/x/crypto/ssh"
)

// gitServer serves bare repositories under root with git-http-backend,
// behind basic auth (user "ci", password "s3cret"), like a private forge.
func gitServer(t *testing.T, root string) string {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git not available: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available: %v", err)
	}
	h := &cgi.Handler{
		Path: backend,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "ci" || p != "s3cret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		// Allow the local file:// submodule add below.
		"GIT_ALLOW_PROTOCOL=file:http")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestGitContextPrivateRepoWithSubmodules clones a private repository that
// has a private submodule, shallowly, and uses a subdirectory as the
// context, the way `--context git://host/app.git#refs/heads/main:docker
// --git recurse-submodules=true --git depth=1` does.
func TestGitContextPrivateRepoWithSubmodules(t *testing.T) {
	root := t.TempDir()
	host := gitServer(t, root)
	work := t.TempDir()

	// The submodule repository.
	lib := filepath.Join(work, "lib")
	run(t, work, "init", "-q", "-b", "main", lib)
	writeFile(t, filepath.Join(lib, "lib.txt"), "library\n")
	run(t, lib, "add", ".")
	run(t, lib, "commit", "-qm", "lib")
	run(t, work, "clone", "-q", "--bare", lib, filepath.Join(root, "lib.git"))

	// The application repository, with history and the submodule.
	app := filepath.Join(work, "app")
	run(t, work, "init", "-q", "-b", "main", app)
	writeFile(t, filepath.Join(app, "docker", "Dockerfile"), "FROM scratch\n")
	run(t, app, "add", ".")
	run(t, app, "commit", "-qm", "one")
	writeFile(t, filepath.Join(app, "docker", "Dockerfile"), "FROM scratch\nCOPY vendor/lib/lib.txt /\n")
	run(t, app, "add", ".")
	run(t, app, "commit", "-qm", "two")
	run(t, app, "-c", "protocol.file.allow=always", "submodule", "add", "-q", filepath.Join(root, "lib.git"), "docker/vendor/lib")
	// Point the submodule at the private HTTP URL, as a real repo would.
	run(t, app, "config", "-f", ".gitmodules", "submodule.docker/vendor/lib.url", "http://"+host+"/lib.git")
	run(t, app, "add", ".")
	run(t, app, "commit", "-qm", "three")
	run(t, work, "clone", "-q", "--bare", app, filepath.Join(root, "app.git"))

	t.Setenv(gitPullMethodEnvKey, gitPullMethodHTTP)
	ctx := host + "/app.git#refs/heads/main:docker"

	unpack := func(opts BuildOptions) (string, error) {
		old := kConfig.BuildContextDir
		kConfig.BuildContextDir = filepath.Join(t.TempDir(), "buildcontext")
		t.Cleanup(func() { kConfig.BuildContextDir = old })
		g := &Git{context: ctx, opts: opts}
		return g.UnpackTarFromBuildContext()
	}

	// Without credentials the clone is refused.
	if _, err := unpack(BuildOptions{GitRecurseSubmodules: true}); err == nil {
		t.Fatal("cloning a private repository without credentials succeeded")
	}

	// With a token file (password) and GIT_USERNAME.
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeFile(t, tokenFile, "s3cret\n")
	t.Setenv(gitAuthUsernameEnvKey, "ci")
	dir, err := unpack(BuildOptions{GitRecurseSubmodules: true, GitDepth: 1, GitTokenFile: tokenFile})
	if err != nil {
		t.Fatalf("git context: %v", err)
	}
	if filepath.Base(dir) != "docker" {
		t.Errorf("context dir %s is not the docker subdirectory", dir)
	}
	b, err := os.ReadFile(filepath.Join(dir, "vendor", "lib", "lib.txt"))
	if err != nil || string(b) != "library\n" {
		t.Fatalf("submodule not checked out: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	// depth=1: only the tip commit was fetched.
	shallow, err := os.ReadFile(filepath.Join(filepath.Dir(dir), ".git", "shallow"))
	if err != nil || len(strings.Fields(string(shallow))) != 1 {
		t.Errorf("expected a shallow clone with one commit, .git/shallow = %q (%v)", shallow, err)
	}

	// With GIT_USERNAME/GIT_PASSWORD, a missing subdirectory is an error.
	t.Setenv(gitAuthPasswordEnvKey, "s3cret")
	ctx = host + "/app.git#refs/heads/main:nope"
	if _, err := unpack(BuildOptions{}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("want a missing-subdirectory error, got %v", err)
	}
	ctx = host + "/app.git#refs/heads/main:../../etc"
	if dir, err := unpack(BuildOptions{}); err == nil && !strings.HasPrefix(dir, kConfig.BuildContextDir) {
		t.Fatalf("subdirectory escaped the clone: %s", dir)
	}
}

func TestParseGitContext(t *testing.T) {
	for in, want := range map[string]gitSource{
		"github.com/a/b.git":                        {repo: "github.com/a/b.git"},
		"github.com/a/b.git#refs/heads/dev":         {repo: "github.com/a/b.git", ref: "refs/heads/dev"},
		"github.com/a/b.git#refs/heads/dev:ctx/x":   {repo: "github.com/a/b.git", ref: "refs/heads/dev", subdir: "ctx/x"},
		"github.com/a/b.git#:ctx":                   {repo: "github.com/a/b.git", subdir: "ctx"},
		"github.com/a/b.git#refs/pull/1/head#abc:d": {repo: "github.com/a/b.git", ref: "refs/pull/1/head", commit: "abc", subdir: "d"},
	} {
		if got := parseGitContext(in); got != want {
			t.Errorf("parseGitContext(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestGitURL(t *testing.T) {
	for _, tc := range []struct{ repo, method, want string }{
		{"github.com/a/b.git", "https", "https://github.com/a/b.git"},
		{"github.com/a/b.git", "ssh", "ssh://git@github.com/a/b.git"},
		{"git@github.com:a/b.git", "ssh", "ssh://git@github.com/a/b.git"},
		{"me@host:2222/a/b.git", "ssh", "ssh://me@host:2222/a/b.git"},
	} {
		if got := gitURL(tc.repo, tc.method); got != tc.want {
			t.Errorf("gitURL(%q, %q) = %q, want %q", tc.repo, tc.method, got, tc.want)
		}
	}
}

func TestGitSSHAuth(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	writeFile(t, keyFile, string(pem.EncodeToMemory(block)))
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, knownHosts, "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("SSH_KNOWN_HOSTS", "")

	if _, err := getGitSSHAuth("ssh://git@example.com/a.git", BuildOptions{GitSSHKey: keyFile}); err == nil || !strings.Contains(err.Error(), "known_hosts") {
		t.Fatalf("want a known_hosts error, got %v", err)
	}
	auth, err := getGitSSHAuth("ssh://deploy@example.com/a.git", BuildOptions{GitSSHKey: keyFile, GitKnownHosts: knownHosts})
	if err != nil {
		t.Fatal(err)
	}
	pk, ok := auth.(*gitssh.PublicKeys)
	if !ok || pk.User != "deploy" || pk.HostKeyCallback == nil {
		t.Fatalf("unexpected auth %#v", auth)
	}
	if _, err := getGitSSHAuth("ssh://git@example.com/a.git", BuildOptions{GitKnownHosts: knownHosts}); err == nil {
		t.Fatal("want an error without a key or agent")
	}
}
