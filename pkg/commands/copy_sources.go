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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
	"github.com/sirupsen/logrus"

	kConfig "github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/util"
)

// copyOptions are the resolved flags of a COPY or ADD.
type copyOptions struct {
	uid, gid        int64
	chmod           fs.FileMode
	useDefaultChmod bool
	cwd             string
	// link is COPY --link: the destination's existing symlinks are not followed.
	link bool
	// parents is COPY --parents: the source's path below the context root, or
	// below a "/./" pivot in the source, is kept under the destination.
	parents bool
	// excludes are --exclude patterns, relative to each source.
	excludes []string
}

// pivotSeparator marks where COPY --parents stops keeping the source path, as in
// COPY --parents ./src/./pkg/*.go /dst/ which creates /dst/pkg/<file>.go.
const pivotSeparator = "/./"

// copySources copies the path sources of a COPY or ADD and returns the files it created.
func copySources(sd instructions.SourcesAndDest, fileContext util.FileContext, envs []string, opts copyOptions) ([]string, error) {
	// sources from the Copy command are resolved with wildcards {*?[}
	srcs, dest, err := util.ResolveEnvAndWildcards(sd, fileContext, envs)
	if err != nil {
		return nil, fmt.Errorf("resolving src: %w", err)
	}

	type source struct {
		path string
		// keep is the part of path that --parents recreates under dest.
		keep string
	}
	var sources []source
	if opts.parents {
		for _, raw := range sd.SourcePaths {
			pivoted, err := parentsSources(raw, fileContext, envs)
			if err != nil {
				return nil, err
			}
			for _, p := range pivoted {
				sources = append(sources, source{path: p[0], keep: p[1]})
			}
		}
	} else {
		for _, src := range srcs {
			sources = append(sources, source{path: src})
		}
	}

	var copied []string
	for _, src := range sources {
		fullPath := filepath.Join(fileContext.Root, src.path)
		ctx := withExcludes(fileContext, src.path, fullPath, opts.excludes)

		fi, err := os.Lstat(fullPath)
		if err != nil {
			return nil, fmt.Errorf("could not copy source: %w", err)
		}
		if fi.IsDir() && !strings.HasSuffix(fullPath, string(os.PathSeparator)) {
			fullPath += "/"
		}

		var destPath string
		if opts.parents {
			destDir := dest
			if !filepath.IsAbs(destDir) {
				destDir = filepath.Join(opts.cwd, destDir)
			}
			destPath = filepath.Join(destDir, src.keep)
		} else {
			destPath, err = util.DestinationFilepath(fullPath, dest, opts.cwd)
			if err != nil {
				return nil, fmt.Errorf("find destination path: %w", err)
			}
		}

		destPath, err = prepareDestination(destPath, opts.link)
		if err != nil {
			return nil, err
		}

		switch {
		case fi.IsDir():
			copiedFiles, err := util.CopyDir(fullPath, destPath, ctx, opts.uid, opts.gid, opts.chmod, opts.useDefaultChmod)
			if err != nil {
				return nil, fmt.Errorf("copying dir: %w", err)
			}
			copied = append(copied, copiedFiles...)
		case util.IsSymlink(fi):
			// If file is a symlink, we want to copy the target file to destPath
			exclude, err := util.CopySymlink(fullPath, destPath, ctx)
			if err != nil {
				return nil, fmt.Errorf("copying symlink: %w", err)
			}
			if !exclude {
				copied = append(copied, destPath)
			}
		default:
			exclude, err := util.CopyFile(fullPath, destPath, ctx, opts.uid, opts.gid, opts.chmod, opts.useDefaultChmod)
			if err != nil {
				return nil, fmt.Errorf("copying file: %w", err)
			}
			if !exclude {
				copied = append(copied, destPath)
			}
		}
	}
	return copied, nil
}

// parentsSources resolves one COPY --parents source to pairs of (source path,
// path to recreate under the destination).
func parentsSources(raw string, fileContext util.FileContext, envs []string) ([][2]string, error) {
	expanded, err := util.ResolveEnvironmentReplacement(raw, envs, false)
	if err != nil {
		return nil, fmt.Errorf("resolving src: %w", err)
	}
	pivot := ""
	if i := strings.LastIndex(expanded, pivotSeparator); i >= 0 {
		pivot = filepath.Clean(expanded[:i])
	}
	pattern := filepath.Clean(expanded)
	matches, err := util.ResolveSources([]string{pattern}, fileContext.Root)
	if err != nil {
		return nil, fmt.Errorf("resolving src: %w", err)
	}
	var out [][2]string
	for _, m := range matches {
		keep := filepath.Clean(m)
		if pivot != "" {
			keep, err = filepath.Rel(pivot, keep)
			if err != nil || keep == ".." || strings.HasPrefix(keep, "../") {
				return nil, fmt.Errorf("source %s is outside of its --parents pivot %s", m, pivot)
			}
		}
		keep = strings.TrimPrefix(keep, "/")
		out = append(out, [2]string{m, keep})
	}
	return out, nil
}

// withExcludes returns fileContext with the --exclude patterns added. The patterns
// are relative to the copied directory, or for a file source to its directory,
// while the context's own patterns (from .dockerignore) are relative to its root.
func withExcludes(fileContext util.FileContext, src, fullPath string, excludes []string) util.FileContext {
	if len(excludes) == 0 {
		return fileContext
	}
	base := filepath.Clean(src)
	if fi, err := os.Stat(fullPath); err != nil || !fi.IsDir() {
		base = filepath.Dir(base)
	}
	if filepath.IsAbs(base) {
		if rel, err := filepath.Rel(fileContext.Root, base); err == nil {
			base = rel
		}
	}
	ctx := util.FileContext{
		Root:          fileContext.Root,
		ExcludedFiles: slices.Clone(fileContext.ExcludedFiles),
	}
	for _, pattern := range excludes {
		negate := strings.HasPrefix(pattern, "!")
		pattern = strings.TrimPrefix(pattern, "!")
		joined := filepath.Join(base, pattern)
		if negate {
			joined = "!" + joined
		}
		ctx.ExcludedFiles = append(ctx.ExcludedFiles, joined)
	}
	return ctx
}

// prepareDestination returns the path on disk to write a copied file or
// directory to, for the destination destPath in the image.
//
// Without --link a symlinked destination directory is followed, as the classic
// builder does. With --link the layer must not depend on the content below it,
// so, like BuildKit merging the linked layer over its base, a symlink in the
// destination path is replaced by a real directory.
//
// It refuses destinations inside the kaniko directory, so that a build can
// never overwrite kaniko's executor, credential helpers or certificates.
func prepareDestination(destPath string, link bool) (string, error) {
	if !filepath.IsAbs(destPath) {
		return "", errors.New("dest path must be abs")
	}
	var dest string
	var err error
	switch {
	case link:
		dest, err = replaceDestinationSymlinks(destPath)
	case kConfig.InRootDir():
		dest, err = util.ImagePath(destPath)
	default:
		dest, err = resolveIfSymlink(destPath)
	}
	if err != nil {
		return "", fmt.Errorf("resolving dest symlink: %w", err)
	}
	if err := util.CheckDestination(dest); err != nil {
		return "", err
	}
	return dest, nil
}

// replaceDestinationSymlinks replaces every symlink in destPath by a directory,
// for COPY --link, and returns the path of destPath on disk.
func replaceDestinationSymlinks(destPath string) (string, error) {
	trailing := strings.HasSuffix(destPath, "/")
	clean := filepath.Clean(destPath)
	root := filepath.Clean(kConfig.RootDir)
	current := root
	for _, part := range strings.Split(strings.TrimPrefix(clean, "/"), "/") {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		fi, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("failed to lstat: %w", err)
		}
		if !util.IsSymlink(fi) {
			continue
		}
		logrus.Debugf("COPY --link: replacing symlink %s instead of following it", current)
		if err := os.Remove(current); err != nil {
			return "", err
		}
		if current == filepath.Join(root, clean) && !trailing {
			// The destination itself: the copy creates it.
			break
		}
		if err := os.Mkdir(current, 0o755); err != nil {
			return "", err
		}
	}
	dest := filepath.Join(root, clean)
	if trailing && dest != "/" {
		dest += "/"
	}
	return dest, nil
}

// copyHeredocs creates the files of COPY <<EOF heredoc sources.
func copyHeredocs(sd instructions.SourcesAndDest, envs []string, opts copyOptions) ([]string, error) {
	dest, err := util.ResolveEnvironmentReplacement(sd.DestPath, envs, true)
	if err != nil {
		return nil, fmt.Errorf("resolving dest: %w", err)
	}
	if !filepath.IsAbs(dest) {
		trailing := strings.HasSuffix(dest, "/") || dest == "."
		dest = filepath.Join(opts.cwd, dest)
		if trailing {
			dest += "/"
		}
	}
	if len(sd.SourcePaths)+len(sd.SourceContents) > 1 && !util.IsImageDestDir(dest) {
		return nil, errors.New("when specifying multiple sources in a COPY command, destination must be a directory and end in '/'")
	}

	contents, err := expandHeredocs(sd.SourceContents, envs)
	if err != nil {
		return nil, err
	}

	uid, gid := opts.uid, opts.gid
	if uid < 0 {
		uid = 0
	}
	if gid < 0 {
		gid = 0
	}
	mode := opts.chmod
	if opts.useDefaultChmod {
		mode = 0o644
	}

	var created []string
	for _, content := range contents {
		destPath, err := util.DestinationFilepath(content.Path, dest, opts.cwd)
		if err != nil {
			return nil, fmt.Errorf("find destination path: %w", err)
		}
		destPath, err = prepareDestination(destPath, opts.link)
		if err != nil {
			return nil, err
		}
		logrus.Debugf("Creating %s from heredoc %s", destPath, content.Path)
		if err := util.CreateFile(destPath, strings.NewReader(content.Data), mode, uint32(uid), uint32(gid)); err != nil {
			return nil, fmt.Errorf("creating file from heredoc: %w", err)
		}
		created = append(created, destPath)
	}
	return created, nil
}

// expandHeredocs expands variables in heredocs whose delimiter is not quoted,
// as BuildKit does: quotes are kept as written and only $VAR and ${VAR} forms
// are replaced.
func expandHeredocs(contents []instructions.SourceContent, envs []string) ([]instructions.SourceContent, error) {
	out := make([]instructions.SourceContent, len(contents))
	copy(out, contents)
	lex := shell.NewLex(parser.DefaultEscapeToken)
	lex.SkipProcessQuotes = true
	for i, c := range out {
		if !c.Expand {
			continue
		}
		data, _, err := lex.ProcessWord(c.Data, shell.EnvsFromSlice(envs))
		if err != nil {
			return nil, fmt.Errorf("expanding heredoc %s: %w", c.Path, err)
		}
		out[i].Data = data
	}
	return out, nil
}

// copyExtraCacheKeys returns the expanded heredoc bodies of a COPY or ADD, which
// the cache key must include because the instruction text only holds the markers.
func copyExtraCacheKeys(sd instructions.SourcesAndDest, envs []string) ([]string, error) {
	contents, err := expandHeredocs(sd.SourceContents, envs)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, c := range contents {
		keys = append(keys, "|heredoc "+c.Path, c.Data)
	}
	return keys, nil
}

// copyCwd returns the directory relative destinations are resolved against.
func copyCwd(workingDir string) string {
	if workingDir == "" {
		return "/"
	}
	return workingDir
}
