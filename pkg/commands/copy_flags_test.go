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
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"

	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/util"
)

// parseCopy parses a COPY or ADD line, whose destination may use the DEST
// placeholder for an absolute temporary directory.
func parseInstruction(t *testing.T, line string) instructions.Command {
	t.Helper()
	stages, _, err := dockerfile.Parse([]byte("FROM scratch\n" + line))
	if err != nil {
		t.Fatalf("parsing %q: %v", line, err)
	}
	return stages[0].Commands[0]
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// listFiles returns the regular files under root, relative to it.
func listFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func runCopy(t *testing.T, line, contextDir string, cfg *v1.Config) *CopyCommand {
	t.Helper()
	c := &CopyCommand{
		cmd:         parseInstruction(t, line).(*instructions.CopyCommand),
		fileContext: util.FileContext{Root: contextDir},
	}
	if cfg == nil {
		cfg = &v1.Config{}
	}
	if err := c.ExecuteCommand(cfg, dockerfile.NewBuildArgs(nil)); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return c
}

func TestCopyHeredoc(t *testing.T) {
	dest := t.TempDir()

	runCopy(t, "COPY <<EOF "+dest+"/greeting\nhello $NAME\nEOF\n", t.TempDir(), &v1.Config{Env: []string{"NAME=world"}})
	assertFile(t, filepath.Join(dest, "greeting"), "hello world\n", 0o644, 0, 0)

	runCopy(t, "COPY <<'EOF' "+dest+"/literal\nhello $NAME \"quoted\"\nEOF\n", t.TempDir(), &v1.Config{Env: []string{"NAME=world"}})
	assertFile(t, filepath.Join(dest, "literal"), "hello $NAME \"quoted\"\n", 0o644, 0, 0)

	runCopy(t, "COPY --chmod=755 --chown=1234:5678 <<EOF "+dest+"/script.sh\n#!/bin/sh\nEOF\n", t.TempDir(), nil)
	assertFile(t, filepath.Join(dest, "script.sh"), "#!/bin/sh\n", 0o755, 1234, 5678)

	runCopy(t, "COPY <<-EOF "+dest+"/tabs\n\tindented\n\tEOF\n", t.TempDir(), nil)
	assertFile(t, filepath.Join(dest, "tabs"), "indented\n", 0o644, 0, 0)

	// Several heredocs and a file into a directory.
	ctx := t.TempDir()
	writeFiles(t, ctx, map[string]string{"plain.txt": "plain"})
	c := runCopy(t, "COPY plain.txt <<one <<two "+dest+"/multi/\nfirst\none\nsecond\ntwo\n", ctx, nil)
	assertFile(t, filepath.Join(dest, "multi", "one"), "first\n", 0o644, 0, 0)
	assertFile(t, filepath.Join(dest, "multi", "two"), "second\n", 0o644, 0, 0)
	if got := listFiles(t, filepath.Join(dest, "multi")); strings.Join(got, ",") != "one,plain.txt,two" {
		t.Errorf("files = %v", got)
	}
	if len(c.FilesToSnapshot()) != 3 {
		t.Errorf("snapshot files = %v", c.FilesToSnapshot())
	}

	// Relative destinations use the working directory.
	runCopy(t, "COPY <<EOF relative.txt\nrel\nEOF\n", t.TempDir(), &v1.Config{WorkingDir: dest})
	assertFile(t, filepath.Join(dest, "relative.txt"), "rel\n", 0o644, 0, 0)
}

func TestCopyHeredocCacheKeys(t *testing.T) {
	keys := func(line string, env ...string) string {
		c := &CopyCommand{cmd: parseInstruction(t, line).(*instructions.CopyCommand)}
		k, err := c.ExtraCacheKeys(env)
		if err != nil {
			t.Fatal(err)
		}
		files, err := c.FilesUsedFromContext(&v1.Config{}, dockerfile.NewBuildArgs(nil))
		if err != nil || len(files) != 0 {
			t.Fatalf("files used from context = %v, %v", files, err)
		}
		return strings.Join(k, "\n")
	}
	if keys("COPY <<EOF /f\na\nEOF\n") == keys("COPY <<EOF /f\nb\nEOF\n") {
		t.Error("heredoc content is not part of the cache key")
	}
	if keys("COPY <<EOF /f\n$V\nEOF\n", "V=1") == keys("COPY <<EOF /f\n$V\nEOF\n", "V=2") {
		t.Error("expanded heredoc content is not part of the cache key")
	}
}

func TestAddHeredoc(t *testing.T) {
	dest := t.TempDir()
	a := &AddCommand{
		cmd:         parseInstruction(t, "ADD <<EOF "+dest+"/added\nadded\nEOF\n").(*instructions.AddCommand),
		fileContext: util.FileContext{Root: t.TempDir()},
	}
	if err := a.ExecuteCommand(&v1.Config{}, dockerfile.NewBuildArgs(nil)); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dest, "added"), "added\n", 0o644, 0, 0)
}

func TestCopyParents(t *testing.T) {
	ctx := t.TempDir()
	writeFiles(t, ctx, map[string]string{
		"x/a/one.txt":     "1",
		"x/b/two.txt":     "2",
		"x/b/skip.md":     "md",
		"y/three.txt":     "3",
		"dir/sub/f.txt":   "f",
		"dir/sub/g.txt":   "g",
		"top.txt":         "top",
		"pivot/keep/k.go": "k",
	})

	tests := []struct {
		line string
		want []string
	}{
		{"COPY --parents x/*/*.txt y/three.txt DEST/", []string{"x/a/one.txt", "x/b/two.txt", "y/three.txt"}},
		{"COPY --parents dir/sub DEST/", []string{"dir/sub/f.txt", "dir/sub/g.txt"}},
		{"COPY --parents top.txt DEST/", []string{"top.txt"}},
		{"COPY --parents ./pivot/./keep/k.go DEST/", []string{"keep/k.go"}},
		{"COPY --parents x/./*/two.txt DEST/", []string{"b/two.txt"}},
		{"COPY x/a/one.txt x/b/two.txt DEST/", []string{"one.txt", "two.txt"}},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			dest := t.TempDir()
			runCopy(t, strings.ReplaceAll(tt.line, "DEST", dest), ctx, nil)
			if got := listFiles(t, dest); strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("files = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCopyExclude(t *testing.T) {
	ctx := t.TempDir()
	writeFiles(t, ctx, map[string]string{
		"app/main.go":          "go",
		"app/README.md":        "md",
		"app/docs/guide.md":    "md",
		"app/docs/keep.txt":    "txt",
		"app/vendor/v/v.go":    "v",
		"homefile.txt":         "h",
		"homefile.go":          "h",
		"other/nested/file.md": "md",
	})

	tests := []struct {
		line string
		want []string
	}{
		{"COPY --exclude=*.md app DEST/", []string{"docs/guide.md", "docs/keep.txt", "main.go", "vendor/v/v.go"}},
		{"COPY --exclude=**/*.md app DEST/", []string{"docs/keep.txt", "main.go", "vendor/v/v.go"}},
		{"COPY --exclude=vendor --exclude=docs app DEST/", []string{"README.md", "main.go"}},
		{"COPY --exclude=*.txt hom* DEST/", []string{"homefile.go"}},
		{"COPY --exclude=**/*.md --parents other app/docs DEST/", []string{"app/docs/keep.txt"}},
		{"COPY --exclude=*.md --exclude=!README.md app DEST/", []string{"README.md", "docs/guide.md", "docs/keep.txt", "main.go", "vendor/v/v.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			dest := t.TempDir()
			runCopy(t, strings.ReplaceAll(tt.line, "DEST", dest), ctx, nil)
			if got := listFiles(t, dest); strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("files = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCopyLinkDoesNotFollowSymlinks(t *testing.T) {
	ctx := t.TempDir()
	writeFiles(t, ctx, map[string]string{"f.txt": "f"})

	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	// Without --link the symlinked directory is followed.
	runCopy(t, "COPY f.txt "+root+"/link/", ctx, nil)
	if _, err := os.Stat(filepath.Join(target, "f.txt")); err != nil {
		t.Fatalf("expected the copy to follow the symlink: %v", err)
	}
	if err := os.Remove(filepath.Join(target, "f.txt")); err != nil {
		t.Fatal(err)
	}

	// With --link the symlink is replaced by a directory, as in a BuildKit merge.
	c := runCopy(t, "COPY --link f.txt "+root+"/link/", ctx, nil)
	fi, err := os.Lstat(filepath.Join(root, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() {
		t.Fatalf("%s is %v, want a directory", filepath.Join(root, "link"), fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(target, "f.txt")); !os.IsNotExist(err) {
		t.Errorf("--link wrote through the symlink: %v", err)
	}
	assertFile(t, filepath.Join(root, "link", "f.txt"), "f", 0o644, 0, 0)
	if !c.IsLinked() {
		t.Error("IsLinked() = false")
	}

	// A symlink as the destination file itself is replaced, not followed.
	if err := os.Symlink(filepath.Join(target, "victim"), filepath.Join(root, "file-link")); err != nil {
		t.Fatal(err)
	}
	runCopy(t, "COPY --link f.txt "+root+"/file-link", ctx, nil)
	if _, err := os.Stat(filepath.Join(target, "victim")); !os.IsNotExist(err) {
		t.Errorf("--link wrote through a symlinked destination file: %v", err)
	}
}

func assertFile(t *testing.T, path, content string, mode fs.FileMode, uid, gid uint32) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Errorf("%s content = %q, want %q", path, got, content)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != mode {
		t.Errorf("%s mode = %v, want %v", path, fi.Mode().Perm(), mode)
	}
	if os.Geteuid() != 0 {
		return
	}
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != uid || st.Gid != gid {
		t.Errorf("%s owner = %d:%d, want %d:%d", path, st.Uid, st.Gid, uid, gid)
	}
}
