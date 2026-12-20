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
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"

	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/dockerfile"

	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/util"
)

type AddCommand struct {
	BaseCommand
	cmd           *instructions.AddCommand
	fileContext   util.FileContext
	snapshotFiles []string
}

// ExecuteCommand executes the ADD command
// Special stuff about ADD:
//  1. If <src> is a remote file URL:
//     - destination will have permissions of 0600
//     - If remote file has HTTP Last-Modified header, we set the mtime of the file to that timestamp
//     - If dest doesn't end with a slash, the filepath is inferred to be <dest>/<filename>
//     - With --checksum the content must match the given digest
//     - With --unpack=true a tar archive is unpacked at the dest
//  2. If <src> is a git repository URL, it is cloned and its files are added to dest
//     (the .git directory only with --keep-git-dir)
//  3. If <src> is a local tar archive:
//     - it is unpacked at the dest, as 'tar -x' would, unless --unpack=false
func (a *AddCommand) ExecuteCommand(config *v1.Config, buildArgs *dockerfile.BuildArgs) error {
	replacementEnvs := buildArgs.ReplacementEnvs(config.Env)

	chmod, useDefaultChmod, err := util.GetChmod(a.cmd.Chmod, replacementEnvs)
	if err != nil {
		return fmt.Errorf("getting permissions from chmod: %w", err)
	}
	if useDefaultChmod {
		chmod = fs.FileMode(0o600)
	}

	uid, gid, err := util.GetUserGroup(a.cmd.Chown, replacementEnvs)
	if err != nil {
		return fmt.Errorf("getting user group from chown: %w", err)
	}
	if a.cmd.Chown == "" {
		// Like Docker, added files belong to root unless --chown says
		// otherwise, whoever owns them in the build context. Local tar
		// archives keep the owners recorded in them.
		uid, gid = 0, 0
	}

	checksum, err := util.ResolveEnvironmentReplacement(a.cmd.Checksum, replacementEnvs, false)
	if err != nil {
		return fmt.Errorf("resolving checksum: %w", err)
	}

	// Git sources are handled before wildcard resolution, which would treat
	// user@host:path URLs as local paths.
	var pathSrcs []string
	for _, raw := range a.cmd.SourcePaths {
		src, err := util.ResolveEnvironmentReplacement(raw, replacementEnvs, false)
		if err != nil {
			return err
		}
		gitSrc, ok := util.ParseGitSource(src)
		if !ok {
			if checksum != "" && !util.IsSrcRemoteFileURL(src) {
				return fmt.Errorf("ADD --checksum is only supported for remote sources, not %s", src)
			}
			pathSrcs = append(pathSrcs, raw)
			continue
		}
		dest, err := util.ResolveEnvironmentReplacement(a.cmd.DestPath, replacementEnvs, true)
		if err != nil {
			return err
		}
		files, err := a.addGitSource(gitSrc, dest, config.WorkingDir, uid, gid, checksum)
		if err != nil {
			return err
		}
		a.snapshotFiles = append(a.snapshotFiles, files...)
	}

	var unresolvedSrcs []string
	if len(pathSrcs) > 0 {
		sd := a.cmd.SourcesAndDest
		sd.SourcePaths = pathSrcs
		srcs, dest, err := util.ResolveEnvAndWildcards(sd, a.fileContext, replacementEnvs)
		if err != nil {
			return err
		}

		// If any of the sources are local tar archives:
		// 	1. Unpack them to the specified destination
		// If any of the sources is a remote file URL:
		//	1. Download and copy it to the specified dest
		// Else, add to the list of unresolved sources
		for _, src := range srcs {
			fullPath := filepath.Join(a.fileContext.Root, src)
			if util.IsSrcRemoteFileURL(src) {
				files, err := a.addRemoteFile(src, dest, config.WorkingDir, replacementEnvs, uid, gid, chmod, checksum)
				if err != nil {
					return err
				}
				a.snapshotFiles = append(a.snapshotFiles, files...)
			} else if a.unpackLocal() && util.IsFileLocalTarArchive(fullPath) {
				tarDest, err := util.DestinationFilepath("", dest, config.WorkingDir)
				if err != nil {
					return fmt.Errorf("determining dest for tar: %w", err)
				}
				if tarDest, err = prepareDestination(tarDest, false); err != nil {
					return err
				}
				logrus.Infof("Unpacking local tar archive %s to %s", src, tarDest)
				extractedFiles, err := util.UnpackLocalTarArchive(fullPath, tarDest)
				if err != nil {
					return fmt.Errorf("unpacking local tar: %w", err)
				}
				logrus.Debugf("Added %v from local tar archive %s", extractedFiles, src)
				a.snapshotFiles = append(a.snapshotFiles, extractedFiles...)
			} else {
				unresolvedSrcs = append(unresolvedSrcs, src)
			}
		}
	}
	// With the remaining "normal" sources and any heredocs, create and execute a standard copy command
	if len(unresolvedSrcs) == 0 && len(a.cmd.SourceContents) == 0 {
		return nil
	}

	copyCmd := CopyCommand{
		cmd: &instructions.CopyCommand{
			SourcesAndDest: instructions.SourcesAndDest{
				SourcePaths:    unresolvedSrcs,
				SourceContents: a.cmd.SourceContents,
				DestPath:       a.cmd.DestPath,
			},
			Chown:           a.cmd.Chown,
			Chmod:           a.cmd.Chmod,
			Link:            a.cmd.Link,
			ExcludePatterns: a.cmd.ExcludePatterns,
		},
		fileContext: a.fileContext,
	}

	if err := copyCmd.ExecuteCommand(config, buildArgs); err != nil {
		return fmt.Errorf("executing copy command: %w", err)
	}
	a.snapshotFiles = append(a.snapshotFiles, copyCmd.snapshotFiles...)
	return nil
}

// unpackLocal reports whether local tar archives are unpacked, which is the
// default unless --unpack=false is given.
func (a *AddCommand) unpackLocal() bool {
	return a.cmd.Unpack == nil || *a.cmd.Unpack
}

// addRemoteFile downloads src, verifies it against checksum if one is set and,
// with --unpack=true, unpacks it when it is a tar archive.
func (a *AddCommand) addRemoteFile(src, dest, workingDir string, envs []string, uid, gid int64, chmod fs.FileMode, checksum string) ([]string, error) {
	if a.cmd.Unpack != nil && *a.cmd.Unpack {
		tmp, err := os.MkdirTemp(kConfig.KanikoDir, "add-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		archive := filepath.Join(tmp, "archive")
		logrus.Infof("Downloading remote URL %s to unpack it", src)
		if err := util.DownloadFileToDestWithChecksum(src, archive, 0, 0, 0o600, checksum); err != nil {
			return nil, fmt.Errorf("downloading remote source file: %w", err)
		}
		if util.IsFileLocalTarArchive(archive) {
			tarDest, err := util.DestinationFilepath("", dest, workingDir)
			if err != nil {
				return nil, fmt.Errorf("determining dest for tar: %w", err)
			}
			if tarDest, err = prepareDestination(tarDest, false); err != nil {
				return nil, err
			}
			logrus.Infof("Unpacking remote tar archive %s to %s", src, tarDest)
			return util.UnpackLocalTarArchive(archive, tarDest)
		}
		logrus.Warnf("ADD --unpack: %s is not a tar archive, adding it as a file", src)
	}

	urlDest, err := util.URLDestinationFilepath(src, dest, copyCwd(workingDir), envs)
	if err != nil {
		return nil, err
	}
	if urlDest, err = prepareDestination(urlDest, false); err != nil {
		return nil, err
	}
	logrus.Infof("Adding remote URL %s to %s", src, urlDest)
	if err := util.DownloadFileToDestWithChecksum(src, urlDest, uid, gid, chmod, checksum); err != nil {
		return nil, fmt.Errorf("downloading remote source file: %w", err)
	}
	return []string{urlDest}, nil
}

// addGitSource clones a git source and copies its files into dest, which is
// always treated as a directory, as BuildKit does.
func (a *AddCommand) addGitSource(src *util.GitSource, dest, workingDir string, uid, gid int64, checksum string) ([]string, error) {
	tmp, err := os.MkdirTemp(kConfig.KanikoDir, "git-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	keepGitDir := a.cmd.KeepGitDir != nil && *a.cmd.KeepGitDir
	commit, contentDir, err := fetchGitSource(src, filepath.Join(tmp, "repo"), keepGitDir)
	if err != nil {
		return nil, fmt.Errorf("adding git source: %w", err)
	}
	if checksum != "" && !strings.HasPrefix(commit, strings.TrimPrefix(checksum, "sha1:")) {
		return nil, fmt.Errorf("checksum mismatch for %s: checked out commit %s, expected %s", src.Remote, commit, checksum)
	}

	destDir := dest
	if !filepath.IsAbs(destDir) {
		destDir = filepath.Join(copyCwd(workingDir), destDir)
	}
	if destDir, err = prepareDestination(destDir, false); err != nil {
		return nil, err
	}
	logrus.Infof("Adding git source %s at commit %s to %s", src.Remote, commit, destDir)
	if err := util.MkdirAllWithPermissions(destDir, 0o755, max(uid, 0), max(gid, 0)); err != nil {
		return nil, err
	}
	files, err := util.CopyDir(contentDir+"/", destDir, util.FileContext{}, uid, gid, 0, true)
	if err != nil {
		return nil, fmt.Errorf("copying git source: %w", err)
	}
	return append([]string{destDir}, files...), nil
}

// FilesToSnapshot should return an empty array if still nil; no files were changed
func (a *AddCommand) FilesToSnapshot() []string {
	return a.snapshotFiles
}

// String returns some information about the command for the image config
func (a *AddCommand) String() string {
	return a.cmd.String()
}

func (a *AddCommand) FilesUsedFromContext(config *v1.Config, buildArgs *dockerfile.BuildArgs) ([]string, error) {
	replacementEnvs := buildArgs.ReplacementEnvs(config.Env)

	sd := a.cmd.SourcesAndDest
	sd.SourcePaths = nil
	for _, raw := range a.cmd.SourcePaths {
		src, err := util.ResolveEnvironmentReplacement(raw, replacementEnvs, false)
		if err != nil {
			return nil, err
		}
		if !util.IsGitSource(src) {
			sd.SourcePaths = append(sd.SourcePaths, raw)
		}
	}
	files := []string{}
	if len(sd.SourcePaths) == 0 {
		return files, nil
	}

	srcs, _, err := util.ResolveEnvAndWildcards(sd, a.fileContext, replacementEnvs)
	if err != nil {
		return nil, err
	}

	for _, src := range srcs {
		if util.IsSrcRemoteFileURL(src) {
			continue
		}
		if util.IsFileLocalTarArchive(src) {
			continue
		}
		fullPath := filepath.Join(a.fileContext.Root, src)
		files = append(files, fullPath)
	}

	logrus.Infof("Using files from context: %v", files)
	return files, nil
}

func (a *AddCommand) ExtraCacheKeys(replacementEnvs []string) ([]string, error) {
	return copyExtraCacheKeys(a.cmd.SourcesAndDest, replacementEnvs)
}

func (a *AddCommand) MetadataOnly() bool {
	return false
}

func (a *AddCommand) RequiresUnpackedFS() bool {
	return true
}

// for testing
var fetchGitSource = util.FetchGitSource
