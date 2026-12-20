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

package executor

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/suhdev/kaniko/pkg/attest"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/dockerfile"
)

func TestParseAnnotations(t *testing.T) {
	anns, err := ParseAnnotations([]string{
		"org.opencontainers.image.title=app",
		"index:org.opencontainers.image.source=https://example.com/a=b",
		"manifest,manifest-descriptor[linux/arm64]:arch=arm",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := AnnotationsFor(anns, AnnotationManifest, "linux/amd64"); len(got) != 1 || got["org.opencontainers.image.title"] != "app" {
		t.Errorf("manifest annotations for amd64 = %v", got)
	}
	if got := AnnotationsFor(anns, AnnotationManifest, "linux/arm64"); got["arch"] != "arm" || len(got) != 2 {
		t.Errorf("manifest annotations for arm64 = %v", got)
	}
	if got := AnnotationsFor(anns, AnnotationIndex, ""); got["org.opencontainers.image.source"] != "https://example.com/a=b" || len(got) != 1 {
		t.Errorf("index annotations = %v", got)
	}
	if got := AnnotationsFor(anns, AnnotationManifestDescriptor, "linux/arm64"); got["arch"] != "arm" {
		t.Errorf("descriptor annotations = %v", got)
	}
	for _, bad := range []string{"novalue", "=x", "bogus:k=v", "index[linux/amd64]:k=v", "manifest[linux/amd64:k=v", "index:=v"} {
		if _, err := ParseAnnotations([]string{bad}); err == nil {
			t.Errorf("ParseAnnotations(%q) succeeded", bad)
		}
	}
}

func TestParsePlatforms(t *testing.T) {
	got, err := ParsePlatforms("linux/amd64, linux/arm64/v8,linux/arm/v7")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"linux/amd64", "linux/arm64/v8", "linux/arm/v7"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, bad := range []string{"linux/amd64,linux/amd64", "linux", ","} {
		if _, err := ParsePlatforms(bad); err == nil {
			t.Errorf("ParsePlatforms(%q) succeeded", bad)
		}
	}
	if got, err := ParsePlatforms(""); err != nil || len(got) != 1 {
		t.Errorf("ParsePlatforms(\"\") = %v, %v", got, err)
	}
}

func TestCanRun(t *testing.T) {
	dir := t.TempDir()
	old := binfmtDir
	binfmtDir = dir
	t.Cleanup(func() { binfmtDir = old })
	if !CanRun(dockerfile.BuildPlatform()) {
		t.Error("the native platform must run")
	}
	other := "linux/s390x"
	if strings.HasSuffix(dockerfile.BuildPlatform(), "s390x") {
		other = "linux/riscv64"
	}
	if CanRun(other) {
		t.Errorf("%s runs without a binfmt handler", other)
	}
	q := qemuArch[strings.TrimPrefix(other, "linux/")]
	if err := os.WriteFile(filepath.Join(dir, "qemu-"+q), []byte("enabled\ninterpreter /usr/bin/qemu\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !CanRun(other) {
		t.Errorf("%s does not run with an enabled binfmt handler", other)
	}
	if CanRun("windows/amd64") {
		t.Error("windows binaries run")
	}
}

// platformImage returns a random OCI image whose config names platform and
// that carries a label and an OCI label.
func platformImage(t *testing.T, platform string, created time.Time) v1.Image {
	t.Helper()
	img, err := random.Image(256, 1)
	if err != nil {
		t.Fatal(err)
	}
	img = mutate.MediaType(img, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	p, err := v1.ParsePlatform(platform)
	if err != nil {
		t.Fatal(err)
	}
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture, cf.Variant = p.OS, p.Architecture, p.Variant
	cf.Created = v1.Time{Time: created}
	cf.Config.Labels = map[string]string{
		"org.opencontainers.image.source":  "https://example.com/app",
		"org.opencontainers.image.version": "base-version",
		"other":                            "x",
	}
	img, err = mutate.ConfigFile(img, cf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestDefaultAnnotations(t *testing.T) {
	created := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	res := &BuildResult{
		Image:      platformImage(t, "linux/amd64", created),
		Platform:   "linux/amd64",
		Base:       &Dependency{Name: "alpine:3.21", Digest: "sha256:" + strings.Repeat("a", 64)},
		BaseLabels: map[string]string{"org.opencontainers.image.version": "base-version"},
	}
	got, err := DefaultAnnotations(res)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		AnnotationCreated:                 "2026-12-20T10:00:00Z",
		AnnotationBaseName:                "alpine:3.21",
		AnnotationBaseDigest:              "sha256:" + strings.Repeat("a", 64),
		"org.opencontainers.image.source": "https://example.com/app",
	}
	if len(got) != len(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	anns, _ := ParseAnnotations([]string{"org.opencontainers.image.source=override", "extra=1"})
	img, err := AnnotateImage(res, anns, true)
	if err != nil {
		t.Fatal(err)
	}
	m, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if m.Annotations["org.opencontainers.image.source"] != "override" || m.Annotations["extra"] != "1" || m.Annotations[AnnotationBaseName] != "alpine:3.21" {
		t.Errorf("manifest annotations = %v", m.Annotations)
	}
	// Annotations of the base image manifest are dropped with defaults on.
	inherited, ok := mutate.Annotations(res.Image, map[string]string{"org.opencontainers.image.url": "https://base"}).(v1.Image)
	if !ok {
		t.Fatal("annotating")
	}
	res2 := *res
	res2.Image = inherited
	img, err = AnnotateImage(&res2, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = img.Manifest()
	if _, ok := m.Annotations["org.opencontainers.image.url"]; ok {
		t.Errorf("base annotation kept: %v", m.Annotations)
	}
	ol, _ := res.Image.Layers()
	nl, _ := img.Layers()
	od, _ := ol[0].Digest()
	nd, _ := nl[0].Digest()
	if od != nd {
		t.Error("dropping annotations changed the layers")
	}
	img, err = AnnotateImage(&res2, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if img != inherited {
		t.Error("without default annotations the image must not change")
	}
	plain, err := AnnotateImage(res, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if plain != res.Image {
		t.Error("an image without annotations must not change")
	}
}

func TestAnnotateDockerImage(t *testing.T) {
	img, err := random.Image(256, 2)
	if err != nil {
		t.Fatal(err)
	}
	res := &BuildResult{Image: img, Platform: "linux/amd64", Base: &Dependency{Name: "x", Digest: "sha256:1"}}
	// Default annotations only: a Docker image is left alone.
	got, err := AnnotateImage(res, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if got != img {
		t.Error("default annotations changed a Docker image")
	}
	// User annotations: the image is converted to OCI with the same layers.
	anns, _ := ParseAnnotations([]string{"k=v"})
	got, err = AnnotateImage(res, anns, false)
	if err != nil {
		t.Fatal(err)
	}
	m, err := got.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if m.MediaType != types.OCIManifestSchema1 || m.Config.MediaType != types.OCIConfigJSON || m.Annotations["k"] != "v" {
		t.Errorf("manifest = %+v", m)
	}
	orig, _ := img.Manifest()
	for i, l := range m.Layers {
		if l.Digest != orig.Layers[i].Digest || l.MediaType != types.OCILayer {
			t.Errorf("layer %d = %+v, was %+v", i, l, orig.Layers[i])
		}
	}
	origCfg, _ := img.RawConfigFile()
	newCfg, _ := got.RawConfigFile()
	if !bytes.Equal(origCfg, newCfg) {
		t.Error("the config file changed")
	}
}

func TestNewIndex(t *testing.T) {
	now := time.Now()
	amd := platformImage(t, "linux/amd64", now)
	arm := platformImage(t, "linux/arm64/v8", now)
	idx, err := NewIndex([]PlatformImage{{Image: amd}, {Image: arm, Annotations: map[string]string{"d": "1"}}}, map[string]string{"i": "2"})
	if err != nil {
		t.Fatal(err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if im.MediaType != types.OCIImageIndex || im.Annotations["i"] != "2" || len(im.Manifests) != 2 {
		t.Fatalf("index = %+v", im)
	}
	for _, m := range im.Manifests {
		if m.ArtifactType != "" {
			t.Errorf("image %s has artifactType %q in the index", m.Digest, m.ArtifactType)
		}
	}
	if im.Manifests[0].Platform.String() != "linux/amd64" || im.Manifests[1].Platform.String() != "linux/arm64/v8" || im.Manifests[1].Annotations["d"] != "1" {
		t.Errorf("manifests = %+v", im.Manifests)
	}
	if _, err := NewIndex([]PlatformImage{{Image: amd}, {Image: amd}}, nil); err == nil {
		t.Error("two images of one platform were accepted")
	}
	docker, _ := random.Image(10, 1)
	cf, _ := docker.ConfigFile()
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture = "linux", "s390x"
	docker, _ = mutate.ConfigFile(docker, cf)
	idx, err = NewIndex([]PlatformImage{{Image: docker}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mt, _ := idx.MediaType(); mt != types.DockerManifestList {
		t.Errorf("index of Docker images has media type %s", mt)
	}
}

func newTestRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(nopLogger()), registry.WithReferrersSupport(true)))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// sbomImage returns an OCI image of platform with a dpkg database.
func sbomImage(t *testing.T, platform string) v1.Image {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{
		"etc/os-release":      "ID=debian\nVERSION_ID=\"12\"\n",
		"var/lib/dpkg/status": "Package: libc6\nStatus: install ok installed\nVersion: 2.36-9\nArchitecture: amd64\nSource: glibc\nMaintainer: GNU Libc Maintainers\nDescription: x\n continued\n\nPackage: removed\nStatus: deinstall ok config-files\nVersion: 1\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil }, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		t.Fatal(err)
	}
	base := mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), types.OCIConfigJSON)
	img, err := mutate.AppendLayers(base, layer)
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	cf = cf.DeepCopy()
	p, _ := v1.ParsePlatform(platform)
	cf.OS, cf.Architecture, cf.Variant = p.OS, p.Architecture, p.Variant
	img, err = mutate.ConfigFile(img, cf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestPublishMultiPlatformWithAttestations(t *testing.T) {
	reg := newTestRegistry(t)
	dir := t.TempDir()
	dockerfile := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(dockerfile, []byte("FROM debian\nRUN true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := &config.KanikoOptions{
		Destinations:       []string{reg + "/app:1.0"},
		Platforms:          []string{"linux/amd64", "linux/arm64"},
		DockerfilePath:     dockerfile,
		DockerfileSource:   "Dockerfile",
		ContextSource:      "git://user:secret@example.com/app.git#main",
		BuildArgs:          []string{"VERSION=1.0", "TOKEN=hunter2"},
		Annotations:        []string{"index:org.opencontainers.image.title=app", "manifest-descriptor[linux/arm64]:note=arm"},
		DefaultAnnotations: true,
		Provenance:         attest.ProvenanceMin,
		SBOM:               true,
		DigestFile:         filepath.Join(dir, "digest"),
	}
	var results []*BuildResult
	for _, p := range opts.Platforms {
		results = append(results, &BuildResult{
			Image:        sbomImage(t, p),
			Platform:     p,
			Base:         &Dependency{Name: "debian:12", Digest: "sha256:" + strings.Repeat("b", 64), Platform: p},
			Dependencies: []Dependency{{Name: "debian:12", Digest: "sha256:" + strings.Repeat("b", 64), Platform: p}},
			StartedOn:    time.Now(),
			FinishedOn:   time.Now(),
		})
	}
	if err := Publish(results, opts); err != nil {
		t.Fatal(err)
	}

	ref, err := name.ParseReference(reg + "/app:1.0")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := remote.Index(ref)
	if err != nil {
		t.Fatal(err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Manifests) != 2 || im.Annotations["org.opencontainers.image.title"] != "app" {
		t.Fatalf("index = %+v", im)
	}
	if im.Manifests[1].Annotations["note"] != "arm" || im.Manifests[0].Annotations["note"] != "" {
		t.Errorf("descriptor annotations = %v / %v", im.Manifests[0].Annotations, im.Manifests[1].Annotations)
	}
	d, _ := idx.Digest()
	if b, err := os.ReadFile(opts.DigestFile); err != nil || string(b) != d.String() {
		t.Errorf("digest file = %q, %v; want %s", b, err, d)
	}

	for _, desc := range im.Manifests {
		img, err := idx.Image(desc.Digest)
		if err != nil {
			t.Fatal(err)
		}
		m, _ := img.Manifest()
		if m.Annotations[AnnotationBaseName] != "debian:12" {
			t.Errorf("%s: manifest annotations = %v", desc.Platform, m.Annotations)
		}
		refs, err := remote.Referrers(ref.Context().Digest(desc.Digest.String()))
		if err != nil {
			t.Fatal(err)
		}
		rm, _ := refs.IndexManifest()
		types := map[string]bool{}
		for _, r := range rm.Manifests {
			// The test registry reports the config media type instead of
			// artifactType; registries that follow OCI 1.1 report artifactType.
			if r.ArtifactType != string(attest.InTotoMediaType) && r.ArtifactType != string(attest.EmptyMediaType) {
				t.Errorf("referrer artifact type %q", r.ArtifactType)
			}
			types[r.Annotations[attest.PredicateTypeAnnotation]] = true
			art, err := remote.Image(ref.Context().Digest(r.Digest.String()))
			if err != nil {
				t.Fatal(err)
			}
			layers, err := art.Layers()
			if err != nil || len(layers) != 1 {
				t.Fatalf("attestation layers = %v, %v", layers, err)
			}
			rc, err := layers[0].Compressed()
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(rc)
			rc.Close()
			var st attest.Statement
			if err := json.Unmarshal(body, &st); err != nil {
				t.Fatal(err)
			}
			if st.Subject[0].Digest["sha256"] != desc.Digest.Hex {
				t.Errorf("statement subject %v, want %s", st.Subject, desc.Digest)
			}
			s := string(body)
			switch st.PredicateType {
			case attest.ProvenancePredicateType:
				if strings.Contains(s, "hunter2") || strings.Contains(s, "secret@") {
					t.Errorf("min provenance leaks a secret: %s", s)
				}
				if !strings.Contains(s, "pkg:docker/debian@12?platform="+strings.ReplaceAll(desc.Platform.String(), "/", "%2F")) {
					t.Errorf("provenance lacks the base image: %s", s)
				}
			case attest.SPDXPredicateType:
				if !strings.Contains(s, "pkg:deb/debian/libc6@2.36-9?arch=amd64\\u0026distro=debian-12\\u0026upstream=glibc") || strings.Contains(s, "\"removed\"") {
					t.Errorf("unexpected SBOM: %s", s)
				}
			}
		}
		if !types[attest.ProvenancePredicateType] || !types[attest.SPDXPredicateType] || len(rm.Manifests) != 2 {
			t.Errorf("%s: referrers = %+v", desc.Platform, rm.Manifests)
		}
	}
}

func TestManifestSources(t *testing.T) {
	reg := newTestRegistry(t)
	repo, err := name.NewRepository(reg + "/app")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	amd := platformImage(t, "linux/amd64", now)
	arm := platformImage(t, "linux/arm64", now)
	armRef := repo.Tag("arm64")
	for _, x := range []struct {
		ref name.Reference
		img v1.Image
	}{{repo.Tag("amd64"), amd}, {armRef, arm}} {
		if err := remote.Write(x.ref, x.img); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	amdDigest, _ := amd.Digest()
	bare := filepath.Join(dir, "amd64.digest")
	if err := os.WriteFile(bare, []byte(amdDigest.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	armDigest, _ := arm.Digest()
	named := filepath.Join(dir, "arm64.names")
	if err := os.WriteFile(named, []byte(armRef.String()+"@"+armDigest.String()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	images, err := ManifestSources(nil, []string{bare, named}, repo, &config.RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 || images[0].Platform.String() != "linux/amd64" || images[1].Platform.String() != "linux/arm64" {
		t.Fatalf("images = %+v", images)
	}
	idx, err := NewIndex(images, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := &config.KanikoOptions{Destinations: []string{repo.Tag("multi").String()}}
	if err := DoPushIndex(idx, opts); err != nil {
		t.Fatal(err)
	}
	// An index as a source contributes its images.
	images, err = ManifestSources([]string{repo.Tag("multi").String()}, nil, name.Repository{}, &config.RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 {
		t.Errorf("index source gave %d images", len(images))
	}
	if _, err := ManifestSources(nil, []string{bare}, name.Repository{}, &config.RegistryOptions{}); err == nil {
		t.Error("a bare digest without a repository was accepted")
	}
}
