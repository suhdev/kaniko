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
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	securejoin "github.com/cyphar/filepath-securejoin"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

// An intermediate stage that later stages only read files from, through
// COPY --from or RUN --mount=from, is cached as a whole: after it is built,
// the files that later stages need are pushed to the cache under a key made
// of the stage's composite key and those paths. When a later build finds that
// entry, the stage is not built at all, not even unpacked: its files are
// extracted straight into the directory that later stages read them from.

// stageFilesKey returns the cache key of the files that later stages need
// from a stage whose composite key is stageKey.
func stageFilesKey(stageKey string, deps []string) (string, error) {
	sorted := slices.Clone(deps)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	k := NewCompositeCache("stage-files", stageKey)
	k.AddKey(sorted...)
	return k.Hash()
}

// canCacheStageFiles reports whether the files of stage index can be cached
// as a whole: caching is on for every kind of layer, the stage is neither the
// final one nor the base of a later stage, and later stages read files from it.
func (s *stageBuilder) canCacheStageFiles(deps []string) bool {
	return s.opts.Cache && s.opts.CacheRunLayers && s.opts.CacheCopyLayers &&
		!s.stage.Final && !s.stage.SaveStage && len(deps) > 0
}

// reuseCachedStage looks up the files of the stage in the cache and, when
// they are there, extracts them into dstDir and applies the stage's metadata
// instructions, so that the stage does not need to be built.
func (s *stageBuilder) reuseCachedStage(deps []string, dstDir string) (bool, error) {
	if !s.canCacheStageFiles(deps) {
		return false, nil
	}
	if _, err := s.cacheKeys(*s.initialCompositeKey(), s.cf.Config); err != nil {
		return false, err
	}
	key, err := stageFilesKey(s.finalCacheKey, deps)
	if err != nil {
		return false, err
	}
	img, err := s.layerCache.RetrieveLayer(key)
	if err != nil {
		logrus.Debugf("No cached files for stage %d: %v", s.stage.Index, err)
		return false, nil
	}
	layers, err := img.Layers()
	if err != nil || len(layers) != 1 {
		logrus.Debugf("Ignoring cached files for stage %d: unexpected layers (%v)", s.stage.Index, err)
		return false, nil
	}
	rc, err := layers[0].Uncompressed()
	if err != nil {
		logrus.Debugf("Ignoring cached files for stage %d: %v", s.stage.Index, err)
		return false, nil
	}
	defer rc.Close()
	if err := os.RemoveAll(dstDir); err != nil {
		return false, err
	}
	if err := extractStageFiles(rc, dstDir); err != nil {
		// A partial extraction must not be used; the stage is built instead.
		logrus.Warnf("Extracting cached files of stage %d failed, building it: %v", s.stage.Index, err)
		return false, os.RemoveAll(dstDir)
	}

	// The metadata instructions still run: a later stage that starts from
	// the same build args must see the ones this stage declared.
	for _, cmd := range s.cmds {
		if cmd != nil && cmd.MetadataOnly() {
			if err := cmd.ExecuteCommand(&s.cf.Config, s.args); err != nil {
				return false, err
			}
		}
	}
	logrus.Infof("Using cached files of stage %d (%s); skipping its build", s.stage.Index, s.stage.BaseName)
	return true, nil
}

// pushStageFiles pushes the files that later stages need from the stage,
// which DoBuild saved in srcDir, to the cache.
func (s *stageBuilder) pushStageFiles(deps []string, srcDir string) error {
	if !s.canCacheStageFiles(deps) || s.opts.NoPushCache || s.finalCacheKey == "" {
		return nil
	}
	key, err := stageFilesKey(s.finalCacheKey, deps)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(config.KanikoDir, "stage-files-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := writeStageFiles(f, srcDir); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return s.pushLayerToCache(s.opts, key, f.Name(), fmt.Sprintf("kaniko: files of stage %d", s.stage.Index))
}

// writeStageFiles writes the tree below dir to w as a tar with paths relative
// to dir, keeping the modes, owners and link targets that cache keys of
// COPY --from hash.
func writeStageFiles(w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	err := filepath.Walk(dir, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." {
			return err
		}
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(path); err != nil {
				return err
			}
		}
		if !fi.Mode().IsRegular() && !fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
			logrus.Debugf("Not caching special file %s of a stage", path)
			return nil
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if fi.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uname, hdr.Gname = "", ""
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			hdr.Uid, hdr.Gid = int(st.Uid), int(st.Gid)
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(tw, src)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// extractStageFiles extracts a tar written by writeStageFiles into dir.
func extractStageFiles(r io.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	type dirMeta struct {
		path  string
		mode  os.FileMode
		mtime time.Time
	}
	var dirs []dirMeta
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		path, err := securejoin.SecureJoin(dir, hdr.Name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		mode := hdr.FileInfo().Mode()
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{path, mode, hdr.ModTime})
		case tar.TypeReg:
			f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.Symlink(hdr.Linkname, path); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected entry %s of type %c", hdr.Name, hdr.Typeflag)
		}
		if err := util.Lchown(path, hdr.Uid, hdr.Gid); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg {
			if err := os.Chmod(path, mode.Perm()|mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)); err != nil {
				return err
			}
			if err := os.Chtimes(path, hdr.ModTime, hdr.ModTime); err != nil {
				return err
			}
		}
	}
	// Directories get their modes last, so that a read-only directory does
	// not stop its contents from being written.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := os.Chmod(d.path, d.mode.Perm()|d.mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)); err != nil {
			return err
		}
		if err := os.Chtimes(d.path, d.mtime, d.mtime); err != nil {
			return err
		}
	}
	return nil
}
