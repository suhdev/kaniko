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
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/sirupsen/logrus"

	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

// heredocScriptDir is where scripts of RUN heredocs starting with a shebang are
// written. It lives under the kaniko directory, which is never snapshotted.
// With --root-dir the command runs chrooted into the root directory, so the
// script is written there, and removed before the snapshot.
var heredocScriptDir = func() string {
	if kConfig.InRootDir() {
		return kConfig.RootDir
	}
	return kConfig.KanikoDir
}

// shellScript returns the string a shell-form RUN passes to the shell. Heredocs
// are handled like BuildKit does it:
//
//   - RUN <<EOF with a single heredoc runs the heredoc content as the script, or,
//     if the content starts with "#!", writes it to an executable file and runs that
//     file, so the shebang picks the interpreter.
//   - Any other use, such as RUN python3 <<EOF or several heredocs, is passed to
//     the shell together with the heredoc bodies, and the shell resolves them.
//
// The returned cleanup function removes any file that was written.
func shellScript(cmdRun *instructions.RunCommand) (string, func(), error) {
	noop := func() {}
	if len(cmdRun.Files) == 0 {
		return strings.Join(cmdRun.CmdLine, " "), noop, nil
	}
	if len(cmdRun.CmdLine) != 1 {
		return "", noop, fmt.Errorf("parsing produced an invalid run command: %v", cmdRun.CmdLine)
	}

	heredoc := parser.MustParseHeredoc(cmdRun.CmdLine[0])
	if heredoc == nil {
		// Several heredocs, or a heredoc fed to a command: let the shell handle it.
		full := cmdRun.CmdLine[0]
		for _, file := range cmdRun.Files {
			full += "\n" + file.Data + file.Name
		}
		return full, noop, nil
	}

	file := cmdRun.Files[0]
	data := file.Data
	if file.Chomp {
		data = parser.ChompHeredocContent(data)
	}
	if !strings.HasPrefix(file.Data, "#!") {
		return data, noop, nil
	}

	dir, err := os.MkdirTemp(heredocScriptDir(), "heredoc-")
	if err != nil {
		return "", noop, fmt.Errorf("creating directory for heredoc script: %w", err)
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			logrus.Warnf("Removing heredoc script %s: %v", dir, err)
		}
	}
	// The command may run as a non-root USER, so the script must be readable by everyone.
	if err := os.Chmod(dir, 0o755); err != nil {
		cleanup()
		return "", noop, err
	}
	script := filepath.Join(dir, filepath.Base(file.Name))
	if err := os.WriteFile(script, []byte(data), 0o755); err != nil {
		cleanup()
		return "", noop, fmt.Errorf("writing heredoc script: %w", err)
	}
	if err := os.Chmod(script, 0o755); err != nil { // not subject to the umask
		cleanup()
		return "", noop, err
	}
	return util.ContainerPath(script), cleanup, nil
}

// heredocCacheKeys returns the heredoc bodies of a RUN, which the cache key must
// include because the instruction text only holds the heredoc markers.
func heredocCacheKeys(cmdRun *instructions.RunCommand) []string {
	var keys []string
	for _, f := range cmdRun.Files {
		keys = append(keys, fmt.Sprintf("|heredoc %s chomp=%t", f.Name, f.Chomp), f.Data)
	}
	return keys
}
