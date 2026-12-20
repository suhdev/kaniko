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

// Package runmount implements the mounts of RUN --mount: it puts secrets, SSH
// agent sockets, cache directories, bind sources and scratch directories in
// place before a RUN command starts, and removes them again before kaniko
// takes the snapshot, so that none of them ends up in the layer.
package runmount

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/docker/go-units"
	"github.com/tonistiigi/go-csvvalue"

	"github.com/suhdev/kaniko/pkg/config"
)

// Config holds the build-wide settings of RUN --mount.
type Config struct {
	// Secrets are the secrets given with --secret, by id.
	Secrets map[string]Secret
	// SSH are the SSH agents or keys given with --ssh, by id.
	SSH map[string]SSHSource
	// CacheDir holds the directories of RUN --mount=type=cache.
	CacheDir string
	// CacheMaxSize is the size in bytes that CacheDir is pruned to after a build. 0 is unlimited.
	CacheMaxSize int64
	// Stages maps lower-case stage names to stage indexes.
	Stages map[string]string
	// DependencyDir holds the files of earlier stages and images, which
	// from= reads. It is the kaniko directory.
	DependencyDir string
}

// Secret is where the value of a secret comes from: a file or an environment variable.
type Secret struct {
	File string
	Env  string
}

// SSHSource is an SSH agent socket, or a list of private key files that
// kaniko serves with its own agent.
type SSHSource struct {
	Paths []string
}

// DefaultSSHID is the id of the SSH agent that RUN --mount=type=ssh uses without id=.
const DefaultSSHID = "default"

// NewConfig returns the RUN --mount settings of opts.
func NewConfig(opts *config.KanikoOptions) (*Config, error) {
	c := &Config{
		Secrets:       map[string]Secret{},
		SSH:           map[string]SSHSource{},
		CacheDir:      opts.MountCacheDir,
		DependencyDir: config.KanikoDir,
	}
	if c.CacheDir == "" {
		c.CacheDir = defaultCacheDir(opts.CacheDir)
	}
	if !filepath.IsAbs(c.CacheDir) {
		abs, err := filepath.Abs(c.CacheDir)
		if err != nil {
			return nil, err
		}
		c.CacheDir = abs
	}
	if opts.MountCacheMaxSize != "" {
		size, err := units.RAMInBytes(opts.MountCacheMaxSize)
		if err != nil {
			return nil, fmt.Errorf("--mount-cache-max-size: %w", err)
		}
		c.CacheMaxSize = size
	}
	for _, s := range opts.Secrets {
		id, secret, err := ParseSecret(s)
		if err != nil {
			return nil, err
		}
		c.Secrets[id] = secret
	}
	for _, s := range opts.SSH {
		id, src, err := ParseSSH(s)
		if err != nil {
			return nil, err
		}
		c.SSH[id] = src
	}
	return c, nil
}

// defaultCacheDir returns the "mounts" directory under the base image cache
// directory when that exists, which is usually a volume. Otherwise it returns
// a directory under the kaniko directory, so that kaniko does not create a
// directory in the root filesystem that the snapshots would have to ignore.
func defaultCacheDir(baseImageCacheDir string) string {
	if baseImageCacheDir != "" {
		if fi, err := os.Stat(baseImageCacheDir); err == nil && fi.IsDir() {
			return filepath.Join(baseImageCacheDir, "mounts")
		}
	}
	return filepath.Join(config.KanikoDir, "mount-cache")
}

// ParseSecret parses a --secret value, which has the same format as for
// docker buildx build: id=ID[,src=FILE][,env=VAR][,type=file|env].
// Without src or env, the secret comes from the environment variable named ID
// if it is set, and from the file ID otherwise.
func ParseSecret(value string) (string, Secret, error) {
	fields, err := csvvalue.Fields(value, nil)
	if err != nil {
		return "", Secret{}, fmt.Errorf("--secret %q: %w", value, err)
	}
	var id, typ, src, env string
	for _, field := range fields {
		key, val, ok := strings.Cut(field, "=")
		if !ok {
			return "", Secret{}, fmt.Errorf("--secret %q: %q must be a key=value pair", value, field)
		}
		switch strings.ToLower(key) {
		case "id":
			id = val
		case "type":
			typ = strings.ToLower(val)
		case "src", "source":
			src = val
		case "env":
			env = val
		default:
			return "", Secret{}, fmt.Errorf("--secret %q: unexpected key %q", value, key)
		}
	}
	if id == "" {
		return "", Secret{}, fmt.Errorf("--secret %q: id is required", value)
	}

	var s Secret
	switch typ {
	case "file":
		s.File = firstOf(src, id)
	case "env":
		s.Env = firstOf(env, src, id)
	case "":
		switch {
		case src != "":
			s.File = src
		case env != "":
			s.Env = env
		default:
			if _, ok := os.LookupEnv(id); ok {
				s.Env = id
			} else {
				s.File = id
			}
		}
	default:
		return "", Secret{}, fmt.Errorf("--secret %q: type must be file or env, not %q", value, typ)
	}

	if s.File != "" {
		fi, err := os.Stat(s.File)
		if err != nil {
			return "", Secret{}, fmt.Errorf("--secret id=%s: %w", id, err)
		}
		if fi.IsDir() {
			return "", Secret{}, fmt.Errorf("--secret id=%s: %s is a directory", id, s.File)
		}
	} else if _, ok := os.LookupEnv(s.Env); !ok {
		return "", Secret{}, fmt.Errorf("--secret id=%s: environment variable %s is not set", id, s.Env)
	}
	return id, s, nil
}

// read returns the value of the secret.
func (s Secret) read() ([]byte, error) {
	if s.File != "" {
		return os.ReadFile(s.File)
	}
	v, ok := os.LookupEnv(s.Env)
	if !ok {
		return nil, fmt.Errorf("environment variable %s is not set", s.Env)
	}
	return []byte(v), nil
}

// ParseSSH parses an --ssh value, which has the same format as for docker
// buildx build: ID[=SOCKET|KEY[,KEY...]]. Without a path, the agent at
// $SSH_AUTH_SOCK is used.
func ParseSSH(value string) (string, SSHSource, error) {
	id, rest, hasPaths := strings.Cut(value, "=")
	if id == "" {
		return "", SSHSource{}, fmt.Errorf("--ssh %q: id is required", value)
	}
	var paths []string
	if hasPaths {
		for _, p := range strings.Split(rest, ",") {
			if p != "" {
				paths = append(paths, p)
			}
		}
	}
	if len(paths) == 0 {
		sock := os.Getenv("SSH_AUTH_SOCK")
		if sock == "" {
			return "", SSHSource{}, fmt.Errorf("--ssh %s: no socket or key given, and SSH_AUTH_SOCK is not set", id)
		}
		paths = []string{sock}
	}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return "", SSHSource{}, fmt.Errorf("--ssh %s: %w", id, err)
		}
		if fi.Mode()&os.ModeSocket != 0 && len(paths) > 1 {
			return "", SSHSource{}, fmt.Errorf("--ssh %s: an agent socket cannot be combined with other paths", id)
		}
	}
	return id, SSHSource{Paths: paths}, nil
}

// FromDir returns the directory that holds the files of the stage or image named by from=.
func (c *Config) FromDir(from string) (string, error) {
	if from == "" {
		return "", errors.New("no stage or image given")
	}
	name := from
	if idx, ok := c.Stages[strings.ToLower(from)]; ok {
		name = idx
	}
	depDir := c.DependencyDir
	if depDir == "" {
		depDir = config.KanikoDir
	}
	dir := filepath.Join(depDir, name)
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("files of %q are not available: %w", from, err)
	}
	return dir, nil
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
