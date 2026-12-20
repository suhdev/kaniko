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

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/platforms"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/suhdev/kaniko/pkg/attest"
	"github.com/suhdev/kaniko/pkg/buildcontext"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/constants"
	"github.com/suhdev/kaniko/pkg/executor"
	"github.com/suhdev/kaniko/pkg/hints"
	"github.com/suhdev/kaniko/pkg/logging"
	"github.com/suhdev/kaniko/pkg/progress"
	"github.com/suhdev/kaniko/pkg/timing"
	"github.com/suhdev/kaniko/pkg/tracing"
	"github.com/suhdev/kaniko/pkg/util"
	"github.com/suhdev/kaniko/pkg/util/proc"
	"go.opentelemetry.io/otel/attribute"
)

var (
	opts         = &config.KanikoOptions{}
	ctxSubPath   string
	force        bool
	logLevel     string
	logFormat    string
	logTimestamp bool

	buildSummary     bool
	buildSummaryFile string
)

func init() {
	RootCmd.PersistentFlags().StringVarP(&logLevel, "verbosity", "v", logging.DefaultLevel, "Log level (trace, debug, info, warn, error, fatal, panic)")
	RootCmd.PersistentFlags().StringVar(&logFormat, "log-format", logging.FormatColor, "Log format (text, color, json)")
	RootCmd.PersistentFlags().BoolVar(&logTimestamp, "log-timestamp", logging.DefaultLogTimestamp, "Timestamp in log output")
	RootCmd.PersistentFlags().BoolVarP(&force, "force", "", false, "Force building outside of a container")
	RootCmd.PersistentFlags().BoolVar(&buildSummary, "build-summary", true, "Log a summary of the build at the end: every step with its time and cache status.")
	RootCmd.PersistentFlags().StringVar(&buildSummaryFile, "build-summary-file", "", "Write the build summary as JSON to this file.")

	addKanikoOptionsFlags()
	addHiddenFlags(RootCmd)
	RootCmd.PersistentFlags().BoolVarP(&opts.IgnoreVarRun, "whitelist-var-run", "", true, "Ignore /var/run directory when taking image snapshot. Set it to false to preserve /var/run/ in destination image.")
	if err := RootCmd.PersistentFlags().MarkDeprecated("whitelist-var-run", "Please use ignore-var-run instead."); err != nil {
		logrus.Fatalf("marking flag as deprecated: %v", err)
	}
}

func validateFlags() {
	checkNoDeprecatedFlags()

	// Allow setting --registry-mirror using an environment variable.
	if val, ok := os.LookupEnv("KANIKO_REGISTRY_MIRROR"); ok {
		if err := opts.RegistryMirrors.Set(val); err != nil {
			logrus.Warnf("Ignoring invalid KANIKO_REGISTRY_MIRROR value %q: %v", val, err)
		}
	}

	// Allow setting --no-push using an environment variable.
	if val, ok := os.LookupEnv("KANIKO_NO_PUSH"); ok {
		valBoolean, err := strconv.ParseBool(val)
		if err != nil {
			logrus.Warnf("Invalid value %q (expected true/false) for KANIKO_NO_PUSH environment variable, treating it as false", val)
		}
		opts.NoPush = valBoolean
	}

	// Allow setting --registry-maps using an environment variable.
	if val, ok := os.LookupEnv("KANIKO_REGISTRY_MAP"); ok {
		if err := opts.RegistryMaps.Set(val); err != nil {
			logrus.Warnf("Ignoring invalid KANIKO_REGISTRY_MAP value %q: %v", val, err)
		}
	}

	for _, target := range opts.RegistryMirrors {
		if err := opts.RegistryMaps.Set(fmt.Sprintf("%s=%s", name.DefaultRegistry, target)); err != nil {
			logrus.Warnf("Ignoring registry mirror %q: %v", target, err)
		}
	}

	if len(opts.RegistryMaps) > 0 {
		for src, dsts := range opts.RegistryMaps {
			logrus.Debugf("registry-map remaps %s to %s.", src, strings.Join(dsts, ", "))
		}
	}

	if err := opts.LoadRegistriesConfig(); err != nil {
		logrus.Fatalf("Loading registries config: %v", err)
	}

	// Default the custom platform flag to our current platform, and validate it.
	// A comma-separated list builds each platform and pushes an image index.
	if opts.CustomPlatform == "" {
		opts.CustomPlatform = platforms.Format(platforms.Normalize(platforms.DefaultSpec()))
	}
	list, err := executor.ParsePlatforms(opts.CustomPlatform)
	if err != nil {
		logrus.Fatalf("Invalid --custom-platform: %v", err)
	}
	opts.Platforms = list
	opts.CustomPlatform = list[0]
}

// validateOutputFlags checks the flags about the pushed image: platforms,
// annotations and attestations.
func validateOutputFlags() error {
	if len(opts.Platforms) > 1 && opts.TarPath != "" {
		return errors.New("--tar-path cannot hold a multi-platform image; use --oci-layout-path or push it")
	}
	if _, err := executor.ParseAnnotations(opts.Annotations); err != nil {
		return err
	}
	switch strings.ToLower(opts.Provenance) {
	case "", "false", "0", "off":
		opts.Provenance = ""
	case "true", "1", "on", "min", "mode=min":
		opts.Provenance = attest.ProvenanceMin
	case "max", "mode=max":
		opts.Provenance = attest.ProvenanceMax
	default:
		return fmt.Errorf("invalid --provenance %q: want min, max or false", opts.Provenance)
	}
	return nil
}

// RootCmd is the kaniko command that is run
var RootCmd = &cobra.Command{
	Use:   "executor",
	Short: "Build a container image from a Dockerfile, without a Docker daemon, and push it",
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if cmd.Use == "executor" {

			if err := logging.Configure(logLevel, logFormat, logTimestamp); err != nil {
				return err
			}

			validateFlags()

			// Command line flag takes precedence over the KANIKO_DIR environment variable.
			dir := config.KanikoDir
			if opts.KanikoDir != constants.DefaultKanikoPath {
				dir = opts.KanikoDir
			}

			if err := checkKanikoDir(dir); err != nil {
				return err
			}
			config.SetKanikoDir(dir)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("creating the kaniko directory: %w", err)
			}
			if err := setRootDir(opts.RootDir); err != nil {
				return err
			}

			resolveEnvironmentBuildArgs(opts.BuildArgs, os.Getenv)

			if !opts.NoPush && len(opts.Destinations) == 0 {
				return errors.New("you must provide --destination, or use --no-push")
			}
			if err := cacheFlagsValid(); err != nil {
				return fmt.Errorf("cache flags invalid: %w", err)
			}
			if err := validateOutputFlags(); err != nil {
				return err
			}
			opts.ContextSource = opts.SrcContext
			if opts.Bucket != "" {
				opts.ContextSource = opts.Bucket
			}
			if ctxSubPath != "" {
				opts.ContextSource += " (sub path " + ctxSubPath + ")"
			}
			opts.DockerfileSource = opts.DockerfilePath
			if err := resolveSourceContext(); err != nil {
				return fmt.Errorf("error resolving source context: %w", err)
			}
			if err := resolveDockerfilePath(); err != nil {
				return fmt.Errorf("error resolving dockerfile path: %w", err)
			}
			if len(opts.Destinations) == 0 && opts.ImageNameDigestFile != "" {
				return errors.New("you must provide --destination if setting ImageNameDigestFile")
			}
			if len(opts.Destinations) == 0 && opts.ImageNameTagDigestFile != "" {
				return errors.New("you must provide --destination if setting ImageNameTagDigestFile")
			}
			// Update ignored paths
			if opts.IgnoreVarRun {
				// /var/run is a special case. It's common to mount in /var/run/docker.sock
				// or something similar which leads to a special mount on the /var/run/docker.sock
				// file itself, but the directory to exist in the image with no way to tell if it came
				// from the base image or not.
				logrus.Trace("Adding /var/run to default ignore list")
				util.AddToDefaultIgnoreList(util.IgnoreListEntry{
					Path:            "/var/run",
					PrefixMatchOnly: false,
				})
			}
			for _, p := range opts.IgnorePaths {
				util.AddToDefaultIgnoreList(util.IgnoreListEntry{
					Path:            p,
					PrefixMatchOnly: false,
				})
			}
		}
		return nil
	},
	Run: func(cmd *cobra.Command, args []string) {
		ctx := context.Background()
		shutdownTracing, err := tracing.Init(ctx)
		if err != nil {
			logrus.Warnf("Tracing is off: %v", err)
		}
		ctx, span := tracing.Start(tracing.ParentFromEnv(ctx, os.Getenv), "kaniko build",
			attribute.String("kaniko.dockerfile", opts.DockerfileSource),
			attribute.String("kaniko.context", opts.ContextSource),
			attribute.StringSlice("kaniko.destinations", opts.Destinations))
		rec := progress.New(ctx)
		progress.SetDefault(rec)

		err = build()
		rec.Finish(err)
		tracing.End(span, err)
		reportSummary(rec)
		if err := shutdownTracing(context.Background()); err != nil {
			logrus.Warnf("Sending traces: %v", err)
		}
		if err != nil {
			exit(err)
		}

		benchmarkFile := os.Getenv("BENCHMARK_FILE")
		// false is a keyword for integration tests to turn off benchmarking
		if benchmarkFile != "" && benchmarkFile != "false" {
			s, err := timing.JSON()
			if err != nil {
				logrus.Warnf("Unable to write benchmark file: %s", err)
				return
			}
			if strings.HasPrefix(benchmarkFile, "gs://") {
				logrus.Info("Uploading to gcs")
				if err := buildcontext.UploadToBucket(strings.NewReader(s), benchmarkFile); err != nil {
					logrus.Infof("Unable to upload %s due to %v", benchmarkFile, err)
				}
				logrus.Infof("Benchmark file written at %s", benchmarkFile)
			} else {
				f, err := os.Create(benchmarkFile)
				if err != nil {
					logrus.Warnf("Unable to create benchmarking file %s: %s", benchmarkFile, err)
					return
				}
				defer f.Close()
				if _, err := f.WriteString(s); err != nil {
					logrus.Warnf("Unable to write benchmarking file %s: %s", benchmarkFile, err)
					return
				}
				logrus.Infof("Benchmark file written at %s", benchmarkFile)
			}
		}
	},
}

// build builds and pushes the image.
func build() error {
	if !checkContained() && !config.InRootDir() {
		if !force {
			return errors.New("kaniko should only be run inside of a container, run with the --force flag if you are sure you want to continue")
		}
		logrus.Warn("Kaniko is being run outside of a container. This can have dangerous effects on your system")
	}
	if !opts.NoPush || opts.CacheRepo != "" {
		end := progress.Current().Phase("check push permissions")
		err := executor.CheckPushPermissions(opts)
		end(err)
		if err != nil {
			return fmt.Errorf("error checking push permissions -- make sure you entered the correct tag name, and that you are authenticated correctly, and try again: %w", err)
		}
	}
	if err := resolveRelativePaths(); err != nil {
		return fmt.Errorf("error resolving relative paths to absolute paths: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("error changing to root dir: %w", err)
	}
	results, err := executor.BuildPlatforms(opts)
	if err != nil {
		return fmt.Errorf("error building image: %w", err)
	}
	if err := executor.Publish(results, opts); err != nil {
		return fmt.Errorf("error pushing image: %w", err)
	}
	return nil
}

// reportSummary prints the build summary and writes it to
// --build-summary-file.
func reportSummary(rec *progress.Recorder) {
	summary := rec.Summary()
	if buildSummary && len(summary.Stages) > 0 {
		if logFormat == logging.FormatJSON {
			logrus.WithField("summary", summary).Info("Build summary")
		} else if err := summary.WriteTable(logrus.StandardLogger().Out); err != nil {
			logrus.Warnf("Printing the build summary: %v", err)
		}
	}
	if buildSummaryFile == "" {
		return
	}
	f, err := os.Create(buildSummaryFile)
	if err != nil {
		logrus.Warnf("Writing the build summary: %v", err)
		return
	}
	defer f.Close()
	if err := summary.WriteJSON(f); err != nil {
		logrus.Warnf("Writing the build summary: %v", err)
	}
}

// PrintHint prints advice on how to fix err, if kaniko has some.
func PrintHint(err error) {
	if h, ok := hints.For(err); ok {
		fmt.Fprintf(os.Stderr, "hint: %s\n      More: %s\n", h.Text, h.URL())
	}
}

// addKanikoOptionsFlags configures opts
func addKanikoOptionsFlags() {
	RootCmd.PersistentFlags().StringVarP(&opts.DockerfilePath, "dockerfile", "f", "Dockerfile", "Path to the dockerfile to be built.")
	RootCmd.PersistentFlags().StringVarP(&opts.SrcContext, "context", "c", "/workspace/", "Path to the dockerfile build context.")
	RootCmd.PersistentFlags().StringVarP(&ctxSubPath, "context-sub-path", "", "", "Sub path within the given context.")
	RootCmd.PersistentFlags().StringVarP(&opts.Bucket, "bucket", "b", "", "Name of the GCS bucket from which to access build context as tarball.")
	RootCmd.PersistentFlags().VarP(&opts.Destinations, "destination", "d", "Registry the final image should be pushed to. Set it repeatedly for multiple destinations.")
	RootCmd.PersistentFlags().StringVarP(&opts.SnapshotMode, "snapshot-mode", "", "full", "Change the file attributes inspected during snapshotting")
	RootCmd.PersistentFlags().StringVarP(&opts.CustomPlatform, "custom-platform", "", "", "Platform to build for, such as linux/arm64, if different from the current host. A comma-separated list (linux/amd64,linux/arm64) builds each platform in turn and pushes a multi-platform image index; RUN instructions of other architectures need QEMU registered with binfmt_misc.")
	RootCmd.PersistentFlags().StringVarP(&opts.CustomPlatform, "platform", "", "", "Alias of --custom-platform, as in docker buildx.")
	RootCmd.PersistentFlags().VarP(&opts.Annotations, "annotation", "", "Add an annotation to the image, as in docker buildx: [type:]key=value, where type is manifest (the default), index or manifest-descriptor, optionally limited to a platform as in manifest[linux/arm64]:key=value. Set it repeatedly for multiple annotations.")
	RootCmd.PersistentFlags().BoolVarP(&opts.DefaultAnnotations, "default-annotations", "", true, "Add org.opencontainers.image.* annotations (created, base.name, base.digest and the OCI labels the build sets) to OCI image manifests.")
	RootCmd.PersistentFlags().StringVarP(&opts.Provenance, "provenance", "", "", "Attach a SLSA provenance attestation to the pushed image as an OCI referrer: min (build argument names only) or max (also their values). --provenance alone means min.")
	RootCmd.PersistentFlags().Lookup("provenance").NoOptDefVal = attest.ProvenanceMin
	RootCmd.PersistentFlags().BoolVarP(&opts.SBOM, "sbom", "", false, "Attach an SPDX SBOM of the OS packages (dpkg and apk) of the pushed image as an OCI referrer.")
	RootCmd.PersistentFlags().VarP(&opts.BuildArgs, "build-arg", "", "This flag allows you to pass in ARG values at build time. Set it repeatedly for multiple values.")
	RootCmd.PersistentFlags().BoolVarP(&opts.Insecure, "insecure", "", false, "Push to insecure registry using plain HTTP")
	RootCmd.PersistentFlags().BoolVarP(&opts.SkipTLSVerify, "skip-tls-verify", "", false, "Push to insecure registry ignoring TLS verify")
	RootCmd.PersistentFlags().BoolVarP(&opts.InsecurePull, "insecure-pull", "", false, "Pull from insecure registry using plain HTTP")
	RootCmd.PersistentFlags().BoolVarP(&opts.SkipTLSVerifyPull, "skip-tls-verify-pull", "", false, "Pull from insecure registry ignoring TLS verify")
	config.AddRegistryFlags(RootCmd.PersistentFlags(), &opts.RegistryOptions)
	RootCmd.PersistentFlags().IntVar(&opts.PushRetry, "push-retry", 0, "Number of retries for the push operation")
	RootCmd.PersistentFlags().BoolVar(&opts.PushIgnoreImmutableTagErrors, "push-ignore-immutable-tag-errors", false, "If true, known tag immutability errors are ignored and the push finishes with success.")
	RootCmd.PersistentFlags().IntVar(&opts.ImageFSExtractRetry, "image-fs-extract-retry", 0, "Number of retries for image FS extraction")
	RootCmd.PersistentFlags().IntVar(&opts.ImageDownloadRetry, "image-download-retry", 0, "Number of retries for downloading the remote image")
	RootCmd.PersistentFlags().StringVarP(&opts.KanikoDir, "kaniko-dir", "", constants.DefaultKanikoPath, "Path to the kaniko directory, this takes precedence over the KANIKO_DIR environment variable.")
	RootCmd.PersistentFlags().StringVarP(&opts.RootDir, "root-dir", "", constants.RootDir, "Directory to build the image in. RUN commands run chrooted into it, so kaniko can run in any image (such as a CI agent image) without overwriting it. It must be empty or missing, and is emptied after the build. Defaults to / (kaniko's own root), which only works in the kaniko image.")
	RootCmd.PersistentFlags().StringVarP(&opts.TarPath, "tar-path", "", "", "Path to save the image in as a tarball instead of pushing")
	RootCmd.PersistentFlags().BoolVarP(&opts.SingleSnapshot, "single-snapshot", "", false, "Take a single snapshot at the end of the build.")
	RootCmd.PersistentFlags().BoolVarP(&opts.Reproducible, "reproducible", "", false, "Strip timestamps out of the image to make it reproducible")
	RootCmd.PersistentFlags().StringVarP(&opts.Target, "target", "", "", "Set the target build stage to build")
	RootCmd.PersistentFlags().BoolVarP(&opts.NoPush, "no-push", "", false, "Do not push the image to the registry")
	RootCmd.PersistentFlags().BoolVarP(&opts.NoPushCache, "no-push-cache", "", false, "Do not push the cache layers to the registry")
	RootCmd.PersistentFlags().StringVarP(&opts.CacheRepo, "cache-repo", "", "", "Specify a repository to use as a cache, otherwise one will be inferred from the destination provided; when prefixed with 'oci:' the repository will be written in OCI image layout format at the path provided")
	RootCmd.PersistentFlags().StringVarP(&opts.CacheDir, "cache-dir", "", "/cache", "Specify a local directory to use as a cache.")
	RootCmd.PersistentFlags().StringVarP(&opts.DigestFile, "digest-file", "", "", "Specify a file to save the digest of the built image to.")
	RootCmd.PersistentFlags().StringVarP(&opts.ImageNameDigestFile, "image-name-with-digest-file", "", "", "Specify a file to save the image name w/ digest of the built image to.")
	RootCmd.PersistentFlags().StringVarP(&opts.ImageNameTagDigestFile, "image-name-tag-with-digest-file", "", "", "Specify a file to save the image name w/ image tag w/ digest of the built image to.")
	RootCmd.PersistentFlags().StringVarP(&opts.OCILayoutPath, "oci-layout-path", "", "", "Path to save the OCI image layout of the built image.")
	RootCmd.PersistentFlags().VarP(&opts.Compression, "compression", "", "Compression algorithm (gzip, zstd)")
	RootCmd.PersistentFlags().IntVarP(&opts.CompressionLevel, "compression-level", "", -1, "Compression level")
	RootCmd.PersistentFlags().BoolVarP(&opts.Cache, "cache", "", false, "Use cache when building image")
	RootCmd.PersistentFlags().BoolVarP(&opts.CompressedCaching, "compressed-caching", "", true, "Compress the cached layers. Decreases build time, but increases memory usage.")
	RootCmd.PersistentFlags().BoolVarP(&opts.Cleanup, "cleanup", "", false, "Clean the filesystem at the end")
	RootCmd.PersistentFlags().DurationVarP(&opts.CacheTTL, "cache-ttl", "", time.Hour*336, "How long cache entries stay valid, as a duration such as 6h. 0 keeps them forever. Defaults to two weeks.")
	RootCmd.PersistentFlags().VarP(&opts.InsecureRegistries, "insecure-registry", "", "Insecure registry using plain HTTP to push and pull. Set it repeatedly for multiple registries.")
	RootCmd.PersistentFlags().VarP(&opts.SkipTLSVerifyRegistries, "skip-tls-verify-registry", "", "Insecure registry ignoring TLS verify to push and pull. Set it repeatedly for multiple registries.")
	opts.RegistriesCertificates = make(map[string]string)
	RootCmd.PersistentFlags().VarP(&opts.RegistriesCertificates, "registry-certificate", "", "Use the provided certificate for TLS communication with the given registry. Expected format is 'my.registry.url=/path/to/the/server/certificate'.")
	opts.RegistriesClientCertificates = make(map[string]string)
	RootCmd.PersistentFlags().VarP(&opts.RegistriesClientCertificates, "registry-client-cert", "", "Use the provided client certificate for mutual TLS (mTLS) communication with the given registry. Expected format is 'my.registry.url=/path/to/client/cert,/path/to/client/key'.")
	opts.RegistryMaps = make(map[string][]string)
	RootCmd.PersistentFlags().VarP(&opts.RegistryMaps, "registry-map", "", "Registry map of mirror to use as pull-through cache instead. Expected format is 'orignal.registry=new.registry;other-original.registry=other-remap.registry'")
	RootCmd.PersistentFlags().VarP(&opts.RegistryMirrors, "registry-mirror", "", "Registry mirror to use as pull-through cache instead of docker.io. Set it repeatedly for multiple mirrors.")
	RootCmd.PersistentFlags().BoolVarP(&opts.SkipDefaultRegistryFallback, "skip-default-registry-fallback", "", false, "If an image is not found on any mirrors (defined with registry-mirror) do not fallback to the default registry. If registry-mirror is not defined, this flag is ignored.")
	RootCmd.PersistentFlags().BoolVarP(&opts.IgnoreVarRun, "ignore-var-run", "", true, "Ignore /var/run directory when taking image snapshot. Set it to false to preserve /var/run/ in destination image.")
	RootCmd.PersistentFlags().VarP(&opts.Labels, "label", "", "Set metadata for an image. Set it repeatedly for multiple labels.")
	RootCmd.PersistentFlags().BoolVarP(&opts.SkipUnusedStages, "skip-unused-stages", "", false, "Build only used stages if defined to true. Otherwise it builds by default all stages, even the unnecessaries ones until it reaches the target stage / end of Dockerfile")
	RootCmd.PersistentFlags().BoolVarP(&opts.AllowUnsupportedFeatures, "allow-unsupported-features", "", false, "Warn instead of failing when the Dockerfile uses a feature kaniko does not implement (for example RUN --security=insecure). The unsupported part is ignored, which can produce a different image than docker buildx.")
	RootCmd.PersistentFlags().VarP(&opts.Secrets, "secret", "", "Secret that RUN --mount=type=secret can use, as for docker buildx: 'id=mysecret,src=/path/to/file' or 'id=mysecret,env=VARIABLE'. Set it repeatedly for multiple secrets.")
	RootCmd.PersistentFlags().VarP(&opts.SSH, "ssh", "", "SSH agent socket or private keys that RUN --mount=type=ssh can use, as for docker buildx: 'default', 'default=$SSH_AUTH_SOCK' or 'id=/path/to/key[,/path/to/key]'. Set it repeatedly for multiple ids.")
	RootCmd.PersistentFlags().StringVarP(&opts.MountCacheDir, "mount-cache-dir", "", "", "Directory that holds the caches of RUN --mount=type=cache. Mount a volume here to keep them between builds. Defaults to the 'mounts' directory under --cache-dir if that exists, and to <kaniko-dir>/mount-cache otherwise.")
	RootCmd.PersistentFlags().StringVarP(&opts.MountCacheMaxSize, "mount-cache-max-size", "", "", "Prune the least recently used caches of RUN --mount=type=cache after the build until they take at most this size, such as 10GB. Unlimited by default.")
	RootCmd.PersistentFlags().BoolVarP(&opts.RunV2, "use-new-run", "", false, "Use the experimental run implementation for detecting changes without requiring file system snapshots.")
	RootCmd.PersistentFlags().StringVar(&opts.S3.Endpoint, "s3-endpoint", "", "Endpoint URL for s3:// contexts in S3-compatible stores such as MinIO, Ceph or Cloudflare R2. Defaults to $S3_ENDPOINT.")
	RootCmd.PersistentFlags().StringVar(&opts.S3.Region, "s3-region", "", "Region for s3:// contexts. Defaults to the AWS SDK configuration ($AWS_REGION, profiles), or us-east-1 with a custom endpoint.")
	RootCmd.PersistentFlags().BoolVar(&opts.S3.ForcePathStyle, "s3-force-path-style", false, "Use path-style addressing (endpoint/bucket/key) for s3:// contexts, which most S3-compatible stores need. Defaults to $S3_FORCE_PATH_STYLE.")
	RootCmd.PersistentFlags().Var(&opts.Git, "git", "Options for a git:// build context, as key=value; set it repeatedly. Keys: branch, single-branch, recurse-submodules, insecure-skip-tls, depth (shallow clone), ssh-key (private key file for ssh), known-hosts (file), token-file (file holding an HTTPS token).")
	RootCmd.PersistentFlags().BoolVarP(&opts.CacheCopyLayers, "cache-copy-layers", "", false, "Caches copy layers")
	RootCmd.PersistentFlags().BoolVarP(&opts.CacheRunLayers, "cache-run-layers", "", true, "Caches run layers")
	RootCmd.PersistentFlags().VarP(&opts.IgnorePaths, "ignore-path", "", "Ignore these paths when taking a snapshot. Set it repeatedly for multiple paths.")
	RootCmd.PersistentFlags().BoolVarP(&opts.ForceBuildMetadata, "force-build-metadata", "", false, "Force add metadata layers to build image")
	RootCmd.PersistentFlags().BoolVarP(&opts.SkipPushPermissionCheck, "skip-push-permission-check", "", false, "Skip check of the push permission")

	// Deprecated flags.
	RootCmd.PersistentFlags().StringVarP(&opts.SnapshotModeDeprecated, "snapshotMode", "", "", "This flag is deprecated. Please use '--snapshot-mode'.")
	RootCmd.PersistentFlags().StringVarP(&opts.CustomPlatformDeprecated, "customPlatform", "", "", "This flag is deprecated. Please use '--custom-platform'.")
	RootCmd.PersistentFlags().StringVarP(&opts.TarPath, "tarPath", "", "", "This flag is deprecated. Please use '--tar-path'.")
}

// addHiddenFlags marks certain flags as hidden from the executor help text
func addHiddenFlags(cmd *cobra.Command) {
	// This flag is added in a vendored directory, hide so that it doesn't come up via --help
	// The flag may not be registered (for example if the vendored package
	// drops it), in which case there is nothing to hide.
	_ = pflag.CommandLine.MarkHidden("azure-container-registry-config")
	// Hide this flag as we want to encourage people to use the --context flag instead
	if err := cmd.PersistentFlags().MarkHidden("bucket"); err != nil {
		logrus.Fatalf("hiding flag: %v", err)
	}
}

// setRootDir validates --root-dir and makes kaniko build in it.
func setRootDir(dir string) error {
	if dir == "" {
		dir = constants.RootDir
	}
	if err := util.CheckRootDir(dir); err != nil {
		return err
	}
	config.RootDir = filepath.Clean(dir)
	if config.InRootDir() {
		logrus.Infof("Building in the root directory %s", config.RootDir)
	}
	return nil
}

// checkKanikoDir will check whether the executor is operating in the default '/kaniko' directory,
// conducting the relevant operations if it is not
func checkKanikoDir(dir string) error {
	if dir != constants.DefaultKanikoPath && util.FilepathExists(constants.DefaultKanikoPath) {

		// The destination directory may be across a different partition, so we cannot simply rename/move the directory in this case.
		if _, err := util.CopyDir(constants.DefaultKanikoPath, dir, util.FileContext{}, util.DoNotChangeUID, util.DoNotChangeGID, fs.FileMode(0o600), true); err != nil {
			return err
		}

		if err := os.RemoveAll(constants.DefaultKanikoPath); err != nil {
			return err
		}
		// After remove DefaultKankoPath, the DOKCER_CONFIG env will point to a non-exist dir, so we should update DOCKER_CONFIG env to new dir
		if err := os.Setenv("DOCKER_CONFIG", filepath.Join(dir, "/.docker")); err != nil {
			return err
		}
	}
	return nil
}

func checkContained() bool {
	return proc.GetContainerRuntime(0, 0) != proc.RuntimeNotFound
}

// checkNoDeprecatedFlags return an error if deprecated flags are used.
func checkNoDeprecatedFlags() {
	// In version >=2.0.0 make it fail (`Warn` -> `Fatal`)
	if opts.CustomPlatformDeprecated != "" {
		logrus.Warn("Flag --customPlatform is deprecated. Use: --custom-platform")
		opts.CustomPlatform = opts.CustomPlatformDeprecated
	}

	if opts.SnapshotModeDeprecated != "" {
		logrus.Warn("Flag --snapshotMode is deprecated. Use: --snapshot-mode")
		opts.SnapshotMode = opts.SnapshotModeDeprecated
	}

	if opts.TarPathDeprecated != "" {
		logrus.Warn("Flag --tarPath is deprecated. Use: --tar-path")
		opts.TarPath = opts.TarPathDeprecated
	}
}

// cacheFlagsValid makes sure the flags passed in related to caching are valid
func cacheFlagsValid() error {
	if !opts.Cache {
		return nil
	}
	// If --cache=true and --no-push=true, then cache repo must be provided
	// since cache can't be inferred from destination
	if opts.CacheRepo == "" && opts.NoPush {
		return errors.New("if using cache with --no-push, specify cache repo with --cache-repo")
	}
	return nil
}

// resolveDockerfilePath resolves the Dockerfile path to an absolute path
func resolveDockerfilePath() error {
	if isURL(opts.DockerfilePath) {
		return nil
	}
	if util.FilepathExists(opts.DockerfilePath) {
		abs, err := filepath.Abs(opts.DockerfilePath)
		if err != nil {
			return fmt.Errorf("getting absolute path for dockerfile: %w", err)
		}
		opts.DockerfilePath = abs
		return copyDockerfile()
	}
	// Otherwise, check if the path relative to the build context exists
	if util.FilepathExists(filepath.Join(opts.SrcContext, opts.DockerfilePath)) {
		abs, err := filepath.Abs(filepath.Join(opts.SrcContext, opts.DockerfilePath))
		if err != nil {
			return fmt.Errorf("getting absolute path for src context/dockerfile path: %w", err)
		}
		opts.DockerfilePath = abs
		return copyDockerfile()
	}
	return errors.New("please provide a valid path to a Dockerfile within the build context with --dockerfile")
}

// resolveEnvironmentBuildArgs replace build args without value by the same named environment variable
func resolveEnvironmentBuildArgs(arguments []string, resolver func(string) string) {
	for index, argument := range arguments {
		i := strings.Index(argument, "=")
		if i < 0 {
			value := resolver(argument)
			arguments[index] = fmt.Sprintf("%s=%s", argument, value)
		}
	}
}

// copy Dockerfile to /kaniko/Dockerfile so that if it's specified in the .dockerignore
// it won't be copied into the image
func copyDockerfile() error {
	if _, err := util.CopyFile(opts.DockerfilePath, config.DockerfilePath, util.FileContext{}, util.DoNotChangeUID, util.DoNotChangeGID, fs.FileMode(0o600), true); err != nil {
		return fmt.Errorf("copying dockerfile: %w", err)
	}
	dockerignorePath := opts.DockerfilePath + ".dockerignore"
	if util.FilepathExists(dockerignorePath) {
		if _, err := util.CopyFile(dockerignorePath, config.DockerfilePath+".dockerignore", util.FileContext{}, util.DoNotChangeUID, util.DoNotChangeGID, fs.FileMode(0o600), true); err != nil {
			return fmt.Errorf("copying Dockerfile.dockerignore: %w", err)
		}
	}
	opts.DockerfilePath = config.DockerfilePath
	return nil
}

// resolveSourceContext unpacks the source context if it is a tar in a bucket or in kaniko container
// it resets srcContext to be the path to the unpacked build context within the image
func resolveSourceContext() error {
	if opts.SrcContext == "" && opts.Bucket == "" {
		return errors.New("please specify a path to the build context with the --context flag or a bucket with the --bucket flag")
	}
	if opts.SrcContext != "" && !strings.Contains(opts.SrcContext, "://") {
		return nil
	}
	if opts.Bucket != "" {
		if !strings.Contains(opts.Bucket, "://") {
			// if no prefix use Google Cloud Storage as default for backwards compatibility
			opts.SrcContext = constants.GCSBuildContextPrefix + opts.Bucket
		} else {
			opts.SrcContext = opts.Bucket
		}
	}
	contextExecutor, err := buildcontext.GetBuildContext(opts.SrcContext, buildcontext.BuildOptions{
		GitBranch:            opts.Git.Branch,
		GitSingleBranch:      opts.Git.SingleBranch,
		GitRecurseSubmodules: opts.Git.RecurseSubmodules,
		InsecureSkipTLS:      opts.Git.InsecureSkipTLS,
		GitDepth:             opts.Git.Depth,
		GitSSHKey:            opts.Git.SSHKey,
		GitKnownHosts:        opts.Git.KnownHosts,
		GitTokenFile:         opts.Git.TokenFile,
		S3Endpoint:           opts.S3.Endpoint,
		S3Region:             opts.S3.Region,
		S3ForcePathStyle:     opts.S3.ForcePathStyle,
		RegistryOptions:      opts.RegistryOptions,
		Platform:             opts.CustomPlatform,
	})
	if err != nil {
		return err
	}
	logrus.Debugf("Getting source context from %s", opts.SrcContext)
	opts.SrcContext, err = contextExecutor.UnpackTarFromBuildContext()
	if err != nil {
		return err
	}
	if ctxSubPath != "" {
		opts.SrcContext = filepath.Join(opts.SrcContext, ctxSubPath)
		if _, err := os.Stat(opts.SrcContext); os.IsNotExist(err) {
			return err
		}
	}
	logrus.Debugf("Build context located at %s", opts.SrcContext)
	return nil
}

func resolveRelativePaths() error {
	optsPaths := []*string{
		&opts.DockerfilePath,
		&opts.SrcContext,
		&opts.CacheDir,
		&opts.MountCacheDir,
		&opts.TarPath,
		&opts.DigestFile,
		&opts.ImageNameDigestFile,
		&opts.ImageNameTagDigestFile,
	}

	for _, p := range optsPaths {
		if path := *p; shdSkip(path) {
			logrus.Debugf("Skip resolving path %s", path)
			continue
		}

		// Resolve relative path to absolute path
		var err error
		relp := *p // save original relative path
		if *p, err = filepath.Abs(*p); err != nil {
			return fmt.Errorf("Couldn't resolve relative path %s to an absolute path: %w", *p, err)
		}
		logrus.Debugf("Resolved relative path %s to %s", relp, *p)
	}
	return nil
}

func exit(err error) {
	var execErr *exec.ExitError
	if errors.As(err, &execErr) {
		// if there is an exit code propagate it
		exitWithCode(err, execErr.ExitCode())
	}
	// otherwise exit with catch all 1
	exitWithCode(err, 1)
}

// exits with the given error and exit code
func exitWithCode(err error, exitCode int) {
	fmt.Fprintln(os.Stderr, err)
	PrintHint(err)
	os.Exit(exitCode)
}

func isURL(path string) bool {
	if match, _ := regexp.MatchString("^https?://", path); match {
		return true
	}
	return false
}

func shdSkip(path string) bool {
	return path == "" || isURL(path) || filepath.IsAbs(path)
}
