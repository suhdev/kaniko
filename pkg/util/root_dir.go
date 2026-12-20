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
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	securejoin "github.com/cyphar/filepath-securejoin"
	"github.com/sirupsen/logrus"

	"github.com/suhdev/kaniko/pkg/config"
)

// ErrKanikoPath is returned for a path of the image being built that kaniko
// keeps for itself, such as /kaniko, where the executor, its credential
// helpers and certificates live.
var ErrKanikoPath = errors.New("path is reserved for kaniko")

// ImagePath returns where the absolute path p of the image being built is on
// disk. When kaniko builds in its own root it is p itself. With --root-dir it
// is p inside the root directory, with every symbolic link resolved as if the
// root directory were /, so that no link in the image leads out of it.
func ImagePath(p string) (string, error) {
	p = filepath.Clean("/" + p)
	if !config.InRootDir() {
		return p, nil
	}
	resolved, err := securejoin.SecureJoin(config.RootDir, p)
	if err != nil {
		return "", fmt.Errorf("resolving %s in %s: %w", p, config.RootDir, err)
	}
	return resolved, nil
}

// ImageParentPath is ImagePath, except that the last element of p is not
// resolved, for a path that is replaced rather than followed.
func ImageParentPath(p string) (string, error) {
	p = filepath.Clean("/" + p)
	if p == "/" {
		return ImagePath(p)
	}
	dir, err := ImagePath(filepath.Dir(p))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(p)), nil
}

// ContainerPath is the reverse of ImagePath: it returns the path that the
// file at hostPath has in the image being built.
func ContainerPath(hostPath string) string {
	if !config.InRootDir() {
		return hostPath
	}
	rel, err := filepath.Rel(config.RootDir, hostPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return hostPath
	}
	return filepath.Clean("/" + rel)
}

// CheckDestination returns ErrKanikoPath when the path on disk dest, where an
// instruction is about to write, is inside the kaniko directory.
func CheckDestination(dest string) error {
	p := filepath.Clean(dest)
	if HasFilepathPrefix(p, config.KanikoDir, false) {
		return fmt.Errorf("%w: %s is inside %s, which holds kaniko's executor, credentials and build state; build with --root-dir to use this path in the image", ErrKanikoPath, p, config.KanikoDir)
	}
	return nil
}

// EvalSymlinks is filepath.EvalSymlinks for paths of the image being built:
// with --root-dir, absolute symbolic links are resolved inside the root
// directory. Like filepath.EvalSymlinks it fails when the path does not exist.
func EvalSymlinks(path string) (string, error) {
	if !config.InRootDir() || !HasFilepathPrefix(path, config.RootDir, false) {
		return filepath.EvalSymlinks(path)
	}
	resolved, err := ImagePath(ContainerPath(path))
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// rootDirIgnoreList returns the paths below the root directory that are never
// part of a layer when building with --root-dir. They are the paths that are
// mounts in a container: the build gets the ones of kaniko's container.
func rootDirIgnoreList() []IgnoreListEntry {
	var entries []IgnoreListEntry
	for _, p := range RootDirRuntimePaths {
		entries = append(entries, IgnoreListEntry{Path: filepath.Join(config.RootDir, p)})
	}
	return entries
}

// RootDirRuntimePaths are the paths that a container runtime mounts into
// every container, and that kaniko provides to RUN commands when it builds
// with --root-dir.
var RootDirRuntimePaths = []string{
	"/dev",
	"/proc",
	"/sys",
	"/etc/hosts",
	"/etc/hostname",
	"/etc/resolv.conf",
}

// MountPoints returns the mount points listed in the mountinfo file of
// kaniko's process.
func MountPoints() ([]string, error) {
	f, err := os.Open(config.MountInfoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var points []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 {
			continue
		}
		points = append(points, unescapeMountPath(fields[4]))
	}
	return points, scanner.Err()
}

// unescapeMountPath decodes the octal escapes (such as \040 for a space)
// that mountinfo uses in paths.
func unescapeMountPath(p string) string {
	if !strings.Contains(p, `\`) {
		return p
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' && i+4 <= len(p) {
			if n, err := strconv.ParseUint(p[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// CheckRootDir makes sure that dir can be used as --root-dir, and creates it
// when it does not exist.
func CheckRootDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("--root-dir must be an absolute path, not %q", dir)
	}
	dir = filepath.Clean(dir)
	if dir == "/" {
		return nil
	}
	if HasFilepathPrefix(config.KanikoDir, dir, false) {
		return fmt.Errorf("--root-dir %s must not contain the kaniko directory %s", dir, config.KanikoDir)
	}
	if HasFilepathPrefix(dir, config.KanikoDir, false) {
		return fmt.Errorf("--root-dir %s must not be inside the kaniko directory %s", dir, config.KanikoDir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating --root-dir: %w", err)
	}
	return nil
}

// CheckRootDirEmpty makes sure that the --root-dir dir is empty, so that
// nothing but the image being built ends up in it.
func CheckRootDirEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading --root-dir: %w", err)
	}
	for _, e := range entries {
		if e.Name() == "lost+found" {
			continue
		}
		return fmt.Errorf("--root-dir %s is not empty (it holds %s); kaniko unpacks the image into it, so it must start empty", dir, e.Name())
	}
	return nil
}

// CleanRootDir removes everything kaniko put into the --root-dir. It never
// descends into a mount point, so that a mount left behind by a failed
// unmount cannot have its files deleted.
func CleanRootDir() error {
	if !config.InRootDir() {
		return nil
	}
	points, err := MountPoints()
	if err != nil {
		return fmt.Errorf("listing mount points: %w", err)
	}
	root := filepath.Clean(config.RootDir)
	var below []string
	for _, p := range points {
		if p != root && HasFilepathPrefix(p, root, false) {
			below = append(below, filepath.Clean(p))
		}
	}
	logrus.Infof("Removing the contents of the root directory %s", root)
	return removeContents(root, below)
}

func removeContents(dir string, mounts []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		switch {
		case isMountPoint(p, mounts):
			logrus.Warnf("Not removing %s: something is still mounted there", p)
		case containsMountPoint(p, mounts) && e.IsDir():
			if err := removeContents(p, mounts); err != nil {
				errs = append(errs, err)
			}
		default:
			if err := os.RemoveAll(p); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func isMountPoint(p string, mounts []string) bool {
	for _, m := range mounts {
		if m == p {
			return true
		}
	}
	return false
}

func containsMountPoint(p string, mounts []string) bool {
	for _, m := range mounts {
		if HasFilepathPrefix(m, p, true) {
			return true
		}
	}
	return false
}
