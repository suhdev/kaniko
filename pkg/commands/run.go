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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/sirupsen/logrus"
	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/constants"
	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/rootdir"
	"github.com/suhdev/kaniko/pkg/util"
)

type RunCommand struct {
	BaseCommand
	cmd         *instructions.RunCommand
	fileContext util.FileContext
	shdCache    bool
}

// for testing
var (
	userLookup = util.LookupUser
)

func (r *RunCommand) IsArgsEnvsRequiredInCache() bool {
	return true
}

func (r *RunCommand) ExecuteCommand(config *v1.Config, buildArgs *dockerfile.BuildArgs) error {
	return runCommandInExec(config, buildArgs, r.cmd, r.fileContext)
}

func runCommandInExec(config *v1.Config, buildArgs *dockerfile.BuildArgs, cmdRun *instructions.RunCommand, fileContext util.FileContext) (err error) {
	mounts, err := runMounts(config, buildArgs, cmdRun, fileContext)
	if err != nil {
		return err
	}
	if mounts != nil {
		defer func() {
			if cerr := mounts.Close(); cerr != nil && err == nil {
				err = fmt.Errorf("removing RUN mounts: %w", cerr)
			}
		}()
	}

	var newCommand []string
	if cmdRun.PrependShell {
		// This is the default shell on Linux
		var shell []string
		if len(config.Shell) > 0 {
			shell = config.Shell
		} else {
			shell = append(shell, "/bin/sh", "-c")
		}

		script, cleanup, err := shellScript(cmdRun)
		if err != nil {
			return err
		}
		defer cleanup()
		newCommand = append(shell, script)
	} else {
		if len(cmdRun.Files) > 0 {
			return fmt.Errorf("heredocs are only supported in the shell form of RUN: %s", cmdRun.String())
		}
		newCommand = cmdRun.CmdLine
		// Find and set absolute path of executable by setting PATH temporary
		replacementEnvs := buildArgs.ReplacementEnvs(config.Env)
		for _, v := range replacementEnvs {
			entry := strings.SplitN(v, "=", 2)
			if entry[0] != "PATH" {
				continue
			}
			if kConfig.InRootDir() {
				if path, err := lookPathInRoot(newCommand[0], entry[1]); err == nil {
					newCommand[0] = path
				}
				continue
			}
			oldPath := os.Getenv("PATH")
			defer os.Setenv("PATH", oldPath)
			os.Setenv("PATH", entry[1])
			path, err := exec.LookPath(newCommand[0])
			if err == nil {
				newCommand[0] = path
			}
		}
	}

	logrus.Infof("Cmd: %s", newCommand[0])
	logrus.Infof("Args: %s", newCommand[1:])

	cmd := exec.Command(newCommand[0], newCommand[1:]...)

	cmd.Dir = setWorkDirIfExists(config.WorkingDir)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	replacementEnvs := buildArgs.ReplacementEnvs(config.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if kConfig.InRootDir() {
		// The command runs in the image being built, which is in the root
		// directory, not in kaniko's own root.
		cmd.SysProcAttr.Chroot = kConfig.RootDir
		leave, enterErr := rootdir.Enter(kConfig.RootDir)
		if enterErr != nil {
			return enterErr
		}
		defer func() {
			if lerr := leave(); lerr != nil && err == nil {
				err = lerr
			}
		}()
	}

	u := config.User
	userAndGroup := strings.Split(u, ":")
	userStr, err := util.ResolveEnvironmentReplacement(userAndGroup[0], replacementEnvs, false)
	if err != nil {
		return fmt.Errorf("resolving user %s: %w", userAndGroup[0], err)
	}

	// If specified, run the command as a specific user
	if userStr != "" {
		cmd.SysProcAttr.Credential, err = util.SyscallCredentials(userStr)
		if err != nil {
			return fmt.Errorf("credentials: %w", err)
		}
	}

	env, err := addDefaultHOME(userStr, replacementEnvs)
	if err != nil {
		return fmt.Errorf("adding default HOME variable: %w", err)
	}
	if mounts != nil {
		// These can hold secrets: never log them.
		env = append(env, mounts.Env()...)
	}

	cmd.Env = env

	logrus.Infof("Running: %s", cmd.Args)
	if err := startCommand(cmd, runNetworkMode(cmdRun)); err != nil {
		return err
	}

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		return fmt.Errorf("getting group id for process: %w", err)
	}
	waitErr := cmd.Wait()
	// Kill any process the command left behind, also when it failed, so that
	// nothing still uses the mounts when they are removed.
	// It's not an error if there are no grandchildren.
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	if waitErr != nil {
		return fmt.Errorf("waiting for process to exit: %w", waitErr)
	}
	return nil
}

// addDefaultHOME adds the default value for HOME if it isn't already set
func addDefaultHOME(u string, envs []string) ([]string, error) {
	for _, env := range envs {
		split := strings.SplitN(env, "=", 2)
		if split[0] == constants.HOME {
			return envs, nil
		}
	}

	// If user isn't set, set default value of HOME
	if u == "" || u == constants.RootUser {
		return append(envs, fmt.Sprintf("%s=%s", constants.HOME, constants.DefaultHOMEValue)), nil
	}

	// If user is set to username, set value of HOME to /home/${user}
	// Otherwise the user is set to uid and HOME is /
	userObj, err := userLookup(u)
	if err != nil {
		return nil, fmt.Errorf("lookup user %v: %w", u, err)
	}

	return append(envs, fmt.Sprintf("%s=%s", constants.HOME, userObj.HomeDir)), nil
}

// String returns some information about the command for the image config
func (r *RunCommand) String() string {
	return r.cmd.String()
}

func (r *RunCommand) FilesToSnapshot() []string {
	return nil
}

func (r *RunCommand) ProvidesFilesToSnapshot() bool {
	return false
}

// CacheCommand returns true since this command should be cached
func (r *RunCommand) CacheCommand(img v1.Image) DockerCommand {

	return &CachingRunCommand{
		img:         img,
		cmd:         r.cmd,
		fileContext: r.fileContext,
		extractFn:   util.ExtractFile,
	}
}

func (r *RunCommand) MetadataOnly() bool {
	return false
}

func (r *RunCommand) RequiresUnpackedFS() bool {
	return true
}

func (r *RunCommand) ShouldCacheOutput() bool {
	return r.shdCache
}

type CachingRunCommand struct {
	BaseCommand
	caching
	img            v1.Image
	extractedFiles []string
	cmd            *instructions.RunCommand
	fileContext    util.FileContext
	extractFn      util.ExtractFunction
}

func (cr *CachingRunCommand) IsArgsEnvsRequiredInCache() bool {
	return true
}

func (cr *CachingRunCommand) ExecuteCommand(config *v1.Config, buildArgs *dockerfile.BuildArgs) error {
	logrus.Infof("Found cached layer, extracting to filesystem")
	var err error

	if cr.img == nil {
		return fmt.Errorf("command image is nil %v", cr.String())
	}

	layers, err := cr.img.Layers()
	if err != nil {
		return fmt.Errorf("retrieving image layers: %w", err)
	}

	if len(layers) != 1 {
		return fmt.Errorf("expected %d layers but got %d", 1, len(layers))
	}

	cr.layer = unwrapLayer(layers[0])

	cr.extractedFiles, err = util.GetFSFromLayers(
		kConfig.RootDir,
		layers,
		util.ExtractFunc(cr.extractFn),
		util.IncludeWhiteout(),
	)
	if err != nil {
		return fmt.Errorf("extracting fs from image: %w", err)
	}

	return nil
}

func (cr *CachingRunCommand) FilesToSnapshot() []string {
	f := cr.extractedFiles
	logrus.Debugf("%d files extracted by caching run command", len(f))
	logrus.Tracef("Extracted files: %s", f)

	return f
}

func (cr *CachingRunCommand) String() string {
	if cr.cmd == nil {
		return "nil command"
	}
	return cr.cmd.String()
}

func (cr *CachingRunCommand) MetadataOnly() bool {
	return false
}

// todo: this should create the workdir if it doesn't exist, atleast this is what docker does
func setWorkDirIfExists(workdir string) string {
	if workdir == "" {
		return ""
	}
	hostDir, err := util.ImagePath(workdir)
	if err != nil {
		return ""
	}
	if _, err := os.Lstat(hostDir); err == nil {
		return workdir
	}
	if kConfig.InRootDir() {
		// The chroot starts in /, which is what Docker uses as well
		// when the working directory is missing.
		return "/"
	}
	return ""
}

// lookPathInRoot finds the executable name in the directories of path, as
// exec.LookPath does, but in the image in the root directory. It returns the
// path the command has inside the image.
func lookPathInRoot(name, path string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		if !filepath.IsAbs(p) {
			continue
		}
		hostPath, err := util.ImagePath(p)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(hostPath); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

func (r *RunCommand) ExtraCacheKeys(envs []string) ([]string, error) {
	return runCacheKeys(r.cmd, envs)
}

func (cr *CachingRunCommand) ExtraCacheKeys(envs []string) ([]string, error) {
	return runCacheKeys(cr.cmd, envs)
}

func (r *RunCommand) FilesUsedFromContext(config *v1.Config, buildArgs *dockerfile.BuildArgs) ([]string, error) {
	return runMountContextFiles(config, buildArgs, r.cmd, r.fileContext)
}

func (cr *CachingRunCommand) FilesUsedFromContext(config *v1.Config, buildArgs *dockerfile.BuildArgs) ([]string, error) {
	return runMountContextFiles(config, buildArgs, cr.cmd, cr.fileContext)
}
