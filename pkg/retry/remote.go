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
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// Backoff converts p for go-containerregistry, which retries network errors
// and restarts failed blob uploads itself.
func (p Policy) Backoff() remote.Backoff {
	initial := p.InitialDelay
	if initial <= 0 {
		initial = DefaultInitialDelay
	}
	maxDelay := p.MaxDelay
	if maxDelay <= 0 {
		maxDelay = DefaultMaxDelay
	}
	steps := p.Retries + 1
	if steps < 1 {
		steps = 1
	}
	return remote.Backoff{Duration: initial, Factor: 2, Jitter: 0.5, Steps: steps, Cap: maxDelay}
}

// RemoteOptions configures go-containerregistry to use p for network errors
// and upload restarts, and to leave status-code retries to Transport (which
// honors Retry-After), so the two layers do not multiply each other's
// attempts for the same 5xx or 429.
func (p Policy) RemoteOptions() []remote.Option {
	return []remote.Option{
		remote.WithRetryBackoff(p.Backoff()),
		remote.WithRetryStatusCodes(),
	}
}
