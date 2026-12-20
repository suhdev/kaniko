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

package commands

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"

	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/util"
)

func runAdd(t *testing.T, line, contextDir string) error {
	t.Helper()
	a := &AddCommand{
		cmd:         parseInstruction(t, line).(*instructions.AddCommand),
		fileContext: util.FileContext{Root: contextDir},
	}
	return a.ExecuteCommand(&v1.Config{}, dockerfile.NewBuildArgs(nil))
}

func tarBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func useTempKanikoDir(t *testing.T) {
	orig := kConfig.KanikoDir
	kConfig.KanikoDir = t.TempDir()
	t.Cleanup(func() { kConfig.KanikoDir = orig })
}

func TestAddChecksum(t *testing.T) {
	content := []byte("remote content\n")
	sum := sha256.Sum256(content)
	good := "sha256:" + hex.EncodeToString(sum[:])
	bad := "sha256:" + strings.Repeat("0", 64)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(content)
	}))
	defer srv.Close()

	dest := t.TempDir()
	if err := runAdd(t, "ADD --checksum="+good+" "+srv.URL+"/file "+dest+"/good", t.TempDir()); err != nil {
		t.Fatalf("matching checksum: %v", err)
	}
	assertFile(t, filepath.Join(dest, "good"), string(content), 0o600, 0, 0)

	err := runAdd(t, "ADD --checksum="+bad+" "+srv.URL+"/file "+dest+"/bad", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected a checksum mismatch, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "bad")); !os.IsNotExist(err) {
		t.Errorf("file with a bad checksum was kept: %v", err)
	}

	err = runAdd(t, "ADD --checksum=md5:abc "+srv.URL+"/file "+dest+"/invalid", t.TempDir())
	if err == nil {
		t.Fatal("expected an invalid checksum to fail")
	}

	ctx := t.TempDir()
	writeFiles(t, ctx, map[string]string{"local": "l"})
	if err := runAdd(t, "ADD --checksum="+good+" local "+dest+"/local", ctx); err == nil {
		t.Fatal("expected --checksum with a local source to fail")
	}
}

func TestAddUnpack(t *testing.T) {
	useTempKanikoDir(t)
	archive := tarBytes(t, map[string]string{"inside.txt": "inside"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()

	// Remote archives are only unpacked with --unpack=true.
	dest := t.TempDir()
	if err := runAdd(t, "ADD "+srv.URL+"/a.tar "+dest+"/", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, dest); strings.Join(got, ",") != "a.tar" {
		t.Errorf("without --unpack: files = %v", got)
	}
	dest = t.TempDir()
	if err := runAdd(t, "ADD --unpack=true "+srv.URL+"/a.tar "+dest+"/", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, dest); strings.Join(got, ",") != "inside.txt" {
		t.Errorf("with --unpack=true: files = %v", got)
	}

	// Local archives are unpacked unless --unpack=false.
	ctx := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctx, "local.tar"), archive, 0o644); err != nil {
		t.Fatal(err)
	}
	dest = t.TempDir()
	if err := runAdd(t, "ADD local.tar "+dest+"/", ctx); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, dest); strings.Join(got, ",") != "inside.txt" {
		t.Errorf("local default: files = %v", got)
	}
	dest = t.TempDir()
	if err := runAdd(t, "ADD --unpack=false local.tar "+dest+"/", ctx); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, dest); strings.Join(got, ",") != "local.tar" {
		t.Errorf("--unpack=false: files = %v", got)
	}
}

func TestParseGitSource(t *testing.T) {
	tests := []struct {
		src    string
		ok     bool
		remote string
		ref    string
		subdir string
	}{
		{"https://github.com/moby/buildkit.git", true, "https://github.com/moby/buildkit.git", "", ""},
		{"https://github.com/moby/buildkit.git#v0.10.1", true, "https://github.com/moby/buildkit.git", "v0.10.1", ""},
		{"https://github.com/moby/buildkit.git#main:docs", true, "https://github.com/moby/buildkit.git", "main", "docs"},
		{"git@github.com:moby/buildkit.git#abc1234", true, "git@github.com:moby/buildkit.git", "abc1234", ""},
		{"ssh://git@github.com/moby/buildkit#main", true, "ssh://git@github.com/moby/buildkit", "main", ""},
		{"git://example.com/repo", true, "git://example.com/repo", "", ""},
		{"https://example.com/file.tar.gz", false, "", "", ""},
		{"https://github.com/moby/buildkit", false, "", "", ""},
		{"local/path", false, "", "", ""},
		{"some.git", false, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			g, ok := util.ParseGitSource(tt.src)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			if g.Remote != tt.remote || g.Ref != tt.ref || g.Subdir != tt.subdir {
				t.Errorf("got %+v", g)
			}
		})
	}
}

// makeRepo creates a git repository with two commits, a branch and a tag.
// It returns the repository path and the hashes of both commits.
func makeRepo(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	commit := func(files map[string]string, msg string) plumbing.Hash {
		writeFiles(t, dir, files)
		for name := range files {
			if _, err := wt.Add(name); err != nil {
				t.Fatal(err)
			}
		}
		h, err := wt.Commit(msg, &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.com", When: time.Unix(0, 0)}})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	first := commit(map[string]string{"version": "1", "sub/inner.txt": "inner1"}, "first")
	if _, err := repo.CreateTag("v1", first, nil); err != nil {
		t.Fatal(err)
	}
	second := commit(map[string]string{"version": "2", "sub/inner.txt": "inner2"}, "second")
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("old"), first)); err != nil {
		t.Fatal(err)
	}
	return dir, first.String(), second.String()
}

func TestAddGitSource(t *testing.T) {
	useTempKanikoDir(t)
	repoDir, first, second := makeRepo(t)

	// The test repository is local, which ADD does not accept as a git URL.
	// Clone it through the same code with its file URL instead.
	orig := fetchGitSource
	t.Cleanup(func() { fetchGitSource = orig })
	fetchGitSource = func(src *util.GitSource, dir string, keep bool) (string, string, error) {
		local := *src
		local.Remote = "file://" + repoDir
		return orig(&local, dir, keep)
	}

	tests := []struct {
		name        string
		line        string
		wantVersion string
		wantFiles   string
		wantErr     string
	}{
		{name: "default branch", line: "ADD https://example.com/repo.git DEST", wantVersion: "2", wantFiles: "sub/inner.txt,version"},
		{name: "branch", line: "ADD https://example.com/repo.git#old DEST", wantVersion: "1"},
		{name: "tag", line: "ADD https://example.com/repo.git#v1 DEST", wantVersion: "1"},
		{name: "commit", line: "ADD https://example.com/repo.git#" + first + " DEST", wantVersion: "1"},
		{name: "short commit", line: "ADD https://example.com/repo.git#" + first[:10] + " DEST", wantVersion: "1"},
		{name: "subdirectory", line: "ADD git@example.com:repo.git#v1:sub DEST", wantFiles: "inner.txt"},
		{name: "keep git dir", line: "ADD --keep-git-dir=true https://example.com/repo.git DEST", wantVersion: "2"},
		{name: "matching checksum", line: "ADD --checksum=" + second + " https://example.com/repo.git DEST", wantVersion: "2"},
		{name: "checksum mismatch", line: "ADD --checksum=" + first + " https://example.com/repo.git DEST", wantErr: "checksum mismatch"},
		{name: "unknown ref", line: "ADD https://example.com/repo.git#nope DEST", wantErr: "no branch or tag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			err := runAdd(t, strings.ReplaceAll(tt.line, "DEST", dest), t.TempDir())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantVersion != "" {
				got, err := os.ReadFile(filepath.Join(dest, "version"))
				if err != nil || string(got) != tt.wantVersion {
					t.Errorf("version = %q (%v), want %q", got, err, tt.wantVersion)
				}
			}
			_, gitErr := os.Stat(filepath.Join(dest, ".git"))
			if strings.Contains(tt.line, "--keep-git-dir=true") {
				if gitErr != nil {
					t.Errorf("expected .git to be kept: %v", gitErr)
				}
			} else {
				if !os.IsNotExist(gitErr) {
					t.Errorf("expected .git to be removed: %v", gitErr)
				}
				if tt.wantFiles != "" {
					if got := strings.Join(listFiles(t, dest), ","); got != tt.wantFiles {
						t.Errorf("files = %s, want %s", got, tt.wantFiles)
					}
				}
			}
		})
	}
}
