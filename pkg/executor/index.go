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
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/creds"
	"github.com/suhdev/kaniko/pkg/util"
)

// PlatformImage is the image of one platform in an image index.
type PlatformImage struct {
	Image    v1.Image
	Platform *v1.Platform
	// Annotations go on the descriptor of the image in the index.
	Annotations map[string]string
}

// NewIndex returns an image index of images. It is an OCI image index,
// unless every image has Docker media types and the index has no
// annotations, in which case it is a Docker manifest list.
func NewIndex(images []PlatformImage, annotations map[string]string) (v1.ImageIndex, error) {
	if len(images) == 0 {
		return nil, fmt.Errorf("an image index needs at least one image")
	}
	mt := types.DockerManifestList
	if len(annotations) > 0 {
		mt = types.OCIImageIndex
	}
	seen := map[string]bool{}
	adds := make([]mutate.IndexAddendum, 0, len(images))
	for _, pi := range images {
		imt, err := pi.Image.MediaType()
		if err != nil {
			return nil, err
		}
		if imt == types.OCIManifestSchema1 {
			mt = types.OCIImageIndex
		}
		p := pi.Platform
		if p == nil {
			if p, err = imagePlatform(pi.Image); err != nil {
				return nil, err
			}
		}
		if seen[p.String()] {
			return nil, fmt.Errorf("two images for platform %s", p)
		}
		seen[p.String()] = true
		if len(pi.Annotations) > 0 {
			mt = types.OCIImageIndex
		}
		add, err := withoutArtifactType(pi.Image)
		if err != nil {
			return nil, err
		}
		adds = append(adds, mutate.IndexAddendum{
			Add: add,
			Descriptor: v1.Descriptor{
				Platform:    p,
				Annotations: pi.Annotations,
			},
		})
	}
	idx := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, mt), adds...)
	if len(annotations) > 0 {
		annotated, ok := mutate.Annotations(idx, annotations).(v1.ImageIndex)
		if !ok {
			return nil, fmt.Errorf("annotating the image index")
		}
		idx = annotated
	}
	return idx, nil
}

// describedImage is an image with a fixed descriptor.
type describedImage struct {
	v1.Image
	desc v1.Descriptor
}

func (d describedImage) Descriptor() (*v1.Descriptor, error) { return &d.desc, nil }

// withoutArtifactType returns img with a descriptor that has no
// artifactType and no annotations: go-containerregistry fills them in from
// the config media type and the image manifest, but the images of an index
// are not artifacts, and descriptor annotations are only the
// manifest-descriptor ones.
func withoutArtifactType(img v1.Image) (v1.Image, error) {
	d, err := partial.Descriptor(img)
	if err != nil {
		return nil, err
	}
	d.ArtifactType = ""
	d.Annotations = nil
	return describedImage{Image: img, desc: *d}, nil
}

// imagePlatform returns the platform in the config file of img.
func imagePlatform(img v1.Image) (*v1.Platform, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("reading the image config: %w", err)
	}
	if p := cf.Platform(); p != nil && p.OS != "" && p.Architecture != "" {
		return p, nil
	}
	return nil, fmt.Errorf("the image config does not name its platform")
}

// registryRef returns ref with the registry marked insecure if the options
// say so, and the remote options to use with it.
func registryRef(ref name.Reference, opts *config.RegistryOptions) (name.Reference, []remote.Option, error) {
	registryName := ref.Context().RegistryStr()
	if opts.Insecure || opts.InsecureRegistries.Contains(registryName) {
		reg, err := name.NewRegistry(registryName, name.WeakValidation, name.Insecure)
		if err != nil {
			return nil, nil, err
		}
		switch r := ref.(type) {
		case name.Tag:
			r.Repository.Registry = reg
			ref = r
		case name.Digest:
			r.Repository.Registry = reg
			ref = r
		}
	}
	rt, err := util.MakeTransport(*opts, registryName)
	if err != nil {
		return nil, nil, fmt.Errorf("making transport for registry %q: %w", registryName, err)
	}
	return ref, append([]remote.Option{
		remote.WithAuthFromKeychain(creds.GetKeychain()),
		remote.WithTransport(&withUserAgent{t: newRetry(rt, transport.WithRetryBackoff(opts.RetryPolicy().Backoff()))}),
	}, opts.RetryPolicy().RemoteOptions()...), nil
}

// ManifestSources returns the images that `executor manifest` puts in an
// index. A source is an image reference (repo:tag or repo@digest) or the
// contents of a digest file: a bare digest, which is looked up in
// defaultRepo, or name@digest lines as --image-name-with-digest-file
// writes them. A source that is itself an index contributes each of its
// images.
func ManifestSources(refs, digestFiles []string, defaultRepo name.Repository, opts *config.RegistryOptions) ([]PlatformImage, error) {
	all := append([]string{}, refs...)
	for _, f := range digestFiles {
		names, err := readDigestFile(f, defaultRepo)
		if err != nil {
			return nil, err
		}
		all = append(all, names...)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no images given")
	}
	var images []PlatformImage
	for _, s := range all {
		ref, err := name.ParseReference(s, name.WeakValidation)
		if err != nil {
			return nil, fmt.Errorf("parsing image reference %q: %w", s, err)
		}
		ref, ropts, err := registryRef(ref, opts)
		if err != nil {
			return nil, err
		}
		desc, err := remote.Get(ref, ropts...)
		if err != nil {
			return nil, fmt.Errorf("getting %s: %w", ref, err)
		}
		if desc.MediaType.IsIndex() {
			idx, err := desc.ImageIndex()
			if err != nil {
				return nil, err
			}
			im, err := idx.IndexManifest()
			if err != nil {
				return nil, err
			}
			for _, d := range im.Manifests {
				if !d.MediaType.IsImage() || d.Platform == nil || d.Platform.OS == "unknown" {
					// Attestation manifests of docker buildx have the
					// platform unknown/unknown.
					continue
				}
				img, err := idx.Image(d.Digest)
				if err != nil {
					return nil, err
				}
				images = append(images, PlatformImage{Image: img, Platform: d.Platform, Annotations: d.Annotations})
			}
			continue
		}
		img, err := desc.Image()
		if err != nil {
			return nil, err
		}
		p, err := imagePlatform(img)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ref, err)
		}
		logrus.Infof("Adding %s (%s)", ref, p)
		images = append(images, PlatformImage{Image: img, Platform: p})
	}
	return images, nil
}

// readDigestFile reads a file written by --digest-file or
// --image-name-with-digest-file and returns the image references in it.
func readDigestFile(path string, defaultRepo name.Repository) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var refs []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "sha256:") {
			if defaultRepo.RepositoryStr() == "" {
				return nil, fmt.Errorf("%s holds a bare digest; set --destination so that kaniko knows its repository", path)
			}
			line = defaultRepo.Digest(line).String()
		}
		refs = append(refs, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	return refs, nil
}
