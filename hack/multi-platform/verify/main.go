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

// Command verify checks the images that hack/multi-platform/run.sh pushes:
// an image index with one image per platform, each built for its platform
// (its RUN instructions ran as that architecture), with the expected
// annotations and with provenance and SBOM attestations as OCI referrers.
//
// Usage: verify [-index-annotation key=value] [-attestations] REF platform...
package main

import (
	"archive/tar"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// unameOf maps an architecture to what uname -m prints for it.
var unameOf = map[string]string{
	"amd64":   "x86_64",
	"arm64":   "aarch64",
	"s390x":   "s390x",
	"ppc64le": "ppc64le",
	"riscv64": "riscv64",
}

func main() {
	indexAnnotation := flag.String("index-annotation", "", "key=value the index must carry")
	attestations := flag.Bool("attestations", false, "require provenance and SBOM referrers on every image")
	flag.Parse()
	if flag.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: verify [flags] REF platform...")
		os.Exit(2)
	}
	if err := verify(flag.Arg(0), flag.Args()[1:], *indexAnnotation, *attestations); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
	fmt.Println("OK:", flag.Arg(0))
}

func verify(refStr string, platforms []string, indexAnnotation string, attestations bool) error {
	ref, err := name.ParseReference(refStr, name.Insecure)
	if err != nil {
		return err
	}
	idx, err := remote.Index(ref)
	if err != nil {
		return fmt.Errorf("%s is not an image index: %w", ref, err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		return err
	}
	if indexAnnotation != "" {
		k, v, _ := strings.Cut(indexAnnotation, "=")
		if im.Annotations[k] != v {
			return fmt.Errorf("index annotation %s = %q, want %q", k, im.Annotations[k], v)
		}
	}
	if len(im.Manifests) != len(platforms) {
		return fmt.Errorf("index has %d images, want %d", len(im.Manifests), len(platforms))
	}
	for i, want := range platforms {
		desc := im.Manifests[i]
		if desc.Platform == nil || desc.Platform.String() != want {
			return fmt.Errorf("image %d has platform %v, want %s", i, desc.Platform, want)
		}
		img, err := idx.Image(desc.Digest)
		if err != nil {
			return err
		}
		if err := verifyImage(img, want); err != nil {
			return fmt.Errorf("%s: %w", want, err)
		}
		if attestations {
			if err := verifyReferrers(ref.Context().Digest(desc.Digest.String())); err != nil {
				return fmt.Errorf("%s: %w", want, err)
			}
		}
		fmt.Printf("  %s %s ok\n", want, desc.Digest)
	}
	return nil
}

func verifyImage(img v1.Image, platform string) error {
	cf, err := img.ConfigFile()
	if err != nil {
		return err
	}
	p, err := v1.ParsePlatform(platform)
	if err != nil {
		return err
	}
	if cf.OS != p.OS || cf.Architecture != p.Architecture {
		return fmt.Errorf("config platform %s/%s", cf.OS, cf.Architecture)
	}
	m, err := img.Manifest()
	if err != nil {
		return err
	}
	for _, k := range []string{"org.opencontainers.image.base.name", "org.opencontainers.image.base.digest", "org.opencontainers.image.created", "org.opencontainers.image.title"} {
		if m.Annotations[k] == "" {
			return fmt.Errorf("manifest annotation %s missing: %v", k, m.Annotations)
		}
	}
	info, err := readFile(img, "info")
	if err != nil {
		return err
	}
	for _, want := range []string{
		"target=" + platform,
		"uname=" + unameOf[p.Architecture],
		"targetarch=" + p.Architecture,
	} {
		if !strings.Contains(info, want+"\n") {
			return fmt.Errorf("/info lacks %q:\n%s", want, info)
		}
	}
	return nil
}

func readFile(img v1.Image, path string) (string, error) {
	rc := mutate.Extract(img)
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return "", fmt.Errorf("/%s not found", path)
		}
		if err != nil {
			return "", err
		}
		if strings.TrimPrefix(hdr.Name, "/") == path {
			b, err := io.ReadAll(tr)
			return string(b), err
		}
	}
}

func verifyReferrers(d name.Digest) error {
	idx, err := remote.Referrers(d)
	if err != nil {
		return err
	}
	im, err := idx.IndexManifest()
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for _, r := range im.Manifests {
		found[r.Annotations["in-toto.io/predicate-type"]] = true
	}
	for _, want := range []string{"https://slsa.dev/provenance/v1", "https://spdx.dev/Document"} {
		if !found[want] {
			return fmt.Errorf("no %s attestation among %d referrers", want, len(im.Manifests))
		}
	}
	return nil
}
