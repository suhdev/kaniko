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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"golang.org/x/sys/unix"

	"github.com/suhdev/kaniko/pkg/dockerfile"
	"github.com/suhdev/kaniko/pkg/util"
)

func parseRun(t *testing.T, df string) *instructions.RunCommand {
	t.Helper()
	stages, _, err := dockerfile.Parse([]byte("FROM scratch\n" + df))
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	run, ok := stages[0].Commands[0].(*instructions.RunCommand)
	if !ok {
		t.Fatalf("not a RUN: %T", stages[0].Commands[0])
	}
	return run
}

// runShell runs the script of a parsed RUN with /bin/sh -c, as kaniko does,
// and returns its output.
func runShell(t *testing.T, run *instructions.RunCommand, env ...string) string {
	t.Helper()
	script, cleanup, err := shellScript(run)
	if err != nil {
		t.Fatalf("shellScript: %v", err)
	}
	defer cleanup()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running %q: %v: %s", script, err, out)
	}
	return string(out)
}

func TestRunHeredocs(t *testing.T) {
	orig := heredocScriptDir
	dir := t.TempDir()
	heredocScriptDir = func() string { return dir }
	t.Cleanup(func() { heredocScriptDir = orig })

	tests := []struct {
		name string
		df   string
		env  []string
		want string
	}{
		{
			name: "plain command without heredoc",
			df:   "RUN echo plain\n",
			want: "plain\n",
		},
		{
			name: "single heredoc is the script",
			df:   "RUN <<EOF\necho one\necho two\nEOF\n",
			want: "one\ntwo\n",
		},
		{
			name: "variables are expanded by the shell",
			df:   "RUN <<EOF\necho $GREETING\nEOF\n",
			env:  []string{"GREETING=hello"},
			want: "hello\n",
		},
		{
			name: "quoted delimiter still runs in the shell",
			df:   "RUN <<'EOF'\necho $GREETING\nEOF\n",
			env:  []string{"GREETING=quoted"},
			want: "quoted\n",
		},
		{
			name: "tab stripping with <<-",
			df:   "RUN <<-EOF\n\techo tabbed\n\tEOF\n",
			want: "tabbed\n",
		},
		{
			name: "shebang selects the interpreter",
			df:   "RUN <<EOF\n#!/bin/sh -e\necho \"from script $(basename $0)\"\nEOF\n",
			want: "from script EOF\n",
		},
		{
			name: "heredoc fed to a command",
			df:   "RUN cat <<EOF\nfed to cat\nEOF\n",
			want: "fed to cat\n",
		},
		{
			name: "several heredocs",
			df:   "RUN cat <<A && cat <<B\nfirst\nA\nsecond\nB\n",
			want: "first\nsecond\n",
		},
		{
			name: "heredoc to a file",
			df:   "RUN cat > " + filepath.Join(dir, "out") + " <<EOF && cat " + filepath.Join(dir, "out") + "\nwritten\nEOF\n",
			want: "written\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runShell(t, parseRun(t, tt.df), tt.env...)
			if got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "heredoc-") {
			t.Errorf("heredoc script directory %s was not removed", e.Name())
		}
	}
}

func TestRunHeredocCacheKeys(t *testing.T) {
	a := (&RunCommand{cmd: parseRun(t, "RUN <<EOF\necho a\nEOF\n")})
	b := (&RunCommand{cmd: parseRun(t, "RUN <<EOF\necho b\nEOF\n")})
	if a.String() != b.String() {
		t.Fatalf("expected the instruction text to be equal: %q vs %q", a.String(), b.String())
	}
	ka, _ := a.ExtraCacheKeys(nil)
	kb, _ := b.ExtraCacheKeys(nil)
	if strings.Join(ka, "\n") == strings.Join(kb, "\n") {
		t.Errorf("heredoc content is not part of the cache key: %v", ka)
	}
	plain, _ := (&RunCommand{cmd: parseRun(t, "RUN echo a\n")}).ExtraCacheKeys(nil)
	if len(plain) != 0 {
		t.Errorf("RUN without heredocs has extra keys %v", plain)
	}
}

func TestRunNetworkMode(t *testing.T) {
	if got := runNetworkMode(parseRun(t, "RUN echo\n")); got != instructions.NetworkDefault {
		t.Errorf("default network = %q", got)
	}
	if got := runNetworkMode(parseRun(t, "RUN --network=none echo\n")); got != instructions.NetworkNone {
		t.Errorf("network = %q, want none", got)
	}
	if got := runNetworkMode(&instructions.RunCommand{}); got != instructions.NetworkDefault {
		t.Errorf("network of a command not built by the parser = %q", got)
	}
}

func TestRunNetworkNoneWithoutPermission(t *testing.T) {
	orig := unshareNetwork
	t.Cleanup(func() { unshareNetwork = orig; AllowUnsupportedFeatures = false })
	unshareNetwork = func() error { return unix.EPERM }

	cmd := exec.Command("/bin/true")
	err := startCommand(cmd, instructions.NetworkNone)
	if err == nil || !strings.Contains(err.Error(), "--allow-unsupported-features") {
		t.Fatalf("expected a clear error, got %v", err)
	}

	AllowUnsupportedFeatures = true
	cmd = exec.Command("/bin/true")
	if err := startCommand(cmd, instructions.NetworkNone); err != nil {
		t.Fatalf("expected the command to run with network access: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestRunNetworkNone(t *testing.T) {
	// Probe whether this environment may create network namespaces.
	probe := exec.Command("/bin/true")
	if err := startCommand(probe, instructions.NetworkNone); err != nil {
		if errors.Is(err, unix.EPERM) || strings.Contains(err.Error(), "CAP_SYS_ADMIN") {
			t.Skipf("no permission to create network namespaces: %v", err)
		}
		t.Fatal(err)
	}
	_ = probe.Wait()

	// /proc/net/dev lists the interfaces of the reading process's network namespace.
	listInterfaces := func(mode instructions.NetworkMode) string {
		cmd := exec.Command("/bin/sh", "-c", "tail -n +3 /proc/net/dev | cut -d: -f1")
		var out strings.Builder
		cmd.Stdout = &out
		if err := startCommand(cmd, mode); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(out.String()), " ")
	}
	if got := listInterfaces(instructions.NetworkNone); got != "lo" {
		t.Errorf("interfaces with --network=none = %q, want only lo", got)
	}
	if got := listInterfaces(instructions.NetworkDefault); got == "lo" {
		t.Errorf("the default network mode must keep kaniko's network, got only %q", got)
	}
}

func TestRunCommandRunsHeredoc(t *testing.T) {
	orig := heredocScriptDir
	dir := t.TempDir()
	heredocScriptDir = func() string { return dir }
	t.Cleanup(func() { heredocScriptDir = orig })

	out := filepath.Join(dir, "result")
	run := parseRun(t, "RUN <<EOF\n#!/bin/sh\necho \"$MSG\" > "+out+"\nEOF\n")
	cfg := &v1.Config{Env: []string{"MSG=from heredoc", "PATH=/usr/bin:/bin"}}
	if err := runCommandInExec(cfg, dockerfile.NewBuildArgs(nil), run, util.FileContext{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "from heredoc\n" {
		t.Errorf("got %q", got)
	}
}
