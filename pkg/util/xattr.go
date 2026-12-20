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
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// skipXattr reports whether an extended attribute is host or runtime state
// that must not be copied into image layers.
func skipXattr(name string) bool {
	switch {
	case name == "security.selinux":
		// SELinux labels belong to the host policy, not the image.
		return true
	case strings.HasPrefix(name, "system."):
		// POSIX ACLs and NFSv4 ACLs use filesystem specific encodings.
		return true
	case strings.HasPrefix(name, "trusted.overlay."), strings.HasPrefix(name, "user.overlay."):
		// overlayfs bookkeeping from the filesystem kaniko runs on.
		return true
	}
	return false
}

// lgetxattr retrieves the value of the extended attribute identified by attr
// on path without following symlinks. It returns a nil slice and nil error if
// the attribute is not set.
func lgetxattr(path string, attr string) ([]byte, error) {
	// Start with a 128 byte buffer, which is enough for security.capability,
	// and grow it if the kernel reports that the value is larger.
	dest := make([]byte, 128)
	sz, err := unix.Lgetxattr(path, attr, dest)
	for errors.Is(err, unix.ERANGE) {
		// Ask the kernel for the actual size, then retry.
		sz, err = unix.Lgetxattr(path, attr, nil)
		if err != nil {
			break
		}
		dest = make([]byte, sz)
		sz, err = unix.Lgetxattr(path, attr, dest)
	}
	if errors.Is(err, unix.ENODATA) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return dest[:sz], nil
}

// Lgetxattr returns the value of the extended attribute attr of path without
// following symlinks, or nil if it is not set.
func Lgetxattr(path string, attr string) ([]byte, error) {
	return lgetxattr(path, attr)
}

func llistxattr(path string) ([]string, error) {
	buf := make([]byte, 256)
	sz, err := unix.Llistxattr(path, buf)
	for errors.Is(err, unix.ERANGE) {
		sz, err = unix.Llistxattr(path, nil)
		if err != nil {
			break
		}
		buf = make([]byte, sz)
		sz, err = unix.Llistxattr(path, buf)
	}
	if errors.Is(err, unix.ENOTSUP) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range bytes.Split(buf[:sz], []byte{0}) {
		if len(name) > 0 {
			names = append(names, string(name))
		}
	}
	sort.Strings(names)
	return names, nil
}

// Xattrs returns the extended attributes of path (not following symlinks)
// that belong in an image layer, sorted by name.
func Xattrs(path string) ([]string, map[string][]byte, error) {
	names, err := llistxattr(path)
	if err != nil {
		return nil, nil, err
	}
	var keep []string
	values := map[string][]byte{}
	for _, name := range names {
		if skipXattr(name) {
			continue
		}
		v, err := lgetxattr(path, name)
		if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading xattr %q of %s: %w", name, path, err)
		}
		if v == nil {
			continue
		}
		keep = append(keep, name)
		values[name] = v
	}
	return keep, values, nil
}

// readXattrsToTarHeader stores the extended attributes of path, including
// file capabilities (security.capability), as PAX records in hdr.
func readXattrsToTarHeader(path string, hdr *tar.Header) error {
	names, values, err := Xattrs(path)
	if err != nil {
		return err
	}
	for _, name := range names {
		if hdr.PAXRecords == nil {
			hdr.PAXRecords = make(map[string]string)
		}
		hdr.PAXRecords[paxXattrPrefix+name] = string(values[name])
	}
	return nil
}

// writeXattrsFromTarHeader applies the extended attributes recorded in hdr
// to path. It must run after chown, which clears security.capability.
// Attributes the filesystem does not support are skipped. Attributes kaniko
// is not allowed to set (for example trusted.* without CAP_SYS_ADMIN) are
// logged and skipped, except file capabilities when running as root, which
// are required for a correct image.
func writeXattrsFromTarHeader(path string, hdr *tar.Header) error {
	if len(hdr.PAXRecords) == 0 {
		return nil
	}
	names := make([]string, 0, len(hdr.PAXRecords))
	for k := range hdr.PAXRecords {
		if name, ok := strings.CutPrefix(k, paxXattrPrefix); ok && !skipXattr(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		err := unix.Lsetxattr(path, name, []byte(hdr.PAXRecords[paxXattrPrefix+name]), 0)
		switch {
		case err == nil, errors.Is(err, unix.ENOTSUP):
		case (errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES)) &&
			(name != securityCapabilityXattr || !isRoot()):
			logrus.Warnf("Not permitted to set xattr %q on %s, skipping", name, path)
		default:
			return fmt.Errorf("failed to write %q attribute to %q: %w", name, path, err)
		}
	}
	return nil
}

// mknod creates the character device, block device or FIFO described by hdr.
// Creating device nodes needs CAP_MKNOD; without it the node is skipped with
// a warning and created is false.
func mknod(path string, hdr *tar.Header) (created bool, err error) {
	mode := uint32(hdr.Mode & 0o7777)
	switch hdr.Typeflag {
	case tar.TypeChar:
		mode |= unix.S_IFCHR
	case tar.TypeBlock:
		mode |= unix.S_IFBLK
	case tar.TypeFifo:
		mode |= unix.S_IFIFO
	default:
		return false, fmt.Errorf("%s is not a special file", hdr.Name)
	}
	dev := unix.Mkdev(uint32(hdr.Devmajor), uint32(hdr.Devminor))
	err = unix.Mknod(path, mode, int(dev))
	if err != nil && hdr.Typeflag != tar.TypeFifo && errors.Is(err, unix.EPERM) {
		logrus.Warnf("Not permitted to create device node %s (needs CAP_MKNOD), skipping", path)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("creating %s: %w", path, err)
	}
	return true, nil
}
