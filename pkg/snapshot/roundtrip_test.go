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

package snapshot

import (
	"bytes"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"golang.org/x/sys/unix"

	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

// TestSnapshotRoundTrip is a property test: it applies random sequences of
// filesystem operations (the kind RUN commands perform), snapshots after
// each batch, extracts every layer on top of a replica directory exactly as
// kaniko does for a base image, and checks that the replica is identical to
// the real filesystem. It covers symlinks, hardlinks, deletions under
// renamed or replaced directories, type changes, FIFOs, setuid bits, xattrs
// and files rewritten with pinned mtimes.
func TestSnapshotRoundTrip(t *testing.T) {
	seeds := 40
	if testing.Short() {
		seeds = 8
	}
	for _, mode := range []Mode{ModeFull, ModeRedo, ModeTime} {
		for seed := range seeds {
			t.Run(fmt.Sprintf("mode%d/seed%d", mode, seed), func(t *testing.T) {
				runRoundTrip(t, mode, uint64(seed))
			})
		}
	}
}

func runRoundTrip(t *testing.T, mode Mode, seed uint64) {
	root := t.TempDir()
	replica := t.TempDir()
	snapshotPathPrefix = t.TempDir()
	origRoot := config.RootDir
	config.RootDir = root
	t.Cleanup(func() {
		config.RootDir = origRoot
		snapshotPathPrefix = ""
		// Extraction initialized the ignore list for the temporary root.
		if err := util.InitIgnoreList(); err != nil {
			t.Error(err)
		}
	})

	fsys := &randomFS{t: t, root: root, rng: rand.New(rand.NewPCG(seed, 0x5eed))}
	for range 6 {
		fsys.op()
	}
	// The base image: copy root to the replica through a first layer.
	l := NewLayeredMap(mode)
	s := NewSnapshotter(l, root)
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	applyLayer(t, replica, s, true)
	var log []string
	for cmd := range 12 {
		n := 1 + fsys.rng.IntN(4)
		for range n {
			log = append(log, fmt.Sprintf("cmd %d: %s", cmd, fsys.op()))
		}
		applyLayer(t, replica, s, false)
		if diff := compareTrees(root, replica); diff != "" {
			t.Fatalf("replica differs after command %d:\n%s\noperations:\n%s", cmd, diff, strings.Join(log, "\n"))
		}
	}
}

// applyLayer snapshots root and extracts the resulting layer into replica.
// The first call copies the whole tree.
func applyLayer(t *testing.T, replica string, s *Snapshotter, initial bool) {
	t.Helper()
	var tarPath string
	var err error
	if initial {
		var files []string
		err = filepath.WalkDir(s.directory, func(p string, _ fs.DirEntry, err error) error {
			files = append(files, p)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		tarPath = filepath.Join(snapshotPathPrefix, "base.tar")
		f, err := os.Create(tarPath)
		if err != nil {
			t.Fatal(err)
		}
		tw := util.NewTar(f)
		if err := writeToTar(tw, files, nil); err != nil {
			t.Fatal(err)
		}
		tw.Close()
		f.Close()
	} else {
		tarPath, err = s.TakeSnapshotFS()
		if err != nil {
			t.Fatal(err)
		}
	}
	layer, err := tarball.LayerFromFile(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := util.GetFSFromLayers(replica, []v1.Layer{layer}, util.ExtractFunc(util.ExtractFile)); err != nil {
		t.Fatal(err)
	}
}

type randomFS struct {
	t    *testing.T
	root string
	rng  *rand.Rand
	n    int
}

func (r *randomFS) paths(filter func(fs.DirEntry) bool) []string {
	var out []string
	_ = filepath.WalkDir(r.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != r.root && filter(d) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func (r *randomFS) pick(filter func(fs.DirEntry) bool) string {
	ps := r.paths(filter)
	if len(ps) == 0 {
		return ""
	}
	return ps[r.rng.IntN(len(ps))]
}

func isDir(d fs.DirEntry) bool     { return d.IsDir() }
func isRegular(d fs.DirEntry) bool { return d.Type().IsRegular() }
func any_(fs.DirEntry) bool        { return true }

// newPath returns a fresh path in a random existing directory.
func (r *randomFS) newPath() string {
	dirs := append(r.paths(isDir), r.root)
	r.n++
	return filepath.Join(dirs[r.rng.IntN(len(dirs))], fmt.Sprintf("n%d", r.n))
}

func (r *randomFS) check(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *randomFS) content() []byte {
	// A small alphabet makes identical rewrites likely.
	return []byte(strings.Repeat(string(rune('a'+r.rng.IntN(3))), 1+r.rng.IntN(3)))
}

// op performs one random operation and describes it.
func (r *randomFS) op() string {
	rel := func(p string) string { return strings.TrimPrefix(p, r.root) }
	switch r.rng.IntN(13) {
	case 0, 1:
		p := r.newPath()
		r.check(os.WriteFile(p, r.content(), 0o644))
		return "create " + rel(p)
	case 2:
		p := r.pick(isRegular)
		if p == "" {
			return "noop"
		}
		r.check(os.WriteFile(p, r.content(), 0o644))
		return "write " + rel(p)
	case 3:
		// Rewrite and pin the mtime, like cp -p or reproducible builds.
		p := r.pick(isRegular)
		if p == "" {
			return "noop"
		}
		fi, err := os.Lstat(p)
		r.check(err)
		r.check(os.WriteFile(p, r.content(), 0o644))
		r.check(os.Chtimes(p, fi.ModTime(), fi.ModTime()))
		return "write-keep-mtime " + rel(p)
	case 4:
		p := r.newPath()
		r.check(os.MkdirAll(filepath.Join(p, "sub"), 0o755))
		r.check(os.WriteFile(filepath.Join(p, "sub", "f"), r.content(), 0o644))
		return "mkdir " + rel(p)
	case 5:
		p := r.pick(any_)
		if p == "" {
			return "noop"
		}
		r.check(os.RemoveAll(p))
		return "rm -rf " + rel(p)
	case 6:
		p := r.pick(any_)
		if p == "" {
			return "noop"
		}
		dst := r.newPath()
		if strings.HasPrefix(dst, p+"/") {
			return "noop"
		}
		r.check(os.Rename(p, dst))
		return "mv " + rel(p) + " " + rel(dst)
	case 7:
		target := r.pick(any_)
		p := r.newPath()
		switch {
		case target == "":
			target = filepath.Join(r.root, "dangling")
		case r.rng.IntN(6) == 0:
			target = p // a symlink loop
		}
		relTarget, err := filepath.Rel(filepath.Dir(p), target)
		r.check(err)
		r.check(os.Symlink(relTarget, p))
		return "ln -s " + relTarget + " " + rel(p)
	case 8:
		target := r.pick(isRegular)
		if target == "" {
			return "noop"
		}
		p := r.newPath()
		r.check(os.Link(target, p))
		return "ln " + rel(target) + " " + rel(p)
	case 9:
		p := r.pick(any_)
		if p == "" {
			return "noop"
		}
		fi, err := os.Lstat(p)
		r.check(err)
		if fi.Mode()&os.ModeSymlink != 0 {
			return "noop"
		}
		modes := []os.FileMode{0o600, 0o644, 0o755, 0o4755, 0o2755}
		if fi.IsDir() {
			modes = []os.FileMode{0o700, 0o755, 0o1777}
		}
		m := modes[r.rng.IntN(len(modes))]
		r.check(os.Chmod(p, m))
		return fmt.Sprintf("chmod %o %s", m, rel(p))
	case 10:
		// Replace something with something of another type.
		p := r.pick(any_)
		if p == "" {
			return "noop"
		}
		fi, err := os.Lstat(p)
		r.check(err)
		r.check(os.RemoveAll(p))
		if fi.IsDir() {
			r.check(os.WriteFile(p, r.content(), 0o644))
			return "replace dir with file " + rel(p)
		}
		r.check(os.MkdirAll(p, 0o755))
		r.check(os.WriteFile(filepath.Join(p, "f"), r.content(), 0o644))
		return "replace file with dir " + rel(p)
	case 11:
		p := r.newPath()
		r.check(unix.Mkfifo(p, 0o640))
		return "mkfifo " + rel(p)
	default:
		p := r.pick(isRegular)
		if p == "" {
			return "noop"
		}
		err := unix.Lsetxattr(p, "user.kaniko", r.content(), 0)
		if err != nil {
			return "noop (xattrs unsupported)"
		}
		return "setxattr " + rel(p)
	}
}

type entryInfo struct {
	mode   os.FileMode
	data   string
	link   string
	mtime  time.Time
	xattrs string
}

func describeTree(root string) (map[string]entryInfo, error) {
	out := map[string]entryInfo{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, root)
		if rel == "" {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		e := entryInfo{mode: fi.Mode()}
		switch {
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.data = string(b)
			e.mtime = fi.ModTime()
		case fi.Mode()&os.ModeSymlink != 0:
			e.link, err = os.Readlink(p)
			if err != nil {
				return err
			}
		}
		if !fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
			names, values, err := util.Xattrs(p)
			if err != nil {
				return err
			}
			var b bytes.Buffer
			for _, n := range names {
				fmt.Fprintf(&b, "%s=%s;", n, values[n])
			}
			e.xattrs = b.String()
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Geteuid()) {
			return fmt.Errorf("%s owned by %d", p, st.Uid)
		}
		out[rel] = e
		return nil
	})
	return out, err
}

func compareTrees(want, got string) string {
	w, err := describeTree(want)
	if err != nil {
		return err.Error()
	}
	g, err := describeTree(got)
	if err != nil {
		return err.Error()
	}
	var diffs []string
	for p, we := range w {
		ge, ok := g[p]
		switch {
		case !ok:
			diffs = append(diffs, "missing "+p)
		case we.mode != ge.mode:
			diffs = append(diffs, fmt.Sprintf("%s: mode %v, want %v", p, ge.mode, we.mode))
		case we.data != ge.data:
			diffs = append(diffs, fmt.Sprintf("%s: content %q, want %q", p, ge.data, we.data))
		case we.link != ge.link:
			diffs = append(diffs, fmt.Sprintf("%s: link %q, want %q", p, ge.link, we.link))
		case !we.mtime.Equal(ge.mtime):
			diffs = append(diffs, fmt.Sprintf("%s: mtime %v, want %v", p, ge.mtime, we.mtime))
		case we.xattrs != ge.xattrs:
			diffs = append(diffs, fmt.Sprintf("%s: xattrs %q, want %q", p, ge.xattrs, we.xattrs))
		}
	}
	for p := range g {
		if _, ok := w[p]; !ok {
			diffs = append(diffs, "unexpected "+p)
		}
	}
	sort.Strings(diffs)
	return strings.Join(diffs, "\n")
}
