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
	"strings"
	"sync"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/cache"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/constants"
)

// countingCache counts the hits and misses of a layer cache.
type countingCache struct {
	cache.LayerCache
	mu           sync.Mutex
	hits, misses int
}

func (c *countingCache) RetrieveLayer(key string) (v1.Image, error) {
	img, err := c.LayerCache.RetrieveLayer(key)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.misses++
	} else {
		c.hits++
	}
	return img, err
}

// logCapture records log messages.
type logCapture struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logCapture) Levels() []logrus.Level { return logrus.AllLevels }
func (l *logCapture) Fire(e *logrus.Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, e.Message)
	return nil
}

func (l *logCapture) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.msgs {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// cachedBuild builds dockerfile in the multistage test workspace with an OCI
// layout cache and returns the cache hits and misses and the log.
func cachedBuild(t *testing.T, testDir, dockerfile string) (hits, misses int, log *logCapture) {
	t.Helper()
	// Building a stage deletes the root filesystem, the workspace included.
	writeWorkspace(t, testDir)
	if err := os.WriteFile(filepath.Join(testDir, "workspace", "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	counter := &countingCache{}
	orig := layerCacheFactory
	layerCacheFactory = func(opts *config.KanikoOptions) cache.LayerCache {
		counter.LayerCache = newLayerCache(opts)
		return counter
	}
	defer func() { layerCacheFactory = orig }()
	log = &logCapture{}
	logrus.AddHook(log)
	defer logrus.StandardLogger().ReplaceHooks(logrus.LevelHooks{})

	opts := &config.KanikoOptions{
		DockerfilePath:  filepath.Join(testDir, "workspace", "Dockerfile"),
		SrcContext:      filepath.Join(testDir, "workspace"),
		SnapshotMode:    constants.SnapshotModeFull,
		Cache:           true,
		CacheRepo:       "oci:" + filepath.Join(testDir, "kaniko", "cache-repo"),
		CacheRunLayers:  true,
		CacheCopyLayers: true,
		CacheOptions:    config.CacheOptions{CacheTTL: 3600e9},
		NoPush:          true,
	}
	if _, err := DoBuild(opts); err != nil {
		t.Fatal(err)
	}
	return counter.hits, counter.misses, log
}

// workspaceExec is the content of the workspace's exec file.
var workspaceExec = "woof"

// workspaceBam is the content of the workspace's foo/bam.txt.
var workspaceBam = "meow"

// writeWorkspace (re)creates the files of setupMultistageTests' workspace.
func writeWorkspace(t *testing.T, testDir string) {
	t.Helper()
	ws := filepath.Join(testDir, "workspace")
	for _, d := range []string{"foo", "bin"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"foo/bam.txt": workspaceBam, "exec": workspaceExec}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{"foo/bam.link": "bam.txt", "bin/exec.link": "../exec"}
	for name, target := range links {
		os.Remove(filepath.Join(ws, name))
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCacheResumesAfterMiss(t *testing.T) {
	testDir, cleanup := setupMultistageTests(t)
	defer cleanup()
	dockerfile := `
FROM scratch
COPY foo/bam.txt early/
COPY --link exec linked/exec
COPY bin late/
`
	if hits, _, _ := cachedBuild(t, testDir, dockerfile); hits != 0 {
		t.Fatalf("first build: %d cache hits, want 0", hits)
	}
	workspaceBam = "changed"
	defer func() { workspaceBam = "meow" }()
	hits, misses, _ := cachedBuild(t, testDir, dockerfile)
	// The changed first layer and the one after it miss; the linked layer
	// after the miss is still found.
	if hits != 1 || misses != 2 {
		t.Errorf("second build: %d hits and %d misses, want 1 and 2", hits, misses)
	}
}

func TestCacheReusesBuilderStage(t *testing.T) {
	testDir, cleanup := setupMultistageTests(t)
	defer cleanup()
	builder := `
FROM scratch AS builder
COPY foo copied
COPY exec copied/exec
`
	if _, _, log := cachedBuild(t, testDir, builder+`
FROM scratch
COPY --from=builder copied out/
`); log.contains("Using cached files of stage") {
		t.Fatal("first build reused a stage")
	}

	// Only the final stage changes.
	_, _, log := cachedBuild(t, testDir, builder+`
FROM scratch
COPY --from=builder copied out/
COPY bin bin2/
`)
	if !log.contains("Using cached files of stage 0") {
		t.Error("builder stage was built again")
	}
	for _, f := range []string{"out/bam.txt", "out/exec", "bin2/exec.link"} {
		if _, err := os.Lstat(filepath.Join(testDir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(testDir, "out", "exec")); err != nil || string(b) != "woof" {
		t.Errorf("out/exec = %q, %v", b, err)
	}

	// A change in the builder stage builds it again.
	workspaceExec = "changed"
	defer func() { workspaceExec = "woof" }()
	_, _, log = cachedBuild(t, testDir, builder+`
FROM scratch
COPY --from=builder copied out/
`)
	if log.contains("Using cached files of stage") {
		t.Error("changed builder stage was reused")
	}
	if b, err := os.ReadFile(filepath.Join(testDir, "out", "exec")); err != nil || string(b) != "changed" {
		t.Errorf("out/exec = %q, %v, want the changed file", b, err)
	}
}
