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
	"io"
	"net/http"
	"time"

	"github.com/sirupsen/logrus"
)

// maxDrain bounds how much of a failed response body is read before the
// connection is reused for the retry.
const maxDrain = 64 << 10

// Transport is an http.RoundTripper that retries requests answered with a
// transient status (408, 429, 5xx), waiting with the policy's backoff or the
// server's Retry-After, whichever is longer. Requests whose body cannot be
// replayed (no GetBody) are sent once. Network errors are returned at once,
// because go-containerregistry already retries those at a higher level where
// it can restart a whole blob upload.
type Transport struct {
	Inner  http.RoundTripper
	Policy Policy
}

// NewTransport wraps inner with p.
func NewTransport(inner http.RoundTripper, p Policy) http.RoundTripper {
	if inner == nil {
		inner = http.DefaultTransport
	}
	if p.Retries <= 0 {
		return inner
	}
	return &Transport{Inner: inner, Policy: p}
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	for attempt := 0; ; attempt++ {
		resp, err := t.Inner.RoundTrip(req)
		if err != nil || !RetryableStatus(resp.StatusCode) || !replayable || attempt >= t.Policy.Retries {
			return resp, err
		}
		after := ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		d := t.Policy.wait(attempt, after)
		logrus.Warnf("%s %s returned %s (attempt %d of %d), retrying in %s", req.Method, redact(req), resp.Status, attempt+1, t.Policy.Retries+1, d.Round(time.Millisecond))
		_, _ = io.CopyN(io.Discard, resp.Body, maxDrain)
		resp.Body.Close()
		if err := sleep(req.Context(), d); err != nil {
			return nil, err
		}
		if req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			req = req.Clone(req.Context())
			req.Body = body
		}
	}
}

// redact returns the request URL without its query, which can hold tokens.
func redact(req *http.Request) string {
	u := *req.URL
	u.RawQuery = ""
	u.User = nil
	return u.String()
}
