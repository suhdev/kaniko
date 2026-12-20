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

package executor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/suhdev/kaniko/pkg/config"
)

func writeFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// useTestDirs points the kaniko directory and the --root-dir at new
// temporary directories.
func useTestDirs(t *testing.T) (kanikoDir, root string) {
	t.Helper()
	base := t.TempDir()
	kanikoDir, root = filepath.Join(base, "kaniko"), filepath.Join(base, "root")
	for _, d := range []string{kanikoDir, root} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	origKaniko, origRoot := config.KanikoDir, config.RootDir
	config.SetKanikoDir(kanikoDir)
	config.RootDir = root
	t.Cleanup(func() {
		config.SetKanikoDir(origKaniko)
		config.RootDir = origRoot
	})
	return kanikoDir, root
}

func TestRemoveStaleBuildState(t *testing.T) {
	kanikoDir, _ := useTestDirs(t)
	writeFile(t, filepath.Join(kanikoDir, "0", "from-earlier-build"))
	writeFile(t, filepath.Join(kanikoDir, "stages", "1"))
	writeFile(t, filepath.Join(kanikoDir, "executor"))
	writeFile(t, filepath.Join(kanikoDir, "mount-cache", "keep"))

	if err := prepareFilesystem(); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(kanikoDir, "0")) || exists(filepath.Join(kanikoDir, "stages")) {
		t.Error("files of an earlier build were kept")
	}
	if !exists(filepath.Join(kanikoDir, "executor")) || !exists(filepath.Join(kanikoDir, "mount-cache", "keep")) {
		t.Error("kaniko's own files and caches must be kept")
	}
}

// A second build in the same container with the same --root-dir removes
// what the first one left behind; another directory is never touched.
func TestPrepareContainerFilesystemInRootDir(t *testing.T) {
	_, root := useTestDirs(t)
	mountInfo := filepath.Join(t.TempDir(), "mountinfo")
	writeFile(t, mountInfo)
	origInfo := config.MountInfoPath
	config.MountInfoPath = mountInfo
	t.Cleanup(func() { config.MountInfoPath = origInfo })
	opts := &config.KanikoOptions{}

	if err := PrepareContainerFilesystem(opts); err != nil {
		t.Fatalf("an empty root directory: %v", err)
	}
	writeFile(t, filepath.Join(root, "etc", "left-by-build"))
	if err := PrepareContainerFilesystem(opts); err != nil {
		t.Fatalf("a root directory left by an earlier build: %v", err)
	}
	if exists(filepath.Join(root, "etc")) {
		t.Error("the files of the earlier build were kept")
	}

	// Without the marker, a non-empty root directory is not kaniko's to delete.
	if err := os.Remove(filesystemMarker()); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "precious"))
	if err := PrepareContainerFilesystem(opts); err == nil {
		t.Error("a root directory with files kaniko did not put there must be refused")
	}
	if !exists(filepath.Join(root, "precious")) {
		t.Error("files kaniko did not put there were deleted")
	}

	// --cleanup empties the root directory and removes the marker.
	if err := cleanupFilesystem(&config.KanikoOptions{Cleanup: true}, nil); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(root, "precious")) || exists(filepath.Join(root, "etc")) {
		t.Error("--cleanup left files in the root directory")
	}
	if exists(filesystemMarker()) {
		t.Error("--cleanup left the marker")
	}
	if !exists(root) {
		t.Error("the root directory itself must be kept")
	}
}
