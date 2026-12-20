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

// Package retry is kaniko's single retry policy: exponential backoff with
// jitter, a cap on each delay, and respect for a registry's Retry-After.
// Every retry in kaniko (pulls, pushes, cache lookups, layer extraction and
// build contexts) uses it, so one set of flags tunes them all.
package retry

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/sirupsen/logrus"
)

const (
	// DefaultRetries is the default number of retries for each request.
	DefaultRetries = 3
	// DefaultInitialDelay is the delay before the first retry.
	DefaultInitialDelay = time.Second
	// DefaultMaxDelay caps every computed delay.
	DefaultMaxDelay = 30 * time.Second
	// MaxRetryAfter caps the delay a server can ask for with Retry-After, so a
	// misbehaving registry cannot stall a build for hours.
	MaxRetryAfter = 2 * time.Minute
)

// Policy describes how often and how long to retry.
type Policy struct {
	// Retries is the number of retries after the first attempt. 0 disables
	// retries.
	Retries int
	// InitialDelay is the base delay; it doubles after each retry.
	InitialDelay time.Duration
	// MaxDelay caps each computed delay.
	MaxDelay time.Duration
}

// Default returns the default policy.
func Default() Policy {
	return Policy{Retries: DefaultRetries, InitialDelay: DefaultInitialDelay, MaxDelay: DefaultMaxDelay}
}

// WithRetries returns a copy of p with a different number of retries.
func (p Policy) WithRetries(n int) Policy {
	p.Retries = n
	return p
}

// randFloat is replaced in tests.
var randFloat = rand.Float64

// sleep waits for d or until ctx is done. It is replaced in tests.
var sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Delay returns how long to wait before retry number attempt (counted from
// 0). It uses "equal jitter": half the exponential delay is fixed and the
// other half is random, so clients spread out but never retry immediately.
func (p Policy) Delay(attempt int) time.Duration {
	initial := p.InitialDelay
	if initial <= 0 {
		initial = DefaultInitialDelay
	}
	maxDelay := p.MaxDelay
	if maxDelay <= 0 {
		maxDelay = DefaultMaxDelay
	}
	d := initial
	for i := 0; i < attempt && d < maxDelay; i++ {
		d *= 2
	}
	if d > maxDelay {
		d = maxDelay
	}
	half := d / 2
	return half + time.Duration(randFloat()*float64(d-half))
}

// wait returns the delay before the next retry: the backoff delay, or the
// server's Retry-After if that is longer (capped by MaxRetryAfter).
func (p Policy) wait(attempt int, retryAfter time.Duration) time.Duration {
	d := p.Delay(attempt)
	if retryAfter > MaxRetryAfter {
		retryAfter = MaxRetryAfter
	}
	if retryAfter > d {
		return retryAfter
	}
	return d
}

// retryAfterError is implemented by errors that carry a server's Retry-After.
type retryAfterError interface {
	RetryAfter() time.Duration
}

// Error wraps a failed HTTP response so that callers see the status code and
// the server's Retry-After.
type Error struct {
	StatusCode int
	After      time.Duration
	Err        error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// RetryAfter returns the delay the server asked for.
func (e *Error) RetryAfter() time.Duration { return e.After }

// Permanent marks an error that must not be retried.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// Permanent wraps err so that Do returns it at once.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanent{err}
}

// IsRetryable reports whether an operation that failed with err is worth
// another attempt. HTTP errors are retried only for statuses that signal a
// transient problem (408, 429, 5xx); authentication, authorization, "not
// found" and validation errors are not, because they fail again. Errors
// without a status (network errors, truncated streams) are retried.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var p permanent
	if errors.As(err, &p) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var re *Error
	if errors.As(err, &re) {
		return RetryableStatus(re.StatusCode)
	}
	var te *transport.Error
	if errors.As(err, &te) && te.StatusCode != 0 {
		return RetryableStatus(te.StatusCode)
	}
	return true
}

// RetryableStatus reports whether an HTTP status is transient.
func RetryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		499, // nginx: client closed request
		522: // Cloudflare: connection timed out
		return true
	}
	return false
}

// Do runs op, retrying it according to p while IsRetryable says the error
// is transient. what names the operation in log messages.
func Do(ctx context.Context, p Policy, what string, op func() error) error {
	_, err := DoWithResult(ctx, p, what, func() (struct{}, error) {
		return struct{}{}, op()
	})
	return err
}

// DoWithResult is Do for operations that return a value.
func DoWithResult[T any](ctx context.Context, p Policy, what string, op func() (T, error)) (T, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		result T
		err    error
	)
	for attempt := 0; ; attempt++ {
		result, err = op()
		if err == nil {
			return result, nil
		}
		if attempt >= p.Retries || !IsRetryable(err) {
			break
		}
		var after time.Duration
		var ra retryAfterError
		if errors.As(err, &ra) {
			after = ra.RetryAfter()
		}
		d := p.wait(attempt, after)
		logrus.Warnf("%s failed (attempt %d of %d), retrying in %s: %v", what, attempt+1, p.Retries+1, d.Round(time.Millisecond), err)
		if serr := sleep(ctx, d); serr != nil {
			return result, fmt.Errorf("%s: %w (gave up: %w)", what, err, serr)
		}
	}
	if p.Retries > 0 && IsRetryable(err) {
		return result, fmt.Errorf("%s failed after %d attempts: %w", what, p.Retries+1, err)
	}
	return result, err
}

// ParseRetryAfter parses a Retry-After header value: either a number of
// seconds or an HTTP date. It returns 0 if the value is missing or invalid.
func ParseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}
