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

package commands

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	securejoin "github.com/cyphar/filepath-securejoin"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"

	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/runmount"
	"github.com/suhdev/kaniko/pkg/util"
)

// RunMountConfig holds the build-wide settings of RUN --mount. The executor
// sets it before the build.
var RunMountConfig = &runmount.Config{}

// runMounts puts the mounts of cmdRun in place. It returns nil when the
// command has no mounts.
func runMounts(config *v1.Config, buildArgs *dockerfile.BuildArgs, cmdRun *instructions.RunCommand, fileContext util.FileContext) (*runmount.Session, error) {
	mounts, err := dockerfile.RunMounts(cmdRun, buildArgs.ReplacementEnvs(config.Env))
	if err != nil {
		return nil, fmt.Errorf("parsing RUN --mount: %w", err)
	}
	if len(mounts) == 0 {
		return nil, nil
	}
	return RunMountConfig.Setup(runmount.Request{
		Mounts:  mounts,
		WorkDir: config.WorkingDir,
		Context: fileContext,
	})
}

// runMountContextFiles returns the files of the build context that bind
// mounts of cmdRun read, so that changing them changes the cache key.
func runMountContextFiles(config *v1.Config, buildArgs *dockerfile.BuildArgs, cmdRun *instructions.RunCommand, fileContext util.FileContext) ([]string, error) {
	mounts, err := dockerfile.RunMounts(cmdRun, buildArgs.ReplacementEnvs(config.Env))
	if err != nil {
		return nil, fmt.Errorf("parsing RUN --mount: %w", err)
	}
	var files []string
	for _, m := range mounts {
		if m.Type != instructions.MountTypeBind || m.From != "" {
			continue
		}
		p, err := securejoin.SecureJoin(fileContext.Root, m.Source)
		if err != nil {
			return nil, err
		}
		if _, err := os.Lstat(p); err != nil {
			// The mount fails when the command runs.
			continue
		}
		files = append(files, p)
	}
	return files, nil
}

// runCacheKeys returns the cache keys of a RUN command besides its text,
// which already holds the mount options: the heredoc contents, and the hash
// of the files that bind mounts read from earlier stages and images. Secret
// and SSH mounts add nothing, so their values never reach a cache key.
func runCacheKeys(cmdRun *instructions.RunCommand, envs []string) ([]string, error) {
	keys := heredocCacheKeys(cmdRun)
	mounts, err := dockerfile.RunMounts(cmdRun, envs)
	if err != nil {
		return nil, fmt.Errorf("parsing RUN --mount: %w", err)
	}
	for _, m := range mounts {
		if m.Type != instructions.MountTypeBind || m.From == "" {
			continue
		}
		key, err := hashFromSource(m)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// hashFromSource hashes the files that a bind mount reads from an earlier
// stage or image, or returns a marker when they are not available yet.
func hashFromSource(m *instructions.Mount) (string, error) {
	root, err := RunMountConfig.FromDir(m.From)
	if err != nil {
		return "mount-from-missing:" + m.From, nil
	}
	src, err := securejoin.SecureJoin(root, m.Source)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	hasher := util.CacheHasher()
	err = filepath.Walk(src, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		fh, err := hasher(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%s\x00", rel, fh)
		return nil
	})
	if os.IsNotExist(err) {
		return "mount-from-missing:" + m.From + ":" + m.Source, nil
	}
	if err != nil {
		return "", fmt.Errorf("hashing RUN --mount source %s: %w", m.Source, err)
	}
	return fmt.Sprintf("mount-from:%x", h.Sum(nil)), nil
}
