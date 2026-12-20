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

package snapshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/suhdev/kaniko/testutil"
)

// A cached layer extracted after the snapshotter was initialized must not end
// up in the next snapshot again, and neither must the files it deleted.
func TestAbsorbKeepsCachedFilesOutOfNextSnapshot(t *testing.T) {
	testDir, snapshotter, cleanup, err := setUpTest(t)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// What a cached layer extracts: a new file and a deletion.
	if err := testutil.SetupFiles(testDir, map[string]string{"cached/file": "from cache"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(testDir, "foo")); err != nil {
		t.Fatal(err)
	}
	if err := snapshotter.Absorb([]string{filepath.Join(testDir, "cached/file"), filepath.Join(testDir, "foo")}); err != nil {
		t.Fatal(err)
	}

	// What the next command changes.
	if err := testutil.SetupFiles(testDir, map[string]string{"built": "by run"}); err != nil {
		t.Fatal(err)
	}
	tarPath, err := snapshotter.TakeSnapshotFS()
	if err != nil {
		t.Fatal(err)
	}
	files, err := listFilesInTar(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	var sawBuilt bool
	for _, f := range files {
		if strings.Contains(f, "cached") || strings.HasSuffix(f, ".wh.foo") {
			t.Errorf("snapshot repeats %s from the cached layer", f)
		}
		if strings.HasSuffix(f, "built") {
			sawBuilt = true
		}
	}
	if !sawBuilt {
		t.Errorf("snapshot misses the new file: %v", files)
	}
}
