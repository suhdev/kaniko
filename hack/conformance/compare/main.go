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

// Command compare reports the differences between two images saved as docker
// tarballs (docker save, docker buildx --output type=docker, kaniko --tar-path):
// the flattened filesystems (type, mode, owner, link target and content, but not
// timestamps) and the parts of the config a Dockerfile controls.
//
// It exits 0 when the images match, 1 when they differ and 2 on errors.
package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

type entry struct {
	Type     string
	Mode     string
	UID, GID int
	Link     string
	Digest   string
}

func (e entry) String() string {
	s := fmt.Sprintf("%s %s %d:%d", e.Type, e.Mode, e.UID, e.GID)
	if e.Link != "" {
		s += " -> " + e.Link
	}
	if e.Digest != "" {
		s += " " + e.Digest[:12]
	}
	return s
}

func main() {
	ignore := flag.String("ignore", "", "comma-separated path prefixes to leave out of the filesystem comparison")
	// BuildKit leaves the mount points of /proc and /sys behind as empty
	// directories after a RUN; they never hold content in an image.
	ignoreMountpoints := flag.Bool("ignore-mountpoints", true, "leave /proc and /sys out of the comparison")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s [-ignore=/a,/b] <expected.tar> <actual.tar>\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}
	var prefixes []string
	for _, p := range strings.Split(*ignore, ",") {
		if p = strings.TrimSpace(p); p != "" {
			prefixes = append(prefixes, path.Clean("/"+p))
		}
	}

	if *ignoreMountpoints {
		prefixes = append(prefixes, "/proc", "/sys")
	}

	diffs, err := compare(flag.Arg(0), flag.Arg(1), prefixes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
	if len(diffs) == 0 {
		fmt.Println("images match")
		return
	}
	for _, d := range diffs {
		fmt.Println(d)
	}
	os.Exit(1)
}

func compare(expectedPath, actualPath string, ignore []string) ([]string, error) {
	expected, err := tarball.ImageFromPath(expectedPath, nil)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", expectedPath, err)
	}
	actual, err := tarball.ImageFromPath(actualPath, nil)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", actualPath, err)
	}

	var diffs []string
	cfgDiffs, err := compareConfig(expected, actual)
	if err != nil {
		return nil, err
	}
	diffs = append(diffs, cfgDiffs...)

	ef, err := files(expected, ignore)
	if err != nil {
		return nil, fmt.Errorf("reading files of %s: %w", expectedPath, err)
	}
	af, err := files(actual, ignore)
	if err != nil {
		return nil, fmt.Errorf("reading files of %s: %w", actualPath, err)
	}
	var paths []string
	for p := range ef {
		paths = append(paths, p)
	}
	for p := range af {
		if _, ok := ef[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		e, inE := ef[p]
		a, inA := af[p]
		switch {
		case !inA:
			diffs = append(diffs, fmt.Sprintf("file %s: missing (expected %s)", p, e))
		case !inE:
			diffs = append(diffs, fmt.Sprintf("file %s: unexpected (%s)", p, a))
		case e != a:
			diffs = append(diffs, fmt.Sprintf("file %s: expected %s, got %s", p, e, a))
		}
	}
	return diffs, nil
}

// files returns the entries of the flattened filesystem of img.
func files(img v1.Image, ignore []string) (map[string]entry, error) {
	rc := mutate.Extract(img)
	defer rc.Close()
	out := map[string]entry{}
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		name := path.Clean("/" + hdr.Name)
		if name == "/" || ignored(name, ignore) {
			continue
		}
		e := entry{
			Mode: fmt.Sprintf("%04o", hdr.Mode&0o7777),
			UID:  hdr.Uid,
			GID:  hdr.Gid,
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			e.Type = "dir"
		case tar.TypeSymlink:
			e.Type = "symlink"
			e.Link = hdr.Linkname
		case tar.TypeLink:
			e.Type = "hardlink"
			e.Link = path.Clean("/" + hdr.Linkname)
		case tar.TypeReg:
			e.Type = "file"
			h := sha256.New()
			if _, err := io.Copy(h, tr); err != nil {
				return nil, err
			}
			e.Digest = hex.EncodeToString(h.Sum(nil))
		default:
			e.Type = fmt.Sprintf("type-%c", hdr.Typeflag)
		}
		out[name] = e
	}
}

func ignored(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if name == p || strings.HasPrefix(name, p+"/") {
			return true
		}
	}
	return false
}

// compareConfig compares the config fields a Dockerfile sets.
func compareConfig(expected, actual v1.Image) ([]string, error) {
	ec, err := expected.ConfigFile()
	if err != nil {
		return nil, err
	}
	ac, err := actual.ConfigFile()
	if err != nil {
		return nil, err
	}
	fields := map[string][2]any{
		"Env":          {ec.Config.Env, ac.Config.Env},
		"Cmd":          {ec.Config.Cmd, ac.Config.Cmd},
		"Entrypoint":   {ec.Config.Entrypoint, ac.Config.Entrypoint},
		"WorkingDir":   {ec.Config.WorkingDir, ac.Config.WorkingDir},
		"User":         {ec.Config.User, ac.Config.User},
		"Labels":       {ec.Config.Labels, ac.Config.Labels},
		"ExposedPorts": {ec.Config.ExposedPorts, ac.Config.ExposedPorts},
		"Volumes":      {ec.Config.Volumes, ac.Config.Volumes},
		"StopSignal":   {ec.Config.StopSignal, ac.Config.StopSignal},
		"Shell":        {ec.Config.Shell, ac.Config.Shell},
		"OnBuild":      {ec.Config.OnBuild, ac.Config.OnBuild},
		"Healthcheck":  {ec.Config.Healthcheck, ac.Config.Healthcheck},
	}
	var names []string
	for n := range fields {
		names = append(names, n)
	}
	sort.Strings(names)
	var diffs []string
	for _, n := range names {
		e, a := normalize(fields[n][0]), normalize(fields[n][1])
		if !reflect.DeepEqual(e, a) {
			ej, _ := json.Marshal(e)
			aj, _ := json.Marshal(a)
			diffs = append(diffs, fmt.Sprintf("config %s: expected %s, got %s", n, ej, aj))
		}
	}
	return diffs, nil
}

// normalize treats empty and nil slices and maps as equal.
func normalize(v any) any {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map:
		if rv.Len() == 0 {
			return nil
		}
	case reflect.Pointer:
		if rv.IsNil() {
			return nil
		}
	}
	return v
}
