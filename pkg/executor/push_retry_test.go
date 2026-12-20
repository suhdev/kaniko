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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/suhdev/kaniko/pkg/config"
)

// TestPushRecoversFromTransientErrors injects 503 and 429 (with Retry-After)
// answers for the first requests to every registry path and checks that the
// push, including blob uploads and the manifest PUT, still succeeds.
func TestPushRecoversFromTransientErrors(t *testing.T) {
	inner := registry.New(registry.Logger(nopLogger()))
	var mu sync.Mutex
	seen := map[string]int{}
	faults := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		n := seen[key]
		seen[key]++
		mu.Unlock()
		switch {
		case n == 0 && r.Method != http.MethodPatch:
			// Streamed PATCH bodies cannot be replayed, so only fault
			// requests that can be (go-containerregistry restarts failed
			// uploads separately).
			mu.Lock()
			faults++
			mu.Unlock()
			http.Error(w, "injected", http.StatusServiceUnavailable)
		case n == 1 && r.Method == http.MethodPut:
			mu.Lock()
			faults++
			mu.Unlock()
			w.Header().Set("Retry-After", "0")
			http.Error(w, "slow down", http.StatusTooManyRequests)
		default:
			inner.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	img, err := random.Image(512, 3)
	if err != nil {
		t.Fatal(err)
	}
	opts := config.KanikoOptions{
		Destinations: []string{host + "/app:1"},
		RegistryOptions: config.RegistryOptions{
			RegistryRetry:     3,
			RetryInitialDelay: time.Millisecond,
			RetryMaxDelay:     5 * time.Millisecond,
		},
	}
	if err := DoPush(img, &opts); err != nil {
		t.Fatalf("push with transient faults: %v", err)
	}
	if faults < 5 {
		t.Errorf("expected faults on most requests, injected %d", faults)
	}
	ref, err := name.ParseReference(host + "/app:1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := remote.Image(ref)
	if err != nil {
		t.Fatal(err)
	}
	gd, _ := got.Digest()
	wd, _ := img.Digest()
	if gd != wd {
		t.Errorf("pushed %s, registry has %s", wd, gd)
	}
}
