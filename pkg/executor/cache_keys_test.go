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
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/suhdev/kaniko/pkg/commands"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/util"
)

// keyInput describes one build: the Dockerfile body after FROM, the build
// args, the files of the build context and the platform.
type keyInput struct {
	body     string
	args     []string
	files    map[string]string
	platform string
	baseEnv  []string
}

// layerKeys returns the cache keys of the cached layers of in and the key of
// the whole stage.
func layerKeys(t *testing.T, in keyInput) ([]string, string) {
	t.Helper()
	ctx := t.TempDir()
	files := in.files
	if files == nil {
		files = map[string]string{"f.txt": "content"}
	}
	for name, content := range files {
		p := filepath.Join(ctx, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stages, _, err := dockerfile.Parse([]byte("FROM scratch\n" + in.body))
	if err != nil {
		t.Fatal(err)
	}
	fc := util.FileContext{Root: ctx}
	s := &stageBuilder{
		fileContext:     fc,
		opts:            &config.KanikoOptions{CustomPlatform: in.platform},
		args:            dockerfile.NewBuildArgs(in.args),
		baseImageDigest: "sha256:base",
	}
	for _, c := range stages[0].Commands {
		cmd, err := commands.GetCommand(c, fc, false, true, true)
		if err != nil {
			t.Fatal(err)
		}
		s.cmds = append(s.cmds, cmd)
	}
	probes, err := s.cacheKeys(*s.initialCompositeKey(), v1.Config{Env: in.baseEnv})
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, len(probes))
	for i, p := range probes {
		keys[i] = p.key
	}
	return keys, s.finalCacheKey
}

func lastKey(t *testing.T, in keyInput) string {
	t.Helper()
	keys, _ := layerKeys(t, in)
	if len(keys) == 0 {
		t.Fatalf("no cached layer in %q", in.body)
	}
	return keys[len(keys)-1]
}

// TestCacheKeyInputs has one case per input listed in docs/caching.md: the
// key must change with each input, and must not change with what is not one.
func TestCacheKeyInputs(t *testing.T) {
	tests := []struct {
		name      string
		a, b      keyInput
		wantEqual bool
	}{
		{
			name: "RUN sees every build arg in scope",
			a:    keyInput{body: "ARG V\nRUN true", args: []string{"V=1"}},
			b:    keyInput{body: "ARG V\nRUN true", args: []string{"V=2"}},
		},
		{
			name:      "undeclared build args are not inputs",
			a:         keyInput{body: "RUN true", args: []string{"V=1"}},
			b:         keyInput{body: "RUN true", args: []string{"V=2"}},
			wantEqual: true,
		},
		{
			name: "COPY destination from a build arg",
			a:    keyInput{body: "ARG D\nCOPY f.txt ${D}", args: []string{"D=/a"}},
			b:    keyInput{body: "ARG D\nCOPY f.txt ${D}", args: []string{"D=/b"}},
		},
		{
			name: "COPY --chown from an environment variable",
			a:    keyInput{body: "ENV U=1\nCOPY --chown=$U f.txt /f"},
			b:    keyInput{body: "ENV U=2\nCOPY --chown=$U f.txt /f"},
		},
		{
			name:      "COPY ignores build args it does not refer to",
			a:         keyInput{body: "ARG X\nCOPY f.txt /f", args: []string{"X=1"}},
			b:         keyInput{body: "ARG X\nCOPY f.txt /f", args: []string{"X=2"}},
			wantEqual: true,
		},
		{
			name: "COPY --chmod",
			a:    keyInput{body: "COPY --chmod=644 f.txt /f"},
			b:    keyInput{body: "COPY --chmod=755 f.txt /f"},
		},
		{
			name: "COPY --chown",
			a:    keyInput{body: "COPY --chown=1:1 f.txt /f"},
			b:    keyInput{body: "COPY --chown=2:2 f.txt /f"},
		},
		{
			name: "content of a copied file",
			a:    keyInput{body: "COPY f.txt /f", files: map[string]string{"f.txt": "a"}},
			b:    keyInput{body: "COPY f.txt /f", files: map[string]string{"f.txt": "b"}},
		},
		{
			name: "name of a file a wildcard matches",
			a:    keyInput{body: "COPY *.txt /d/", files: map[string]string{"a.txt": "x"}},
			b:    keyInput{body: "COPY *.txt /d/", files: map[string]string{"b.txt": "x"}},
		},
		{
			name: "name of a file in a copied directory",
			a:    keyInput{body: "COPY dir /d", files: map[string]string{"dir/a": "x"}},
			b:    keyInput{body: "COPY dir /d", files: map[string]string{"dir/b": "x"}},
		},
		{
			name: "USER before a RUN",
			a:    keyInput{body: "USER a\nRUN true"},
			b:    keyInput{body: "USER b\nRUN true"},
		},
		{
			name: "WORKDIR before a RUN",
			a:    keyInput{body: "WORKDIR /a\nRUN true"},
			b:    keyInput{body: "WORKDIR /b\nRUN true"},
		},
		{
			name: "SHELL before a RUN",
			a:    keyInput{body: `SHELL ["/bin/sh", "-c"]` + "\nRUN true"},
			b:    keyInput{body: `SHELL ["/bin/bash", "-c"]` + "\nRUN true"},
		},
		{
			name: "environment of the base image",
			a:    keyInput{body: "RUN true", baseEnv: []string{"A=1"}},
			b:    keyInput{body: "RUN true", baseEnv: []string{"A=2"}},
		},
		{
			name: "RUN --mount options",
			a:    keyInput{body: "RUN --mount=type=cache,target=/a true"},
			b:    keyInput{body: "RUN --mount=type=cache,target=/b true"},
		},
		{
			name: "files a RUN bind mount reads from the context",
			a:    keyInput{body: "RUN --mount=type=bind,source=f.txt,target=/f true", files: map[string]string{"f.txt": "a"}},
			b:    keyInput{body: "RUN --mount=type=bind,source=f.txt,target=/f true", files: map[string]string{"f.txt": "b"}},
		},
		{
			name: "ONBUILD triggers that run in the stage",
			a:    keyInput{body: "RUN true"},
			b:    keyInput{body: "RUN echo from onbuild\nRUN true"},
		},
		{
			name: "explicit platform",
			a:    keyInput{body: "COPY f.txt /f", platform: "linux/amd64"},
			b:    keyInput{body: "COPY f.txt /f", platform: "linux/arm64"},
		},
		{
			name: "COPY --link with a relative destination depends on WORKDIR",
			a:    keyInput{body: "WORKDIR /a\nCOPY --link f.txt f"},
			b:    keyInput{body: "WORKDIR /b\nCOPY --link f.txt f"},
		},
		{
			name:      "COPY --link does not depend on earlier layers",
			a:         keyInput{body: "RUN echo a\nCOPY --link f.txt /f"},
			b:         keyInput{body: "RUN echo b\nCOPY --link f.txt /f"},
			wantEqual: true,
		},
		{
			name: "COPY --link --chown=name depends on earlier layers",
			a:    keyInput{body: "RUN echo a\nCOPY --link --chown=app f.txt /f"},
			b:    keyInput{body: "RUN echo b\nCOPY --link --chown=app f.txt /f"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, b := lastKey(t, tc.a), lastKey(t, tc.b)
			if (a == b) != tc.wantEqual {
				t.Errorf("keys equal = %t, want %t", a == b, tc.wantEqual)
			}
		})
	}
}

// The key of a stage, which later stages and the stage-files cache build on,
// changes with an instruction that adds no layer.
func TestStageKeyCoversMetadata(t *testing.T) {
	_, a := layerKeys(t, keyInput{body: "COPY f.txt /f\nENV A=1"})
	_, b := layerKeys(t, keyInput{body: "COPY f.txt /f\nENV A=2"})
	if a == b {
		t.Error("stage key does not change with ENV")
	}
}

// A layer whose key is unchanged is found even after a miss before it.
func TestOptimizeResumesAfterMiss(t *testing.T) {
	ctx := t.TempDir()
	f := filepath.Join(ctx, "f")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmds := func() []commands.DockerCommand {
		return []commands.DockerCommand{
			MockDockerCommand{command: "first", contextFiles: []string{f}, cacheCommand: MockCachedDockerCommand{}},
			MockDockerCommand{command: "second", contextFiles: []string{f}, cacheCommand: MockCachedDockerCommand{}},
		}
	}
	s := &stageBuilder{opts: &config.KanikoOptions{Cache: true}, args: dockerfile.NewBuildArgs(nil), cmds: cmds()}
	probes, err := s.cacheKeys(CompositeCache{}, v1.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// Only the second layer is in the cache, as when the first expired.
	lc := &fakeLayerCache{keySequence: []string{probes[1].key}}
	s.layerCache = lc
	if err := s.optimize(CompositeCache{}, v1.Config{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.cmds[0].(MockCachedDockerCommand); ok {
		t.Error("first command was replaced by a cached one")
	}
	if _, ok := s.cmds[1].(MockCachedDockerCommand); !ok {
		t.Error("second command was not found in the cache after the first missed")
	}
	if len(lc.receivedKeys) != 2 {
		t.Errorf("looked up %d keys, want 2", len(lc.receivedKeys))
	}
}
