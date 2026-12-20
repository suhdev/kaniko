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
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"

	"github.com/suhdev/kaniko/pkg/constants"
	"github.com/suhdev/kaniko/pkg/util"
)

// Mode selects how much work the snapshotter does to decide whether a file
// changed. Every mode detects every change: they all compare the inode
// change time (ctime), which the kernel updates on any write, chmod, chown,
// xattr change or rename and which user space cannot set, and the
// snapshotter waits for the filesystem clock to tick after each scan so that
// a later change can never carry the same ctime as the recorded one.
type Mode int

const (
	// ModeFull additionally reads the content of files whose ctime or inode
	// changed while every other attribute stayed the same, so that no-op
	// changes (chmod to the same mode, rewriting a file with the same bytes
	// and mtime) do not end up in a layer.
	ModeFull Mode = iota
	// ModeRedo compares stat attributes only.
	ModeRedo
	// ModeTime compares mtime, ctime and inode only.
	ModeTime
)

// ParseMode converts a --snapshot-mode value.
func ParseMode(s string) (Mode, error) {
	switch s {
	case constants.SnapshotModeFull:
		return ModeFull, nil
	case constants.SnapshotModeRedo:
		return ModeRedo, nil
	case constants.SnapshotModeTime:
		return ModeTime, nil
	}
	return 0, fmt.Errorf("%s is not a valid snapshot mode", s)
}

// fileState is what the snapshotter remembers about a path. It is kept small
// because the layered map holds one per file in the image.
type fileState struct {
	ino   uint64
	size  int64
	mtime int64 // nanoseconds
	ctime int64 // nanoseconds
	mode  uint32
	uid   uint32
	gid   uint32
	// digest is the SHA-256 of the file's content, symlink target and
	// xattrs. It is only computed in ModeFull for files that were added to a
	// layer, and is nil otherwise.
	digest *[sha256.Size]byte
}

func statState(path string) (fileState, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return fileState{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileState{}, fmt.Errorf("can't read stat of %s", path)
	}
	return fileState{
		ino:   st.Ino,
		size:  st.Size,
		mtime: st.Mtim.Nano(),
		ctime: st.Ctim.Nano(),
		mode:  st.Mode,
		uid:   st.Uid,
		gid:   st.Gid,
	}, nil
}

// sameStat reports whether nothing about the inode changed.
func (s fileState) sameStat(o fileState) bool {
	return s.ino == o.ino && s.size == o.size && s.mtime == o.mtime && s.ctime == o.ctime &&
		s.mode == o.mode && s.uid == o.uid && s.gid == o.gid
}

// sameVisible reports whether the attributes stored in a layer tar header
// are unchanged.
func (s fileState) sameVisible(o fileState) bool {
	return s.size == o.size && s.mtime == o.mtime && s.mode == o.mode && s.uid == o.uid && s.gid == o.gid
}

// String renders the state for Key().
func (s fileState) String() string {
	var b [44]byte
	binary.BigEndian.PutUint64(b[0:], s.ino)
	binary.BigEndian.PutUint64(b[8:], uint64(s.size))
	binary.BigEndian.PutUint64(b[16:], uint64(s.mtime))
	binary.BigEndian.PutUint64(b[24:], uint64(s.ctime))
	binary.BigEndian.PutUint32(b[32:], s.mode)
	binary.BigEndian.PutUint32(b[36:], s.uid)
	binary.BigEndian.PutUint32(b[40:], s.gid)
	out := hex.EncodeToString(b[:])
	if s.digest != nil {
		out += ":" + hex.EncodeToString(s.digest[:])
	}
	return out
}

var copyBufPool = sync.Pool{New: func() any { b := make([]byte, 128*1024); return &b }}

// contentDigest hashes everything about path that a stat does not cover:
// regular file content, the symlink target and extended attributes. SHA-256
// is used so that snapshotting works with GODEBUG=fips140=only.
func contentDigest(path string, st fileState) (*[sha256.Size]byte, error) {
	h := sha256.New()
	switch st.mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		buf := copyBufPool.Get().(*[]byte)
		defer copyBufPool.Put(buf)
		if _, err := io.CopyBuffer(h, f, *buf); err != nil {
			return nil, err
		}
	case syscall.S_IFLNK:
		target, err := os.Readlink(path)
		if err != nil {
			return nil, err
		}
		h.Write([]byte(target))
	}
	names, values, err := util.Xattrs(path)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		h.Write([]byte{0})
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(values[name])
	}
	var d [sha256.Size]byte
	h.Sum(d[:0])
	return &d, nil
}
