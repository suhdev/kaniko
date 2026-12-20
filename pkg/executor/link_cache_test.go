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

	"github.com/suhdev/kaniko/pkg/commands"
	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/util"
)

func TestCacheKeyCopyLink(t *testing.T) {
	ctx := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctx, "f.txt"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	fc := util.FileContext{Root: ctx}
	s := &stageBuilder{fileContext: fc}
	args := dockerfile.NewBuildArgs(nil)

	key := func(line, base string) string {
		t.Helper()
		stages, _, err := dockerfile.Parse([]byte("FROM scratch\n" + line))
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := commands.GetCommand(stages[0].Commands[0], fc, false, true, true)
		if err != nil {
			t.Fatal(err)
		}
		files := []string{filepath.Join(ctx, "f.txt")}
		composite, err := s.populateCompositeKey(cmd, files, *NewCompositeCache(base), args, nil)
		if err != nil {
			t.Fatal(err)
		}
		k, err := s.cacheKey(cmd, files, composite, args, nil)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}

	if key("COPY --link f.txt /f.txt", "sha256:base1") != key("COPY --link f.txt /f.txt", "sha256:base2") {
		t.Error("COPY --link cache key changes with the base image")
	}
	if key("COPY f.txt /f.txt", "sha256:base1") == key("COPY f.txt /f.txt", "sha256:base2") {
		t.Error("COPY cache key does not change with the base image")
	}
	if key("COPY --link f.txt /f.txt", "sha256:base1") == key("COPY --link f.txt /other.txt", "sha256:base1") {
		t.Error("COPY --link cache key does not depend on the command")
	}
	if key("COPY --link <<EOF /f\na\nEOF\n", "b") == key("COPY --link <<EOF /f\nb\nEOF\n", "b") {
		t.Error("COPY --link cache key does not depend on heredoc content")
	}
}
