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

package image

import (
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/suhdev/kaniko/pkg/cache"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/constants"
	"github.com/suhdev/kaniko/pkg/image/remote"
	"github.com/suhdev/kaniko/pkg/timing"
	"github.com/suhdev/kaniko/pkg/util"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/sirupsen/logrus"
)

var (
	// RetrieveRemoteImage downloads an image from a remote location
	RetrieveRemoteImage = remote.RetrieveRemoteImage
	retrieveTarImage    = tarballImage
)

// stageArgs returns the arguments that FROM lines can use.
func stageArgs(stage config.KanikoStage, opts *config.KanikoOptions) []string {
	var buildArgs []string
	for _, marg := range stage.MetaArgs {
		for _, arg := range marg.Args {
			buildArgs = append(buildArgs, fmt.Sprintf("%s=%s", arg.Key, arg.ValueString()))
		}
	}
	return append(buildArgs, opts.BuildArgs...)
}

// ResolveBaseName returns the base image name of the stage with its
// arguments replaced.
func ResolveBaseName(stage config.KanikoStage, opts *config.KanikoOptions) (string, error) {
	return util.ResolveEnvironmentReplacement(stage.BaseName, stageArgs(stage, opts), false)
}

// StagePlatform returns the platform the base image of the stage is pulled
// for: the value of FROM --platform (as in FROM --platform=$BUILDPLATFORM)
// if the stage sets it, and the build's --custom-platform otherwise.
func StagePlatform(stage config.KanikoStage, opts *config.KanikoOptions) (string, error) {
	if stage.Platform == "" {
		return opts.CustomPlatform, nil
	}
	p, err := util.ResolveEnvironmentReplacement(stage.Platform, stageArgs(stage, opts), false)
	if err != nil {
		return "", fmt.Errorf("resolving FROM --platform=%s: %w", stage.Platform, err)
	}
	if p == "" {
		return opts.CustomPlatform, nil
	}
	parsed, err := v1.ParsePlatform(p)
	if err != nil {
		return "", fmt.Errorf("invalid FROM --platform=%s: %w", stage.Platform, err)
	}
	return parsed.String(), nil
}

// RetrieveSourceImage returns the base image of the stage at index
func RetrieveSourceImage(stage config.KanikoStage, opts *config.KanikoOptions) (v1.Image, error) {
	t := timing.Start("Retrieving Source Image")
	defer timing.DefaultRun.Stop(t)
	currentBaseName, err := ResolveBaseName(stage, opts)
	if err != nil {
		return nil, err
	}
	platform, err := StagePlatform(stage, opts)
	if err != nil {
		return nil, err
	}
	// First, check if the base image is a scratch image
	if currentBaseName == constants.NoBaseImage {
		logrus.Info("No base image, nothing to extract")
		return empty.Image, nil
	}
	// Next, check if the base image of the current stage is built from a previous stage
	// If so, retrieve the image from the stored tarball
	if stage.BaseImageStoredLocally {
		return retrieveTarImage(stage.BaseImageIndex)
	}

	// Finally, check if local caching is enabled
	// If so, look in the local cache before trying the remote registry
	if opts.Cache && opts.CacheDir != "" {
		cachedImage, err := cachedImage(opts, currentBaseName, platform)
		if err != nil {
			switch {
			case cache.IsNotFound(err):
				logrus.Debugf("Image %v not found in cache", currentBaseName)
			case cache.IsExpired(err):
				logrus.Debugf("Image %v found in cache but was expired", currentBaseName)
			default:
				logrus.Errorf("Error while retrieving image from cache: %v %v", currentBaseName, err)
			}
		} else if cachedImage != nil {
			return cachedImage, nil
		}
	}

	// Otherwise, initialize image as usual
	if platform != opts.CustomPlatform {
		logrus.Infof("Pulling %s for platform %s (FROM --platform)", currentBaseName, platform)
	}
	return RetrieveRemoteImage(currentBaseName, opts.RegistryOptions, platform)
}

func tarballImage(index int) (v1.Image, error) {
	tarPath := filepath.Join(config.KanikoIntermediateStagesDir, strconv.Itoa(index))
	logrus.Infof("Base image from previous stage %d found, using saved tar at path %s", index, tarPath)
	return tarball.ImageFromPath(tarPath, nil)
}

func cachedImage(opts *config.KanikoOptions, image, platform string) (v1.Image, error) {
	ref, err := name.ParseReference(image, name.WeakValidation)
	if err != nil {
		return nil, err
	}

	var cacheKey string
	if d, ok := ref.(name.Digest); ok {
		cacheKey = d.DigestStr()
	} else {
		image, err := remote.RetrieveRemoteImage(image, opts.RegistryOptions, platform)
		if err != nil {
			return nil, err
		}

		d, err := image.Digest()
		if err != nil {
			return nil, err
		}
		cacheKey = d.String()
	}
	return cache.LocalSource(&opts.CacheOptions, cacheKey)
}
