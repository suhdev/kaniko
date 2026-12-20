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
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/timing"
)

// WalkFS walks dir and returns the paths for which changeFunc reports a
// change, and the subset of existingPaths that no longer exist (deleted
// files). existingPaths is modified and returned as the deleted files map.
//
// Directories are read concurrently, so changeFunc must be safe for
// concurrent use. Ignore-listed paths are skipped together with everything
// below them. Paths below a directory that cannot be read, and ignored paths
// with everything below them, are not reported as deleted.
//
// It times out after 90 minutes, which can be changed with the
// SNAPSHOT_TIMEOUT_DURATION environment variable.
func WalkFS(
	dir string,
	existingPaths map[string]struct{},
	changeFunc func(string) (bool, error),
) ([]string, map[string]struct{}) {
	timeOutStr := os.Getenv(snapshotTimeout)
	if timeOutStr == "" {
		logrus.Tracef("Environment '%s' not set. Using default snapshot timeout '%s'", snapshotTimeout, defaultTimeout)
		timeOutStr = defaultTimeout
	}
	timeOut, err := time.ParseDuration(timeOutStr)
	if err != nil {
		logrus.Fatalf("Could not parse duration '%s'", timeOutStr)
	}
	timer := timing.Start("Walking filesystem with timeout")
	defer timing.DefaultRun.Stop(timer)

	type result struct {
		found   []string
		deleted map[string]struct{}
	}
	ch := make(chan result, 1)
	go func() {
		found, deleted := walkParallel(dir, existingPaths, changeFunc, walkWorkers())
		ch <- result{found, deleted}
	}()

	select {
	case res := <-ch:
		return res.found, res.deleted
	case <-time.After(timeOut):
		logrus.Fatalf("Timed out snapshotting FS in %s", timeOutStr)
		return nil, nil
	}
}

// walkWorkers is the number of directories read at the same time. Walking
// is dominated by system calls and, in full snapshot mode, by hashing, so
// it scales past the number of CPUs.
func walkWorkers() int {
	return min(max(2*runtime.GOMAXPROCS(0), 4), 32)
}

type parallelWalker struct {
	changeFunc func(string) (bool, error)
	ignore     ignoreMatcher
	sem        chan struct{}
	wg         sync.WaitGroup

	mu         sync.Mutex
	existing   map[string]struct{}
	found      []string
	unreadable []string
	ignored    []string
}

func walkParallel(dir string, existing map[string]struct{}, changeFunc func(string) (bool, error), workers int) ([]string, map[string]struct{}) {
	w := &parallelWalker{
		changeFunc: changeFunc,
		ignore:     newIgnoreMatcher(ignorelist),
		sem:        make(chan struct{}, workers),
		existing:   existing,
	}
	dir = filepath.Clean(dir)
	if w.ignore.match(dir) {
		return nil, existing
	}
	var found []string
	w.visit(dir, &found)
	w.commit([]string{dir}, found)

	fi, err := os.Lstat(dir)
	if err == nil && fi.IsDir() {
		w.walkDir(dir)
		w.wg.Wait()
	}
	for _, d := range w.unreadable {
		prefix := d + string(filepath.Separator)
		for p := range w.existing {
			if strings.HasPrefix(p, prefix) {
				delete(w.existing, p)
			}
		}
	}
	// What an ignored path holds was not looked at, so it was not deleted
	// either: a file that COPY wrote into a VOLUME stays in the image even
	// though later changes below the volume are not snapshotted.
	for _, d := range w.ignored {
		prefix := d + string(filepath.Separator)
		for p := range w.existing {
			if p == d || strings.HasPrefix(p, prefix) {
				delete(w.existing, p)
			}
		}
	}
	return w.found, w.existing
}

// visit runs changeFunc on path and appends it to found if it changed.
// It returns false if path vanished.
func (w *parallelWalker) visit(path string, found *[]string) bool {
	changed, err := w.changeFunc(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		logrus.Warnf("Error checking %s for changes: %v", path, err)
		return true
	}
	if changed {
		*found = append(*found, path)
	}
	return true
}

func (w *parallelWalker) commit(seen, found []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range seen {
		delete(w.existing, p)
	}
	w.found = append(w.found, found...)
}

func (w *parallelWalker) walkDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logrus.Warnf("Error reading directory %s: %v", dir, err)
			w.mu.Lock()
			w.unreadable = append(w.unreadable, dir)
			w.mu.Unlock()
		}
		return
	}
	seen := make([]string, 0, len(entries))
	var found, subdirs []string
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if w.ignore.match(path) {
			logrus.Tracef("Skipping %s, as it is ignored", path)
			w.mu.Lock()
			w.ignored = append(w.ignored, path)
			w.mu.Unlock()
			continue
		}
		if !w.visit(path, &found) {
			continue
		}
		seen = append(seen, path)
		if e.IsDir() {
			subdirs = append(subdirs, path)
		}
	}
	w.commit(seen, found)

	for _, sub := range subdirs {
		select {
		case w.sem <- struct{}{}:
			w.wg.Add(1)
			go func() {
				defer w.wg.Done()
				defer func() { <-w.sem }()
				w.walkDir(sub)
			}()
		default:
			w.walkDir(sub)
		}
	}
}

// ignoreMatcher is a faster CheckCleanedPathAgainstIgnoreList for the walk,
// which tests every path in the filesystem. Entries without glob characters
// are matched with string comparisons.
type ignoreMatcher struct {
	plain []IgnoreListEntry
	globs []IgnoreListEntry
}

func newIgnoreMatcher(entries []IgnoreListEntry) ignoreMatcher {
	var m ignoreMatcher
	for _, e := range entries {
		e.Path = filepath.Clean(e.Path)
		if strings.ContainsAny(e.Path, `*?[\`) {
			m.globs = append(m.globs, e)
		} else {
			m.plain = append(m.plain, e)
		}
	}
	return m
}

func (m ignoreMatcher) match(path string) bool {
	for _, e := range m.plain {
		if e.Path == "/" {
			// Like hasCleanedFilepathPrefix, "/" only matches itself.
			if !e.PrefixMatchOnly && path == "/" {
				return true
			}
			continue
		}
		if (!e.PrefixMatchOnly && path == e.Path) || strings.HasPrefix(path, e.Path+"/") {
			return true
		}
	}
	for _, e := range m.globs {
		if hasCleanedFilepathPrefix(path, e.Path, e.PrefixMatchOnly) {
			return true
		}
	}
	return false
}
