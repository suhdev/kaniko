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

package runmount

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/suhdev/kaniko/pkg/util"
)

// withMounts runs f once without real mounts and, when the test runs with
// CAP_SYS_ADMIN, once with them.
func withMounts(t *testing.T, f func(t *testing.T, real bool)) {
	t.Helper()
	modes := []bool{false}
	if probeMountIn(t) {
		modes = append(modes, true)
	}
	for _, real := range modes {
		name := "copy"
		if real {
			name = "mount"
		}
		t.Run(name, func(t *testing.T) {
			old := canMount
			canMount = func() bool { return real }
			t.Cleanup(func() { canMount = old })
			f(t, real)
		})
	}
}

func probeMountIn(t *testing.T) bool {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if os.Mkdir(src, 0o700) != nil || os.Mkdir(dst, 0o700) != nil {
		return false
	}
	if mountFn(src, dst, "", 4096 /* MS_BIND */, "") != nil {
		return false
	}
	return unmountFn(dst) == nil
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ptr[T any](v T) *T { return &v }

func setup(t *testing.T, cfg *Config, req Request) *Session {
	t.Helper()
	s, err := cfg.Setup(req)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	return s
}

func closeSession(t *testing.T, s *Session) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestBindFromContext(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		ctx := t.TempDir()
		mustWrite(t, filepath.Join(ctx, "src", "a.txt"), "a")
		mustWrite(t, filepath.Join(ctx, "src", "secret.key"), "excluded")

		root := t.TempDir()
		parent := filepath.Join(root, "work")
		mustWrite(t, filepath.Join(parent, "in", "original"), "original")
		old := time.Unix(1_600_000_000, 0)
		if err := os.Chtimes(parent, old, old); err != nil {
			t.Fatal(err)
		}

		cfg := &Config{}
		s := setup(t, cfg, Request{
			Mounts:  []*instructions.Mount{{Type: instructions.MountTypeBind, Source: "src", Target: "in", ReadOnly: true}},
			WorkDir: parent,
			Context: util.FileContext{Root: ctx, ExcludedFiles: []string{"src/*.key"}},
		})
		target := filepath.Join(parent, "in")
		if got := mustRead(t, filepath.Join(target, "a.txt")); got != "a" {
			t.Errorf("a.txt = %q", got)
		}
		if _, err := os.Stat(filepath.Join(target, "secret.key")); !os.IsNotExist(err) {
			t.Errorf("file excluded by .dockerignore is mounted: %v", err)
		}
		if _, err := os.Stat(filepath.Join(target, "original")); !os.IsNotExist(err) {
			t.Errorf("the original content of the target is visible: %v", err)
		}
		closeSession(t, s)

		if got := mustRead(t, filepath.Join(target, "original")); got != "original" {
			t.Errorf("original content not restored: %q", got)
		}
		if _, err := os.Stat(filepath.Join(target, "a.txt")); !os.IsNotExist(err) {
			t.Errorf("mounted file left behind: %v", err)
		}
		fi, err := os.Stat(parent)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(old) {
			t.Errorf("parent mtime = %v, want %v", fi.ModTime(), old)
		}
		if got := mustRead(t, filepath.Join(ctx, "src", "a.txt")); got != "a" {
			t.Errorf("context changed: %q", got)
		}
	})
}

func TestBindReadOnlyMount(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		ctx := t.TempDir()
		mustWrite(t, filepath.Join(ctx, "file"), "x")
		target := filepath.Join(t.TempDir(), "missing", "parents", "in")
		s := setup(t, &Config{}, Request{
			Mounts:  []*instructions.Mount{{Type: instructions.MountTypeBind, Target: target, ReadOnly: true}},
			Context: util.FileContext{Root: ctx},
		})
		err := os.WriteFile(filepath.Join(target, "new"), []byte("y"), 0o644)
		if real && err == nil {
			t.Error("writing to a read-only bind mount succeeded")
		}
		closeSession(t, s)
		if _, err := os.Stat(filepath.Join(ctx, "new")); !os.IsNotExist(err) {
			t.Errorf("write reached the build context: %v", err)
		}
		if _, err := os.Stat(filepath.Dir(filepath.Dir(target))); !os.IsNotExist(err) {
			t.Errorf("created parent directories were not removed: %v", err)
		}
	})
}

func TestBindReadWriteDiscardsChanges(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		ctx := t.TempDir()
		mustWrite(t, filepath.Join(ctx, "file"), "x")
		target := filepath.Join(t.TempDir(), "in")
		s := setup(t, &Config{}, Request{
			Mounts:  []*instructions.Mount{{Type: instructions.MountTypeBind, Target: target}},
			Context: util.FileContext{Root: ctx},
		})
		mustWrite(t, filepath.Join(target, "file"), "changed")
		closeSession(t, s)
		if got := mustRead(t, filepath.Join(ctx, "file")); got != "x" {
			t.Errorf("write reached the build context: %q", got)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("target left behind: %v", err)
		}
	})
}

func TestBindFromStage(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		deps := t.TempDir()
		mustWrite(t, filepath.Join(deps, "1", "out", "bin"), "binary")
		target := filepath.Join(t.TempDir(), "in")
		cfg := &Config{DependencyDir: deps, Stages: map[string]string{"builder": "1"}}
		s := setup(t, cfg, Request{
			Mounts: []*instructions.Mount{{Type: instructions.MountTypeBind, From: "Builder", Source: "/out", Target: target, ReadOnly: true}},
		})
		if got := mustRead(t, filepath.Join(target, "bin")); got != "binary" {
			t.Errorf("bin = %q", got)
		}
		closeSession(t, s)

		_, err := cfg.Setup(Request{
			Mounts: []*instructions.Mount{{Type: instructions.MountTypeBind, From: "other", Target: target}},
		})
		if err == nil {
			t.Error("expected an error for a stage whose files are not available")
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("failed setup left the target behind: %v", err)
		}
	})
}

func TestBindSourceCannotEscape(t *testing.T) {
	ctx := t.TempDir()
	outside := filepath.Join(filepath.Dir(ctx), "outside-"+filepath.Base(ctx))
	mustWrite(t, filepath.Join(outside, "f"), "secret")
	t.Cleanup(func() { os.RemoveAll(outside) })
	target := filepath.Join(t.TempDir(), "in")
	old := canMount
	canMount = func() bool { return false }
	t.Cleanup(func() { canMount = old })
	_, err := (&Config{}).Setup(Request{
		Mounts:  []*instructions.Mount{{Type: instructions.MountTypeBind, Source: "../" + filepath.Base(outside), Target: target}},
		Context: util.FileContext{Root: ctx},
	})
	if err == nil {
		t.Fatal("expected a source outside the context to be missing")
	}
}

func TestTmpfs(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		target := filepath.Join(t.TempDir(), "scratch")
		mustWrite(t, filepath.Join(target, "kept"), "kept")
		s := setup(t, &Config{}, Request{
			Mounts: []*instructions.Mount{{Type: instructions.MountTypeTmpfs, Target: target, SizeLimit: 1 << 20}},
		})
		if _, err := os.Stat(filepath.Join(target, "kept")); !os.IsNotExist(err) {
			t.Errorf("tmpfs is not empty: %v", err)
		}
		mustWrite(t, filepath.Join(target, "scratch"), "x")
		closeSession(t, s)
		if _, err := os.Stat(filepath.Join(target, "scratch")); !os.IsNotExist(err) {
			t.Errorf("file written to tmpfs survived: %v", err)
		}
		if got := mustRead(t, filepath.Join(target, "kept")); got != "kept" {
			t.Errorf("covered file = %q", got)
		}
	})
}

func TestSecret(t *testing.T) {
	src := filepath.Join(t.TempDir(), "token")
	mustWrite(t, src, "s3cr3t")
	cfg := &Config{Secrets: map[string]Secret{"token": {File: src}}}
	dir := t.TempDir()

	target := filepath.Join(dir, "run", "secrets", "token")
	s := setup(t, cfg, Request{Mounts: []*instructions.Mount{
		{Type: instructions.MountTypeSecret, CacheID: "token", Target: target, Mode: ptr(uint64(0o440)), UID: ptr(uint64(1000))},
		{Type: instructions.MountTypeSecret, CacheID: "token", Env: ptr("TOKEN")},
		{Type: instructions.MountTypeSecret, CacheID: "absent"},
	}})
	if got := mustRead(t, target); got != "s3cr3t" {
		t.Errorf("secret file = %q", got)
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o440 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
	if env := s.Env(); len(env) != 1 || env[0] != "TOKEN=s3cr3t" {
		t.Errorf("env = %v", env)
	}
	closeSession(t, s)
	if _, err := os.Stat(filepath.Join(dir, "run")); !os.IsNotExist(err) {
		t.Errorf("secret directory left behind: %v", err)
	}

	_, err = cfg.Setup(Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeSecret, CacheID: "absent", Required: true}}})
	if err == nil || !strings.Contains(err.Error(), `secret "absent" is required`) {
		t.Errorf("missing required secret: err = %v", err)
	}
}

func TestSecretDefaultTarget(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("writes to /run/secrets")
	}
	if _, err := os.Stat("/run/secrets"); err == nil {
		t.Skip("/run/secrets exists on this machine")
	}
	t.Setenv("KANIKO_TEST_SECRET", "value")
	cfg := &Config{Secrets: map[string]Secret{"api": {Env: "KANIKO_TEST_SECRET"}}}
	s := setup(t, cfg, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeSecret, CacheID: "api"}}})
	if got := mustRead(t, "/run/secrets/api"); got != "value" {
		t.Errorf("secret = %q", got)
	}
	closeSession(t, s)
	if _, err := os.Stat("/run/secrets"); !os.IsNotExist(err) {
		t.Errorf("/run/secrets left behind: %v", err)
	}
}

func TestCache(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		cfg := &Config{CacheDir: t.TempDir()}
		target := filepath.Join(t.TempDir(), "root", ".cache")
		mount := &instructions.Mount{Type: instructions.MountTypeCache, Target: target, UID: ptr(uint64(1000))}

		s := setup(t, cfg, Request{Mounts: []*instructions.Mount{mount}})
		mustWrite(t, filepath.Join(target, "pkg"), "downloaded")
		closeSession(t, s)
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("cache contents left at the target: %v", err)
		}

		s = setup(t, cfg, Request{Mounts: []*instructions.Mount{mount}})
		if got := mustRead(t, filepath.Join(target, "pkg")); got != "downloaded" {
			t.Errorf("second build does not see the cache: %q", got)
		}
		fi, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		// Only root can give files away to another user.
		if uid := fi.Sys().(*syscall.Stat_t).Uid; os.Geteuid() == 0 && uid != 1000 {
			t.Errorf("cache owner = %d, want 1000", uid)
		}
		closeSession(t, s)

		// Another id is another cache.
		other := &instructions.Mount{Type: instructions.MountTypeCache, CacheID: "other", Target: target}
		s = setup(t, cfg, Request{Mounts: []*instructions.Mount{other}})
		if _, err := os.Stat(filepath.Join(target, "pkg")); !os.IsNotExist(err) {
			t.Errorf("cache id other sees the default cache: %v", err)
		}
		closeSession(t, s)
	})
}

func TestCachePrivateWhileInUse(t *testing.T) {
	old := canMount
	canMount = func() bool { return false }
	t.Cleanup(func() { canMount = old })

	cfg := &Config{CacheDir: t.TempDir()}
	t1 := filepath.Join(t.TempDir(), "c")
	t2 := filepath.Join(t.TempDir(), "c")
	first := setup(t, cfg, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeCache, CacheID: "x", Target: t1}}})
	mustWrite(t, filepath.Join(t1, "f"), "1")

	second := setup(t, cfg, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeCache, CacheID: "x", Target: t2, CacheSharing: instructions.MountSharingPrivate}}})
	if _, err := os.Stat(filepath.Join(t2, "f")); !os.IsNotExist(err) {
		t.Errorf("private cache in use is shared: %v", err)
	}
	closeSession(t, second)
	closeSession(t, first)
}

func TestCacheFrom(t *testing.T) {
	old := canMount
	canMount = func() bool { return false }
	t.Cleanup(func() { canMount = old })
	deps := t.TempDir()
	mustWrite(t, filepath.Join(deps, "0", "seed", "f"), "seeded")
	cfg := &Config{CacheDir: t.TempDir(), DependencyDir: deps}
	target := filepath.Join(t.TempDir(), "c")
	s := setup(t, cfg, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeCache, From: "0", Source: "seed", Target: target}}})
	if got := mustRead(t, filepath.Join(target, "f")); got != "seeded" {
		t.Errorf("f = %q", got)
	}
	closeSession(t, s)
}

func TestPruneCache(t *testing.T) {
	old := canMount
	canMount = func() bool { return false }
	t.Cleanup(func() { canMount = old })
	cfg := &Config{CacheDir: t.TempDir()}
	for i, id := range []string{"old", "new"} {
		target := filepath.Join(t.TempDir(), id)
		s := setup(t, cfg, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeCache, CacheID: id, Target: target}}})
		mustWrite(t, filepath.Join(target, "data"), strings.Repeat("x", 1000))
		closeSession(t, s)
		stamp := time.Now().Add(time.Duration(i-10) * time.Hour)
		lock, _ := filepath.Glob(filepath.Join(cfg.CacheDir, "*"+lockSuffix))
		for _, l := range lock {
			if strings.HasSuffix(mustRead(t, strings.TrimSuffix(l, lockSuffix)+idSuffix), id) {
				_ = os.Chtimes(l, stamp, stamp)
			}
		}
	}
	if err := PruneCache(cfg.CacheDir, 1500); err != nil {
		t.Fatal(err)
	}
	ids, _ := filepath.Glob(filepath.Join(cfg.CacheDir, "*"+idSuffix))
	if len(ids) != 1 || mustRead(t, ids[0]) != "new" {
		var left []string
		for _, p := range ids {
			left = append(left, mustRead(t, p))
		}
		t.Errorf("caches left = %v, want [new]", left)
	}
}

func TestNestedMounts(t *testing.T) {
	withMounts(t, func(t *testing.T, real bool) {
		ctx := t.TempDir()
		mustWrite(t, filepath.Join(ctx, "package.json"), "{}")
		cfg := &Config{CacheDir: t.TempDir()}
		app := filepath.Join(t.TempDir(), "app")
		s := setup(t, cfg, Request{
			// The child comes first, and is still mounted after its parent.
			Mounts: []*instructions.Mount{
				{Type: instructions.MountTypeCache, Target: filepath.Join(app, "node_modules")},
				{Type: instructions.MountTypeBind, Target: app},
			},
			Context: util.FileContext{Root: ctx},
		})
		if _, err := os.Stat(filepath.Join(app, "package.json")); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(filepath.Join(app, "node_modules")); err != nil {
			t.Error(err)
		}
		closeSession(t, s)
		if _, err := os.Stat(app); !os.IsNotExist(err) {
			t.Errorf("app left behind: %v", err)
		}
	})
}

func TestSSHKeyFile(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{SSH: map[string]SSHSource{"default": {Paths: []string{keyFile}}}}
	target := filepath.Join(t.TempDir(), "agent.sock")
	s := setup(t, cfg, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeSSH, Target: target}}})
	if env := s.Env(); len(env) != 1 || env[0] != "SSH_AUTH_SOCK="+target {
		t.Errorf("env = %v", env)
	}
	keys := listKeys(t, target)
	if len(keys) != 1 || keys[0].Type() != ssh.KeyAlgoED25519 {
		t.Errorf("keys = %v", keys)
	}

	// A forwarded agent socket is proxied.
	proxied := filepath.Join(t.TempDir(), "proxied.sock")
	cfg2 := &Config{SSH: map[string]SSHSource{"default": {Paths: []string{target}}}}
	s2 := setup(t, cfg2, Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeSSH, Target: proxied}}})
	if keys := listKeys(t, proxied); len(keys) != 1 {
		t.Errorf("proxied keys = %v", keys)
	}
	closeSession(t, s2)
	closeSession(t, s)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("socket left behind: %v", err)
	}

	if _, err := cfg.Setup(Request{Mounts: []*instructions.Mount{{Type: instructions.MountTypeSSH, CacheID: "other", Required: true, Target: target}}}); err == nil {
		t.Error("expected an error for a missing required SSH agent")
	}
}

func listKeys(t *testing.T, sock string) []*agent.Key {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	keys, err := agent.NewClient(c).List()
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestResolveTarget(t *testing.T) {
	for _, tt := range []struct {
		target, workdir, want string
		wantErr               bool
	}{
		{target: "/a/b/", want: "/a/b"},
		{target: "cache", workdir: "/src", want: "/src/cache"},
		{target: "cache", want: "/cache"},
		{target: "/", wantErr: true},
		{target: "..", workdir: "/", wantErr: true},
		{target: "/kaniko/x", wantErr: true},
	} {
		got, err := resolveTarget(tt.target, tt.workdir)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("resolveTarget(%q, %q) = %q, %v", tt.target, tt.workdir, got, err)
		}
	}
}

func TestParseSecret(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	mustWrite(t, file, "x")
	t.Setenv("MY_TOKEN", "t")
	for _, tt := range []struct {
		value   string
		id      string
		want    Secret
		wantErr bool
	}{
		{value: "id=a,src=" + file, id: "a", want: Secret{File: file}},
		{value: "id=a,source=" + file, id: "a", want: Secret{File: file}},
		{value: "id=a,env=MY_TOKEN", id: "a", want: Secret{Env: "MY_TOKEN"}},
		{value: "id=MY_TOKEN", id: "MY_TOKEN", want: Secret{Env: "MY_TOKEN"}},
		{value: "type=env,id=a,src=MY_TOKEN", id: "a", want: Secret{Env: "MY_TOKEN"}},
		{value: "type=file,id=a,src=" + file, id: "a", want: Secret{File: file}},
		{value: "id=a,env=UNSET_VARIABLE_FOR_TEST", wantErr: true},
		{value: "id=a,src=/does/not/exist", wantErr: true},
		{value: "src=" + file, wantErr: true},
		{value: "id=a,bogus=1", wantErr: true},
		{value: "id=a,type=s3", wantErr: true},
	} {
		id, got, err := ParseSecret(tt.value)
		if (err != nil) != tt.wantErr || id != tt.id || got != tt.want {
			t.Errorf("ParseSecret(%q) = %q, %+v, %v", tt.value, id, got, err)
		}
	}
}

func TestParseSSH(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	mustWrite(t, key, "k")
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	sock := l.Addr().String()

	t.Setenv("SSH_AUTH_SOCK", sock)
	if id, src, err := ParseSSH("default"); err != nil || id != "default" || len(src.Paths) != 1 || src.Paths[0] != sock {
		t.Errorf("ParseSSH(default) = %q, %v, %v", id, src, err)
	}
	if id, src, err := ParseSSH("git=" + key + "," + key); err != nil || id != "git" || len(src.Paths) != 2 {
		t.Errorf("ParseSSH(keys) = %q, %v, %v", id, src, err)
	}
	if _, _, err := ParseSSH("x=" + sock + "," + key); err == nil {
		t.Error("expected an error for a socket combined with keys")
	}
	if _, _, err := ParseSSH("x=/does/not/exist"); err == nil {
		t.Error("expected an error for a missing path")
	}
	t.Setenv("SSH_AUTH_SOCK", "")
	if _, _, err := ParseSSH("default"); err == nil {
		t.Error("expected an error without SSH_AUTH_SOCK")
	}
}

func TestCacheOnAnotherFilesystem(t *testing.T) {
	if !probeMountIn(t) {
		t.Skip("needs CAP_SYS_ADMIN to mount a tmpfs")
	}
	old := canMount
	canMount = func() bool { return false }
	t.Cleanup(func() { canMount = old })

	cacheDir := t.TempDir()
	if err := mountFn("tmpfs", cacheDir, "tmpfs", 0, ""); err != nil {
		t.Skipf("mounting tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = unmountFn(cacheDir) })
	cfg := &Config{CacheDir: cacheDir}
	target := filepath.Join(t.TempDir(), "c")
	m := &instructions.Mount{Type: instructions.MountTypeCache, Target: target}

	s := setup(t, cfg, Request{Mounts: []*instructions.Mount{m}})
	mustWrite(t, filepath.Join(target, "f"), "copied back")
	closeSession(t, s)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target left behind: %v", err)
	}
	s = setup(t, cfg, Request{Mounts: []*instructions.Mount{m}})
	if got := mustRead(t, filepath.Join(target, "f")); got != "copied back" {
		t.Errorf("f = %q", got)
	}
	closeSession(t, s)
}

func TestIgnoreRoot(t *testing.T) {
	dir := t.TempDir()
	if got := IgnoreRoot(filepath.Join(dir, "mounts")); got != filepath.Join(dir, "mounts") {
		t.Errorf("existing parent: %s", got)
	}
	if got := IgnoreRoot(filepath.Join(dir, "cache", "a", "mounts")); got != filepath.Join(dir, "cache") {
		t.Errorf("missing parents: %s", got)
	}
}
