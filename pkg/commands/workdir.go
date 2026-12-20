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

package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/suhdev/kaniko/pkg/dockerfile"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/util"
)

type WorkdirCommand struct {
	BaseCommand
	cmd           *instructions.WorkdirCommand
	snapshotFiles []string
}

// For testing
var mkdirAllWithPermissions = util.MkdirAllWithPermissions

// WorkingDir returns the working directory that the command sets, without
// creating it.
func (w *WorkdirCommand) WorkingDir(config *v1.Config, buildArgs *dockerfile.BuildArgs) (string, error) {
	replacementEnvs := buildArgs.ReplacementEnvs(config.Env)
	resolvedWorkingDir, err := util.ResolveEnvironmentReplacement(w.cmd.Path, replacementEnvs, true)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(resolvedWorkingDir) {
		return resolvedWorkingDir, nil
	}
	if config.WorkingDir != "" {
		return filepath.Join(config.WorkingDir, resolvedWorkingDir), nil
	}
	return filepath.Join("/", resolvedWorkingDir), nil
}

func (w *WorkdirCommand) ExecuteCommand(config *v1.Config, buildArgs *dockerfile.BuildArgs) error {
	logrus.Info("Cmd: workdir")
	replacementEnvs := buildArgs.ReplacementEnvs(config.Env)
	workingDir, err := w.WorkingDir(config, buildArgs)
	if err != nil {
		return err
	}
	config.WorkingDir = workingDir
	logrus.Infof("Changed working directory to %s", config.WorkingDir)

	// Only create and snapshot the dir if it didn't exist already
	w.snapshotFiles = []string{}
	hostDir, err := util.ImagePath(config.WorkingDir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(hostDir); os.IsNotExist(err) {
		uid, gid := int64(-1), int64(-1)

		if config.User != "" {
			logrus.Debugf("Fetching uid and gid for USER '%s'", config.User)
			uid, gid, err = util.GetUserGroup(config.User, replacementEnvs)
			if err != nil {
				return fmt.Errorf("identifying uid and gid for user %s: %w", config.User, err)
			}
		}

		logrus.Infof("Creating directory %s with uid %d and gid %d", config.WorkingDir, uid, gid)
		w.snapshotFiles = append(w.snapshotFiles, hostDir)
		if err := mkdirAllWithPermissions(hostDir, 0755, uid, gid); err != nil {
			return fmt.Errorf("creating workdir %s: %w", config.WorkingDir, err)
		}
	}
	return nil
}

// FilesToSnapshot returns the workingdir, which should have been created if it didn't already exist
func (w *WorkdirCommand) FilesToSnapshot() []string {
	return w.snapshotFiles
}

// String returns some information about the command for the image config history
func (w *WorkdirCommand) String() string {
	return w.cmd.String()
}

func (w *WorkdirCommand) MetadataOnly() bool {
	return false
}
