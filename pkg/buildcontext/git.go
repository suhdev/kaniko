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

package buildcontext

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	securejoin "github.com/cyphar/filepath-securejoin"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/sirupsen/logrus"
	"golang.org/x/crypto/ssh"

	kConfig "github.com/suhdev/kaniko/pkg/config"
)

const (
	gitPullMethodEnvKey = "GIT_PULL_METHOD"
	gitPullMethodHTTPS  = "https"
	gitPullMethodHTTP   = "http"
	gitPullMethodSSH    = "ssh"

	gitAuthUsernameEnvKey  = "GIT_USERNAME"
	gitAuthPasswordEnvKey  = "GIT_PASSWORD"
	gitAuthTokenEnvKey     = "GIT_TOKEN"
	gitAuthTokenFileEnvKey = "GIT_TOKEN_FILE"

	gitSSHKeyEnvKey             = "GIT_SSH_KEY"
	gitSSHKeyPassphraseEnvKey   = "GIT_SSH_KEY_PASSPHRASE"
	gitSSHKnownHostsEnvKey      = "GIT_SSH_KNOWN_HOSTS"
	gitSSHInsecureHostKeyEnvKey = "GIT_SSH_INSECURE_IGNORE_HOST_KEY"
)

var (
	supportedGitPullMethods = map[string]bool{gitPullMethodHTTPS: true, gitPullMethodHTTP: true, gitPullMethodSSH: true}
)

// Git unifies calls to download and unpack the build context.
type Git struct {
	context string
	opts    BuildOptions
}

// gitSource is a parsed git:// context:
// git://host/repo[#ref-or-commit[#commit]][:subdir], where the :subdir
// suffix of the last fragment follows Docker's git URL syntax.
type gitSource struct {
	repo   string
	ref    string
	commit string
	subdir string
}

func parseGitContext(context string) gitSource {
	var src gitSource
	parts := strings.Split(context, "#")
	if len(parts) > 1 {
		last := len(parts) - 1
		if before, subdir, ok := strings.Cut(parts[last], ":"); ok {
			parts[last], src.subdir = before, subdir
		}
	}
	src.repo = parts[0]
	if len(parts) > 1 {
		src.ref = parts[1]
	}
	if len(parts) > 2 {
		src.commit = parts[2]
	}
	return src
}

// gitURL builds the clone URL for the repository part of the context.
func gitURL(repo, method string) string {
	if method == gitPullMethodSSH {
		// Accept scp-like user@host:path as well as host/path.
		hostPart, rest, _ := strings.Cut(repo, "/")
		if h, p, ok := strings.Cut(hostPart, ":"); ok {
			if _, err := strconv.Atoi(firstSegment(p)); err != nil {
				repo = h + "/" + p
				if rest != "" {
					repo += "/" + rest
				}
			}
		}
		if !strings.Contains(strings.SplitN(repo, "/", 2)[0], "@") {
			repo = gitssh.DefaultUsername + "@" + repo
		}
	}
	return method + "://" + repo
}

func firstSegment(s string) string {
	seg, _, _ := strings.Cut(s, "/")
	return seg
}

// UnpackTarFromBuildContext will provide the directory where Git Repository is Cloned
func (g *Git) UnpackTarFromBuildContext() (string, error) {
	directory := kConfig.BuildContextDir
	src := parseGitContext(g.context)
	url := gitURL(src.repo, getGitPullMethod())
	auth, err := g.auth(url)
	if err != nil {
		return directory, err
	}

	depth := g.opts.GitDepth
	if depth > 0 && (plumbing.IsHash(src.ref) || src.commit != "") {
		logrus.Infof("Ignoring git depth %d: checking out a commit needs its history", depth)
		depth = 0
	}
	options := git.CloneOptions{
		URL:               url,
		Auth:              auth,
		Progress:          os.Stdout,
		SingleBranch:      g.opts.GitSingleBranch || depth > 0,
		Depth:             depth,
		RecurseSubmodules: getRecurseSubmodules(g.opts.GitRecurseSubmodules),
		ShallowSubmodules: depth > 0,
		InsecureSkipTLS:   g.opts.InsecureSkipTLS,
	}
	var fetchRef string
	var checkoutRef string
	if src.ref != "" {
		if plumbing.IsHash(src.ref) || !strings.HasPrefix(src.ref, "refs/pull/") {
			// Handle any non-branch refs separately. First, clone the repo HEAD, and
			// then fetch and check out the fetchRef.
			fetchRef = src.ref
			if plumbing.IsHash(src.ref) {
				checkoutRef = fetchRef
			} else {
				// The ReferenceName still needs to be present in the options passed
				// to the clone operation for non-hash references of private repositories.
				options.ReferenceName = plumbing.ReferenceName(fetchRef)
			}
		} else {
			// Branches will be cloned directly.
			options.ReferenceName = plumbing.ReferenceName(src.ref)
		}
	}

	if branch := g.opts.GitBranch; branch != "" {
		ref, err := getGitReferenceName(directory, url, branch, auth, g.opts.InsecureSkipTLS)
		if err != nil {
			return directory, err
		}
		options.ReferenceName = ref
	}

	logrus.Debugf("Getting source from reference %s", options.ReferenceName)
	r, err := git.PlainClone(directory, false, &options)
	if err != nil {
		return directory, fmt.Errorf("cloning %s: %w", url, err)
	}

	if fetchRef != "" {
		err = r.Fetch(&git.FetchOptions{
			RemoteName:      "origin",
			Auth:            auth,
			Depth:           depth,
			InsecureSkipTLS: g.opts.InsecureSkipTLS,
			RefSpecs:        []config.RefSpec{config.RefSpec(fetchRef + ":" + fetchRef)},
		})
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return directory, err
		}
	}

	if src.commit != "" {
		checkoutRef = src.commit
	}
	if checkoutRef != "" {
		// ... retrieving the commit being pointed by HEAD
		_, err := r.Head()
		if err != nil {
			return directory, err
		}

		w, err := r.Worktree()
		if err != nil {
			return directory, err
		}

		// ... checking out to desired commit
		err = w.Checkout(&git.CheckoutOptions{
			Hash: plumbing.NewHash(checkoutRef),
		})
		if err != nil {
			return directory, err
		}
		if g.opts.GitRecurseSubmodules {
			subs, err := w.Submodules()
			if err != nil {
				return directory, err
			}
			if err := subs.Update(&git.SubmoduleUpdateOptions{Init: true, RecurseSubmodules: git.DefaultSubmoduleRecursionDepth, Auth: auth}); err != nil {
				return directory, fmt.Errorf("updating submodules: %w", err)
			}
		}
	}

	if src.subdir != "" {
		dir, err := securejoin.SecureJoin(directory, src.subdir)
		if err != nil {
			return directory, err
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return directory, fmt.Errorf("git context subdirectory %q not found in the repository", src.subdir)
		}
		return dir, nil
	}
	return directory, nil
}

func getGitReferenceName(directory string, url string, branch string, auth transport.AuthMethod, insecureSkipTLS bool) (plumbing.ReferenceName, error) {
	var remote = git.NewRemote(
		filesystem.NewStorage(
			osfs.New(directory),
			cache.NewObjectLRUDefault(),
		),
		&config.RemoteConfig{
			URLs: []string{url},
		},
	)

	refs, err := remote.List(&git.ListOptions{
		Auth:            auth,
		InsecureSkipTLS: insecureSkipTLS,
	})
	if err != nil {
		return plumbing.HEAD, err
	}

	if ref := plumbing.NewBranchReferenceName(branch); gitRefExists(ref, refs) {
		return ref, nil
	}

	if ref := plumbing.NewTagReferenceName(branch); gitRefExists(ref, refs) {
		return ref, nil
	}

	return plumbing.HEAD, fmt.Errorf("invalid branch: %s", branch)
}

func gitRefExists(ref plumbing.ReferenceName, refs []*plumbing.Reference) bool {
	for _, ref2 := range refs {
		if ref.String() == ref2.Name().String() {
			return true
		}
	}
	return false
}

func getRecurseSubmodules(v bool) git.SubmoduleRescursivity {
	if v {
		return git.DefaultSubmoduleRecursionDepth
	}
	return git.NoRecurseSubmodules
}

// auth picks the credentials for url: SSH keys or agent for ssh:// URLs,
// otherwise HTTP basic auth from the GIT_* variables or --git token-file.
func (g *Git) auth(url string) (transport.AuthMethod, error) {
	if strings.HasPrefix(url, gitPullMethodSSH+"://") {
		return getGitSSHAuth(url, g.opts)
	}
	tokenFile := g.opts.GitTokenFile
	if tokenFile == "" {
		tokenFile = os.Getenv(gitAuthTokenFileEnvKey)
	}
	if tokenFile != "" {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return nil, fmt.Errorf("reading git token file: %w", err)
		}
		username := os.Getenv(gitAuthUsernameEnvKey)
		if username == "" {
			// GitHub and Gitea accept any non-empty user with a token;
			// GitLab wants oauth2 or the token owner (set GIT_USERNAME).
			username = "x-access-token"
		}
		return &http.BasicAuth{Username: username, Password: strings.TrimSpace(string(b))}, nil
	}
	if a := getGitAuth(); a != nil {
		return a, nil
	}
	return nil, nil
}

func getGitAuth() transport.AuthMethod {
	username := os.Getenv(gitAuthUsernameEnvKey)
	password := os.Getenv(gitAuthPasswordEnvKey)
	token := os.Getenv(gitAuthTokenEnvKey)
	if token != "" {
		if username != "" && password == "" {
			// GIT_USERNAME + GIT_TOKEN: the token is the password, as
			// GitLab and Bitbucket need.
			return &http.BasicAuth{Username: username, Password: token}
		}
		username = token
		password = ""
	}
	if username != "" || password != "" {
		return &http.BasicAuth{
			Username: username,
			Password: password,
		}
	}
	return nil
}

// getGitSSHAuth returns public-key auth from --git ssh-key (or $GIT_SSH_KEY),
// or the SSH agent at $SSH_AUTH_SOCK. Host keys are checked against
// --git known-hosts, $GIT_SSH_KNOWN_HOSTS, $SSH_KNOWN_HOSTS or
// ~/.ssh/known_hosts unless $GIT_SSH_INSECURE_IGNORE_HOST_KEY is true.
func getGitSSHAuth(url string, opts BuildOptions) (transport.AuthMethod, error) {
	user := gitssh.DefaultUsername
	if ep, err := transport.NewEndpoint(url); err == nil && ep.User != "" {
		user = ep.User
	}
	hostKeyCallback, err := gitHostKeyCallback(opts)
	if err != nil {
		return nil, err
	}
	key := opts.GitSSHKey
	if key == "" {
		key = os.Getenv(gitSSHKeyEnvKey)
	}
	if key != "" {
		auth, err := gitssh.NewPublicKeysFromFile(user, key, os.Getenv(gitSSHKeyPassphraseEnvKey))
		if err != nil {
			return nil, fmt.Errorf("loading git SSH key %s: %w", key, err)
		}
		auth.HostKeyCallback = hostKeyCallback
		return auth, nil
	}
	if os.Getenv("SSH_AUTH_SOCK") != "" {
		auth, err := gitssh.NewSSHAgentAuth(user)
		if err != nil {
			return nil, fmt.Errorf("using the SSH agent: %w", err)
		}
		auth.HostKeyCallback = hostKeyCallback
		return auth, nil
	}
	return nil, errors.New("a git SSH context needs a key: set --git ssh-key=<file>, GIT_SSH_KEY or SSH_AUTH_SOCK")
}

func gitHostKeyCallback(opts BuildOptions) (ssh.HostKeyCallback, error) {
	if v, _ := strconv.ParseBool(os.Getenv(gitSSHInsecureHostKeyEnvKey)); v {
		logrus.Warn("Not verifying the git server's SSH host key")
		return ssh.InsecureIgnoreHostKey(), nil //nolint:gosec // explicitly requested
	}
	var files []string
	for _, f := range []string{opts.GitKnownHosts, os.Getenv(gitSSHKnownHostsEnvKey)} {
		if f != "" {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			if p := filepath.Join(home, ".ssh", "known_hosts"); fileExists(p) {
				files = append(files, p)
			}
		}
	}
	if len(files) == 0 && os.Getenv("SSH_KNOWN_HOSTS") == "" {
		return nil, errors.New("no SSH known_hosts file: set --git known-hosts=<file> or GIT_SSH_KNOWN_HOSTS (or GIT_SSH_INSECURE_IGNORE_HOST_KEY=true to skip the check)")
	}
	return gitssh.NewKnownHostsCallback(files...)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func getGitPullMethod() string {
	gitPullMethod := os.Getenv(gitPullMethodEnvKey)
	if ok := supportedGitPullMethods[gitPullMethod]; !ok {
		gitPullMethod = gitPullMethodHTTPS
	}
	return gitPullMethod
}
