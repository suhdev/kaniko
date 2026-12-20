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
	"os"
	"path/filepath"
	"testing"
)

// Files below a VOLUME, which is ignored with PrefixMatchOnly, are skipped by
// the walk but are not deleted (Dockerfile_test_volume_2).
func TestWalkFSDoesNotDeleteIgnoredPaths(t *testing.T) {
	root := t.TempDir()
	vol := filepath.Join(root, "vol")
	for _, p := range []string{filepath.Join(vol, "sub", "f"), filepath.Join(root, "gone")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	existing := map[string]struct{}{
		root:                           {},
		vol:                            {},
		filepath.Join(vol, "sub"):      {},
		filepath.Join(vol, "sub", "f"): {},
		filepath.Join(root, "gone"):    {},
		filepath.Join(root, "deleted"): {},
	}
	if err := os.Remove(filepath.Join(root, "gone")); err != nil {
		t.Fatal(err)
	}

	orig := ignorelist
	defer func() { ignorelist = orig }()
	ignorelist = []IgnoreListEntry{{Path: vol, PrefixMatchOnly: true}}

	_, deleted := WalkFS(root, existing, func(string) (bool, error) { return false, nil })
	want := map[string]bool{filepath.Join(root, "gone"): true, filepath.Join(root, "deleted"): true}
	if len(deleted) != len(want) {
		t.Errorf("deleted = %v, want %v", deleted, want)
	}
	for p := range deleted {
		if !want[p] {
			t.Errorf("%s reported deleted", p)
		}
	}
}
