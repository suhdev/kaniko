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
	"errors"
	"os"
	"path/filepath"
	"testing"

	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

func useRootDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	orig := kConfig.RootDir
	kConfig.RootDir = root
	t.Cleanup(func() { kConfig.RootDir = orig })
	return root
}

func TestPrepareDestinationInRootDir(t *testing.T) {
	root := useRootDir(t)
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}

	got, err := prepareDestination("/lib/app/file", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "usr", "lib", "app", "file"); got != want {
		t.Errorf("prepareDestination = %s, want %s", got, want)
	}

	got, err = prepareDestination("/lib/app/", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "lib", "app") + "/"; got != want {
		t.Errorf("prepareDestination with --link = %s, want %s", got, want)
	}
	if fi, err := os.Lstat(filepath.Join(root, "lib")); err != nil || !fi.IsDir() {
		t.Errorf("COPY --link must replace the link by a directory: %v", err)
	}
}

func TestPrepareDestinationRefusesKanikoDir(t *testing.T) {
	_, err := prepareDestination(filepath.Join(kConfig.KanikoDir, "executor"), false)
	if !errors.Is(err, util.ErrKanikoPath) {
		t.Errorf("prepareDestination into the kaniko directory = %v, want ErrKanikoPath", err)
	}
}

func TestLookPathInRoot(t *testing.T) {
	root := useRootDir(t)
	for p, mode := range map[string]os.FileMode{"usr/bin/tool": 0o755, "bin/data": 0o644} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := lookPathInRoot("tool", "/bin:/usr/bin"); err != nil || got != "/usr/bin/tool" {
		t.Errorf("lookPathInRoot(tool) = %s, %v", got, err)
	}
	if _, err := lookPathInRoot("data", "/bin"); err == nil {
		t.Error("a file that is not executable must not be found")
	}
	if got, _ := lookPathInRoot("./x", "/bin"); got != "./x" {
		t.Errorf("a path with a slash is used as is, got %s", got)
	}
}

func TestSetWorkDirIfExistsInRootDir(t *testing.T) {
	root := useRootDir(t)
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := setWorkDirIfExists("/app"); got != "/app" {
		t.Errorf("setWorkDirIfExists(/app) = %s", got)
	}
	if got := setWorkDirIfExists("/missing"); got != "/" {
		t.Errorf("setWorkDirIfExists(/missing) = %s, want /", got)
	}
}
