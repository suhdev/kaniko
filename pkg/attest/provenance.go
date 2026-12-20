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
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
)

// Provenance modes.
const (
	// ProvenanceMin records the build inputs, but only the names of build
	// arguments, which can hold secrets.
	ProvenanceMin = "min"
	// ProvenanceMax also records the values of build arguments.
	ProvenanceMax = "max"
)

// BuildType identifies the meaning of the parameters of kaniko provenance.
const BuildType = "https://github.com/suhdev/kaniko/blob/main/docs/attestations.md#provenance-v1"

// Material is an input of the build: an image, the Dockerfile or the
// build context.
type Material struct {
	URI    string            `json:"uri"`
	Digest map[string]string `json:"digest,omitempty"`
}

// ProvenanceInput describes a build for its provenance.
type ProvenanceInput struct {
	Mode           string
	Dockerfile     string
	DockerfileHash string // sha256 hex of the Dockerfile
	Context        string
	Target         string
	Platform       string
	BuildArgs      []string // KEY=value
	Labels         []string
	Images         []ImageMaterial
	BuilderID      string
	BuilderVersion string
	StartedOn      time.Time
	FinishedOn     time.Time
	// Parameters are kaniko settings that change the image, such as
	// snapshotMode or reproducible.
	Parameters map[string]any
}

// ImageMaterial is an image the build pulled.
type ImageMaterial struct {
	Name     string
	Digest   string // algorithm:hex
	Platform string
}

// Provenance is a SLSA v1 provenance predicate.
type Provenance struct {
	BuildDefinition BuildDefinition `json:"buildDefinition"`
	RunDetails      RunDetails      `json:"runDetails"`
}

// BuildDefinition is the buildDefinition of SLSA v1 provenance.
type BuildDefinition struct {
	BuildType            string         `json:"buildType"`
	ExternalParameters   map[string]any `json:"externalParameters"`
	InternalParameters   map[string]any `json:"internalParameters,omitempty"`
	ResolvedDependencies []Material     `json:"resolvedDependencies,omitempty"`
}

// RunDetails is the runDetails of SLSA v1 provenance.
type RunDetails struct {
	Builder  Builder       `json:"builder"`
	Metadata BuildMetadata `json:"metadata"`
}

// Builder identifies the builder.
type Builder struct {
	ID      string            `json:"id"`
	Version map[string]string `json:"version,omitempty"`
}

// BuildMetadata is the metadata of a run.
type BuildMetadata struct {
	InvocationID string     `json:"invocationId,omitempty"`
	StartedOn    *time.Time `json:"startedOn,omitempty"`
	FinishedOn   *time.Time `json:"finishedOn,omitempty"`
}

// NewProvenance returns the SLSA v1 provenance predicate of a build.
func NewProvenance(in ProvenanceInput) Provenance {
	ext := map[string]any{
		"dockerfile": in.Dockerfile,
		"platform":   in.Platform,
	}
	if in.Context != "" {
		ext["context"] = redactURL(in.Context)
	}
	if in.Target != "" {
		ext["target"] = in.Target
	}
	if len(in.BuildArgs) > 0 {
		if in.Mode == ProvenanceMax {
			args := map[string]string{}
			for _, a := range in.BuildArgs {
				k, v, _ := strings.Cut(a, "=")
				args[k] = v
			}
			ext["buildArgs"] = args
		} else {
			var names []string
			for _, a := range in.BuildArgs {
				k, _, _ := strings.Cut(a, "=")
				names = append(names, k)
			}
			sort.Strings(names)
			ext["buildArgNames"] = names
		}
	}
	if len(in.Labels) > 0 {
		labels := map[string]string{}
		for _, l := range in.Labels {
			k, v, _ := strings.Cut(l, "=")
			labels[k] = v
		}
		ext["labels"] = labels
	}

	var deps []Material
	if in.DockerfileHash != "" {
		deps = append(deps, Material{URI: "file:" + in.Dockerfile, Digest: map[string]string{"sha256": in.DockerfileHash}})
	}
	if c := contextMaterial(in.Context); c != nil {
		deps = append(deps, *c)
	}
	for _, img := range in.Images {
		deps = append(deps, imageMaterial(img))
	}

	p := Provenance{
		BuildDefinition: BuildDefinition{
			BuildType:            BuildType,
			ExternalParameters:   ext,
			InternalParameters:   in.Parameters,
			ResolvedDependencies: deps,
		},
		RunDetails: RunDetails{
			Builder: Builder{ID: in.BuilderID},
			Metadata: BuildMetadata{
				InvocationID: invocationID(),
			},
		},
	}
	if in.BuilderVersion != "" {
		p.RunDetails.Builder.Version = map[string]string{"kaniko": in.BuilderVersion}
	}
	if !in.StartedOn.IsZero() {
		t := in.StartedOn.UTC()
		p.RunDetails.Metadata.StartedOn = &t
	}
	if !in.FinishedOn.IsZero() {
		t := in.FinishedOn.UTC()
		p.RunDetails.Metadata.FinishedOn = &t
	}
	return p
}

// imageMaterial returns the package URL of an image, as docker buildx
// writes it: pkg:docker/<name>@<tag or digest>?platform=<platform>.
func imageMaterial(img ImageMaterial) Material {
	m := Material{URI: "pkg:docker/" + img.Name}
	if ref, err := name.ParseReference(img.Name, name.WeakValidation); err == nil {
		repo := ref.Context().RepositoryStr()
		if reg := ref.Context().RegistryStr(); reg != name.DefaultRegistry {
			repo = reg + "/" + repo
		} else {
			repo = strings.TrimPrefix(repo, "library/")
		}
		m.URI = "pkg:docker/" + repo + "@" + ref.Identifier()
	}
	if img.Platform != "" {
		m.URI += "?platform=" + url.QueryEscape(img.Platform)
	}
	if alg, hex, ok := strings.Cut(img.Digest, ":"); ok {
		m.Digest = map[string]string{alg: hex}
	}
	return m
}

// contextMaterial returns the build context as a material if it is remote.
func contextMaterial(ctx string) *Material {
	if !strings.Contains(ctx, "://") {
		return nil
	}
	m := &Material{URI: redactURL(ctx)}
	if strings.HasPrefix(ctx, "git://") {
		// git://host/repo.git#ref[:sha] -- a full commit hash after # is
		// recorded as the digest.
		if _, frag, ok := strings.Cut(ctx, "#"); ok {
			for _, part := range strings.Split(frag, ":") {
				if isCommitHash(part) {
					m.Digest = map[string]string{"gitCommit": part}
				}
			}
		}
	}
	return m
}

func isCommitHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// redactURL removes credentials from a URL such as
// git://user:token@host/repo.
func redactURL(s string) string {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return s
	}
	host, path, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if path == "" && !strings.Contains(rest, "/") {
		return scheme + "://" + host
	}
	return scheme + "://" + host + "/" + path
}

// invocationID names the CI run that ran kaniko, if kaniko can tell.
func invocationID() string {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		server, repo, run := os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID")
		if server != "" && repo != "" && run != "" {
			id := server + "/" + repo + "/actions/runs/" + run
			if a := os.Getenv("GITHUB_RUN_ATTEMPT"); a != "" {
				id += "/attempts/" + a
			}
			return id
		}
	}
	if u := os.Getenv("CI_JOB_URL"); u != "" { // GitLab
		return u
	}
	if u := os.Getenv("BUILD_URL"); u != "" { // Jenkins
		return u
	}
	return ""
}
