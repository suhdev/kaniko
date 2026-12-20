/*
Copyright 2018 Google LLC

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
	"testing"
	"time"
)

func Test_CacheKey(t *testing.T) {
	a := fileState{ino: 1, size: 2, mtime: 3}
	b := fileState{ino: 1, size: 2, mtime: 4}
	tests := []struct {
		name  string
		map1  map[string]fileState
		map2  map[string]fileState
		equal bool
	}{
		{
			name:  "maps are the same",
			map1:  map[string]fileState{"a": a, "b": b, "c": a},
			map2:  map[string]fileState{"c": a, "b": b, "a": a},
			equal: true,
		},
		{
			name:  "maps are different",
			map1:  map[string]fileState{"a": a, "b": b},
			map2:  map[string]fileState{"a": a, "b": a},
			equal: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			lm1 := NewLayeredMap(ModeFull)
			lm1.adds = test.map1
			lm2 := NewLayeredMap(ModeFull)
			lm2.adds = test.map2
			k1, err := lm1.Key()
			if err != nil {
				t.Fatalf("error getting key for map 1: %v", err)
			}
			k2, err := lm2.Key()
			if err != nil {
				t.Fatalf("error getting key for map 2: %v", err)
			}
			if test.equal != (k1 == k2) {
				t.Fatalf("unexpected result: \nExpected\n%s\nActual\n%s\n", k1, k2)
			}
		})
	}
}

func Test_FlattenPaths(t *testing.T) {
	lm := NewLayeredMap(ModeFull)
	assertPath := func(f string, exists bool) {
		t.Helper()
		_, ok := lm.GetCurrentPaths()[f]
		if exists != ok {
			t.Fatalf("path %q present = %v, want %v", f, ok, exists)
		}
	}

	lm.adds = map[string]fileState{"a": {}, "b": {}}
	lm.deletes = map[string]struct{}{"a": {}}
	delete(lm.adds, "a")
	assertPath("a", false)
	assertPath("b", true)

	lm.Snapshot()
	lm.adds = map[string]fileState{"c": {}}
	lm.deletes = map[string]struct{}{"b": {}}
	assertPath("a", false)
	assertPath("b", false)
	assertPath("c", true)

	lm.Snapshot()
	lm.adds = map[string]fileState{"a": {}}
	lm.deletes = map[string]struct{}{"c": {}}
	assertPath("a", true)
	assertPath("b", false)
	assertPath("c", false)
}

// record scans path into the image like the snapshotter does.
func record(t *testing.T, l *LayeredMap, path string) {
	t.Helper()
	if _, err := l.CheckFileChange(path); err != nil {
		t.Fatal(err)
	}
	if err := l.Add(path); err != nil {
		t.Fatal(err)
	}
	l.Snapshot()
	waitForTimestampTick(l.takeMaxTime(), t.TempDir())
}

func TestCheckFileChange(t *testing.T) {
	type step func(t *testing.T, path string)
	write := func(content string) step {
		return func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	keepMtime := func(s step) step {
		return func(t *testing.T, path string) {
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			s(t, path)
			if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
	}
	chmod := func(mode os.FileMode) step {
		return func(t *testing.T, path string) {
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	replace := func(content string) step {
		return func(t *testing.T, path string) {
			tmp := path + ".new"
			if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
		}
	}
	noop := func(*testing.T, string) {}

	tests := []struct {
		name string
		step step
		want map[Mode]bool
	}{
		{"nothing", noop, map[Mode]bool{ModeFull: false, ModeRedo: false, ModeTime: false}},
		{"same size content change", write("BBBB"), map[Mode]bool{ModeFull: true, ModeRedo: true, ModeTime: true}},
		// Tools that pin mtimes (cp -p, tar, SOURCE_DATE_EPOCH) used to
		// slip through every mode except full.
		{"content change with mtime kept", keepMtime(write("BBBB")), map[Mode]bool{ModeFull: true, ModeRedo: true, ModeTime: true}},
		{"same content with mtime kept", keepMtime(write("AAAA")), map[Mode]bool{ModeFull: false, ModeRedo: true, ModeTime: true}},
		{"chmod", chmod(0o600), map[Mode]bool{ModeFull: true, ModeRedo: true, ModeTime: true}},
		{"chmod to same mode", chmod(0o644), map[Mode]bool{ModeFull: false, ModeRedo: true, ModeTime: true}},
		{"replaced by rename", keepMtime(replace("CCCC")), map[Mode]bool{ModeFull: true, ModeRedo: true, ModeTime: true}},
	}
	for _, mode := range []Mode{ModeFull, ModeRedo, ModeTime} {
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "f")
				if err := os.WriteFile(path, []byte("AAAA"), 0o644); err != nil {
					t.Fatal(err)
				}
				l := NewLayeredMap(mode)
				record(t, l, path)
				tc.step(t, path)
				got, err := l.CheckFileChange(path)
				if err != nil {
					t.Fatal(err)
				}
				if got != tc.want[mode] {
					t.Errorf("mode %d: changed = %v, want %v", mode, got, tc.want[mode])
				}
			})
		}
	}
}

// TestCheckFileChangeSameTick modifies a file right after it was recorded,
// many times in a row. Before the snapshotter waited for the clock to tick,
// changes made within the timestamp granularity could be missed.
func TestCheckFileChangeSameTick(t *testing.T) {
	for _, mode := range []Mode{ModeFull, ModeRedo, ModeTime} {
		dir := t.TempDir()
		path := filepath.Join(dir, "f")
		l := NewLayeredMap(mode)
		for i := range 200 {
			if err := os.WriteFile(path, []byte{byte(i)}, 0o644); err != nil {
				t.Fatal(err)
			}
			// Pin the mtime, as reproducible-build tools do, so only
			// ctime can reveal the change.
			if err := os.Chtimes(path, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
				t.Fatal(err)
			}
			changed, err := l.CheckFileChange(path)
			if err != nil {
				t.Fatal(err)
			}
			if !changed {
				t.Fatalf("mode %d: write %d was not detected", mode, i)
			}
			if err := l.Add(path); err != nil {
				t.Fatal(err)
			}
			l.Snapshot()
			waitForTimestampTick(l.takeMaxTime(), dir)
		}
	}
}
