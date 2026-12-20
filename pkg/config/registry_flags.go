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

package config

import (
	"github.com/spf13/pflag"
	"github.com/suhdev/kaniko/pkg/retry"
)

// AddRegistryFlags adds the retry and registries-config flags shared by the
// executor and the warmer.
func AddRegistryFlags(fs *pflag.FlagSet, o *RegistryOptions) {
	fs.IntVar(&o.RegistryRetry, "registry-retry", retry.DefaultRetries, "Number of retries for each registry request that fails with a transient error (HTTP 408, 429, 5xx or a network error). A Retry-After header from the registry is honored. 0 disables these retries.")
	fs.DurationVar(&o.RetryInitialDelay, "retry-initial-delay", retry.DefaultInitialDelay, "Delay before the first retry of any kaniko retry (registry requests, --push-retry, --image-download-retry, --image-fs-extract-retry). It doubles after each retry, with jitter.")
	fs.DurationVar(&o.RetryMaxDelay, "retry-max-delay", retry.DefaultMaxDelay, "Maximum delay between two retries.")
	fs.StringVar(&o.RegistriesConfig, "registries-config", "", "Path of a registries.conf file (containers-registries.conf v2 subset) with per-registry mirrors, path prefixes, location rewrites, insecure and blocked registries. Defaults to $KANIKO_REGISTRIES_CONFIG.")
}
