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

package executor

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/cache"
	"github.com/suhdev/kaniko/pkg/config"
)

// BenchmarkCacheLookup measures what a cache-hit build spends on the cache:
// looking up the key of every layer and reading every hit layer, against a
// registry that adds latency to each request like a remote one. "sequential"
// is the lookup kaniko did before, one key and one download at a time;
// "parallel" is the current one. Run it with `make benchmark-cache`.
func BenchmarkCacheLookup(b *testing.B) {
	const layers = 16
	const layerSize = 2 << 20
	const latency = 20 * time.Millisecond

	logrus.SetLevel(logrus.WarnLevel)
	reg := registry.New(registry.Logger(nopLogger()))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(latency)
		reg.ServeHTTP(w, r)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	repo := host + "/cache"

	keys := make([]string, layers)
	for i := range keys {
		keys[i] = fmt.Sprintf("key%02d", i)
		l, err := random.Layer(layerSize, "application/vnd.docker.image.rootfs.diff.tar.gzip")
		if err != nil {
			b.Fatal(err)
		}
		img, err := mutate.AppendLayers(empty.Image, l)
		if err != nil {
			b.Fatal(err)
		}
		img, err = mutate.CreatedAt(img, v1.Time{Time: time.Now()})
		if err != nil {
			b.Fatal(err)
		}
		ref, err := name.NewTag(repo+":"+keys[i], name.Insecure)
		if err != nil {
			b.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			b.Fatal(err)
		}
	}

	opts := &config.KanikoOptions{CacheRepo: repo, Insecure: true, CacheOptions: config.CacheOptions{CacheTTL: time.Hour}}

	run := func(b *testing.B, probe, prefetch int) {
		origProbe := cacheProbeConcurrency
		defer func() { cacheProbeConcurrency = origProbe }()
		cacheProbeConcurrency = probe
		for b.Loop() {
			s := &stageBuilder{layerCache: &cache.RegistryCache{Opts: opts}}
			if prefetch > 0 {
				s.prefetcher = cache.NewPrefetcher(b.TempDir(), prefetch)
			}
			probes := make([]cacheProbe, layers)
			for i := range probes {
				probes[i] = cacheProbe{index: i, key: keys[i]}
			}
			s.probeCache(probes)
			// The build extracts the hit layers one after the other.
			for _, p := range probes {
				if p.err != nil {
					b.Fatal(p.err)
				}
				ls, err := p.img.Layers()
				if err != nil {
					b.Fatal(err)
				}
				rc, err := ls[0].Uncompressed()
				if err != nil {
					b.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, rc); err != nil {
					b.Fatal(err)
				}
				rc.Close()
			}
			if s.prefetcher != nil {
				s.prefetcher.Close()
			}
		}
	}
	b.Run("sequential", func(b *testing.B) { run(b, 1, 0) })
	b.Run("parallel", func(b *testing.B) { run(b, cacheProbeConcurrency, cachePrefetchConcurrency) })
}

func nopLogger() *log.Logger { return log.New(io.Discard, "", 0) }
