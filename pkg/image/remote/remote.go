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

package remote

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/creds"
	"github.com/suhdev/kaniko/pkg/registries"
	"github.com/suhdev/kaniko/pkg/retry"
	"github.com/suhdev/kaniko/pkg/util"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/sirupsen/logrus"
)

var (
	manifestCache   = make(map[string]v1.Image)
	remoteImageFunc = remote.Image
)

// RetrieveRemoteImage retrieves the manifest for the specified image from the specified registry
func RetrieveRemoteImage(image string, opts config.RegistryOptions, customPlatform string) (v1.Image, error) {
	logrus.Infof("Retrieving image manifest %s", image)

	// The same image can be pulled for several platforms in one run
	// (--custom-platform with a list, or FROM --platform), so the platform
	// is part of the key.
	cacheKey := manifestCacheKey(image, customPlatform)
	cachedRemoteImage := manifestCache[cacheKey]
	if cachedRemoteImage != nil {
		logrus.Infof("Returning cached image manifest")
		return cachedRemoteImage, nil
	}

	ref, err := name.ParseReference(image, name.WeakValidation)
	if err != nil {
		return nil, err
	}

	sources, err := pullSources(ref, opts)
	if err != nil {
		return nil, err
	}

	var errs []error
	for _, src := range sources {
		logrus.Infof("Retrieving image %s from registry %s", src.ref, src.registry)
		retryFunc := func() (v1.Image, error) {
			return remoteImageFunc(src.ref, remoteOptions(src.registry, opts, customPlatform)...)
		}
		remoteImage, err := retry.DoWithResult(context.Background(), opts.OperationRetryPolicy(opts.ImageDownloadRetry), "retrieving "+src.ref.String(), retryFunc)
		if err == nil {
			manifestCache[cacheKey] = remoteImage
			return remoteImage, nil
		}
		if !src.mirror {
			return nil, err
		}
		logrus.Warnf("Failed to retrieve image %s from mirror %s: %s. Will try the next mirror, or fall back to the original registry.", src.ref, src.registry, err)
		errs = append(errs, err)
	}
	return nil, fmt.Errorf("image %s not found on any configured mirror and fallback to the original registry is disabled: %w", ref, errors.Join(errs...))
}

// pullSource is one place to try when pulling an image.
type pullSource struct {
	ref      name.Reference
	registry string
	mirror   bool
}

// pullSources lists where to pull ref from, in order: the mirrors of the
// matching registries config entry, then --registry-map/--registry-mirror
// targets, then the registry itself (or the config entry's location), unless
// --skip-default-registry-fallback is set and there are mirrors. Both the
// config and --registry-map accept a registry host or a host/path prefix;
// the matched prefix is replaced by the mirror location.
func pullSources(ref name.Reference, opts config.RegistryOptions) ([]pullSource, error) {
	repo := registries.Normalize(ref.Context().RegistryStr()) + "/" + ref.Context().RepositoryStr()

	var sources []pullSource
	add := func(location string, insecure, mirror bool) error {
		host, path, _ := strings.Cut(location, "/")
		insecure = insecure || opts.InsecurePull || opts.InsecureRegistries.Contains(host)
		regOpts := []name.Option{name.WeakValidation}
		if insecure {
			regOpts = append(regOpts, name.Insecure)
		}
		reg, err := name.NewRegistry(host, regOpts...)
		if err != nil {
			return fmt.Errorf("invalid registry location %q: %w", location, err)
		}
		if path == "" {
			return fmt.Errorf("registry location %q has no repository path", location)
		}
		sources = append(sources, pullSource{ref: setNewRepository(ref, reg.Repo(path)), registry: host, mirror: mirror})
		return nil
	}

	primary, primaryInsecure := repo, false
	if entry := opts.Registries.Match(repo); entry != nil {
		if entry.Blocked {
			return nil, fmt.Errorf("pulling %s: %w (prefix %q)", ref, registries.ErrBlocked, entry.Prefix)
		}
		for _, m := range entry.Mirrors {
			if err := add(registries.Rewrite(repo, entry.Prefix, m.Location), m.Insecure, true); err != nil {
				return nil, err
			}
		}
		primary = registries.Rewrite(repo, entry.Prefix, entry.Location)
		primaryInsecure = entry.Insecure
	}

	if key, targets := matchRegistryMap(opts.RegistryMaps, repo); key != "" {
		for _, target := range targets {
			if err := add(registries.Rewrite(repo, key, registries.Normalize(target)), false, true); err != nil {
				return nil, err
			}
		}
	}

	if len(sources) > 0 && opts.SkipDefaultRegistryFallback {
		return sources, nil
	}
	if primary == repo && !primaryInsecure {
		// Keep the reference as written (tag or digest, Docker Hub naming).
		host := ref.Context().RegistryStr()
		if opts.InsecurePull || opts.InsecureRegistries.Contains(host) {
			reg, err := name.NewRegistry(host, name.WeakValidation, name.Insecure)
			if err != nil {
				return nil, err
			}
			ref = setNewRegistry(ref, reg)
		}
		return append(sources, pullSource{ref: ref, registry: host}), nil
	}
	if err := add(primary, primaryInsecure, false); err != nil {
		return nil, err
	}
	return sources, nil
}

// matchRegistryMap returns the --registry-map key with the longest match
// for repo, and its targets. Keys are registry hosts (docker.io and
// index.docker.io are the same) or host/path prefixes.
func matchRegistryMap(maps map[string][]string, repo string) (string, []string) {
	best := ""
	for key := range maps {
		if k := registries.Normalize(key); registries.HasPrefix(repo, k) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return "", nil
	}
	keys := make([]string, 0, len(maps))
	for key := range maps {
		if registries.Normalize(key) == best {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var targets []string
	for _, key := range keys {
		targets = append(targets, maps[key]...)
	}
	return best, targets
}

func setNewRepository(ref name.Reference, newRepo name.Repository) name.Reference {
	switch r := ref.(type) {
	case name.Tag:
		r.Repository = newRepo
		return r
	case name.Digest:
		r.Repository = newRepo
		return r
	default:
		return ref
	}
}

func setNewRegistry(ref name.Reference, newReg name.Registry) name.Reference {
	switch r := ref.(type) {
	case name.Tag:
		r.Repository.Registry = newReg
		return r
	case name.Digest:
		r.Repository.Registry = newReg
		return r
	default:
		return ref
	}
}

func remoteOptions(registryName string, opts config.RegistryOptions, customPlatform string) []remote.Option {
	tr, err := util.MakeTransport(opts, registryName)

	// The MakeTransport function will only return errors if there was a problem
	// with registry certificates (Verification or mTLS)
	if err != nil {
		logrus.Fatalf("Unable to setup transport for registry %q: %v", registryName, err)
	}

	// The platform value has previously been validated.
	platform, err := v1.ParsePlatform(customPlatform)
	if err != nil {
		logrus.Fatalf("Invalid platform %q: %v", customPlatform, err)
	}

	return append([]remote.Option{remote.WithTransport(tr), remote.WithAuthFromKeychain(creds.GetKeychain()), remote.WithPlatform(*platform)}, opts.RetryPolicy().RemoteOptions()...)
}

func manifestCacheKey(image, platform string) string {
	if platform == "" {
		return image
	}
	return image + "|" + platform
}
