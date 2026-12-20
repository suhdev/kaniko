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
	"fmt"
	"maps"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/sirupsen/logrus"
)

// Annotation types of --annotation, as in docker buildx.
const (
	AnnotationManifest           = "manifest"
	AnnotationIndex              = "index"
	AnnotationManifestDescriptor = "manifest-descriptor"
)

// OCI annotation keys kaniko sets by default.
const (
	AnnotationCreated    = "org.opencontainers.image.created"
	AnnotationBaseName   = "org.opencontainers.image.base.name"
	AnnotationBaseDigest = "org.opencontainers.image.base.digest"
	ociAnnotationPrefix  = "org.opencontainers.image."
)

// Annotation is one parsed --annotation value.
type Annotation struct {
	// Types are the places the annotation goes to (manifest, index or
	// manifest-descriptor).
	Types []string
	// Platform limits a manifest or manifest-descriptor annotation to the
	// image of one platform, as in manifest[linux/arm64]:key=value.
	Platform string
	Key      string
	Value    string
}

// ParseAnnotations parses --annotation values of the form
// [type[,type...][platform]:]key=value. Without a type the annotation goes
// on the image manifest.
func ParseAnnotations(values []string) ([]Annotation, error) {
	var anns []Annotation
	for _, v := range values {
		kv, value, ok := strings.Cut(v, "=")
		if !ok || kv == "" {
			return nil, fmt.Errorf("invalid annotation %q: expected [type:]key=value", v)
		}
		a := Annotation{Types: []string{AnnotationManifest}, Key: kv, Value: value}
		if prefix, key, ok := strings.Cut(kv, ":"); ok {
			types, platform, err := parseAnnotationTypes(prefix)
			if err != nil {
				return nil, fmt.Errorf("invalid annotation %q: %w", v, err)
			}
			if key == "" {
				return nil, fmt.Errorf("invalid annotation %q: empty key", v)
			}
			a.Types, a.Platform, a.Key = types, platform, key
		}
		anns = append(anns, a)
	}
	return anns, nil
}

func parseAnnotationTypes(prefix string) ([]string, string, error) {
	platform := ""
	if i := strings.Index(prefix, "["); i >= 0 {
		if !strings.HasSuffix(prefix, "]") {
			return nil, "", fmt.Errorf("unterminated platform in %q", prefix)
		}
		p, err := v1.ParsePlatform(prefix[i+1 : len(prefix)-1])
		if err != nil {
			return nil, "", err
		}
		platform = p.String()
		prefix = prefix[:i]
	}
	var types []string
	for _, t := range strings.Split(prefix, ",") {
		switch t {
		case AnnotationManifest, AnnotationIndex, AnnotationManifestDescriptor:
			types = append(types, t)
		default:
			return nil, "", fmt.Errorf("unknown annotation type %q (want manifest, index or manifest-descriptor)", t)
		}
	}
	if platform != "" {
		for _, t := range types {
			if t == AnnotationIndex {
				return nil, "", fmt.Errorf("an index annotation cannot be limited to a platform")
			}
		}
	}
	return types, platform, nil
}

// AnnotationsFor returns the annotations of type typ that apply to the
// image of platform ("" for index annotations).
func AnnotationsFor(anns []Annotation, typ, platform string) map[string]string {
	out := map[string]string{}
	for _, a := range anns {
		if a.Platform != "" && platform != "" && !samePlatform(a.Platform, platform) {
			continue
		}
		for _, t := range a.Types {
			if t == typ {
				out[a.Key] = a.Value
			}
		}
	}
	return out
}

func samePlatform(a, b string) bool {
	pa, errA := v1.ParsePlatform(a)
	pb, errB := v1.ParsePlatform(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return pa.Equals(*pb)
}

// hasAnnotationType reports whether any annotation goes to typ.
func hasAnnotationType(anns []Annotation, typ string) bool {
	for _, a := range anns {
		for _, t := range a.Types {
			if t == typ {
				return true
			}
		}
	}
	return false
}

// DefaultAnnotations returns the org.opencontainers.image.* annotations
// kaniko puts on the manifest of a built image: when it was created, its
// base image, and the org.opencontainers.image.* labels that the build set
// (labels inherited unchanged from the base image are left out).
func DefaultAnnotations(res *BuildResult) (map[string]string, error) {
	anns := map[string]string{}
	cf, err := res.Image.ConfigFile()
	if err != nil {
		return nil, err
	}
	for k, v := range cf.Config.Labels {
		if !strings.HasPrefix(k, ociAnnotationPrefix) {
			continue
		}
		if base, ok := res.BaseLabels[k]; ok && base == v {
			continue
		}
		anns[k] = v
	}
	if !cf.Created.IsZero() {
		anns[AnnotationCreated] = cf.Created.UTC().Format(time.RFC3339)
	}
	if res.Base != nil {
		anns[AnnotationBaseName] = res.Base.Name
		anns[AnnotationBaseDigest] = res.Base.Digest
	}
	return anns, nil
}

// AnnotateImage puts the default annotations (if enabled) and the manifest
// annotations of --annotation on the built image. Annotations need an OCI
// manifest: an image with Docker media types is converted when the user
// asked for annotations, and only gets no default annotations otherwise.
func AnnotateImage(res *BuildResult, anns []Annotation, defaults bool) (v1.Image, error) {
	user := AnnotationsFor(anns, AnnotationManifest, res.Platform)
	all := map[string]string{}
	if defaults {
		d, err := DefaultAnnotations(res)
		if err != nil {
			return nil, err
		}
		maps.Copy(all, d)
	}
	maps.Copy(all, user)
	if len(all) == 0 {
		return res.Image, nil
	}
	img := res.Image
	mt, err := img.MediaType()
	if err != nil {
		return nil, err
	}
	if mt != types.OCIManifestSchema1 {
		if len(user) == 0 {
			logrus.Debugf("Not adding default annotations to an image with media type %s", mt)
			return img, nil
		}
		logrus.Infof("Converting the image to OCI media types, which annotations need")
		if img, err = ToOCI(img); err != nil {
			return nil, fmt.Errorf("converting the image to OCI media types: %w", err)
		}
	}
	if defaults {
		// The manifest annotations of the base image describe the base
		// image (its source, version and so on), not this one; docker
		// buildx does not keep them either.
		if img, err = rebuild(img, ""); err != nil {
			return nil, err
		}
	}
	annotated, ok := mutate.Annotations(img, all).(v1.Image)
	if !ok {
		return nil, fmt.Errorf("annotating the image")
	}
	return annotated, nil
}

// ToOCI returns img with OCI media types for its manifest, config and
// layers. The layers and the config are unchanged.
func ToOCI(img v1.Image) (v1.Image, error) {
	mt, err := img.MediaType()
	if err != nil {
		return nil, err
	}
	if mt == types.OCIManifestSchema1 {
		return img, nil
	}
	return rebuild(img, types.OCIManifestSchema1)
}

// rebuild returns img with a new manifest that has no annotations, and OCI
// media types if mt is types.OCIManifestSchema1 (the media types of img
// otherwise). The layers and the config file are unchanged.
func rebuild(img v1.Image, mt types.MediaType) (v1.Image, error) {
	m, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	if mt == "" && len(m.Annotations) == 0 {
		return img, nil
	}
	toOCI := mt == types.OCIManifestSchema1
	if mt == "" {
		mt = m.MediaType
	}
	configMT := m.Config.MediaType
	if toOCI {
		configMT = types.OCIConfigJSON
	}
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	adds := make([]mutate.Addendum, 0, len(layers))
	for _, l := range layers {
		lmt, err := l.MediaType()
		if err != nil {
			return nil, err
		}
		if toOCI {
			lmt = ociLayerMediaType(lmt)
		}
		adds = append(adds, mutate.Addendum{Layer: l, MediaType: lmt})
	}
	base := mutate.ConfigMediaType(mutate.MediaType(empty.Image, mt), configMT)
	out, err := mutate.Append(base, adds...)
	if err != nil {
		return nil, err
	}
	// The config file (with its history and diff IDs) is kept as it was.
	return mutate.ConfigFile(out, cf)
}

func ociLayerMediaType(mt types.MediaType) types.MediaType {
	switch mt {
	case types.DockerLayer:
		return types.OCILayer
	case types.DockerForeignLayer:
		return types.OCIRestrictedLayer
	case types.DockerUncompressedLayer:
		return types.OCIUncompressedLayer
	default:
		return mt
	}
}
