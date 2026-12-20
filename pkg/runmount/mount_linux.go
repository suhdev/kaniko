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
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/sirupsen/logrus"

	"github.com/suhdev/kaniko/pkg/config"
)

// These are replaced in tests.
var (
	mountFn   = syscall.Mount
	unmountFn = func(target string) error { return syscall.Unmount(target, syscall.MNT_DETACH) }
	canMount  = sync.OnceValue(probeMount)
)

// CanMount reports whether kaniko may create mounts, which needs CAP_SYS_ADMIN.
func CanMount() bool {
	return canMount()
}

// probeMount reports whether kaniko may create mounts, which needs
// CAP_SYS_ADMIN. The default unprivileged kaniko pod does not have it, and
// RUN --mount then copies and moves files into place instead.
func probeMount() bool {
	dir, err := os.MkdirTemp(config.KanikoDir, ".mount-probe-")
	if err != nil {
		logrus.Debugf("RUN --mount: cannot probe for mount support: %v", err)
		return false
	}
	defer os.RemoveAll(dir)
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.Mkdir(src, 0o700); err != nil {
		return false
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return false
	}
	if err := mountFn(src, dst, "", syscall.MS_BIND, ""); err != nil {
		logrus.Infof("RUN --mount: kaniko cannot create mounts here (%v), so it copies mount sources into place", err)
		return false
	}
	if err := unmountFn(dst); err != nil {
		logrus.Warnf("RUN --mount: removing the probe mount: %v", err)
		return false
	}
	return true
}
