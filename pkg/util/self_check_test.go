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

package util

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/suhdev/kaniko/pkg/config"
)

func TestKanikoFilesVerify(t *testing.T) {
	dir := t.TempDir()
	orig := config.KanikoDir
	config.KanikoDir = dir
	t.Cleanup(func() { config.KanikoDir = orig })

	helper := filepath.Join(dir, "docker-credential-ecr-login")
	cert := filepath.Join(dir, "ssl", "certs", "ca-certificates.crt")
	mustWrite(t, helper, "helper")
	mustWrite(t, cert, "cert")
	// Build state in the kaniko directory changes all the time.
	mustWrite(t, filepath.Join(dir, "Dockerfile"), "FROM scratch")

	k, err := RecordKanikoFiles()
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Verify(); err != nil {
		t.Fatalf("Verify without changes: %v", err)
	}
	mustWrite(t, filepath.Join(dir, "Dockerfile"), "FROM busybox")
	mustWrite(t, filepath.Join(dir, "0", "file"), "x")
	if err := k.Verify(); err != nil {
		t.Fatalf("Verify after changes to build state: %v", err)
	}

	mustWrite(t, cert, "evil")
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	err = k.Verify()
	if err == nil {
		t.Fatal("Verify must notice changed files")
	}
	if !strings.Contains(err.Error(), cert) || !strings.Contains(err.Error(), helper) {
		t.Errorf("Verify error does not name the changed files: %v", err)
	}

	var none *KanikoFiles
	if err := none.Verify(); err != nil {
		t.Errorf("a nil KanikoFiles verifies nothing, got %v", err)
	}
}
