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

package buildcontext

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/containerd/platforms"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/klauspost/compress/zstd"
	"github.com/sirupsen/logrus"

	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/image/remote"
	"github.com/suhdev/kaniko/pkg/util"
)

// ociTitleAnnotation names a file in an ORAS artifact.
const ociTitleAnnotation = "org.opencontainers.image.title"

// OCI is a build context stored in a registry: an image (for example one
// made with `crane append -f context.tar.gz`) or an OCI artifact pushed with
// `oras push`. Every layer or blob that is a tar archive (plain, gzip or
// zstd) is extracted into the context in order; any other blob is written
// as a file named by its org.opencontainers.image.title annotation.
type OCI struct {
	context string
	opts    BuildOptions
}

// retrieveImage is replaced in tests.
var retrieveImage = remote.RetrieveRemoteImage

// UnpackTarFromBuildContext pulls the artifact and unpacks it.
func (o *OCI) UnpackTarFromBuildContext() (string, error) {
	directory := kConfig.BuildContextDir
	platform := o.opts.Platform
	if platform == "" {
		platform = platforms.DefaultString()
	}
	if i := strings.Index(platform, ","); i >= 0 {
		platform = platform[:i]
	}
	img, err := retrieveImage(o.context, o.opts.RegistryOptions, platform)
	if err != nil {
		return directory, fmt.Errorf("pulling OCI build context %s: %w", o.context, err)
	}
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return directory, err
	}
	m, err := img.Manifest()
	if err != nil {
		return directory, err
	}
	if len(m.Layers) == 0 {
		return directory, fmt.Errorf("OCI build context %s has no layers or blobs", o.context)
	}
	for _, desc := range m.Layers {
		if err := o.unpackBlob(img, desc, directory); err != nil {
			return directory, fmt.Errorf("unpacking %s from %s: %w", desc.Digest, o.context, err)
		}
	}
	return directory, nil
}

func (o *OCI) unpackBlob(img v1.Image, desc v1.Descriptor, dir string) error {
	layer, err := img.LayerByDigest(desc.Digest)
	if err != nil {
		return err
	}
	// Compressed() returns the blob as stored and verifies its digest.
	rc, err := layer.Compressed()
	if err != nil {
		return err
	}
	defer rc.Close()

	r, isTar, err := decompressTar(rc)
	if err != nil {
		return err
	}
	if isTar {
		logrus.Debugf("Extracting %s (%s) into the build context", desc.Digest, desc.MediaType)
		return untarSafe(r, dir)
	}
	title := desc.Annotations[ociTitleAnnotation]
	if title == "" {
		return fmt.Errorf("blob of type %s is not a tar archive and has no %s annotation", desc.MediaType, ociTitleAnnotation)
	}
	if !filepath.IsLocal(title) {
		return fmt.Errorf("file name %q leaves the build context", title)
	}
	p := filepath.Join(dir, title)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// decompressTar undoes gzip or zstd compression and reports whether the
// result is a tar archive.
func decompressTar(r io.Reader) (io.Reader, bool, error) {
	br := bufio.NewReaderSize(r, 1024)
	magic, _ := br.Peek(4)
	var out io.Reader = br
	switch {
	case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, false, err
		}
		out = gz
	case bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br)
		if err != nil {
			return nil, false, err
		}
		out = zr.IOReadCloser()
	}
	ob := bufio.NewReaderSize(out, 1024)
	hdr, _ := ob.Peek(512)
	isTar := len(hdr) >= 262 && string(hdr[257:262]) == "ustar"
	if out != io.Reader(br) && !isTar {
		return nil, false, errors.New("compressed blob is not a tar archive")
	}
	return ob, isTar, nil
}

// untarSafe extracts a tar stream into dir, refusing entries that would
// land outside it.
func untarSafe(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(strings.TrimPrefix(hdr.Name, "/"))
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("archive entry %q leaves the build context", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeLink && !filepath.IsLocal(filepath.Clean(strings.TrimPrefix(hdr.Linkname, "/"))) {
			return fmt.Errorf("hard link %q points outside the build context", hdr.Name)
		}
		if err := util.ExtractFile(dir, hdr, name, tr); err != nil {
			return err
		}
	}
}
