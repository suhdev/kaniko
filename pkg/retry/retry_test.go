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

package retry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// recordSleeps replaces sleep with a recorder for the test's duration.
func recordSleeps(t *testing.T) *[]time.Duration {
	t.Helper()
	var got []time.Duration
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error {
		got = append(got, d)
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	return &got
}

func TestDelay(t *testing.T) {
	p := Policy{Retries: 10, InitialDelay: time.Second, MaxDelay: 10 * time.Second}
	for _, r := range []float64{0, 0.5, 0.999} {
		old := randFloat
		randFloat = func() float64 { return r }
		for attempt, base := range []time.Duration{1, 2, 4, 8, 10, 10} {
			base *= time.Second
			d := p.Delay(attempt)
			if d < base/2 || d > base {
				t.Errorf("rand %v attempt %d: delay %s not in [%s, %s]", r, attempt, d, base/2, base)
			}
		}
		randFloat = old
	}
	// Jitter spreads delays.
	seen := map[time.Duration]bool{}
	for i := 0; i < 20; i++ {
		seen[p.Delay(3)] = true
	}
	if len(seen) < 2 {
		t.Errorf("expected jittered delays, got %v", seen)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"":                              0,
		"7":                             7 * time.Second,
		"-1":                            0,
		"soon":                          0,
		"Sun, 20 Dec 2026 10:00:30 GMT": 30 * time.Second,
		"Sun, 20 Dec 2026 09:00:00 GMT": 0,
	} {
		if got := ParseRetryAfter(v, now); got != want {
			t.Errorf("ParseRetryAfter(%q) = %s, want %s", v, got, want)
		}
	}
}

func TestIsRetryable(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New("connection reset"), true},
		{&transport.Error{StatusCode: http.StatusServiceUnavailable}, true},
		{&transport.Error{StatusCode: http.StatusTooManyRequests}, true},
		{&transport.Error{StatusCode: http.StatusUnauthorized}, false},
		{&transport.Error{StatusCode: http.StatusNotFound}, false},
		{&Error{StatusCode: http.StatusBadGateway, Err: errors.New("x")}, true},
		{Permanent(errors.New("bad")), false},
		{context.Canceled, false},
	} {
		if got := IsRetryable(tc.err); got != tc.want {
			t.Errorf("IsRetryable(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestDo(t *testing.T) {
	sleeps := recordSleeps(t)
	p := Policy{Retries: 3, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond}

	calls := 0
	err := Do(context.Background(), p, "op", func() error {
		calls++
		if calls < 3 {
			return &transport.Error{StatusCode: http.StatusServiceUnavailable}
		}
		return nil
	})
	if err != nil || calls != 3 || len(*sleeps) != 2 {
		t.Fatalf("transient errors: err=%v calls=%d sleeps=%d", err, calls, len(*sleeps))
	}

	calls = 0
	err = Do(context.Background(), p, "op", func() error {
		calls++
		return &transport.Error{StatusCode: http.StatusForbidden}
	})
	if err == nil || calls != 1 {
		t.Fatalf("permanent error must not be retried: err=%v calls=%d", err, calls)
	}

	calls = 0
	err = Do(context.Background(), p, "op", func() error {
		calls++
		return errors.New("still broken")
	})
	if err == nil || calls != 4 || !strings.Contains(err.Error(), "after 4 attempts") {
		t.Fatalf("exhausted retries: err=%v calls=%d", err, calls)
	}

	// A Retry-After carried by the error is honored.
	*sleeps = nil
	calls = 0
	_ = Do(context.Background(), p, "op", func() error {
		calls++
		if calls == 1 {
			return &Error{StatusCode: http.StatusTooManyRequests, After: 3 * time.Second, Err: errors.New("slow down")}
		}
		return nil
	})
	if len(*sleeps) != 1 || (*sleeps)[0] != 3*time.Second {
		t.Fatalf("Retry-After not honored: %v", *sleeps)
	}
}

// flaky serves failures first, then 200 "ok".
type flaky struct {
	failures []int
	header   http.Header
	calls    atomic.Int32
	bodies   []string
}

func (f *flaky) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := int(f.calls.Add(1)) - 1
	b, _ := io.ReadAll(r.Body)
	f.bodies = append(f.bodies, string(b))
	if n < len(f.failures) {
		for k, v := range f.header {
			w.Header()[k] = v
		}
		w.WriteHeader(f.failures[n])
		_, _ = w.Write([]byte("failure"))
		return
	}
	_, _ = w.Write([]byte("ok"))
}

func TestTransportRecoversFrom5xxAnd429(t *testing.T) {
	sleeps := recordSleeps(t)
	f := &flaky{failures: []int{503, 502, 429}, header: http.Header{"Retry-After": {"2"}}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	c := &http.Client{Transport: NewTransport(http.DefaultTransport, Policy{Retries: 3, InitialDelay: time.Millisecond, MaxDelay: 10 * time.Millisecond})}
	req, _ := http.NewRequest(http.MethodPut, srv.URL, strings.NewReader("payload"))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || f.calls.Load() != 4 {
		t.Fatalf("status %d after %d calls", resp.StatusCode, f.calls.Load())
	}
	for i, b := range f.bodies {
		if b != "payload" {
			t.Errorf("attempt %d sent body %q", i, b)
		}
	}
	for _, d := range *sleeps {
		if d != 2*time.Second {
			t.Errorf("Retry-After: 2 not honored, slept %s", d)
		}
	}
}

func TestTransportGivesUp(t *testing.T) {
	recordSleeps(t)
	f := &flaky{failures: []int{500, 500, 500, 500}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := &http.Client{Transport: NewTransport(nil, Policy{Retries: 2})}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 500 || f.calls.Load() != 3 {
		t.Fatalf("want the last 500 after 3 calls, got %d after %d", resp.StatusCode, f.calls.Load())
	}
}

func TestTransportDoesNotRetryPermanentOrUnreplayable(t *testing.T) {
	recordSleeps(t)
	f := &flaky{failures: []int{404, 503}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := &http.Client{Transport: NewTransport(nil, Policy{Retries: 3})}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || f.calls.Load() != 1 {
		t.Fatalf("404 must not be retried: %d after %d calls", resp.StatusCode, f.calls.Load())
	}

	// A streamed body without GetBody cannot be sent twice.
	req, _ := http.NewRequest(http.MethodPatch, srv.URL, io.NopCloser(strings.NewReader("stream")))
	req.GetBody = nil
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || f.calls.Load() != 2 {
		t.Fatalf("unreplayable request must be sent once: %d after %d calls", resp.StatusCode, f.calls.Load())
	}
}

func TestTransportStopsOnContextCancel(t *testing.T) {
	f := &flaky{failures: []int{503, 503, 503}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	old := sleep
	sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	defer func() { sleep = old }()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	_, err := (&http.Client{Transport: NewTransport(nil, Policy{Retries: 3})}).Do(req)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}
