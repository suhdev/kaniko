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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/sirupsen/logrus"

	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

// kanikoFiles holds the state of kaniko's own files at the start of the
// build, which is checked after every command. It is nil with --root-dir,
// where RUN commands cannot reach them.
var kanikoFiles *util.KanikoFiles

// filesystemMarker is created in the kaniko directory while an image is
// unpacked into kaniko's own root, and removed once that filesystem has been
// deleted again.
func filesystemMarker() string {
	return filepath.Join(config.KanikoDir, ".filesystem-in-use")
}

// prepareFilesystem gets the filesystem ready for a build: it removes what an
// earlier build in the same container left in the kaniko directory, and
// records kaniko's own files.
func prepareFilesystem() error {
	if err := removeStaleBuildState(); err != nil {
		return fmt.Errorf("removing the state of an earlier build: %w", err)
	}
	if config.InRootDir() {
		kanikoFiles = nil
		return nil
	}
	var err error
	if kanikoFiles, err = util.RecordKanikoFiles(); err != nil {
		return fmt.Errorf("recording kaniko's own files: %w", err)
	}
	return nil
}

// removeStaleBuildState removes the files of earlier stages and the stage
// tarballs that an earlier build in the same container saved, so that they
// can never be used by this one.
func removeStaleBuildState() error {
	entries, err := os.ReadDir(config.KanikoDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		errs = append(errs, os.RemoveAll(filepath.Join(config.KanikoDir, e.Name())))
	}
	errs = append(errs, os.RemoveAll(config.KanikoIntermediateStagesDir))
	return errors.Join(errs...)
}

// cleanupFilesystem runs at the end of a build, also a failed one. With
// --cleanup it deletes the filesystem of the image: the contents of the
// --root-dir, or everything kaniko does not ignore in its own root.
func cleanupFilesystem(opts *config.KanikoOptions, buildErr error) error {
	kanikoFiles = nil
	if !opts.Cleanup {
		return nil
	}
	if buildErr != nil {
		logrus.Info("Cleaning up the filesystem after the failed build")
	}
	if err := deleteImageFilesystem(); err != nil {
		return err
	}
	if err := os.Remove(filesystemMarker()); err != nil && !os.IsNotExist(err) {
		logrus.Warnf("Removing %s: %v", filesystemMarker(), err)
	}
	return nil
}

func deleteImageFilesystem() error {
	if config.InRootDir() {
		return util.CleanRootDir()
	}
	return util.DeleteFilesystem()
}

// PrepareContainerFilesystem is called by the executor before a build. When
// an earlier build in the same container left the filesystem of its image
// behind in the same place (it ran without --cleanup, or did not finish),
// that filesystem is deleted first, so that a build gives the same result as
// in a fresh container. A --root-dir must then be empty. Finally the
// filesystem is marked as in use.
func PrepareContainerFilesystem(opts *config.KanikoOptions) error {
	marker := filesystemMarker()
	if used, err := os.ReadFile(marker); err == nil && filepath.Clean("/"+string(used)) == filepath.Clean(config.RootDir) {
		switch {
		case opts.InitialFSUnpacked && !config.InRootDir():
			logrus.Warn("An earlier build left its filesystem behind, but --initial-fs-unpacked is set, so it is kept")
		default:
			logrus.Warn("An earlier build in this container left its filesystem behind; deleting it before this build")
			if err := util.InitIgnoreList(); err != nil {
				return fmt.Errorf("initializing ignore list: %w", err)
			}
			if err := deleteImageFilesystem(); err != nil {
				return fmt.Errorf("deleting the filesystem of the earlier build: %w", err)
			}
		}
	}
	if config.InRootDir() {
		if err := util.CheckRootDirEmpty(config.RootDir); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(config.KanikoDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(marker, []byte(config.RootDir), 0o600); err != nil {
		logrus.Warnf("Marking the filesystem as in use: %v", err)
	}
	return nil
}
