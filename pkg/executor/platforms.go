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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/attest"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/progress"
	"github.com/suhdev/kaniko/pkg/version"
	"go.opentelemetry.io/otel/attribute"
)

// ParsePlatforms splits a --custom-platform value such as
// "linux/amd64,linux/arm64" into normalized platforms. An empty value is
// the platform kaniko runs on.
func ParsePlatforms(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return []string{dockerfile.BuildPlatform()}, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range strings.Split(value, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p, err := v1.ParsePlatform(s)
		if err != nil {
			return nil, fmt.Errorf("invalid platform %q: %w", s, err)
		}
		if p.OS == "" || p.Architecture == "" {
			return nil, fmt.Errorf("invalid platform %q: want os/arch[/variant]", s)
		}
		ps := p.String()
		if seen[ps] {
			return nil, fmt.Errorf("platform %s is listed twice", ps)
		}
		seen[ps] = true
		out = append(out, ps)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("invalid platform list %q", value)
	}
	return out, nil
}

// BuildPlatforms builds the Dockerfile for each of opts.Platforms in turn
// (or for opts.CustomPlatform if no list is set). Each build starts from
// a clean filesystem.
func BuildPlatforms(opts *config.KanikoOptions) ([]*BuildResult, error) {
	platforms := opts.Platforms
	if len(platforms) == 0 {
		platforms = []string{opts.CustomPlatform}
	}
	var results []*BuildResult
	for i, p := range platforms {
		o := *opts
		o.CustomPlatform = p
		if i > 0 {
			// The filesystem of the previous platform's image is deleted
			// by PrepareContainerFilesystem, whatever the user set.
			o.InitialFSUnpacked = false
		}
		if len(platforms) > 1 {
			logrus.Infof("Building for platform %s (%d of %d)", p, i+1, len(platforms))
		}
		checkEmulation(p, opts.DockerfilePath)
		if err := PrepareContainerFilesystem(&o); err != nil {
			return nil, fmt.Errorf("preparing the filesystem: %w", err)
		}
		res, err := Build(&o)
		if err != nil {
			if len(platforms) > 1 {
				return nil, fmt.Errorf("building for %s: %w", p, err)
			}
			return nil, err
		}
		results = append(results, res)
	}
	return results, nil
}

// Publish annotates the built images, writes and pushes them as DoPush
// does (one image, or an image index when several platforms were built)
// and attaches the attestations that opts ask for.
func Publish(results []*BuildResult, opts *config.KanikoOptions) (err error) {
	phase := "push"
	if opts.NoPush {
		phase = "save image"
	}
	end := progress.Current().Phase(phase, attribute.StringSlice("kaniko.destinations", opts.Destinations))
	defer func() { end(err) }()
	anns, err := ParseAnnotations(opts.Annotations)
	if err != nil {
		return err
	}
	images := make([]v1.Image, len(results))
	for i, r := range results {
		if images[i], err = AnnotateImage(r, anns, opts.DefaultAnnotations); err != nil {
			return err
		}
	}
	if len(results) == 1 {
		if hasAnnotationType(anns, AnnotationIndex) || hasAnnotationType(anns, AnnotationManifestDescriptor) {
			logrus.Warn("index and manifest-descriptor annotations are ignored: a build of one platform pushes no image index")
		}
		if err := DoPush(images[0], opts); err != nil {
			return err
		}
	} else {
		pis := make([]PlatformImage, len(results))
		for i, r := range results {
			p, err := v1.ParsePlatform(r.Platform)
			if err != nil {
				return err
			}
			pis[i] = PlatformImage{
				Image:       images[i],
				Platform:    p,
				Annotations: AnnotationsFor(anns, AnnotationManifestDescriptor, r.Platform),
			}
		}
		idx, err := NewIndex(pis, AnnotationsFor(anns, AnnotationIndex, ""))
		if err != nil {
			return err
		}
		if d, err := idx.Digest(); err == nil {
			logrus.Infof("Built image index %s for %s", d, strings.Join(opts.Platforms, ", "))
		}
		if err := DoPushIndex(idx, opts); err != nil {
			return err
		}
	}
	return pushAttestations(results, images, opts)
}

// pushAttestations attaches provenance and SBOM attestations to every
// pushed image.
func pushAttestations(results []*BuildResult, images []v1.Image, opts *config.KanikoOptions) error {
	if opts.Provenance == "" && !opts.SBOM {
		return nil
	}
	if opts.NoPush {
		logrus.Warn("Attestations are only attached to pushed images; --no-push is set, so none are made")
		return nil
	}
	repos := map[string]name.Repository{}
	var order []string
	for _, d := range opts.Destinations {
		ref, err := name.NewTag(d, name.WeakValidation)
		if err != nil {
			return err
		}
		if _, ok := repos[ref.Context().Name()]; !ok {
			repos[ref.Context().Name()] = ref.Context()
			order = append(order, ref.Context().Name())
		}
	}
	for i, r := range results {
		img := images[i]
		desc, err := partial.Descriptor(img)
		if err != nil {
			return err
		}
		var sbom *attest.SPDXDocument
		if opts.SBOM {
			cf, err := img.ConfigFile()
			if err != nil {
				return err
			}
			if sbom, err = attest.NewSBOM(img, order[0]+"@"+desc.Digest.String(), cf.Created.Time, version.Version()); err != nil {
				return err
			}
			logrus.Infof("SBOM of the %s image lists %d packages", r.Platform, len(sbom.Packages)-1)
		}
		for _, rn := range order {
			repo := repos[rn]
			var statements []attest.Statement
			if opts.Provenance != "" {
				statements = append(statements, attest.NewStatement(repo.Name(), desc.Digest, attest.ProvenancePredicateType, provenance(r, opts)))
			}
			if sbom != nil {
				statements = append(statements, attest.NewStatement(repo.Name(), desc.Digest, attest.SPDXPredicateType, sbom))
			}
			ref, ropts, err := registryRef(repo.Digest(desc.Digest.String()), &opts.RegistryOptions)
			if err != nil {
				return err
			}
			if err := attest.Push(ref.Context(), *desc, statements, ropts...); err != nil {
				return fmt.Errorf("attaching attestations to %s: %w", ref, err)
			}
			logrus.Infof("Attached %d attestation(s) to %s", len(statements), ref)
		}
	}
	return nil
}

func provenance(r *BuildResult, opts *config.KanikoOptions) attest.Provenance {
	in := attest.ProvenanceInput{
		Mode:           opts.Provenance,
		Dockerfile:     opts.DockerfileSource,
		Context:        opts.ContextSource,
		Target:         opts.Target,
		Platform:       r.Platform,
		BuildArgs:      opts.BuildArgs,
		Labels:         opts.Labels,
		BuilderID:      "https://" + version.Repository,
		BuilderVersion: version.Version(),
		StartedOn:      r.StartedOn,
		FinishedOn:     r.FinishedOn,
		Parameters: map[string]any{
			"snapshotMode":   opts.SnapshotMode,
			"reproducible":   opts.Reproducible,
			"singleSnapshot": opts.SingleSnapshot,
			"cache":          opts.Cache,
		},
	}
	if b, err := os.ReadFile(opts.DockerfilePath); err == nil {
		sum := sha256.Sum256(b)
		in.DockerfileHash = hex.EncodeToString(sum[:])
	}
	for _, d := range r.Dependencies {
		in.Images = append(in.Images, attest.ImageMaterial{Name: d.Name, Digest: d.Digest, Platform: d.Platform})
	}
	return attest.NewProvenance(in)
}

// qemuArch maps GOARCH to the name of its binfmt_misc QEMU handler.
var qemuArch = map[string]string{
	"amd64":    "x86_64",
	"386":      "i386",
	"arm64":    "aarch64",
	"arm":      "arm",
	"ppc64le":  "ppc64le",
	"s390x":    "s390x",
	"riscv64":  "riscv64",
	"mips64le": "mips64el",
	"mips64":   "mips64",
	"loong64":  "loongarch64",
}

// binfmtDir is where the kernel lists binfmt_misc handlers; tests change it.
var binfmtDir = "/proc/sys/fs/binfmt_misc"

// CanRun reports whether binaries of platform can run here: natively, or
// through a registered binfmt_misc QEMU handler.
func CanRun(platform string) bool {
	p, err := v1.ParsePlatform(platform)
	if err != nil {
		return false
	}
	if p.OS != "linux" {
		return false
	}
	if p.Architecture == runtime.GOARCH || (runtime.GOARCH == "amd64" && p.Architecture == "386") {
		return true
	}
	q, ok := qemuArch[p.Architecture]
	if !ok {
		return false
	}
	b, err := os.ReadFile(filepath.Join(binfmtDir, "qemu-"+q))
	return err == nil && strings.HasPrefix(string(b), "enabled")
}

// checkEmulation warns when the Dockerfile runs commands but binaries of
// platform cannot run here.
func checkEmulation(platform, dockerfilePath string) {
	if platform == "" || CanRun(platform) {
		return
	}
	if b, err := os.ReadFile(dockerfilePath); err == nil && !runsCommands(b) {
		return
	}
	logrus.Warnf("This machine cannot run %s binaries: RUN instructions will fail unless their stage uses FROM --platform=$BUILDPLATFORM. "+
		"Register QEMU with binfmt_misc on the host first (for example: docker run --privileged --rm tonistiigi/binfmt --install all); see docs/multi-platform.md", platform)
}

func runsCommands(dockerfile []byte) bool {
	for _, line := range strings.Split(string(dockerfile), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && strings.EqualFold(f[0], "RUN") {
			return true
		}
	}
	return false
}
