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

package rootdir

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

type fakeMounts struct {
	calls   []string
	mounted []string
	failFS  string
}

func (f *fakeMounts) install(t *testing.T, mountable bool) {
	t.Helper()
	origMount, origUnmount, origCan, origMknod, origHost := mountFn, unmountFn, canMount, mknodFn, hostRoot
	t.Cleanup(func() {
		mountFn, unmountFn, canMount, mknodFn, hostRoot = origMount, origUnmount, origCan, origMknod, origHost
	})
	canMount = func() bool { return mountable }
	mountFn = func(src, target, fstype string, flags uintptr, data string) error {
		if fstype != "" && fstype == f.failFS {
			return unix.EPERM
		}
		f.calls = append(f.calls, src+"->"+target)
		if flags&unix.MS_SLAVE == 0 {
			f.mounted = append(f.mounted, target)
		}
		return nil
	}
	unmountFn = func(target string) error {
		i := slices.Index(f.mounted, target)
		if i < 0 {
			return errors.New("not mounted: " + target)
		}
		f.mounted = slices.Delete(f.mounted, i, i+1)
		return nil
	}
	mknodFn = func(path string, _ uint32, _ int) error {
		return os.WriteFile(path, nil, 0o666)
	}
	host := t.TempDir()
	for name, content := range map[string]string{"hosts": "127.0.0.1 localhost\n", "resolv.conf": "nameserver 10.0.0.1\n"} {
		if err := os.MkdirAll(filepath.Join(host, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(host, "etc", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hostRoot = host
}

func TestPrepareWithoutMounts(t *testing.T) {
	f := &fakeMounts{}
	f.install(t, false)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A link left in the image must be replaced, never written through.
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Symlink(outside, filepath.Join(root, "etc", "hosts")); err != nil {
		t.Fatal(err)
	}

	leave, err := Enter(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := leave(); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Errorf("no mounts expected, got %v", f.calls)
	}
	for _, p := range []string{"proc", "sys", "dev/null", "dev/urandom", "dev/fd", "dev/shm"} {
		if _, err := os.Lstat(filepath.Join(root, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "etc", "resolv.conf")); err != nil || string(b) != "nameserver 10.0.0.1\n" {
		t.Errorf("resolv.conf = %q, %v", b, err)
	}
	if fi, err := os.Lstat(filepath.Join(root, "etc", "hosts")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("hosts must be a regular file: %v", err)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Errorf("wrote through a link out of the root directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "etc", "hostname")); !os.IsNotExist(err) {
		t.Error("hostname does not exist in kaniko's container, so it must not be created")
	}

	// Unchanged files are left alone.
	before, _ := os.Stat(filepath.Join(root, "etc", "resolv.conf"))
	if err := Prepare(root); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(filepath.Join(root, "etc", "resolv.conf"))
	if !before.ModTime().Equal(after.ModTime()) {
		t.Error("Prepare rewrote an unchanged file")
	}
}

func TestPrepareWithoutEtc(t *testing.T) {
	f := &fakeMounts{}
	f.install(t, false)
	root := t.TempDir()
	if err := Prepare(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "etc")); !os.IsNotExist(err) {
		t.Error("an image without /etc must not get one")
	}
}

func TestEnterMountsAndLeaves(t *testing.T) {
	f := &fakeMounts{failFS: "proc"}
	f.install(t, true)
	root := t.TempDir()
	leave, err := Enter(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(root, "proc"),
		filepath.Join(root, "dev"),
		filepath.Join(root, "sys"),
	}
	if !slices.Equal(f.mounted, want) {
		t.Errorf("mounted %v, want %v", f.mounted, want)
	}
	// proc could not be mounted, so kaniko's own /proc is bound instead.
	if !slices.Contains(f.calls, filepath.Join(hostRoot, "proc")+"->"+filepath.Join(root, "proc")) {
		t.Errorf("expected a bind mount of /proc, got %v", f.calls)
	}
	if _, err := os.Lstat(filepath.Join(root, "dev", "null")); !os.IsNotExist(err) {
		t.Error("devices must not be created when /dev is mounted")
	}
	if err := leave(); err != nil {
		t.Fatal(err)
	}
	if len(f.mounted) != 0 {
		t.Errorf("still mounted: %v", f.mounted)
	}
}
