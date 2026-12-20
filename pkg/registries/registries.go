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

// Package registries reads a registries.conf file (a subset of the
// containers-registries.conf(5) v2 format used by Podman, Buildah and CRI-O)
// and works out where an image should be pulled from: mirrors first, then
// the registry itself, with path prefixes rewritten on the way.
package registries

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/sirupsen/logrus"
)

// dockerHub is how go-containerregistry names Docker Hub.
const dockerHub = "index.docker.io"

// Mirror is one [[registry.mirror]] table.
type Mirror struct {
	Location string `toml:"location"`
	Insecure bool   `toml:"insecure"`
}

// Registry is one [[registry]] table.
type Registry struct {
	// Prefix selects the images this entry applies to: a registry host, or a
	// host and repository path. Defaults to Location.
	Prefix string `toml:"prefix"`
	// Location is where images matching Prefix are really pulled from.
	// The part of the image name that matched Prefix is replaced by it.
	Location string `toml:"location"`
	// Insecure allows plain HTTP and unverified TLS for Location.
	Insecure bool `toml:"insecure"`
	// Blocked refuses to pull images matching Prefix.
	Blocked bool `toml:"blocked"`
	// Mirrors are tried in order before Location.
	Mirrors []Mirror `toml:"mirror"`
}

// Config is a parsed registries.conf.
type Config struct {
	Registries []Registry `toml:"registry"`
}

// Load reads and validates a registries.conf file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading registries config: %w", err)
	}
	return Parse(string(b))
}

// Parse parses and validates registries.conf content.
func Parse(content string) (*Config, error) {
	var c Config
	md, err := toml.Decode(content, &c)
	if err != nil {
		return nil, fmt.Errorf("parsing registries config: %w", err)
	}
	for _, k := range md.Undecoded() {
		logrus.Warnf("registries config: ignoring unsupported key %q", k.String())
	}
	seen := map[string]bool{}
	for i := range c.Registries {
		r := &c.Registries[i]
		if r.Prefix == "" {
			r.Prefix = r.Location
		}
		if r.Prefix == "" {
			return nil, fmt.Errorf("registries config: [[registry]] %d needs a prefix or a location", i+1)
		}
		if strings.HasPrefix(r.Prefix, "*.") {
			return nil, fmt.Errorf("registries config: wildcard prefix %q is not supported", r.Prefix)
		}
		if r.Location == "" && !r.Blocked {
			r.Location = r.Prefix
		}
		r.Prefix = Normalize(r.Prefix)
		r.Location = Normalize(r.Location)
		if seen[r.Prefix] {
			return nil, fmt.Errorf("registries config: prefix %q is listed twice", r.Prefix)
		}
		seen[r.Prefix] = true
		for j := range r.Mirrors {
			if r.Mirrors[j].Location == "" {
				return nil, fmt.Errorf("registries config: a mirror of %q has no location", r.Prefix)
			}
			r.Mirrors[j].Location = Normalize(r.Mirrors[j].Location)
		}
	}
	// Longest prefix first, so Match can return the first hit.
	sort.SliceStable(c.Registries, func(i, j int) bool {
		return len(c.Registries[i].Prefix) > len(c.Registries[j].Prefix)
	})
	return &c, nil
}

// Normalize writes a registry host, or host/path, the way go-containerregistry
// does: Docker Hub becomes index.docker.io, and a URL scheme and trailing
// slashes are dropped.
func Normalize(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimSuffix(s, "/")
	host, rest, hasPath := strings.Cut(s, "/")
	switch host {
	case "docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		host = dockerHub
	}
	if hasPath {
		return host + "/" + rest
	}
	return host
}

// HasPrefix reports whether repo ("host/path") is prefix or lies below it.
// Prefixes match whole path components, so "reg/foo" does not match
// "reg/foobar".
func HasPrefix(repo, prefix string) bool {
	return repo == prefix || strings.HasPrefix(repo, prefix+"/")
}

// Rewrite replaces prefix at the start of repo with location.
// A prefix that is a bare host keeps the old --registry-map behavior: the
// whole repository path is appended to location.
func Rewrite(repo, prefix, location string) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(repo, prefix), "/")
	if rest == "" {
		return location
	}
	return location + "/" + rest
}

// Match returns the entry with the longest prefix that covers repo, or nil.
func (c *Config) Match(repo string) *Registry {
	if c == nil {
		return nil
	}
	for i := range c.Registries {
		if HasPrefix(repo, c.Registries[i].Prefix) {
			return &c.Registries[i]
		}
	}
	return nil
}

// ErrBlocked is returned for images under a blocked prefix.
var ErrBlocked = errors.New("registry is blocked by the registries config")

// Host returns the registry host of a "host/path" location.
func Host(location string) string {
	h, _, _ := strings.Cut(location, "/")
	return h
}
