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

package cache

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/suhdev/kaniko/pkg/config"
)

func TestExpired(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		created time.Time
		ttl     time.Duration
		want    bool
	}{
		{"fresh", now.Add(-time.Hour), 2 * time.Hour, false},
		{"old", now.Add(-3 * time.Hour), 2 * time.Hour, true},
		{"zero ttl never expires", now.Add(-1000 * time.Hour), 0, false},
		{"no creation time", time.Time{}, time.Hour, true},
	}
	for _, tc := range tests {
		if got := Expired(tc.created, tc.ttl, now); got != tc.want {
			t.Errorf("%s: Expired = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func touch(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestPruneCacheDir(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old, fresh := now.Add(-48*time.Hour), now.Add(-time.Minute)
	touch(t, filepath.Join(dir, "sha256:old"), old)
	touch(t, filepath.Join(dir, "sha256:old.json"), old)
	touch(t, filepath.Join(dir, "sha256:fresh"), fresh)
	touch(t, filepath.Join(dir, "sha256:fresh.json"), old)
	touch(t, filepath.Join(dir, "sha256:orphan.json"), fresh)
	touch(t, filepath.Join(dir, "warmingImage.123"), old)
	touch(t, filepath.Join(dir, "warmingImage.456"), fresh)
	if err := os.MkdirAll(filepath.Join(dir, "mounts", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(dir, "mounts", "x", "sha256:old"), old)

	want := []string{"sha256:old", "sha256:old.json", "sha256:orphan.json", "warmingImage.123"}

	res, err := PruneCacheDir(dir, 24*time.Hour, now, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := baseNames(res.Removed); !slices.Equal(got, want) {
		t.Fatalf("dry run would remove %v, want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "sha256:old")); err != nil {
		t.Fatal("dry run removed a file")
	}

	if _, err := PruneCacheDir(dir, 24*time.Hour, now, false); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	wantLeft := []string{"mounts", "sha256:fresh", "sha256:fresh.json", "warmingImage.456"}
	if !slices.Equal(left, wantLeft) {
		t.Errorf("left %v, want %v", left, wantLeft)
	}
	if _, err := os.Stat(filepath.Join(dir, "mounts", "x", "sha256:old")); err != nil {
		t.Error("prune entered a directory")
	}
}

func baseNames(paths []string) []string {
	var names []string
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	slices.Sort(names)
	return names
}

func writeLayoutEntry(t *testing.T, path string, created time.Time) {
	t.Helper()
	img, err := mutate.CreatedAt(empty.Image, v1.Time{Time: created})
	if err != nil {
		t.Fatal(err)
	}
	p, err := layout.Write(path, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AppendImage(img); err != nil {
		t.Fatal(err)
	}
}

func TestPruneLayoutCache(t *testing.T) {
	root := t.TempDir()
	repo := "oci:" + filepath.Join(root, "cache")
	now := time.Now()
	writeLayoutEntry(t, filepath.Join(root, "cache:old"), now.Add(-48*time.Hour))
	writeLayoutEntry(t, filepath.Join(root, "cache:fresh"), now.Add(-time.Minute))
	writeLayoutEntry(t, filepath.Join(root, "other:old"), now.Add(-48*time.Hour))

	res, err := PruneLayoutCache(repo, 24*time.Hour, now, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := baseNames(res.Removed); !slices.Equal(got, []string{"cache:old"}) {
		t.Errorf("removed %v, want [cache:old]", got)
	}
	for _, name := range []string{"cache:fresh", "other:old"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("%s was removed", name)
		}
	}

	// What prune keeps, a lookup finds, and what it removes, a lookup skips.
	lc := &LayoutCache{Opts: &config.KanikoOptions{CacheRepo: repo, CacheOptions: config.CacheOptions{CacheTTL: 24 * time.Hour}}}
	if _, err := lc.RetrieveLayer("fresh"); err != nil {
		t.Errorf("fresh entry not found: %v", err)
	}
	writeLayoutEntry(t, filepath.Join(root, "cache:stale"), now.Add(-48*time.Hour))
	if _, err := lc.RetrieveLayer("stale"); !IsExpired(err) {
		t.Errorf("stale entry: got %v, want an expired error", err)
	}
}
