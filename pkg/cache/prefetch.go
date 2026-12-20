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

package cache

import (
	"fmt"
	"io"
	"os"
	"sync"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/sirupsen/logrus"
)

// Prefetcher downloads the layers of cache hits in the background, so that
// they are on disk by the time the build extracts them.
type Prefetcher struct {
	dir string
	sem chan struct{}
	wg  sync.WaitGroup
}

// NewPrefetcher returns a Prefetcher that keeps its downloads in dir and runs
// at most concurrency of them at once.
func NewPrefetcher(dir string, concurrency int) *Prefetcher {
	return &Prefetcher{dir: dir, sem: make(chan struct{}, max(concurrency, 1))}
}

// Close waits for every download to finish and removes the ones that were
// not read.
func (p *Prefetcher) Close() error {
	p.wg.Wait()
	return os.RemoveAll(p.dir)
}

// Prefetch starts downloading the layers of img and returns an image whose
// layers read the downloaded copy once it is there. Reading a layer before its
// download ends waits for it; when a download fails, the layer is read from
// the registry as usual.
func (p *Prefetcher) Prefetch(img v1.Image) v1.Image {
	layers, err := img.Layers()
	if err != nil {
		return img
	}
	wrapped := make([]v1.Layer, len(layers))
	for i, l := range layers {
		pl := &PrefetchedLayer{Layer: l, done: make(chan struct{})}
		wrapped[i] = pl
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.sem <- struct{}{}
			defer func() { <-p.sem }()
			pl.download(p.dir)
		}()
	}
	return &prefetchedImage{Image: img, layers: wrapped}
}

type prefetchedImage struct {
	v1.Image
	layers []v1.Layer
}

func (i *prefetchedImage) Layers() ([]v1.Layer, error) {
	return i.layers, nil
}

// PrefetchedLayer is a layer whose compressed blob is downloaded ahead of
// use. Its blob is read from disk once, then from the wrapped layer.
type PrefetchedLayer struct {
	v1.Layer
	done chan struct{}

	mu   sync.Mutex
	path string
	err  error
}

// Unwrap returns the layer as the registry serves it. Images should hold that
// one, so that pushing them can mount the blob instead of uploading it.
func (l *PrefetchedLayer) Unwrap() v1.Layer {
	return l.Layer
}

func (l *PrefetchedLayer) download(dir string) {
	defer close(l.done)
	path, err := downloadBlob(l.Layer, dir)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.path, l.err = path, err
	if err != nil {
		logrus.Debugf("Prefetching cached layer failed, reading it from the registry instead: %v", err)
	}
}

func downloadBlob(l v1.Layer, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	rc, err := l.Compressed()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	f, err := os.CreateTemp(dir, "layer-")
	if err != nil {
		return "", err
	}
	// The registry layer verifies the digest of what it reads.
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// take waits for the download and hands its file over to the caller, who
// removes it when done. It returns "" when there is no file to read.
func (l *PrefetchedLayer) take() string {
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	path := l.path
	l.path = ""
	return path
}

// Compressed returns the downloaded blob, or the registry's when there is none.
func (l *PrefetchedLayer) Compressed() (io.ReadCloser, error) {
	path := l.take()
	if path == "" {
		return l.Layer.Compressed()
	}
	f, err := os.Open(path)
	if err != nil {
		return l.Layer.Compressed()
	}
	return &removeOnClose{File: f}, nil
}

// Uncompressed decompresses the downloaded blob, or the registry's when there
// is none.
func (l *PrefetchedLayer) Uncompressed() (io.ReadCloser, error) {
	<-l.done
	l.mu.Lock()
	ready := l.path != ""
	l.mu.Unlock()
	if !ready {
		return l.Layer.Uncompressed()
	}
	cl, err := partial.CompressedToLayer(compressedOnly{l})
	if err != nil {
		return nil, fmt.Errorf("reading prefetched layer: %w", err)
	}
	return cl.Uncompressed()
}

// compressedOnly hides Uncompressed, so that partial.CompressedToLayer
// decompresses Compressed instead of calling back into the layer.
type compressedOnly struct {
	l *PrefetchedLayer
}

func (c compressedOnly) Digest() (v1.Hash, error)            { return c.l.Digest() }
func (c compressedOnly) Compressed() (io.ReadCloser, error)  { return c.l.Compressed() }
func (c compressedOnly) Size() (int64, error)                { return c.l.Size() }
func (c compressedOnly) MediaType() (types.MediaType, error) { return c.l.MediaType() }

type removeOnClose struct {
	*os.File
}

func (r *removeOnClose) Close() error {
	err := r.File.Close()
	os.Remove(r.File.Name())
	return err
}
