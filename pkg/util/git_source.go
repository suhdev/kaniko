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

package util

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/sirupsen/logrus"
)

// GitSource is a git repository used as an ADD source, in BuildKit's syntax:
//
//	ADD https://github.com/org/repo.git#<branch|tag|commit>[:<subdir>] /dest
//	ADD git@github.com:org/repo.git#<ref> /dest
type GitSource struct {
	// Remote is the URL to clone, without the fragment.
	Remote string
	// Ref is a branch, tag, full reference name or commit hash. Empty means the default branch.
	Ref string
	// Subdir is the directory inside the repository to add. Empty means the whole repository.
	Subdir string
}

// scpLikeGitURL matches git@host:path, which net/url cannot parse.
var scpLikeGitURL = regexp.MustCompile(`^[A-Za-z0-9_.-]+@[A-Za-z0-9.-]+:[^/].*$`)

var hexHash = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// ParseGitSource parses src as a git source. It follows BuildKit's rules: http(s)
// URLs are git sources only when their path ends in .git, while git://, ssh:// and
// user@host:path URLs always are.
func ParseGitSource(src string) (*GitSource, bool) {
	remote, fragment, _ := strings.Cut(src, "#")
	switch {
	case scpLikeGitURL.MatchString(remote):
	default:
		u, err := url.Parse(remote)
		if err != nil || u.Host == "" {
			return nil, false
		}
		switch u.Scheme {
		case "git", "ssh", "git+ssh":
		case "http", "https":
			if !strings.HasSuffix(u.Path, ".git") {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	ref, subdir, _ := strings.Cut(fragment, ":")
	return &GitSource{Remote: remote, Ref: ref, Subdir: subdir}, true
}

// IsGitSource returns true if src is a git repository URL that ADD clones.
func IsGitSource(src string) bool {
	_, ok := ParseGitSource(src)
	return ok
}

func gitAuth(remote string) transport.AuthMethod {
	if !strings.HasPrefix(remote, "http://") && !strings.HasPrefix(remote, "https://") {
		// ssh and git URLs use go-git's defaults (the SSH agent for ssh).
		return nil
	}
	username := os.Getenv("GIT_USERNAME")
	password := os.Getenv("GIT_PASSWORD")
	if token := os.Getenv("GIT_TOKEN"); token != "" {
		username, password = token, ""
	}
	if username == "" && password == "" {
		return nil
	}
	return &githttp.BasicAuth{Username: username, Password: password}
}

// resolveGitRef turns a branch or tag name into a full reference name using the remote's refs.
func resolveGitRef(remote, ref string, auth transport.AuthMethod) (plumbing.ReferenceName, error) {
	if strings.HasPrefix(ref, "refs/") {
		return plumbing.ReferenceName(ref), nil
	}
	r := git.NewRemote(memory.NewStorage(), &gitconfig.RemoteConfig{Name: "origin", URLs: []string{remote}})
	refs, err := r.List(&git.ListOptions{Auth: auth})
	if err != nil {
		return "", fmt.Errorf("listing refs of %s: %w", remote, err)
	}
	for _, candidate := range []plumbing.ReferenceName{plumbing.NewBranchReferenceName(ref), plumbing.NewTagReferenceName(ref)} {
		for _, r := range refs {
			if r.Name() == candidate {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("%s has no branch or tag named %q", remote, ref)
}

// FetchGitSource clones the repository into dir and checks out the requested ref.
// The .git directory is removed unless keepGitDir is set. It returns the checked
// out commit hash and the directory holding the requested subdirectory.
func FetchGitSource(src *GitSource, dir string, keepGitDir bool) (string, string, error) {
	auth := gitAuth(src.Remote)
	opts := &git.CloneOptions{URL: src.Remote, Auth: auth}

	isHash := hexHash.MatchString(src.Ref)
	switch {
	case src.Ref == "":
		opts.Depth = 1
		opts.SingleBranch = true
	case isHash:
		// A commit can only be checked out from a full clone.
	default:
		name, err := resolveGitRef(src.Remote, src.Ref, auth)
		if err != nil {
			return "", "", err
		}
		opts.ReferenceName = name
		opts.SingleBranch = true
		opts.Depth = 1
	}

	logrus.Infof("Cloning git source %s (ref %q)", src.Remote, src.Ref)
	repo, err := git.PlainClone(dir, false, opts)
	if err != nil {
		return "", "", fmt.Errorf("cloning %s: %w", src.Remote, err)
	}

	if isHash {
		hash, err := repo.ResolveRevision(plumbing.Revision(src.Ref))
		if err != nil {
			return "", "", fmt.Errorf("resolving commit %s in %s: %w", src.Ref, src.Remote, err)
		}
		wt, err := repo.Worktree()
		if err != nil {
			return "", "", err
		}
		if err := wt.Checkout(&git.CheckoutOptions{Hash: *hash, Force: true}); err != nil {
			return "", "", fmt.Errorf("checking out %s: %w", src.Ref, err)
		}
	}

	head, err := repo.Head()
	if err != nil {
		return "", "", fmt.Errorf("reading HEAD of %s: %w", src.Remote, err)
	}

	if !keepGitDir {
		if err := os.RemoveAll(filepath.Join(dir, git.GitDirName)); err != nil {
			return "", "", err
		}
	}

	contentDir := dir
	if src.Subdir != "" {
		clean := path.Clean("/" + src.Subdir)
		contentDir = filepath.Join(dir, filepath.FromSlash(clean))
		fi, err := os.Stat(contentDir)
		if err != nil {
			return "", "", fmt.Errorf("subdirectory %q of %s: %w", src.Subdir, src.Remote, err)
		}
		if !fi.IsDir() {
			return "", "", errors.New("git source subdirectory " + src.Subdir + " is not a directory")
		}
	}
	return head.Hash().String(), contentDir, nil
}
