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

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	executor "github.com/suhdev/kaniko/cmd/executor/cmd"
)

// TestReferenceUpToDate fails when a flag or command changed without the
// reference being generated again.
func TestReferenceUpToDate(t *testing.T) {
	for file, cmd := range references() {
		path := filepath.Join("..", "..", "docs", "reference", file)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != Generate(strings.TrimSuffix(file, ".md"), cmd) {
			t.Errorf("%s is out of date: run `make docs` and commit the result", path)
		}
	}
}

// TestFlagNotesNameRealFlags fails when docs/reference/flag-notes.md
// explains a flag that the executor no longer has.
func TestFlagNotesNameRealFlags(t *testing.T) {
	notes, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference", "flag-notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	heading := regexp.MustCompile("(?m)^## Flag (.*)$")
	flagName := regexp.MustCompile("`--([a-z0-9-]+)")
	flags := executor.RootCmd.PersistentFlags()
	var n int
	for _, h := range heading.FindAllStringSubmatch(string(notes), -1) {
		for _, f := range flagName.FindAllStringSubmatch(h[1], -1) {
			n++
			if flags.Lookup(f[1]) == nil && executor.RootCmd.Flags().Lookup(f[1]) == nil {
				t.Errorf("flag-notes.md explains --%s, which the executor does not have", f[1])
			}
		}
	}
	if n == 0 {
		t.Error("found no flag headings in flag-notes.md")
	}
}
