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
	"os"
	"sync"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// isRoot reports whether the process runs with an effective UID of 0. It is a
// variable so tests can simulate either case.
var isRoot = func() bool { return os.Geteuid() == 0 }

var warnChownOnce sync.Once

// Chown changes the owner of path, following symlinks. See Lchown.
func Chown(path string, uid, gid int) error {
	return chown(path, uid, gid, os.Chown, os.Stat)
}

// Lchown changes the owner of path without following symlinks.
//
// The call is skipped when the file already has the requested owner, and a
// negative uid or gid leaves that ID unchanged. When kaniko does not run as
// root, the kernel only lets it give files away to itself; in that case a
// permission error is logged once and ignored, so that builds and tests that
// run unprivileged still produce files (owned by the current user) instead of
// failing.
func Lchown(path string, uid, gid int) error {
	return chown(path, uid, gid, os.Lchown, os.Lstat)
}

func chown(path string, uid, gid int, do func(string, int, int) error, stat func(string) (os.FileInfo, error)) error {
	if uid < 0 && gid < 0 {
		return nil
	}
	if fi, err := stat(path); err == nil {
		if st := getSyscallStatT(fi); st != nil &&
			(uid < 0 || int(st.Uid) == uid) && (gid < 0 || int(st.Gid) == gid) {
			return nil
		}
	}
	err := do(path, uid, gid)
	if err != nil && !isRoot() && (errors.Is(err, unix.EPERM) || errors.Is(err, unix.EINVAL)) {
		warnChownOnce.Do(func() {
			logrus.Warnf("Not running as root: cannot change file ownership (first failure: %s to %d:%d); files keep the current user as owner", path, uid, gid)
		})
		return nil
	}
	return err
}
