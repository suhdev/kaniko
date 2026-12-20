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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	securejoin "github.com/cyphar/filepath-securejoin"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	otiai10Cpy "github.com/otiai10/copy"
	"github.com/sirupsen/logrus"

	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

// Request describes the mounts of one RUN command.
type Request struct {
	Mounts []*instructions.Mount
	// WorkDir is the working directory of the command, which relative targets are resolved against.
	WorkDir string
	// Context is the build context, which bind mounts without from= read.
	Context util.FileContext
}

// Session holds the mounts of one RUN command while it runs.
type Session struct {
	cfg  *Config
	env  []string
	undo []func() error
}

// Env returns the environment variables that the mounts add to the command,
// such as SSH_AUTH_SOCK and secrets mounted with env=. They hold secret
// values, so they must never be logged.
func (s *Session) Env() []string {
	return s.env
}

// Close removes the mounts and puts back whatever they covered.
func (s *Session) Close() error {
	var errs []error
	for i := len(s.undo) - 1; i >= 0; i-- {
		if err := s.undo[i](); err != nil {
			errs = append(errs, err)
		}
	}
	s.undo = nil
	return errors.Join(errs...)
}

func (s *Session) onClose(f func() error) {
	s.undo = append(s.undo, f)
}

// Setup puts the mounts of req in place. On success the caller must Close the
// session once the command has finished.
func (c *Config) Setup(req Request) (_ *Session, err error) {
	s := &Session{cfg: c}
	defer func() {
		if err != nil {
			if cerr := s.Close(); cerr != nil {
				logrus.Warnf("Removing RUN mounts after a failed setup: %v", cerr)
			}
		}
	}()

	type indexed struct {
		m      *instructions.Mount
		target string
		ssh    int
	}
	var mounts []indexed
	sshCount := 0
	for _, m := range req.Mounts {
		target := m.Target
		switch m.Type {
		case instructions.MountTypeSecret:
			if target == "" && m.Env == nil {
				target = "/run/secrets/" + secretID(m)
			}
		case instructions.MountTypeSSH:
			if target == "" {
				target = fmt.Sprintf("/run/buildkit/ssh_agent.%d", sshCount)
			}
		}
		if target != "" {
			target, err = resolveTarget(target, req.WorkDir)
			if err != nil {
				return nil, err
			}
		} else if m.Type != instructions.MountTypeSecret {
			return nil, fmt.Errorf("RUN --mount=type=%s needs a target", m.Type)
		}
		mounts = append(mounts, indexed{m: m, target: target, ssh: sshCount})
		if m.Type == instructions.MountTypeSSH {
			sshCount++
		}
	}
	// Mount parents before children, as BuildKit does.
	slices.SortStableFunc(mounts, func(a, b indexed) int {
		return strings.Compare(a.target, b.target)
	})

	for _, im := range mounts {
		target := im.target
		if target != "" {
			// With --root-dir the target is inside the root directory.
			if target, err = util.ImageParentPath(target); err != nil {
				return nil, err
			}
		}
		im.target = target
		switch im.m.Type {
		case instructions.MountTypeBind:
			err = s.bind(im.m, im.target, req.Context)
		case instructions.MountTypeTmpfs:
			err = s.tmpfs(im.m, im.target)
		case instructions.MountTypeCache:
			err = s.cache(im.m, im.target)
		case instructions.MountTypeSecret:
			err = s.secret(im.m, im.target)
		case instructions.MountTypeSSH:
			err = s.ssh(im.m, im.target, im.ssh == 0)
		default:
			err = fmt.Errorf("unknown mount type %q", im.m.Type)
		}
		if err != nil {
			return nil, fmt.Errorf("RUN --mount=type=%s,target=%s: %w", im.m.Type, im.target, err)
		}
	}
	return s, nil
}

// resolveTarget returns the absolute, clean path of a mount target.
func resolveTarget(target, workdir string) (string, error) {
	if !filepath.IsAbs(target) {
		target = filepath.Join("/", workdir, target)
	}
	target = filepath.Clean(target)
	if target == "/" {
		return "", errors.New("RUN --mount cannot target /")
	}
	if util.HasFilepathPrefix(target, config.KanikoDir, false) {
		return "", fmt.Errorf("RUN --mount cannot target %s, which kaniko uses itself", target)
	}
	return target, nil
}

type entryKind int

const (
	// kindNone leaves the target absent, for the caller to create.
	kindNone entryKind = iota
	kindDir
	kindFile
)

// prepare makes target ready to receive a mount, and registers how to put the
// filesystem back as it was. It creates missing parent directories, and keeps
// the modification time of the directory that changes, so that the snapshot
// does not see any change.
//
// With moveAside, an existing target is moved out of the way and put back on
// Close. Otherwise an existing target is kept, for a real mount to cover it.
// It returns the target with symbolic links in its parent resolved.
func (s *Session) prepare(target string, kind entryKind, moveAside bool) (string, error) {
	anc := filepath.Dir(target)
	var missing []string
	for {
		_, err := os.Lstat(anc)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		missing = append([]string{filepath.Base(anc)}, missing...)
		anc = filepath.Dir(anc)
	}
	real, err := filepath.EvalSymlinks(anc)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", anc)
	}
	atime, mtime := fileTimes(fi)
	s.onClose(func() error {
		if err := os.Chtimes(real, atime, mtime); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	})

	dir := real
	for _, m := range missing {
		dir = filepath.Join(dir, m)
		if err := os.Mkdir(dir, 0o755); err != nil {
			return "", err
		}
		created := dir
		s.onClose(func() error { return removeIfEmpty(created) })
	}
	target = filepath.Join(dir, filepath.Base(target))

	existing, err := os.Lstat(target)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	switch {
	case exists && moveAside:
		backup := filepath.Join(dir, ".kaniko-mount-"+randomSuffix())
		if err := os.Rename(target, backup); err != nil {
			return "", fmt.Errorf("moving %s out of the way: %w", target, err)
		}
		s.onClose(func() error {
			if err := os.RemoveAll(target); err != nil {
				return err
			}
			return os.Rename(backup, target)
		})
	case exists:
		if kind == kindDir && !existing.IsDir() {
			return "", fmt.Errorf("%s exists and is not a directory", target)
		}
		if kind == kindFile && existing.IsDir() {
			return "", fmt.Errorf("%s exists and is a directory", target)
		}
		return target, nil
	case moveAside:
		s.onClose(func() error { return os.RemoveAll(target) })
	default:
		// A real mount covers the target. Never remove it recursively,
		// which would delete the mounted files if the unmount failed.
		s.onClose(func() error {
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		})
	}

	switch kind {
	case kindDir:
		if err := os.Mkdir(target, 0o755); err != nil {
			return "", err
		}
	case kindFile:
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return "", err
		}
		if err := f.Close(); err != nil {
			return "", err
		}
	}
	return target, nil
}

// bind makes a file or directory of the build context, or of an earlier stage
// or image, available at target.
func (s *Session) bind(m *instructions.Mount, target string, buildContext util.FileContext) error {
	root := buildContext.Root
	fromContext := m.From == ""
	if !fromContext {
		var err error
		if root, err = s.cfg.FromDir(m.From); err != nil {
			return err
		}
	}
	src, err := securejoin.SecureJoin(root, m.Source)
	if err != nil {
		return err
	}
	fi, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("source: %w", err)
	}
	kind := kindFile
	if fi.IsDir() {
		kind = kindDir
	}

	// A real bind mount cannot leave out files that .dockerignore excludes,
	// and writes through a read-write one would change the source, so both
	// get a copy, whose changes are discarded.
	exclude := fromContext && len(buildContext.ExcludedFiles) > 0
	if m.ReadOnly && !exclude && canMount() {
		target, err := s.prepare(target, kind, false)
		if err != nil {
			return err
		}
		return s.bindMount(src, target, true)
	}

	target, err = s.prepare(target, kind, true)
	if err != nil {
		return err
	}
	opts := otiai10Cpy.Options{
		PreserveOwner: true,
		PreserveTimes: true,
		OnSymlink:     func(string) otiai10Cpy.SymlinkAction { return otiai10Cpy.Shallow },
	}
	if exclude {
		opts.Skip = func(_ os.FileInfo, path, _ string) (bool, error) {
			return path != src && buildContext.ExcludesFile(path), nil
		}
	}
	if err := otiai10Cpy.Copy(src, target, opts); err != nil {
		return fmt.Errorf("copying %s: %w", m.Source, err)
	}
	return nil
}

// tmpfs gives the command an empty directory at target.
func (s *Session) tmpfs(m *instructions.Mount, target string) error {
	if canMount() {
		target, err := s.prepare(target, kindDir, false)
		if err != nil {
			return err
		}
		data := ""
		if m.SizeLimit > 0 {
			data = fmt.Sprintf("size=%d", m.SizeLimit)
		}
		if err := mountFn("tmpfs", target, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, data); err != nil {
			return fmt.Errorf("mounting tmpfs: %w", err)
		}
		s.onClose(func() error { return unmountFn(target) })
		return nil
	}
	_, err := s.prepare(target, kindDir, true)
	return err
}

// bindMount bind mounts src at target until Close.
func (s *Session) bindMount(src, target string, readOnly bool) error {
	if err := mountFn(src, target, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mounting %s: %w", src, err)
	}
	s.onClose(func() error { return unmountFn(target) })
	if readOnly {
		flags := uintptr(syscall.MS_BIND | syscall.MS_REMOUNT | syscall.MS_RDONLY | syscall.MS_REC)
		if err := mountFn("", target, "", flags, ""); err != nil {
			return fmt.Errorf("making %s read-only: %w", target, err)
		}
	}
	return nil
}

func removeIfEmpty(dir string) error {
	err := os.Remove(dir)
	if err == nil || os.IsNotExist(err) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
		return nil
	}
	return err
}

func fileTimes(fi os.FileInfo) (time.Time, time.Time) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Atim.Unix()), fi.ModTime()
	}
	return fi.ModTime(), fi.ModTime()
}

func randomSuffix() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
