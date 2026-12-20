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

package attest

import (
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestPushWithReferrersFallbackTag(t *testing.T) {
	for _, referrersAPI := range []bool{true, false} {
		srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0)), registry.WithReferrersSupport(referrersAPI)))
		repo, err := name.NewRepository(strings.TrimPrefix(srv.URL, "http://") + "/app")
		if err != nil {
			t.Fatal(err)
		}
		img, err := random.Image(100, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(repo.Tag("latest"), img); err != nil {
			t.Fatal(err)
		}
		desc, err := partial.Descriptor(img)
		if err != nil {
			t.Fatal(err)
		}
		st := NewStatement(repo.Name(), desc.Digest, ProvenancePredicateType, NewProvenance(ProvenanceInput{Platform: "linux/amd64"}))
		if err := Push(repo, *desc, []Statement{st}); err != nil {
			t.Fatalf("referrers API %v: %v", referrersAPI, err)
		}
		idx, err := remote.Referrers(repo.Digest(desc.Digest.String()))
		if err != nil {
			t.Fatal(err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			t.Fatal(err)
		}
		if len(im.Manifests) != 1 || im.Manifests[0].Annotations[PredicateTypeAnnotation] != ProvenancePredicateType {
			t.Errorf("referrers API %v: referrers = %+v", referrersAPI, im.Manifests)
		}
		if !referrersAPI {
			// The fallback tag holds the referrer, and names its artifactType.
			if _, err := remote.Index(repo.Tag("sha256-" + desc.Digest.Hex)); err != nil {
				t.Errorf("fallback tag: %v", err)
			}
			if im.Manifests[0].ArtifactType != string(InTotoMediaType) {
				t.Errorf("artifactType = %q", im.Manifests[0].ArtifactType)
			}
		}
		srv.Close()
	}
}

func TestProvenanceModes(t *testing.T) {
	in := ProvenanceInput{
		Mode:       ProvenanceMin,
		Dockerfile: "Dockerfile",
		Context:    "git://oauth2:tok@github.com/acme/app.git#refs/heads/main:0123456789abcdef0123456789abcdef01234567",
		Platform:   "linux/arm64",
		BuildArgs:  []string{"B=2", "A=secret"},
		Images:     []ImageMaterial{{Name: "ghcr.io/acme/base:1", Digest: "sha256:abc", Platform: "linux/arm64"}},
		StartedOn:  time.Unix(0, 0),
	}
	b, _ := json.Marshal(NewProvenance(in))
	s := string(b)
	for _, want := range []string{
		`"buildArgNames":["A","B"]`,
		`"uri":"git://github.com/acme/app.git#refs/heads/main:0123456789abcdef0123456789abcdef01234567","digest":{"gitCommit":"0123456789abcdef0123456789abcdef01234567"}`,
		`"uri":"pkg:docker/ghcr.io/acme/base@1?platform=linux%2Farm64","digest":{"sha256":"abc"}`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("min provenance lacks %s: %s", want, s)
		}
	}
	if strings.Contains(s, "secret") || strings.Contains(s, "tok@") {
		t.Errorf("min provenance leaks a secret: %s", s)
	}
	in.Mode = ProvenanceMax
	b, _ = json.Marshal(NewProvenance(in))
	if !strings.Contains(string(b), `"buildArgs":{"A":"secret","B":"2"}`) {
		t.Errorf("max provenance lacks build arg values: %s", b)
	}
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"git://user:pw@github.com/a/b.git#main": "git://github.com/a/b.git#main",
		"s3://bucket/ctx.tar.gz":                "s3://bucket/ctx.tar.gz",
		"https://tok@host":                      "https://host",
		"dir/":                                  "dir/",
	} {
		if got := redactURL(in); got != want {
			t.Errorf("redactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseApkInstalled(t *testing.T) {
	db := "C:Q1abc=\nP:musl\nV:1.2.5-r0\nA:aarch64\nL:MIT\no:musl\nm:Natanael Copa <ncopa@alpinelinux.org>\n\nP:busybox\nV:1.37.0-r8\nA:aarch64\nL:GPL-2.0-only\n\nP:ssl_client\nV:1.0\nL:MIT BSD\no:busybox\n"
	pkgs := parseApkInstalled([]byte(db))
	if len(pkgs) != 3 || pkgs[0].Name != "musl" || pkgs[1].License != "GPL-2.0-only" {
		t.Fatalf("pkgs = %+v", pkgs)
	}
	osr := osRelease{ID: "alpine", VersionID: "3.21.0"}
	if got, want := pkgs[2].PURL(osr), "pkg:apk/alpine/ssl_client@1.0?distro=alpine-3.21.0&origin=busybox"; got != want {
		t.Errorf("purl = %s, want %s", got, want)
	}
	if validLicense("MIT BSD") || !validLicense("GPL-2.0-or-later AND MIT") || !validLicense("MIT") {
		t.Error("validLicense")
	}
}

func TestParseDpkgStatusDistroless(t *testing.T) {
	// Distroless status.d files have no Status field.
	pkgs := parseDpkgStatus([]byte("Package: tzdata\nVersion: 2024a-0+deb12u1\nArchitecture: all\nSource: tzdata (2024a)\n"))
	if len(pkgs) != 1 || pkgs[0].Source != "tzdata" {
		t.Fatalf("pkgs = %+v", pkgs)
	}
	if got, want := pkgs[0].PURL(osRelease{ID: "debian", VersionID: "12"}), "pkg:deb/debian/tzdata@2024a-0+deb12u1?arch=all&distro=debian-12"; got != want {
		t.Errorf("purl = %s, want %s", got, want)
	}
}
