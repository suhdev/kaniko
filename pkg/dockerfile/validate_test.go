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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/suhdev/kaniko/pkg/config"
)

func TestFindUnsupportedFeatures(t *testing.T) {
	tests := []struct {
		name       string
		dockerfile string
		// want lists "<line>:<feature prefix>:<error|warning>" for every finding.
		want []string
	}{
		{
			name: "supported features",
			dockerfile: `# syntax=docker/dockerfile:1.10
FROM busybox AS base
RUN echo hi
RUN --network=none echo offline
RUN --network=host echo host
RUN --security=sandbox echo sandbox
RUN <<EOF
echo heredoc
EOF
COPY --link --parents --exclude=*.md --chmod=644 a/./b /dst/
COPY <<EOF /file
content
EOF
ADD --checksum=sha256:24454f830cdb571e2c4ad15481119c43b3cafd48dd869a9b2945d1036d1dc68d https://example.com/f /f
ADD --keep-git-dir=true https://github.com/moby/buildkit.git#v0.10.1 /buildkit
ADD --unpack=false archive.tar /a/
ONBUILD RUN echo trigger
`,
		},
		{
			name: "custom frontend",
			dockerfile: `# syntax=example.com/my/frontend:1
FROM busybox
`,
			want: []string{"1:custom Dockerfile frontend:error"},
		},
		{
			name:       "docker hub frontend with digest",
			dockerfile: "# syntax=docker.io/docker/dockerfile:1@sha256:4c68376a702446fc3c79af22de146a148bc3367e73c25a5803d453b6b3f722fb\nFROM busybox\n",
		},
		{
			name:       "FROM --platform",
			dockerfile: "FROM --platform=$BUILDPLATFORM busybox\n",
			want:       []string{"1:FROM --platform:warning"},
		},
		{
			name: "RUN --mount types",
			dockerfile: `FROM busybox
RUN --mount=type=cache,target=/root/.cache echo
RUN --mount=type=secret,id=foo cat /run/secrets/foo
RUN --mount=type=ssh ssh-add -l
RUN --mount=type=bind,source=a,target=/a ls /a
RUN --mount=type=tmpfs,target=/tmp ls
`,
			want: []string{
				"2:RUN --mount=type=cache:warning",
				"3:RUN --mount=type=secret:error",
				"4:RUN --mount=type=ssh:error",
				"5:RUN --mount=type=bind:error",
				"6:RUN --mount=type=tmpfs:error",
			},
		},
		{
			name:       "RUN --security=insecure",
			dockerfile: "FROM busybox\nRUN --security=insecure echo\n",
			want:       []string{"2:RUN --security=insecure:error"},
		},
		{
			name:       "RUN --device",
			dockerfile: "FROM busybox\nRUN --device=/dev/fuse echo\n",
			want:       []string{"2:RUN --device:error"},
		},
		{
			name:       "ADD --checksum with a local source",
			dockerfile: "FROM busybox\nADD --checksum=sha256:24454f830cdb571e2c4ad15481119c43b3cafd48dd869a9b2945d1036d1dc68d file /file\n",
			want:       []string{"2:ADD --checksum with a local source:error"},
		},
		{
			name:       "unsupported ONBUILD trigger",
			dockerfile: "FROM busybox\nONBUILD RUN --mount=type=secret,id=x cat /run/secrets/x\n",
			want:       []string{"2:RUN --mount=type=secret:error"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stages, _, err := Parse([]byte(tt.dockerfile))
			if err != nil {
				t.Fatalf("parsing: %v", err)
			}
			found := FindUnsupportedFeatures([]byte(tt.dockerfile), stages)
			if len(found) != len(tt.want) {
				t.Fatalf("got %d findings %v, want %d %v", len(found), found, len(tt.want), tt.want)
			}
			for i, f := range found {
				parts := strings.SplitN(tt.want[i], ":", 3)
				severity := "error"
				if f.Severity == SeverityWarning {
					severity = "warning"
				}
				got := []string{strconv.Itoa(f.Line), f.Feature, severity}
				if got[0] != parts[0] || !strings.HasPrefix(got[1], parts[1]) || got[2] != parts[2] {
					t.Errorf("finding %d = %v, want %v", i, got, parts)
				}
			}
		})
	}
}

func TestReportUnsupportedFeatures(t *testing.T) {
	found := []UnsupportedFeature{
		{Line: 2, Instruction: "RUN --mount=type=cache,target=/c x", Feature: "RUN --mount=type=cache", Severity: SeverityWarning},
		{Line: 3, Instruction: "RUN --mount=type=secret,id=s x", Feature: "RUN --mount=type=secret", Severity: SeverityError},
	}
	err := ReportUnsupportedFeatures(found, false)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "Dockerfile:3: RUN --mount=type=secret is not supported") {
		t.Errorf("error does not name the line and feature: %v", err)
	}
	if strings.Contains(err.Error(), "type=cache") {
		t.Errorf("warnings must not fail the build: %v", err)
	}
	if !strings.Contains(err.Error(), "--allow-unsupported-features") {
		t.Errorf("error does not mention the opt-out: %v", err)
	}
	if err := ReportUnsupportedFeatures(found, true); err != nil {
		t.Errorf("allow=true must not fail: %v", err)
	}
	if err := ReportUnsupportedFeatures(found[:1], false); err != nil {
		t.Errorf("warnings alone must not fail: %v", err)
	}
}

func TestParseStagesFailsOnUnsupportedFeatures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(path, []byte("FROM busybox\nRUN --mount=type=secret,id=s cat /run/secrets/s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ParseStages(&config.KanikoOptions{DockerfilePath: path}); err == nil {
		t.Fatal("expected ParseStages to fail")
	}
	if _, _, err := ParseStages(&config.KanikoOptions{DockerfilePath: path, AllowUnsupportedFeatures: true}); err != nil {
		t.Fatalf("expected ParseStages to pass with AllowUnsupportedFeatures: %v", err)
	}
}
