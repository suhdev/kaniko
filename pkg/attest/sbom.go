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
	"archive/tar"
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

// SPDXDocument is the part of an SPDX 2.3 JSON document kaniko writes.
type SPDXDocument struct {
	SPDXVersion       string             `json:"spdxVersion"`
	DataLicense       string             `json:"dataLicense"`
	SPDXID            string             `json:"SPDXID"`
	Name              string             `json:"name"`
	DocumentNamespace string             `json:"documentNamespace"`
	CreationInfo      SPDXCreationInfo   `json:"creationInfo"`
	Packages          []SPDXPackage      `json:"packages"`
	Relationships     []SPDXRelationship `json:"relationships"`
}

// SPDXCreationInfo is the creationInfo of an SPDX document.
type SPDXCreationInfo struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

// SPDXPackage is a package of an SPDX document.
type SPDXPackage struct {
	Name             string            `json:"name"`
	SPDXID           string            `json:"SPDXID"`
	VersionInfo      string            `json:"versionInfo,omitempty"`
	Supplier         string            `json:"supplier,omitempty"`
	DownloadLocation string            `json:"downloadLocation"`
	FilesAnalyzed    bool              `json:"filesAnalyzed"`
	LicenseConcluded string            `json:"licenseConcluded"`
	LicenseDeclared  string            `json:"licenseDeclared"`
	CopyrightText    string            `json:"copyrightText"`
	PrimaryPurpose   string            `json:"primaryPackagePurpose,omitempty"`
	SourceInfo       string            `json:"sourceInfo,omitempty"`
	ExternalRefs     []SPDXExternalRef `json:"externalRefs,omitempty"`
}

// SPDXExternalRef is an external reference, such as a package URL.
type SPDXExternalRef struct {
	Category string `json:"referenceCategory"`
	Type     string `json:"referenceType"`
	Locator  string `json:"referenceLocator"`
}

// SPDXRelationship relates two SPDX elements.
type SPDXRelationship struct {
	Element string `json:"spdxElementId"`
	Type    string `json:"relationshipType"`
	Related string `json:"relatedSpdxElement"`
}

const noAssertion = "NOASSERTION"

// Package is an OS package found in an image.
type Package struct {
	Type         string // deb or apk
	Name         string
	Version      string
	Architecture string
	Source       string
	Maintainer   string
	License      string
}

// osRelease is the distribution of an image, from /etc/os-release.
type osRelease struct {
	ID        string
	VersionID string
}

// package databases kaniko reads, without the leading slash.
const (
	dpkgStatus    = "var/lib/dpkg/status"
	dpkgStatusDir = "var/lib/dpkg/status.d/"
	apkInstalled  = "lib/apk/db/installed"
)

// ImagePackages returns the OS packages installed in img, read from the
// dpkg and apk databases, and the distribution of the image.
func ImagePackages(img v1.Image) ([]Package, osRelease, error) {
	rc := mutate.Extract(img)
	defer rc.Close()
	tr := tar.NewReader(rc)
	var pkgs []Package
	var osr osRelease
	var etcRelease, usrRelease []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, osr, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		p := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		switch {
		case p == dpkgStatus || (strings.HasPrefix(p, dpkgStatusDir) && !strings.HasSuffix(p, ".md5sums")):
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, osr, err
			}
			pkgs = append(pkgs, parseDpkgStatus(b)...)
		case p == apkInstalled:
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, osr, err
			}
			pkgs = append(pkgs, parseApkInstalled(b)...)
		case p == "etc/os-release":
			if etcRelease, err = io.ReadAll(io.LimitReader(tr, 64<<10)); err != nil {
				return nil, osr, err
			}
		case p == "usr/lib/os-release":
			if usrRelease, err = io.ReadAll(io.LimitReader(tr, 64<<10)); err != nil {
				return nil, osr, err
			}
		}
	}
	if etcRelease != nil {
		osr = parseOSRelease(etcRelease)
	} else if usrRelease != nil {
		osr = parseOSRelease(usrRelease)
	}
	sort.Slice(pkgs, func(i, j int) bool {
		if pkgs[i].Type != pkgs[j].Type {
			return pkgs[i].Type < pkgs[j].Type
		}
		if pkgs[i].Name != pkgs[j].Name {
			return pkgs[i].Name < pkgs[j].Name
		}
		return pkgs[i].Version < pkgs[j].Version
	})
	return pkgs, osr, nil
}

// paragraphs splits a dpkg or apk database into its records, as maps of
// field name to value. sep separates a field name from its value.
func paragraphs(b []byte, sep string) []map[string]string {
	var out []map[string]string
	cur := map[string]string{}
	last := ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				out = append(out, cur)
			}
			cur, last = map[string]string{}, ""
			continue
		}
		if (line[0] == ' ' || line[0] == '\t') && last != "" {
			continue // continuation line of a multi-line field
		}
		k, v, ok := strings.Cut(line, sep)
		if !ok {
			continue
		}
		last = k
		cur[k] = strings.TrimSpace(v)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func parseDpkgStatus(b []byte) []Package {
	var pkgs []Package
	for _, p := range paragraphs(b, ":") {
		if p["Package"] == "" {
			continue
		}
		// Distroless images keep one status file per package without a
		// Status field; those are installed.
		if s, ok := p["Status"]; ok && !strings.HasSuffix(s, " installed") {
			continue
		}
		src := p["Source"]
		if i := strings.Index(src, " "); i >= 0 {
			src = src[:i]
		}
		pkgs = append(pkgs, Package{
			Type:         "deb",
			Name:         p["Package"],
			Version:      p["Version"],
			Architecture: p["Architecture"],
			Source:       src,
			Maintainer:   p["Maintainer"],
		})
	}
	return pkgs
}

func parseApkInstalled(b []byte) []Package {
	var pkgs []Package
	for _, p := range paragraphs(b, ":") {
		if p["P"] == "" {
			continue
		}
		pkgs = append(pkgs, Package{
			Type:         "apk",
			Name:         p["P"],
			Version:      p["V"],
			Architecture: p["A"],
			Source:       p["o"],
			Maintainer:   p["m"],
			License:      p["L"],
		})
	}
	return pkgs
}

func parseOSRelease(b []byte) osRelease {
	var r osRelease
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, "\"'")
		switch k {
		case "ID":
			r.ID = v
		case "VERSION_ID":
			r.VersionID = v
		}
	}
	return r
}

// PURL returns the package URL of p.
func (p Package) PURL(osr osRelease) string {
	ns := osr.ID
	if ns == "" {
		ns = map[string]string{"deb": "debian", "apk": "alpine"}[p.Type]
	}
	u := fmt.Sprintf("pkg:%s/%s/%s@%s", p.Type, ns, url.PathEscape(p.Name), url.PathEscape(p.Version))
	q := url.Values{}
	if p.Architecture != "" {
		q.Set("arch", p.Architecture)
	}
	if osr.ID != "" && osr.VersionID != "" {
		q.Set("distro", osr.ID+"-"+osr.VersionID)
	}
	if p.Source != "" && p.Source != p.Name {
		if p.Type == "apk" {
			q.Set("origin", p.Source)
		} else {
			q.Set("upstream", p.Source)
		}
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// NewSBOM returns an SPDX document that lists the OS packages of img.
// imageName names the image (repository and digest); created is the
// creation time of the image, so that a reproducible image gets a
// reproducible SBOM.
func NewSBOM(img v1.Image, imageName string, created time.Time, kanikoVersion string) (*SPDXDocument, error) {
	pkgs, osr, err := ImagePackages(img)
	if err != nil {
		return nil, fmt.Errorf("reading the packages of the image: %w", err)
	}
	digest, err := img.Digest()
	if err != nil {
		return nil, err
	}
	doc := &SPDXDocument{
		SPDXVersion:       "SPDX-2.3",
		DataLicense:       "CC0-1.0",
		SPDXID:            "SPDXRef-DOCUMENT",
		Name:              imageName,
		DocumentNamespace: "https://github.com/suhdev/kaniko/sbom/" + digest.Hex,
		CreationInfo: SPDXCreationInfo{
			Created:  created.UTC().Format(time.RFC3339),
			Creators: []string{"Tool: kaniko-" + kanikoVersion},
		},
	}
	imageID := "SPDXRef-Image"
	doc.Packages = append(doc.Packages, SPDXPackage{
		Name:             imageName,
		SPDXID:           imageID,
		VersionInfo:      digest.String(),
		DownloadLocation: noAssertion,
		LicenseConcluded: noAssertion,
		LicenseDeclared:  noAssertion,
		CopyrightText:    noAssertion,
		PrimaryPurpose:   "CONTAINER",
	})
	doc.Relationships = append(doc.Relationships, SPDXRelationship{Element: doc.SPDXID, Type: "DESCRIBES", Related: imageID})
	seen := map[string]bool{}
	for i, p := range pkgs {
		purl := p.PURL(osr)
		if seen[purl] {
			continue
		}
		seen[purl] = true
		id := fmt.Sprintf("SPDXRef-Package-%s-%d", p.Type, i)
		sp := SPDXPackage{
			Name:             p.Name,
			SPDXID:           id,
			VersionInfo:      p.Version,
			DownloadLocation: noAssertion,
			LicenseConcluded: noAssertion,
			LicenseDeclared:  noAssertion,
			CopyrightText:    noAssertion,
			PrimaryPurpose:   "LIBRARY",
			ExternalRefs:     []SPDXExternalRef{{Category: "PACKAGE-MANAGER", Type: "purl", Locator: purl}},
		}
		if p.Maintainer != "" {
			sp.Supplier = "Person: " + p.Maintainer
		}
		if p.License != "" && validLicense(p.License) {
			sp.LicenseDeclared = p.License
		}
		if p.Source != "" && p.Source != p.Name {
			sp.SourceInfo = "built from " + p.Type + " source package " + p.Source
		}
		doc.Packages = append(doc.Packages, sp)
		doc.Relationships = append(doc.Relationships, SPDXRelationship{Element: imageID, Type: "CONTAINS", Related: id})
	}
	return doc, nil
}

// validLicense reports whether an apk license field looks like an SPDX
// expression kaniko can pass on (words, ., -, + and the AND/OR/WITH
// operators); anything else stays NOASSERTION.
func validLicense(l string) bool {
	for _, c := range l {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune(".-+ ", c):
		default:
			return false
		}
	}
	// "MIT BSD" is not an SPDX expression: licenses and operators alternate.
	for i, tok := range strings.Fields(l) {
		op := tok == "AND" || tok == "OR" || tok == "WITH"
		if op != (i%2 == 1) {
			return false
		}
	}
	return len(strings.Fields(l))%2 == 1
}
