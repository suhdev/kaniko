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

package dockerfile

import (
	"strings"
	"testing"
)

func TestPlatformArgs(t *testing.T) {
	args, err := WithPlatformArgs("linux/arm/v7", []string{"TARGETARCH=override"})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	for _, want := range []string{"TARGETPLATFORM=linux/arm/v7", "TARGETOS=linux", "TARGETARCH=arm", "TARGETVARIANT=v7", "BUILDPLATFORM=" + BuildPlatform()} {
		if !strings.Contains(got, want) {
			t.Errorf("args %v lack %s", args, want)
		}
	}
	if args[len(args)-1] != "TARGETARCH=override" {
		t.Errorf("a --build-arg must come last so that it wins: %v", args)
	}
	// The user's value wins where kaniko resolves arguments.
	ba := NewBuildArgs(args)
	ba.AddArg("TARGETARCH", nil)
	if v := ba.GetAllAllowed()["TARGETARCH"]; v != "override" {
		t.Errorf("TARGETARCH = %q", v)
	}
	native, err := PlatformArgs("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(native, " "), "TARGETPLATFORM="+BuildPlatform()) {
		t.Errorf("no target means the build platform: %v", native)
	}
}
