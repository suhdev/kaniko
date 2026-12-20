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

package executor

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/suhdev/kaniko/pkg/commands"
	"github.com/suhdev/kaniko/pkg/util"
)

// The inputs of a layer's cache key are listed in docs/caching.md; keep that
// list in step with populateCompositeKey and cacheKey.

var varRef = regexp.MustCompile(`\$(?:\{([A-Za-z_][A-Za-z0-9_]*)|([A-Za-z_][A-Za-z0-9_]*))`)

// referencedVars returns the entries of envs, sorted "KEY=value" strings,
// whose key the instruction text refers to as $KEY or ${KEY...}. Instructions
// other than RUN only see build args and environment variables through such
// references, so only those values belong in their cache key.
func referencedVars(text string, envs []string) []string {
	matches := varRef.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	names := map[string]bool{}
	for _, m := range matches {
		names[m[1]+m[2]] = true
	}
	var refs []string
	for _, e := range envs {
		k, _, _ := strings.Cut(e, "=")
		if names[k] {
			refs = append(refs, e)
		}
	}
	return refs
}

// linkIndependent reports whether a COPY --link layer can be keyed without
// the layers below it. A --chown that names a user or group is resolved
// against /etc/passwd and /etc/group of the image being built, so such a
// layer depends on the layers below it after all.
func linkIndependent(l commands.LinkedCommand, envs []string) bool {
	if !l.IsLinked() {
		return false
	}
	chown := l.Chown()
	if chown == "" {
		return true
	}
	expanded, err := util.ResolveEnvironmentReplacement(chown, envs, false)
	if err != nil {
		return false
	}
	for _, part := range strings.SplitN(expanded, ":", 2) {
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

// platformKey is the first key of a stage that starts from an image rather
// than from an earlier stage. The base image digest already pins the
// platform of a real image, but not of scratch, so an explicit --custom-platform
// is part of the key too.
func platformKey(baseDigest, customPlatform string) []string {
	if customPlatform == "" {
		return []string{baseDigest}
	}
	return []string{baseDigest, fmt.Sprintf("platform=%s", customPlatform)}
}
