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

// Package rootdir gives RUN commands what a container runtime gives every
// container when kaniko builds in a root directory of its own (--root-dir):
// /dev, /proc, /sys, /etc/hosts, /etc/hostname and /etc/resolv.conf. These
// paths are on kaniko's ignore list, so they are never part of a layer.
package rootdir

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/suhdev/kaniko/pkg/runmount"
)

// These are replaced in tests.
var (
	mountFn   = unix.Mount
	unmountFn = func(target string) error { return unix.Unmount(target, unix.MNT_DETACH) }
	canMount  = runmount.CanMount
	mknodFn   = unix.Mknod
	// hostRoot is the root of kaniko's own container, whose runtime files
	// are copied into the root directory.
	hostRoot = "/"
)

// etcFiles are copied from kaniko's container, as a runtime mounts them.
var etcFiles = []string{"hosts", "hostname", "resolv.conf"}

// devices are created in /dev when kaniko cannot bind mount its own /dev.
var devices = []struct {
	name         string
	major, minor uint32
}{
	{"null", 1, 3},
	{"zero", 1, 5},
	{"full", 1, 7},
	{"random", 1, 8},
	{"urandom", 1, 9},
	{"tty", 5, 0},
}

var warnOnce sync.Once

// Prepare creates the runtime paths in root. It changes nothing that is
// already in place, so calling it again is cheap. Calling it right after the
// base image is unpacked keeps the changes out of the first layer.
func Prepare(root string) error {
	for _, d := range []string{"dev", "proc", "sys"} {
		if err := mkdirIfMissing(filepath.Join(root, d), 0o755); err != nil {
			return err
		}
	}
	if err := copyEtcFiles(root); err != nil {
		return err
	}
	if !canMount() {
		createDevices(filepath.Join(root, "dev"))
	}
	return nil
}

// Enter makes root ready to run a command chrooted into it. The returned
// function undoes it, and must be called once the command has finished and
// before the filesystem is snapshotted or deleted.
func Enter(root string) (func() error, error) {
	if err := Prepare(root); err != nil {
		return nil, fmt.Errorf("preparing %s: %w", root, err)
	}
	if !canMount() {
		warnOnce.Do(func() {
			logrus.Warnf("kaniko cannot create mounts here (it needs CAP_SYS_ADMIN), so RUN commands in --root-dir %s get no /proc or /sys and only basic devices in /dev", root)
		})
		return func() error { return nil }, nil
	}

	var mounted []string
	leave := func() error {
		var errs []error
		for i := len(mounted) - 1; i >= 0; i-- {
			if err := unmountFn(mounted[i]); err != nil {
				errs = append(errs, fmt.Errorf("unmounting %s: %w", mounted[i], err))
			}
		}
		mounted = nil
		return errors.Join(errs...)
	}
	fail := func(err error) (func() error, error) {
		if lerr := leave(); lerr != nil {
			logrus.Warnf("Undoing the mounts of %s: %v", root, lerr)
		}
		return nil, err
	}

	proc := filepath.Join(root, "proc")
	if err := mountFn("proc", proc, "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		// A new proc filesystem can be refused in a container whose own
		// /proc is partly masked; its /proc is used then.
		logrus.Debugf("Mounting proc at %s: %v; bind mounting /proc instead", proc, err)
		if err := bind(filepath.Join(hostRoot, "proc"), proc); err != nil {
			return fail(err)
		}
	}
	mounted = append(mounted, proc)

	for _, d := range []string{"dev", "sys"} {
		target := filepath.Join(root, d)
		if err := bind(filepath.Join(hostRoot, d), target); err != nil {
			return fail(err)
		}
		mounted = append(mounted, target)
	}
	return leave, nil
}

// bind bind mounts src and everything mounted below it at target. The mount
// is made a slave of src, so that unmounting it can never unmount anything
// from kaniko's own container.
func bind(src, target string) error {
	if err := mountFn(src, target, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mounting %s at %s: %w", src, target, err)
	}
	if err := mountFn("", target, "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		if uerr := unmountFn(target); uerr != nil {
			logrus.Warnf("Unmounting %s: %v", target, uerr)
		}
		return fmt.Errorf("making %s a slave mount: %w", target, err)
	}
	return nil
}

func mkdirIfMissing(dir string, mode os.FileMode) error {
	if _, err := os.Lstat(dir); err == nil || !os.IsNotExist(err) {
		return err
	}
	return os.Mkdir(dir, mode)
}

// copyEtcFiles copies /etc/hosts, /etc/hostname and /etc/resolv.conf of
// kaniko's container into the image, when the image has an /etc directory.
func copyEtcFiles(root string) error {
	etc := filepath.Join(root, "etc")
	if fi, err := os.Lstat(etc); err != nil || !fi.IsDir() {
		return nil //nolint:nilerr // an image without /etc gets none of them
	}
	for _, name := range etcFiles {
		data, err := os.ReadFile(filepath.Join(hostRoot, "etc", name))
		if err != nil {
			logrus.Debugf("Not providing /etc/%s: %v", name, err)
			continue
		}
		target := filepath.Join(etc, name)
		if fi, err := os.Lstat(target); err == nil {
			if fi.Mode().IsRegular() {
				if current, err := os.ReadFile(target); err == nil && bytes.Equal(current, data) {
					continue
				}
			}
			if err := os.RemoveAll(target); err != nil {
				return err
			}
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return fmt.Errorf("providing /etc/%s: %w", name, err)
		}
	}
	return nil
}

// createDevices creates the basic character devices in dev, as a fallback
// for the bind mount of kaniko's own /dev.
func createDevices(dev string) {
	for _, d := range devices {
		p := filepath.Join(dev, d.name)
		if _, err := os.Lstat(p); err == nil {
			continue
		}
		if err := mknodFn(p, syscall.S_IFCHR|0o666, int(unix.Mkdev(d.major, d.minor))); err != nil {
			logrus.Warnf("Cannot create %s for RUN commands (it needs CAP_MKNOD): %v", p, err)
			continue
		}
		// mknod is subject to the umask.
		if err := os.Chmod(p, 0o666); err != nil {
			logrus.Warnf("Setting the mode of %s: %v", p, err)
		}
	}
	for name, target := range map[string]string{
		"fd":     "/proc/self/fd",
		"stdin":  "/proc/self/fd/0",
		"stdout": "/proc/self/fd/1",
		"stderr": "/proc/self/fd/2",
	} {
		p := filepath.Join(dev, name)
		if _, err := os.Lstat(p); err == nil {
			continue
		}
		if err := os.Symlink(target, p); err != nil {
			logrus.Warnf("Creating %s: %v", p, err)
		}
	}
	for _, name := range []string{"shm", "pts"} {
		if err := mkdirIfMissing(filepath.Join(dev, name), 0o755); err != nil {
			logrus.Warnf("Creating %s: %v", filepath.Join(dev, name), err)
		}
	}
}
