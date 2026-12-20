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

package runmount

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	securejoin "github.com/cyphar/filepath-securejoin"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	otiai10Cpy "github.com/otiai10/copy"
	"github.com/sirupsen/logrus"
)

const (
	lockSuffix = ".lock"
	idSuffix   = ".id"
)

// cache makes the cache directory of the mount available at target. The
// directory lives under the cache directory of the build, which can be a
// volume, so it is kept between builds. On Close it moves back there, so its
// files never end up in a layer.
func (s *Session) cache(m *instructions.Mount, target string) error {
	id := firstOf(m.CacheID, target)
	useMount := canMount()
	dir, err := s.openCache(id, m, useMount)
	if err != nil {
		return fmt.Errorf("cache %q: %w", id, err)
	}

	if useMount {
		target, err := s.prepare(target, kindDir, false)
		if err != nil {
			return err
		}
		return s.bindMount(dir, target, m.ReadOnly)
	}

	target, err = s.prepare(target, kindNone, true)
	if err != nil {
		return err
	}
	// Moving the directory is instant, but only works within one filesystem.
	if err := os.Rename(dir, target); err == nil {
		s.onClose(func() error { return os.Rename(target, dir) })
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("moving cache into place: %w", err)
	}
	if err := copyDir(dir, target); err != nil {
		return fmt.Errorf("copying cache into place: %w", err)
	}
	s.onClose(func() error {
		if m.ReadOnly {
			return nil
		}
		// Replace the stored cache with what the command left behind.
		tmp := dir + ".new-" + randomSuffix()
		if err := copyDir(target, tmp); err != nil {
			os.RemoveAll(tmp)
			return fmt.Errorf("saving cache %q: %w", id, err)
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		return os.Rename(tmp, dir)
	})
	return nil
}

// openCache locks the cache with the given id according to the sharing mode
// of m, creates it if needed, and returns its directory. The lock is released
// on Close.
func (s *Session) openCache(id string, m *instructions.Mount, useMount bool) (string, error) {
	root := s.cfg.CacheDir
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(id))
	name := hex.EncodeToString(sum[:16])
	dir := filepath.Join(root, name)

	lock, err := os.OpenFile(filepath.Join(root, name+lockSuffix), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	s.onClose(lock.Close)

	// Without real mounts a cache directory is moved into place, so it can
	// only be used by one build at a time, whatever its sharing mode.
	how := syscall.LOCK_EX
	sharing := m.CacheSharing
	if sharing == "" {
		sharing = instructions.MountSharingShared
	}
	if sharing == instructions.MountSharingShared && useMount {
		how = syscall.LOCK_SH
	}
	if sharing == instructions.MountSharingPrivate {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(lock.Fd()), how); err != nil {
		if sharing != instructions.MountSharingPrivate || !errors.Is(err, syscall.EWOULDBLOCK) {
			return "", fmt.Errorf("locking: %w", err)
		}
		// sharing=private gets a new, empty cache when the cache is in use.
		tmp, err := os.MkdirTemp(root, name+".private-")
		if err != nil {
			return "", err
		}
		s.onClose(func() error { return os.RemoveAll(tmp) })
		return tmp, s.initCache(tmp, m)
	}
	now := time.Now()
	_ = os.Chtimes(lock.Name(), now, now) // records the last use, for pruning
	if _, err := os.Stat(filepath.Join(root, name+idSuffix)); os.IsNotExist(err) {
		_ = os.WriteFile(filepath.Join(root, name+idSuffix), []byte(id), 0o600)
	}

	if _, err := os.Lstat(dir); err == nil {
		return dir, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	// Create the cache next to its final place, and move it there once it is
	// complete, so a failed seed never leaves a half-filled cache.
	tmp := dir + ".new-" + randomSuffix()
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return "", err
	}
	if err := s.initCache(tmp, m); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return dir, nil
}

// initCache sets the owner and mode of a new cache directory and, with from=,
// fills it with the files of a stage or image.
func (s *Session) initCache(dir string, m *instructions.Mount) error {
	if m.From != "" {
		root, err := s.cfg.FromDir(m.From)
		if err != nil {
			return err
		}
		src, err := securejoin.SecureJoin(root, m.Source)
		if err != nil {
			return err
		}
		if err := copyDir(src, dir); err != nil {
			return fmt.Errorf("filling cache from %s: %w", m.From, err)
		}
	}
	return chownChmod(dir, m, 0o755)
}

func copyDir(src, dst string) error {
	return otiai10Cpy.Copy(src, dst, otiai10Cpy.Options{
		PreserveOwner: true,
		PreserveTimes: true,
		OnSymlink:     func(string) otiai10Cpy.SymlinkAction { return otiai10Cpy.Shallow },
	})
}

// IgnoreRoot returns the directory that snapshots must ignore to leave out
// the cache directory dir: dir itself if its parent exists, and otherwise the
// highest of its parents that does not exist yet, which kaniko creates along
// with it.
func IgnoreRoot(dir string) string {
	dir = filepath.Clean(dir)
	root := dir
	for p := filepath.Dir(dir); p != filepath.Dir(p); p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			break
		}
		root = p
	}
	return root
}

// PruneCache deletes the least recently used caches in dir until the caches
// take at most maxSize bytes. Caches in use by another build are kept.
func PruneCache(dir string, maxSize int64) error {
	if maxSize <= 0 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	type cacheEntry struct {
		name    string
		size    int64
		lastUse time.Time
	}
	var caches []cacheEntry
	var total int64
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), lockSuffix)
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		size, err := dirSize(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		caches = append(caches, cacheEntry{name: name, size: size, lastUse: info.ModTime()})
		total += size
	}
	sort.Slice(caches, func(i, j int) bool { return caches[i].lastUse.Before(caches[j].lastUse) })
	for _, c := range caches {
		if total <= maxSize {
			break
		}
		if pruneOne(dir, c.name) {
			logrus.Infof("RUN --mount=type=cache: pruned cache %s (%d bytes)", c.name, c.size)
			total -= c.size
		}
	}
	return nil
}

func pruneOne(dir, name string) bool {
	lock, err := os.OpenFile(filepath.Join(dir, name+lockSuffix), os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		logrus.Warnf("Pruning cache %s: %v", name, err)
		return false
	}
	_ = os.Remove(filepath.Join(dir, name+idSuffix))
	_ = os.Remove(filepath.Join(dir, name+lockSuffix))
	return true
}

func dirSize(dir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return nil
			}
			size += info.Size()
		}
		return nil
	})
	return size, err
}
