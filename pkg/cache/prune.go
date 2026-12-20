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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// staleTempAge is how old a leftover download of the warmer must be before
// prune removes it, so that it never removes a download that is running.
const staleTempAge = time.Hour

// PruneResult lists what a prune removed, or would remove in a dry run.
type PruneResult struct {
	Removed []string
	Bytes   int64
}

func (r *PruneResult) add(path string, size int64) {
	r.Removed = append(r.Removed, path)
	r.Bytes += size
}

// PruneCacheDir removes the base images in a --cache-dir directory that are
// older than ttl at now, their manifests, manifests without an image, and
// downloads that the warmer left behind. Directories, such as the caches of
// RUN --mount=type=cache under "mounts", are left alone. With dryRun it only
// reports what it would remove.
func PruneCacheDir(dir string, ttl time.Duration, now time.Time, dryRun bool) (PruneResult, error) {
	var res PruneResult
	entries, err := os.ReadDir(dir)
	if err != nil {
		return res, err
	}
	present := map[string]bool{}
	for _, e := range entries {
		present[e.Name()] = true
	}
	remove := func(name string, fi fs.FileInfo) error {
		path := filepath.Join(dir, name)
		res.add(path, fi.Size())
		if dryRun {
			return nil
		}
		logrus.Infof("Removing %s", path)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return res, err
		}
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "warmingImage.") || strings.HasPrefix(name, "warmingManifest."):
			if now.Sub(fi.ModTime()) > staleTempAge {
				if err := remove(name, fi); err != nil {
					return res, err
				}
			}
		case strings.HasSuffix(name, ".json"):
			// A manifest goes with the image it is named after.
			if !present[strings.TrimSuffix(name, ".json")] {
				if err := remove(name, fi); err != nil {
					return res, err
				}
			}
		case strings.HasPrefix(name, "sha256:"):
			if !Expired(fi.ModTime(), ttl, now) {
				continue
			}
			if err := remove(name, fi); err != nil {
				return res, err
			}
			if mfst, err := os.Lstat(filepath.Join(dir, name+".json")); err == nil {
				if err := remove(name+".json", mfst); err != nil {
					return res, err
				}
			}
		}
	}
	return res, nil
}

// PruneLayoutCache removes the entries of an OCI layout layer cache, given as
// --cache-repo oci:<path>, that are older than ttl at now. Each entry is the
// layout directory <path>:<cache key>; its age is the creation time of the
// image in it, as for lookups. With dryRun it only reports what it would remove.
func PruneLayoutCache(repo string, ttl time.Duration, now time.Time, dryRun bool) (PruneResult, error) {
	var res PruneResult
	repo = filepath.Clean(strings.TrimPrefix(repo, "oci:"))
	parent, base := filepath.Dir(repo), filepath.Base(repo)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), base+":") {
			continue
		}
		path := filepath.Join(parent, e.Name())
		img, err := locateImage(path)
		var created time.Time
		if err == nil {
			if cf, cerr := img.ConfigFile(); cerr == nil {
				created = cf.Created.Time
			}
		}
		if created.IsZero() {
			// An entry that cannot be read is never found by a lookup
			// either, but it may be one that a build is writing.
			fi, err := e.Info()
			if err != nil || now.Sub(fi.ModTime()) <= staleTempAge {
				continue
			}
		} else if !Expired(created, ttl, now) {
			continue
		}
		size, err := dirSize(path)
		if err != nil {
			return res, err
		}
		res.add(path, size)
		if dryRun {
			continue
		}
		logrus.Infof("Removing %s", path)
		if err := os.RemoveAll(path); err != nil {
			return res, fmt.Errorf("removing %s: %w", path, err)
		}
	}
	return res, nil
}

func dirSize(dir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			size += fi.Size()
		}
		return nil
	})
	return size, err
}
