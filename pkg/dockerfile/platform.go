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

package dockerfile

import (
	"fmt"

	"github.com/containerd/platforms"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// BuildPlatform returns the platform kaniko runs on, such as linux/amd64.
func BuildPlatform() string {
	return platforms.Format(platforms.Normalize(platforms.DefaultSpec()))
}

// PlatformArgs returns the build arguments that docker buildx defines for
// every build (TARGETPLATFORM, TARGETOS, TARGETARCH, TARGETVARIANT and the
// BUILD* variants for the platform kaniko runs on), as KEY=value strings.
// As with docker, a stage must declare them with ARG to use them, except in
// FROM lines.
func PlatformArgs(target string) ([]string, error) {
	if target == "" {
		target = BuildPlatform()
	}
	tp, err := v1.ParsePlatform(target)
	if err != nil {
		return nil, fmt.Errorf("parsing platform %q: %w", target, err)
	}
	bp, err := v1.ParsePlatform(BuildPlatform())
	if err != nil {
		return nil, err
	}
	args := []string{}
	for _, p := range []struct {
		prefix   string
		platform *v1.Platform
	}{{"BUILD", bp}, {"TARGET", tp}} {
		args = append(args,
			p.prefix+"PLATFORM="+p.platform.String(),
			p.prefix+"OS="+p.platform.OS,
			p.prefix+"ARCH="+p.platform.Architecture,
			p.prefix+"VARIANT="+p.platform.Variant,
		)
	}
	return args, nil
}

// WithPlatformArgs returns buildArgs with the automatic platform arguments
// of target in front, so that a --build-arg of the same name still wins.
func WithPlatformArgs(target string, buildArgs []string) ([]string, error) {
	args, err := PlatformArgs(target)
	if err != nil {
		return nil, err
	}
	return append(args, buildArgs...), nil
}
