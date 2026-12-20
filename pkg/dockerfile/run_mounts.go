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
	"slices"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"

	"github.com/suhdev/kaniko/pkg/util"
)

// RunMounts returns the --mount options of a RUN instruction, with variables in
// their values expanded from envs. It returns nil for a RUN without --mount.
func RunMounts(cmd *instructions.RunCommand, envs []string) ([]*instructions.Mount, error) {
	// The buildkit helpers only work on commands produced by its parser, which
	// records every flag it saw in FlagsUsed.
	if cmd == nil || !slices.Contains(cmd.FlagsUsed, "mount") {
		return nil, nil
	}
	// The parser defers reading mount options until variables are expanded.
	// Expand reads them again from the flag values every time it is called.
	if err := cmd.Expand(func(word string) (string, error) {
		return util.ResolveEnvironmentReplacement(word, envs, false)
	}); err != nil {
		return nil, err
	}
	return instructions.GetMounts(cmd), nil
}

// RunMountsFrom returns the from= values of the bind and cache mounts of cmd,
// which name a stage or an image that the mount reads from.
func RunMountsFrom(cmd *instructions.RunCommand) []string {
	mounts, err := RunMounts(cmd, nil)
	if err != nil {
		return nil
	}
	var froms []string
	for _, m := range mounts {
		if m.From != "" && (m.Type == instructions.MountTypeBind || m.Type == instructions.MountTypeCache) {
			froms = append(froms, m.From)
		}
	}
	return froms
}
