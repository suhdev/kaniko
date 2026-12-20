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

package registries

import (
	"strings"
	"testing"
)

func TestParseAndMatch(t *testing.T) {
	c, err := Parse(`
unqualified-search-registries = ["docker.io"]

[[registry]]
location = "docker.io"

[[registry.mirror]]
location = "mirror.gcr.io"

[[registry]]
prefix = "docker.io/bitnami"
location = "harbor.example.com/bitnami-proxy"
insecure = true

[[registry]]
prefix = "quay.io/evil"
blocked = true
`)
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{
		"index.docker.io/library/alpine": "index.docker.io",
		"index.docker.io/bitnami/redis":  "index.docker.io/bitnami",
		"index.docker.io/bitnamix/redis": "index.docker.io",
		"quay.io/evil/x":                 "quay.io/evil",
		"quay.io/good/x":                 "",
	} {
		got := ""
		if r := c.Match(repo); r != nil {
			got = r.Prefix
		}
		if got != want {
			t.Errorf("Match(%q) = %q, want %q", repo, got, want)
		}
	}
	r := c.Match("index.docker.io/library/alpine")
	if len(r.Mirrors) != 1 || r.Mirrors[0].Location != "mirror.gcr.io" || r.Location != "index.docker.io" {
		t.Errorf("unexpected entry %+v", r)
	}
	if b := c.Match("quay.io/evil/x"); !b.Blocked {
		t.Error("quay.io/evil should be blocked")
	}
}

func TestParseErrors(t *testing.T) {
	for name, conf := range map[string]string{
		"no prefix or location": "[[registry]]\ninsecure = true\n",
		"wildcard":              "[[registry]]\nprefix = \"*.example.com\"\nlocation = \"x.io\"\n",
		"duplicate":             "[[registry]]\nlocation = \"docker.io\"\n[[registry]]\nlocation = \"index.docker.io\"\n",
		"mirror location":       "[[registry]]\nlocation = \"a.io\"\n[[registry.mirror]]\ninsecure = true\n",
		"bad toml":              "[[registry]\n",
	} {
		if _, err := Parse(conf); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestRewrite(t *testing.T) {
	for _, tc := range []struct{ repo, prefix, location, want string }{
		{"index.docker.io/library/alpine", "index.docker.io", "mirror.gcr.io", "mirror.gcr.io/library/alpine"},
		{"index.docker.io/library/alpine", "index.docker.io", "m.io/cache", "m.io/cache/library/alpine"},
		{"index.docker.io/bitnami/redis", "index.docker.io/bitnami", "h.io/bn", "h.io/bn/redis"},
		{"reg.io/a/b", "reg.io/a/b", "other.io/c", "other.io/c"},
	} {
		if got := Rewrite(tc.repo, tc.prefix, tc.location); got != tc.want {
			t.Errorf("Rewrite(%q, %q, %q) = %q, want %q", tc.repo, tc.prefix, tc.location, got, tc.want)
		}
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"docker.io":            "index.docker.io",
		"docker.io/library/":   "index.docker.io/library",
		"registry-1.docker.io": "index.docker.io",
		"ghcr.io/org":          "ghcr.io/org",
		"https://mirror.io/x/": "mirror.io/x",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	if !strings.HasPrefix(Host("a.io:5000/x/y"), "a.io:5000") {
		t.Error("Host")
	}
}
