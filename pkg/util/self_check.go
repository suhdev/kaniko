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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/sirupsen/logrus"

	"github.com/suhdev/kaniko/pkg/config"
)

// KanikoFiles records kaniko's own files: the executor, the credential helpers
// and the certificates in the kaniko directory. When
// kaniko builds in its own root, a RUN command could change them; Verify
// notices that, so that a build never goes on to push with a tampered
// executor, helper or certificate.
type KanikoFiles struct {
	files map[string]fileStamp
}

type fileStamp struct {
	size  int64
	mode  fs.FileMode
	mtime int64
	ctime int64
	ino   uint64
}

func stampOf(fi os.FileInfo) fileStamp {
	s := fileStamp{size: fi.Size(), mode: fi.Mode(), mtime: fi.ModTime().UnixNano()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		s.ctime = st.Ctim.Nano()
		s.ino = st.Ino
	}
	return s
}

// kanikoFileDirs are the directories under the kaniko directory whose files
// are recorded, besides the executables directly in it.
var kanikoFileDirs = []string{"ssl"}

// RecordKanikoFiles records the current state of kaniko's own files.
func RecordKanikoFiles() (*KanikoFiles, error) {
	k := &KanikoFiles{files: map[string]fileStamp{}}
	dir := config.KanikoDir
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range entries {
		if e.Type().IsRegular() && isKanikoExecutable(e.Name()) {
			if err := k.add(filepath.Join(dir, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	if exe, err := os.Executable(); err == nil {
		if err := k.add(exe); err != nil {
			return nil, err
		}
	}
	for _, sub := range kanikoFileDirs {
		err := filepath.WalkDir(filepath.Join(dir, sub), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.Type().IsRegular() || d.Type()&fs.ModeSymlink != 0 {
				return k.add(p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	logrus.Debugf("Recorded %d of kaniko's own files", len(k.files))
	return k, nil
}

func isKanikoExecutable(name string) bool {
	return name == "executor" || name == "warmer" || strings.HasPrefix(name, "docker-credential-")
}

func (k *KanikoFiles) add(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	k.files[p] = stampOf(fi)
	return nil
}

// Verify returns an error naming the recorded files that were changed or
// removed since they were recorded. A nil KanikoFiles verifies nothing.
func (k *KanikoFiles) Verify() error {
	if k == nil {
		return nil
	}
	var changed []string
	for p, want := range k.files {
		fi, err := os.Lstat(p)
		if err != nil || stampOf(fi) != want {
			changed = append(changed, p)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	return fmt.Errorf("kaniko's own files were changed during the build, so the build cannot be trusted: %s; "+
		"RUN commands share kaniko's root filesystem unless kaniko builds with --root-dir", strings.Join(changed, ", "))
}
