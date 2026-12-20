/*
Copyright 2018 Google LLC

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
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/suhdev/kaniko/pkg/registries"
	"github.com/suhdev/kaniko/pkg/retry"
)

// CacheOptions are base image cache options that are set by command line arguments
type CacheOptions struct {
	CacheDir string
	CacheTTL time.Duration
}

// RegistryOptions are all the options related to the registries, set by command line arguments.
type RegistryOptions struct {
	RegistryMaps                 multiKeyMultiValueArg
	RegistryMirrors              multiArg
	InsecureRegistries           multiArg
	SkipTLSVerifyRegistries      multiArg
	RegistriesCertificates       keyValueArg
	RegistriesClientCertificates keyValueArg
	SkipDefaultRegistryFallback  bool
	Insecure                     bool
	SkipTLSVerify                bool
	InsecurePull                 bool
	SkipTLSVerifyPull            bool
	PushIgnoreImmutableTagErrors bool
	PushRetry                    int
	ImageDownloadRetry           int
	// RegistryRetry is the number of retries for each registry request
	// answered with a transient status (408, 429, 5xx) or failed by a
	// network error.
	RegistryRetry int
	// RetryInitialDelay and RetryMaxDelay shape the backoff of every retry.
	RetryInitialDelay time.Duration
	RetryMaxDelay     time.Duration
	// RegistriesConfig is the path of a registries.conf file with
	// per-registry mirrors, path rewrites, insecure and blocked settings;
	// Registries is its parsed content.
	RegistriesConfig string
	Registries       *registries.Config
}

// RetryPolicy returns the backoff policy for registry requests.
func (o *RegistryOptions) RetryPolicy() retry.Policy {
	return retry.Policy{Retries: o.RegistryRetry, InitialDelay: o.RetryInitialDelay, MaxDelay: o.RetryMaxDelay}
}

// OperationRetryPolicy returns the policy for retrying a whole operation
// (a push, an image download) n times, using the shared backoff settings.
func (o *RegistryOptions) OperationRetryPolicy(n int) retry.Policy {
	return o.RetryPolicy().WithRetries(n)
}

// KanikoOptions are options that are set by command line arguments
type KanikoOptions struct {
	RegistryOptions
	CacheOptions
	Destinations             multiArg
	BuildArgs                multiArg
	Labels                   multiArg
	Git                      KanikoGitOptions
	S3                       S3Options
	IgnorePaths              multiArg
	DockerfilePath           string
	SrcContext               string
	SnapshotMode             string
	SnapshotModeDeprecated   string
	CustomPlatform           string
	CustomPlatformDeprecated string
	Bucket                   string
	TarPath                  string
	TarPathDeprecated        string
	KanikoDir                string
	// RootDir is the directory the image is built in (--root-dir). RUN
	// commands are run chrooted into it. "/" builds in kaniko's own root.
	RootDir                 string
	Target                  string
	CacheRepo               string
	DigestFile              string
	ImageNameDigestFile     string
	ImageNameTagDigestFile  string
	OCILayoutPath           string
	Compression             Compression
	CompressionLevel        int
	ImageFSExtractRetry     int
	SingleSnapshot          bool
	Reproducible            bool
	NoPush                  bool
	NoPushCache             bool
	Cache                   bool
	Cleanup                 bool
	CompressedCaching       bool
	IgnoreVarRun            bool
	SkipUnusedStages        bool
	RunV2                   bool
	CacheCopyLayers         bool
	CacheRunLayers          bool
	ForceBuildMetadata      bool
	InitialFSUnpacked       bool
	SkipPushPermissionCheck bool
	// AllowUnsupportedFeatures downgrades errors about Dockerfile features
	// kaniko does not implement to warnings.
	AllowUnsupportedFeatures bool
	// Secrets are the secrets that RUN --mount=type=secret can use (--secret).
	Secrets multiArg
	// SSH are the SSH agents and keys that RUN --mount=type=ssh can use (--ssh).
	SSH multiArg
	// MountCacheDir holds the directories of RUN --mount=type=cache.
	MountCacheDir string
	// MountCacheMaxSize caps the size of MountCacheDir, such as "10GB".
	MountCacheMaxSize string
	// Platforms are the platforms that --custom-platform lists. A build
	// with more than one builds each in turn and pushes an image index.
	// CustomPlatform is the platform being built.
	Platforms []string
	// Annotations are the --annotation values: [type:]key=value, where
	// type is manifest (the default), index, manifest-descriptor or
	// index-descriptor.
	Annotations multiArg
	// DefaultAnnotations adds org.opencontainers.image.* annotations
	// (created, base.name, base.digest and the OCI labels of the image).
	DefaultAnnotations bool
	// Provenance is the SLSA provenance attestation mode: "" (none), "min"
	// or "max" (which also records build argument values).
	Provenance string
	// SBOM attaches an SPDX SBOM of the OS packages of the image.
	SBOM bool
	// ContextSource is the --context value before a remote context was
	// downloaded, recorded in provenance.
	ContextSource string
	// DockerfileSource is the --dockerfile value before kaniko copied the
	// Dockerfile, recorded in provenance.
	DockerfileSource string
}

type KanikoGitOptions struct {
	Branch            string
	SingleBranch      bool
	RecurseSubmodules bool
	InsecureSkipTLS   bool
	Depth             int
	SSHKey            string
	KnownHosts        string
	TokenFile         string
}

var ErrInvalidGitFlag = errors.New("invalid git flag, must be in the key=value format")

func (k *KanikoGitOptions) Type() string {
	return "gitoptions"
}

func (k *KanikoGitOptions) String() string {
	return fmt.Sprintf("branch=%s,single-branch=%t,recurse-submodules=%t,depth=%d", k.Branch, k.SingleBranch, k.RecurseSubmodules, k.Depth)
}

func (k *KanikoGitOptions) Set(s string) error {
	var parts = strings.SplitN(s, "=", 2)
	if len(parts) != 2 {
		return fmt.Errorf("%w: %s", ErrInvalidGitFlag, s)
	}
	switch parts[0] {
	case "branch":
		k.Branch = parts[1]
	case "single-branch":
		v, err := strconv.ParseBool(parts[1])
		if err != nil {
			return err
		}
		k.SingleBranch = v
	case "recurse-submodules":
		v, err := strconv.ParseBool(parts[1])
		if err != nil {
			return err
		}
		k.RecurseSubmodules = v
	case "insecure-skip-tls":
		v, err := strconv.ParseBool(parts[1])
		if err != nil {
			return err
		}
		k.InsecureSkipTLS = v
	case "depth":
		v, err := strconv.Atoi(parts[1])
		if err != nil || v < 0 {
			return fmt.Errorf("invalid git depth %q", parts[1])
		}
		k.Depth = v
	case "ssh-key":
		k.SSHKey = parts[1]
	case "known-hosts":
		k.KnownHosts = parts[1]
	case "token-file":
		k.TokenFile = parts[1]
	default:
		return fmt.Errorf("%w: unknown key %q", ErrInvalidGitFlag, parts[0])
	}
	return nil
}

// S3Options configure s3:// build contexts for S3-compatible stores.
type S3Options struct {
	Endpoint       string
	Region         string
	ForcePathStyle bool
}

// Compression is an enumeration of the supported compression algorithms
type Compression string

// The collection of known MediaType values.
const (
	GZip Compression = "gzip"
	ZStd Compression = "zstd"
)

func (c *Compression) String() string {
	return string(*c)
}

func (c *Compression) Set(v string) error {
	switch v {
	case "gzip", "zstd":
		*c = Compression(v)
		return nil
	default:
		return errors.New(`must be either "gzip" or "zstd"`)
	}
}

func (c *Compression) Type() string {
	return "compression"
}

// WarmerOptions are options that are set by command line arguments to the cache warmer.
type WarmerOptions struct {
	CacheOptions
	RegistryOptions
	CustomPlatform string
	Images         multiArg
	Force          bool
	DockerfilePath string
	BuildArgs      multiArg
}

// LoadRegistriesConfig reads --registries-config (or $KANIKO_REGISTRIES_CONFIG)
// and marks its insecure registries and mirrors as insecure for pulls.
func (o *RegistryOptions) LoadRegistriesConfig() error {
	path := o.RegistriesConfig
	if path == "" {
		path = os.Getenv("KANIKO_REGISTRIES_CONFIG")
	}
	if path == "" {
		return nil
	}
	c, err := registries.Load(path)
	if err != nil {
		return err
	}
	o.RegistriesConfig = path
	o.Registries = c
	insecure := func(location string) {
		host := registries.Host(location)
		if !o.InsecureRegistries.Contains(host) {
			o.InsecureRegistries = append(o.InsecureRegistries, host)
		}
		if !o.SkipTLSVerifyRegistries.Contains(host) {
			o.SkipTLSVerifyRegistries = append(o.SkipTLSVerifyRegistries, host)
		}
	}
	for _, r := range c.Registries {
		if r.Insecure && r.Location != "" {
			insecure(r.Location)
		}
		for _, m := range r.Mirrors {
			if m.Insecure {
				insecure(m.Location)
			}
		}
	}
	return nil
}
