/*
Copyright 2018 Google LLC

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

package version

import (
	"fmt"
	"runtime/debug"
)

// Repository is the canonical source of this build of kaniko.
const Repository = "github.com/suhdev/kaniko"

// Set with LDFLAGS (-X github.com/suhdev/kaniko/pkg/version.version=...).
var (
	version = "unset"
	commit  = ""
)

// Version returns the release version of kaniko. When the binary was not
// built with LDFLAGS (for example via `go install`), it falls back to the
// module version recorded by the Go toolchain.
func Version() string {
	if version != "unset" && version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return version
}

// Commit returns the git commit the binary was built from, if known.
func Commit() string {
	if commit != "" {
		return commit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return ""
}

// String returns a human readable description of this build.
func String() string {
	s := fmt.Sprintf("%s (%s)", Version(), Repository)
	if c := Commit(); c != "" {
		s += " commit " + c
	}
	return s
}
