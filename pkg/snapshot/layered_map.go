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
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"syscall"

	"github.com/suhdev/kaniko/pkg/timing"
	"github.com/suhdev/kaniko/pkg/util"
)

// LayeredMap tracks the state of every file in the image being built and the
// changes of the layer that is currently being recorded.
//
// Only the merged image state and the open layer are kept in memory: older
// layers are folded into the image state when a new layer starts.
type LayeredMap struct {
	mu   sync.Mutex
	mode Mode

	image   map[string]fileState // state up to the previous layer
	adds    map[string]fileState // files added in the open layer
	deletes map[string]struct{}  // files deleted in the open layer

	// observed holds states computed by CheckFileChange during this layer
	// so that Add does not stat or hash the file again.
	observed map[string]fileState

	// skipContent is set while recording the base image: hashing every
	// file's content up front is the most expensive part of a build, and
	// the digests are only needed to recognize no-op changes, which for
	// base image files are kept in the layer as Docker does.
	skipContent bool

	// maxTime is the newest mtime or ctime recorded since the last call to
	// takeMaxTime; the snapshotter waits for the filesystem clock to pass
	// it before the next command can modify files.
	maxTime int64
}

// NewLayeredMap creates a new layered map which keeps track of adds and deletes.
func NewLayeredMap(mode Mode) *LayeredMap {
	return &LayeredMap{
		mode:     mode,
		image:    map[string]fileState{},
		adds:     map[string]fileState{},
		deletes:  map[string]struct{}{},
		observed: map[string]fileState{},
	}
}

// Snapshot closes the open layer and starts a new one.
func (l *LayeredMap) Snapshot() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for p, s := range l.adds {
		l.image[p] = s
	}
	for p := range l.deletes {
		delete(l.image, p)
	}
	l.adds = map[string]fileState{}
	l.deletes = map[string]struct{}{}
	l.observed = map[string]fileState{}
}

// Key returns a hash of the files added and deleted in the open layer.
func (l *LayeredMap) Key() (string, error) {
	l.mu.Lock()
	adds := make(map[string]string, len(l.adds))
	for p, s := range l.adds {
		adds[p] = s.String()
	}
	deletes := l.deletes
	c := bytes.NewBuffer([]byte{})
	enc := json.NewEncoder(c)
	err := enc.Encode(adds)
	if err == nil {
		err = enc.Encode(deletes)
	}
	l.mu.Unlock()
	if err != nil {
		return "", err
	}
	return util.SHA256(c)
}

func (l *LayeredMap) lookup(p string) (fileState, bool) {
	if s, ok := l.adds[p]; ok {
		return s, true
	}
	if _, ok := l.deletes[p]; ok {
		return fileState{}, false
	}
	s, ok := l.image[p]
	return s, ok
}

// isSymlink reports whether path was a symlink when CheckFileChange last saw
// it. Paths it has not seen are reported as symlinks, the cautious answer.
func (l *LayeredMap) isSymlink(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.observed[path]
	return !ok || st.mode&syscall.S_IFMT == syscall.S_IFLNK
}

// GetCurrentPaths returns all paths in the image including the open layer.
func (l *LayeredMap) GetCurrentPaths() map[string]struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	paths := make(map[string]struct{}, len(l.image)+len(l.adds))
	for f := range l.image {
		if _, ok := l.deletes[f]; !ok {
			paths[f] = struct{}{}
		}
	}
	for f := range l.adds {
		paths[f] = struct{}{}
	}
	return paths
}

// AddDelete records the deletion of s in the open layer.
func (l *LayeredMap) AddDelete(s string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deletes[s] = struct{}{}
	delete(l.adds, s)
	return nil
}

// Add records s as added in the open layer.
func (l *LayeredMap) Add(s string) error {
	l.mu.Lock()
	st, ok := l.observed[s]
	l.mu.Unlock()
	if !ok {
		var err error
		if st, err = statState(s); err != nil {
			return fmt.Errorf("Error creating hash for %s: %w", s, err)
		}
	}
	if l.mode == ModeFull && st.digest == nil && !l.skipContent {
		d, err := contentDigest(s, st)
		if err != nil {
			return fmt.Errorf("Error creating hash for %s: %w", s, err)
		}
		st.digest = d
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.adds[s] = st
	delete(l.deletes, s)
	l.noteTime(st)
	return nil
}

func (l *LayeredMap) noteTime(s fileState) {
	l.maxTime = max(l.maxTime, s.mtime, s.ctime)
}

// takeMaxTime returns and resets the newest timestamp recorded.
func (l *LayeredMap) takeMaxTime() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.maxTime
	l.maxTime = 0
	return t
}

// CheckFileChange reports whether the file at s differs from the image. It
// is safe for concurrent use. A file that is not in the image is changed.
func (l *LayeredMap) CheckFileChange(s string) (bool, error) {
	t := timing.Start("Hashing files")
	defer timing.DefaultRun.Stop(t)

	cur, err := statState(s)
	if err != nil {
		return false, err
	}
	l.mu.Lock()
	old, ok := l.lookup(s)
	l.mu.Unlock()

	changed := true
	switch {
	case !ok:
	case cur.sameStat(old):
		changed = false
		cur.digest = old.digest
	case l.mode == ModeTime:
		changed = cur.mtime != old.mtime || cur.ctime != old.ctime || cur.ino != old.ino
	case l.mode == ModeRedo:
		// Any stat difference, ctime included, is a change.
	case !cur.sameVisible(old) || old.digest == nil:
		// ModeFull: a visible attribute changed, or only ctime or the
		// inode changed on a file whose content was never hashed.
	default:
		// ModeFull: only ctime or the inode changed. Compare content
		// and xattrs to tell a no-op from a real change.
		d, err := contentDigest(s, cur)
		if err != nil {
			return false, err
		}
		cur.digest = d
		changed = *d != *old.digest
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.noteTime(cur)
	if changed {
		l.observed[s] = cur
	} else if !cur.sameStat(old) {
		// Unchanged as far as the layer is concerned; remember the new
		// stat so that the next scan does not hash the file again.
		if _, inAdds := l.adds[s]; inAdds {
			l.adds[s] = cur
		} else {
			l.image[s] = cur
		}
	}
	return changed, nil
}
