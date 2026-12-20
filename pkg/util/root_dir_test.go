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

package util

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/suhdev/kaniko/pkg/config"
)

// useRootDir makes kaniko build in a new temporary root directory for the
// duration of the test, and returns it.
func useRootDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	orig := config.RootDir
	config.RootDir = root
	t.Cleanup(func() { config.RootDir = orig })
	return root
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImagePathDefaultRoot(t *testing.T) {
	got, err := ImagePath("/usr/lib/../bin")
	if err != nil {
		t.Fatal(err)
	}
	if got != "/usr/bin" {
		t.Errorf("ImagePath = %s, want /usr/bin", got)
	}
	if ContainerPath("/usr/bin") != "/usr/bin" {
		t.Error("ContainerPath must be the identity in kaniko's own root")
	}
}

func TestImagePathResolvesLinksInsideRootDir(t *testing.T) {
	root := useRootDir(t)
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An absolute link, as merged-/usr images have, and one escaping with "..".
	if err := os.Symlink("/usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../../etc", filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	for in, want := range map[string]string{
		"/lib/x":    filepath.Join(root, "usr", "lib", "x"),
		"/escape/x": filepath.Join(root, "etc", "x"),
		"/":         root,
		"new/file":  filepath.Join(root, "new", "file"),
	} {
		got, err := ImagePath(in)
		if err != nil {
			t.Fatalf("ImagePath(%s): %v", in, err)
		}
		if got != want {
			t.Errorf("ImagePath(%s) = %s, want %s", in, got, want)
		}
		if c := ContainerPath(got); !strings.HasPrefix(c, "/") || filepath.Join(root, c) != got {
			t.Errorf("ContainerPath(%s) = %s", got, c)
		}
	}

	parent, err := ImageParentPath("/lib")
	if err != nil {
		t.Fatal(err)
	}
	if parent != filepath.Join(root, "lib") {
		t.Errorf("ImageParentPath(/lib) = %s, want the link itself", parent)
	}
	if got := ContainerPath("/elsewhere"); got != "/elsewhere" {
		t.Errorf("ContainerPath of a path outside the root directory = %s", got)
	}
}

func TestEvalSymlinksInRootDir(t *testing.T) {
	root := useRootDir(t)
	mustWrite(t, filepath.Join(root, "usr", "lib", "f"), "x")
	if err := os.Symlink("/usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	got, err := EvalSymlinks(filepath.Join(root, "lib", "f"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "usr", "lib", "f"); got != want {
		t.Errorf("EvalSymlinks = %s, want %s", got, want)
	}
	if _, err := EvalSymlinks(filepath.Join(root, "lib", "missing")); err == nil {
		t.Error("EvalSymlinks of a missing path must fail")
	}
}

func TestCheckDestination(t *testing.T) {
	if err := CheckDestination(filepath.Join(config.KanikoDir, "executor")); !errors.Is(err, ErrKanikoPath) {
		t.Errorf("CheckDestination in the kaniko directory = %v, want ErrKanikoPath", err)
	}
	if err := CheckDestination("/usr/bin/x"); err != nil {
		t.Errorf("CheckDestination(/usr/bin/x) = %v", err)
	}
}

func TestCheckRootDir(t *testing.T) {
	orig := config.KanikoDir
	t.Cleanup(func() { config.KanikoDir = orig })
	base := t.TempDir()
	config.KanikoDir = filepath.Join(base, "kaniko")

	for _, bad := range []string{"relative", base, filepath.Join(config.KanikoDir, "root")} {
		if err := CheckRootDir(bad); err == nil {
			t.Errorf("CheckRootDir(%s) must fail", bad)
		}
	}
	dir := filepath.Join(base, "root")
	if err := CheckRootDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := CheckRootDirEmpty(dir); err != nil {
		t.Errorf("a new root directory must be empty: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "lost+found"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckRootDirEmpty(dir); err != nil {
		t.Errorf("lost+found is allowed: %v", err)
	}
	mustWrite(t, filepath.Join(dir, "leftover"), "x")
	if err := CheckRootDirEmpty(dir); err == nil {
		t.Error("a root directory with files must be refused")
	}
}

func TestCleanRootDirSkipsMountPoints(t *testing.T) {
	root := useRootDir(t)
	mustWrite(t, filepath.Join(root, "etc", "passwd"), "x")
	mustWrite(t, filepath.Join(root, "dev", "null"), "host device")
	mustWrite(t, filepath.Join(root, "var", "cache", "mounted", "keep"), "x")
	mustWrite(t, filepath.Join(root, "var", "cache", "other"), "x")

	mountInfo := filepath.Join(t.TempDir(), "mountinfo")
	mustWrite(t, mountInfo, "1 0 0:1 / / rw - overlay overlay rw\n"+
		"2 1 0:2 / "+filepath.Join(root, "dev")+" rw - devtmpfs dev rw\n"+
		"3 1 0:3 / "+strings.ReplaceAll(filepath.Join(root, "var", "cache", "mounted"), " ", `\040`)+" rw - tmpfs t rw\n")
	origInfo := config.MountInfoPath
	config.MountInfoPath = mountInfo
	t.Cleanup(func() { config.MountInfoPath = origInfo })

	if err := CleanRootDir(); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		"etc":                    false,
		"var/cache/other":        false,
		"dev/null":               true,
		"var/cache/mounted/keep": true,
	} {
		if got := FilepathExists(filepath.Join(root, p)); got != want {
			t.Errorf("%s exists = %t, want %t", p, got, want)
		}
	}
}

func TestUnescapeMountPath(t *testing.T) {
	if got := unescapeMountPath(`/a\040b\134c`); got != `/a b\c` {
		t.Errorf("unescapeMountPath = %q", got)
	}
	if got := unescapeMountPath(`/a\04`); got != `/a\04` {
		t.Errorf("a short escape must be kept, got %q", got)
	}
}

func TestInitIgnoreListInRootDir(t *testing.T) {
	root := useRootDir(t)
	mountInfo := filepath.Join(t.TempDir(), "mountinfo")
	mustWrite(t, mountInfo, "1 0 0:1 / / rw - overlay overlay rw\n"+
		"2 1 0:2 / /proc rw - proc proc rw\n"+
		"3 1 0:3 / "+filepath.Dir(root)+" rw - tmpfs t rw\n"+
		"4 1 0:4 / "+filepath.Join(root, "mnt")+" rw - tmpfs t rw\n")
	origInfo := config.MountInfoPath
	config.MountInfoPath = mountInfo
	origList := ignorelist
	t.Cleanup(func() {
		config.MountInfoPath = origInfo
		ignorelist = origList
	})

	if err := InitIgnoreList(); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		filepath.Join(root, "mnt", "x"):           true, // a mount inside the root directory
		filepath.Join(root, "proc"):               true, // provided to RUN commands
		filepath.Join(root, "etc", "resolv.conf"): true,
		filepath.Join(root, "etc", "mtab"):        true,  // default ignore list, inside the root directory
		filepath.Join(root, "usr", "bin"):         false, // the parent of the root directory is a mount
		"/proc/self":                              false,
		config.KanikoDir:                          true,
	} {
		if got := CheckIgnoreList(p); got != want {
			t.Errorf("CheckIgnoreList(%s) = %t, want %t", p, got, want)
		}
	}
}
