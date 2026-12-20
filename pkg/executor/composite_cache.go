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

package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/suhdev/kaniko/pkg/util"
)

// NewCompositeCache returns an initialized composite cache object.
func NewCompositeCache(initial ...string) *CompositeCache {
	c := CompositeCache{
		keys: initial,
	}
	return &c
}

// CompositeCache is a type that generates a cache key from a series of keys.
type CompositeCache struct {
	keys []string
}

// AddKey adds the specified key to the sequence.
func (s *CompositeCache) AddKey(k ...string) {
	s.keys = append(s.keys, k...)
}

// Key returns the human readable composite key as a string.
func (s *CompositeCache) Key() string {
	return strings.Join(s.keys, "-")
}

// Hash returns the composite key in a string SHA256 format. Every key is
// prefixed with its length, so that keys which join to the same string, such
// as "a-b","c" and "a","b-c", still hash differently.
func (s *CompositeCache) Hash() (string, error) {
	h := sha256.New()
	for _, k := range s.keys {
		fmt.Fprintf(h, "%d:%s\x00", len(k), k)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// AddPath adds the hash of the file or directory at p to the key. The hash
// covers the path relative to the root of context, so that renaming a file
// that a wildcard matches changes the key, and for a directory the names,
// modes, owners and contents of everything below it.
func (s *CompositeCache) AddPath(p string, context util.FileContext) error {
	sha := sha256.New()
	fi, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("could not add path: %w", err)
	}

	if fi.Mode().IsDir() {
		empty, k, err := hashDir(p, context)
		if err != nil {
			return err
		}

		// Only add the hash of this directory to the key
		// if there is any ignored content.
		if !empty || !context.ExcludesFile(p) {
			s.keys = append(s.keys, k)
		}
		return nil
	}

	if context.ExcludesFile(p) {
		return nil
	}
	fh, err := util.CacheHasher()(p)
	if err != nil {
		return err
	}
	fmt.Fprintf(sha, "%s\x00%s", contextRelPath(p, context), fh)

	s.keys = append(s.keys, fmt.Sprintf("%x", sha.Sum(nil)))
	return nil
}

// contextRelPath returns p relative to the root of context, or its base name
// when it is not below it, so that keys do not depend on where the build
// context is on disk.
func contextRelPath(p string, context util.FileContext) string {
	if context.Root != "" {
		if rel, err := filepath.Rel(context.Root, p); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.Base(p)
}

// HashDir returns a hash of the directory.
func hashDir(p string, context util.FileContext) (bool, string, error) {
	sha := sha256.New()
	empty := true
	if err := filepath.Walk(p, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		exclude := context.ExcludesFile(path)
		if exclude {
			return nil
		}

		fileHash, err := util.CacheHasher()(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(p, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(sha, "%s\x00%s\x00", filepath.ToSlash(rel), fileHash)
		empty = false
		return nil
	}); err != nil {
		return false, "", err
	}

	return empty, fmt.Sprintf("%x", sha.Sum(nil)), nil
}
