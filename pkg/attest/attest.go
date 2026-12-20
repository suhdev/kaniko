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

// Package attest makes in-toto attestations (SLSA provenance and SPDX
// SBOMs) for built images and attaches them to the images in a registry
// as OCI referrers, so that `oras discover` and the OCI referrers API
// list them.
package attest

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Media types and annotation keys of attestations.
const (
	// InTotoMediaType is the media type of an in-toto statement and the
	// artifact type of the referrer manifest that holds it.
	InTotoMediaType types.MediaType = "application/vnd.in-toto+json"
	// EmptyMediaType is the media type of the empty config of an OCI
	// artifact.
	EmptyMediaType types.MediaType = "application/vnd.oci.empty.v1+json"
	// PredicateTypeAnnotation names the predicate type of the statement in
	// a referrer manifest and its layer.
	PredicateTypeAnnotation = "in-toto.io/predicate-type"

	StatementType           = "https://in-toto.io/Statement/v1"
	ProvenancePredicateType = "https://slsa.dev/provenance/v1"
	SPDXPredicateType       = "https://spdx.dev/Document"
)

// Subject is the subject of an in-toto statement.
type Subject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// Statement is an in-toto v1 statement.
type Statement struct {
	Type          string    `json:"_type"`
	Subject       []Subject `json:"subject"`
	PredicateType string    `json:"predicateType"`
	Predicate     any       `json:"predicate"`
}

// NewStatement returns a statement about the image with the given digest
// in repo.
func NewStatement(repo string, digest v1.Hash, predicateType string, predicate any) Statement {
	return Statement{
		Type:          StatementType,
		Subject:       []Subject{{Name: repo, Digest: map[string]string{digest.Algorithm: digest.Hex}}},
		PredicateType: predicateType,
		Predicate:     predicate,
	}
}

// emptyJSON is the content of the empty config of an OCI artifact.
var emptyJSON = []byte("{}")

type artifactManifest struct {
	SchemaVersion int64             `json:"schemaVersion"`
	MediaType     types.MediaType   `json:"mediaType"`
	ArtifactType  string            `json:"artifactType"`
	Config        v1.Descriptor     `json:"config"`
	Layers        []v1.Descriptor   `json:"layers"`
	Subject       *v1.Descriptor    `json:"subject"`
	Annotations   map[string]string `json:"annotations,omitempty"`
}

type rawManifest struct {
	raw []byte
	mt  types.MediaType
}

func (r rawManifest) RawManifest() ([]byte, error)        { return r.raw, nil }
func (r rawManifest) MediaType() (types.MediaType, error) { return r.mt, nil }

// Manifest returns the referrer manifest that attaches the statement to
// subject, and the blobs it refers to.
func Manifest(st Statement, subject v1.Descriptor) ([]byte, []v1.Layer, error) {
	body, err := json.Marshal(st)
	if err != nil {
		return nil, nil, err
	}
	statement := static.NewLayer(body, InTotoMediaType)
	config := static.NewLayer(emptyJSON, EmptyMediaType)
	sd, err := descriptor(statement, InTotoMediaType)
	if err != nil {
		return nil, nil, err
	}
	sd.Annotations = map[string]string{PredicateTypeAnnotation: st.PredicateType}
	cd, err := descriptor(config, EmptyMediaType)
	if err != nil {
		return nil, nil, err
	}
	cd.Data = emptyJSON
	sub := v1.Descriptor{MediaType: subject.MediaType, Digest: subject.Digest, Size: subject.Size}
	m := artifactManifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		ArtifactType:  string(InTotoMediaType),
		Config:        cd,
		Layers:        []v1.Descriptor{sd},
		Subject:       &sub,
		Annotations:   map[string]string{PredicateTypeAnnotation: st.PredicateType},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	return raw, []v1.Layer{config, statement}, nil
}

func descriptor(l v1.Layer, mt types.MediaType) (v1.Descriptor, error) {
	d, err := l.Digest()
	if err != nil {
		return v1.Descriptor{}, err
	}
	size, err := l.Size()
	if err != nil {
		return v1.Descriptor{}, err
	}
	return v1.Descriptor{MediaType: mt, Digest: d, Size: size}, nil
}

// Push attaches the statements to the image subject in repo as OCI
// referrers. On a registry without the referrers API, go-containerregistry
// keeps the referrers in the sha256-<digest> fallback tag instead.
func Push(repo name.Repository, subject v1.Descriptor, statements []Statement, opts ...remote.Option) error {
	for _, st := range statements {
		raw, blobs, err := Manifest(st, subject)
		if err != nil {
			return err
		}
		for _, b := range blobs {
			if err := remote.WriteLayer(repo, b, opts...); err != nil {
				return fmt.Errorf("uploading attestation blob: %w", err)
			}
		}
		h, _, err := v1.SHA256(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if err := remote.Put(repo.Digest(h.String()), rawManifest{raw: raw, mt: types.OCIManifestSchema1}, opts...); err != nil {
			return fmt.Errorf("pushing %s attestation: %w", st.PredicateType, err)
		}
	}
	return nil
}
