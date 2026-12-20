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

package commands

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/runmount"
	"github.com/suhdev/kaniko/pkg/util"
)

func withMountConfig(t *testing.T, cfg *runmount.Config) {
	t.Helper()
	old := RunMountConfig
	RunMountConfig = cfg
	t.Cleanup(func() { RunMountConfig = old })
}

func TestRunWithSecretAndTmpfsMounts(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "token")
	if err := os.WriteFile(secretFile, []byte("s3cr3t"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KANIKO_TEST_ENV_SECRET", "from-env")
	withMountConfig(t, &runmount.Config{Secrets: map[string]runmount.Secret{
		"token": {File: secretFile},
		"env":   {Env: "KANIKO_TEST_ENV_SECRET"},
	}})

	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	run := parseRun(t, "RUN --mount=type=secret,id=token,target=secrets/token "+
		"--mount=type=secret,id=env,env=FROM_ENV "+
		"--mount=type=tmpfs,target=scratch "+
		"cat secrets/token > out && echo \" $FROM_ENV\" >> out && touch scratch/file\n")
	cfg := &v1.Config{WorkingDir: work, Env: []string{"PATH=/usr/bin:/bin"}}
	if err := runCommandInExec(cfg, dockerfile.NewBuildArgs(nil), run, util.FileContext{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(work, "out"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "s3cr3t from-env\n" {
		t.Errorf("out = %q", got)
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("mount targets left in the filesystem: %v", names)
	}
}

func TestRunFailsWithoutRequiredSecret(t *testing.T) {
	withMountConfig(t, &runmount.Config{})
	run := parseRun(t, "RUN --mount=type=secret,id=missing,required=true true\n")
	cfg := &v1.Config{Env: []string{"PATH=/usr/bin:/bin"}}
	if err := runCommandInExec(cfg, dockerfile.NewBuildArgs(nil), run, util.FileContext{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestRunMountCacheKeys(t *testing.T) {
	deps := t.TempDir()
	out := filepath.Join(deps, "1", "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	writeOut := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(out, "bin"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secretFile := filepath.Join(t.TempDir(), "secret")
	writeSecret := func(content string) {
		t.Helper()
		if err := os.WriteFile(secretFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	withMountConfig(t, &runmount.Config{
		DependencyDir: deps,
		Stages:        map[string]string{"builder": "1"},
		Secrets:       map[string]runmount.Secret{"s": {File: secretFile}},
	})
	run := parseRun(t, "RUN --mount=type=bind,from=builder,source=/$DIR,target=/in "+
		"--mount=type=secret,id=s ls /in\n")
	envs := []string{"DIR=out"}

	writeOut("v1")
	writeSecret("first")
	keys1, err := runCacheKeys(run, envs)
	if err != nil {
		t.Fatal(err)
	}
	writeSecret("second")
	keys2, err := runCacheKeys(run, envs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys1, keys2) {
		t.Errorf("changing a secret changed the cache keys: %v != %v", keys1, keys2)
	}
	for _, k := range keys1 {
		if k == "first" {
			t.Errorf("secret value in cache keys: %v", keys1)
		}
	}
	writeOut("v2")
	keys3, err := runCacheKeys(run, envs)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(keys1, keys3) {
		t.Errorf("changing a file of the bind source did not change the cache keys: %v", keys3)
	}
}

func TestRunMountContextFiles(t *testing.T) {
	ctx := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ctx, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := parseRun(t, "RUN --mount=type=bind,source=src,target=/src "+
		"--mount=type=bind,source=missing,target=/m "+
		"--mount=type=bind,from=builder,target=/b "+
		"--mount=type=cache,target=/c ls\n")
	cmd := &RunCommand{cmd: run, fileContext: util.FileContext{Root: ctx}}
	files, err := cmd.FilesUsedFromContext(&v1.Config{}, dockerfile.NewBuildArgs(nil))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(ctx, "src")}; !slices.Equal(files, want) {
		t.Errorf("files = %v, want %v", files, want)
	}
	cached := cmd.CacheCommand(nil)
	files2, err := cached.FilesUsedFromContext(&v1.Config{}, dockerfile.NewBuildArgs(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(files, files2) {
		t.Errorf("the caching command uses other files: %v != %v", files2, files)
	}
}
