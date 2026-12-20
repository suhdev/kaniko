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

package remote

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/registries"
)

// faultyRegistry is an in-process registry that answers the first `fail`
// requests for every path with the given status codes, in turn.
type faultyRegistry struct {
	host     string
	mu       sync.Mutex
	seen     map[string]int
	statuses []int
	served   []string
}

func newFaultyRegistry(t *testing.T, statuses ...int) *faultyRegistry {
	t.Helper()
	f := &faultyRegistry{seen: map[string]int{}, statuses: statuses}
	inner := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		f.mu.Lock()
		n := f.seen[key]
		f.seen[key] = n + 1
		f.served = append(f.served, key)
		f.mu.Unlock()
		if n < len(f.statuses) {
			if f.statuses[n] == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "0")
			}
			http.Error(w, "injected fault", f.statuses[n])
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.host = strings.TrimPrefix(srv.URL, "http://")
	return f
}

func (f *faultyRegistry) pause() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.statuses
	f.statuses = nil
	return s
}

func (f *faultyRegistry) resume(s []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = s
	f.seen = map[string]int{}
	f.served = nil
}

func (f *faultyRegistry) requests(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.served {
		if strings.Contains(s, prefix) {
			n++
		}
	}
	return n
}

func pushRandom(t *testing.T, ref string) v1.Image {
	t.Helper()
	img, err := random.Image(256, 2)
	if err != nil {
		t.Fatal(err)
	}
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	return img
}

func fastRetry(n int) config.RegistryOptions {
	return config.RegistryOptions{RegistryRetry: n, RetryInitialDelay: time.Millisecond, RetryMaxDelay: 5 * time.Millisecond}
}

// readAll pulls every blob of img, so faults on blob requests are exercised.
func readAll(t *testing.T, img v1.Image) {
	t.Helper()
	if _, err := img.RawConfigFile(); err != nil {
		t.Fatal(err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		rc, err := l.Compressed()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
	}
}

func TestRetrieveRemoteImageRecoversFromTransientErrors(t *testing.T) {
	for _, statuses := range [][]int{{503, 502}, {429, 500}} {
		t.Run(fmt.Sprint(statuses), func(t *testing.T) {
			manifestCache = make(map[string]v1.Image)
			remoteImageFunc = remote.Image
			reg := newFaultyRegistry(t, statuses...)
			s := reg.pause()
			want := pushRandom(t, reg.host+"/app:1")
			reg.resume(s)

			img, err := RetrieveRemoteImage(reg.host+"/app:1", fastRetry(3), "linux/amd64")
			if err != nil {
				t.Fatalf("pull with transient faults: %v", err)
			}
			readAll(t, img)
			got, _ := img.Digest()
			wantD, _ := want.Digest()
			if got != wantD {
				t.Errorf("digest %s, want %s", got, wantD)
			}
			if n := reg.requests("/blobs/"); n < 3*len(statuses) {
				t.Errorf("expected every blob request to be retried, saw %d blob requests", n)
			}
		})
	}
}

func TestRetrieveRemoteImageWithoutRetriesFails(t *testing.T) {
	manifestCache = make(map[string]v1.Image)
	remoteImageFunc = remote.Image
	reg := newFaultyRegistry(t, 503, 503, 503, 503, 503)
	s := reg.pause()
	pushRandom(t, reg.host+"/app:1")
	reg.resume(s)
	if _, err := RetrieveRemoteImage(reg.host+"/app:1", fastRetry(0), "linux/amd64"); err == nil {
		t.Fatal("expected the pull to fail with retries disabled")
	}
}

func writeRegistriesConf(t *testing.T, content string) *registries.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "registries.conf")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	o := config.RegistryOptions{RegistriesConfig: p}
	if err := o.LoadRegistriesConfig(); err != nil {
		t.Fatal(err)
	}
	return o.Registries
}

func TestRegistriesConfigMirrorFallback(t *testing.T) {
	remoteImageFunc = remote.Image
	upstream := newFaultyRegistry(t)
	mirror := newFaultyRegistry(t)
	broken := newFaultyRegistry(t, 500, 500, 500, 500, 500, 500, 500, 500)

	upImg := pushRandom(t, upstream.host+"/team/app:1")
	// The mirror stores upstream's team/* under cache/team/*.
	mirrorImg := pushRandom(t, mirror.host+"/cache/team/only-on-mirror:1")

	conf := writeRegistriesConf(t, fmt.Sprintf(`
[[registry]]
prefix = %[1]q
location = %[1]q

[[registry.mirror]]
location = "%[3]s/whatever"

[[registry.mirror]]
location = "%[2]s/cache/team"

[[registry]]
prefix = "%[1]s/team"
location = "%[1]s/team"

[[registry.mirror]]
location = "%[3]s/broken"

[[registry.mirror]]
location = "%[2]s/cache/team"

[[registry]]
prefix = "%[1]s/blocked"
blocked = true
`, upstream.host, mirror.host, broken.host))

	opts := fastRetry(1)
	opts.Registries = conf

	// On the mirror (path prefix rewritten), after the broken mirror fails.
	manifestCache = make(map[string]v1.Image)
	img, err := RetrieveRemoteImage(upstream.host+"/team/only-on-mirror:1", opts, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := digest(t, img), digest(t, mirrorImg); got != want {
		t.Errorf("got %s, want the mirror's image %s", got, want)
	}
	if broken.requests("/v2/") == 0 {
		t.Error("the first (broken) mirror was not tried")
	}

	// Not on any mirror: falls back to the registry itself.
	manifestCache = make(map[string]v1.Image)
	img, err = RetrieveRemoteImage(upstream.host+"/team/app:1", opts, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := digest(t, img), digest(t, upImg); got != want {
		t.Errorf("got %s, want upstream's image %s", got, want)
	}

	// Fallback disabled.
	manifestCache = make(map[string]v1.Image)
	opts.SkipDefaultRegistryFallback = true
	if _, err := RetrieveRemoteImage(upstream.host+"/team/app:1", opts, "linux/amd64"); err == nil {
		t.Error("expected failure with --skip-default-registry-fallback")
	}

	// Blocked prefix.
	manifestCache = make(map[string]v1.Image)
	if _, err := RetrieveRemoteImage(upstream.host+"/blocked/x:1", opts, "linux/amd64"); !errors.Is(err, registries.ErrBlocked) {
		t.Errorf("want ErrBlocked, got %v", err)
	}
}

func TestRegistriesConfigLocationRewrite(t *testing.T) {
	remoteImageFunc = remote.Image
	harbor := newFaultyRegistry(t)
	want := pushRandom(t, harbor.host+"/dockerhub/library/busybox:1")
	opts := fastRetry(0)
	opts.Registries = writeRegistriesConf(t, fmt.Sprintf(`
[[registry]]
prefix = "docker.io"
location = "%s/dockerhub"
`, harbor.host))
	manifestCache = make(map[string]v1.Image)
	img, err := RetrieveRemoteImage("busybox:1", opts, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	if got := digest(t, img); got != digest(t, want) {
		t.Errorf("got %s, want %s", got, digest(t, want))
	}
}

func TestRegistryMapPathPrefix(t *testing.T) {
	remoteImageFunc = remote.Image
	mirror := newFaultyRegistry(t)
	want := pushRandom(t, mirror.host+"/bitnami-cache/redis:7")
	opts := fastRetry(0)
	opts.RegistryMaps = map[string][]string{"docker.io/bitnami": {mirror.host + "/bitnami-cache"}}
	opts.SkipDefaultRegistryFallback = true
	manifestCache = make(map[string]v1.Image)
	img, err := RetrieveRemoteImage("bitnami/redis:7", opts, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	if got := digest(t, img); got != digest(t, want) {
		t.Errorf("got %s, want %s", got, digest(t, want))
	}
}

func digest(t *testing.T, img v1.Image) v1.Hash {
	t.Helper()
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}
