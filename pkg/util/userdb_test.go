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
	"path/filepath"
	"slices"
	"testing"
)

// With --root-dir, users and groups come from the image in the root
// directory, not from the container kaniko runs in.
func TestUserLookupsInRootDir(t *testing.T) {
	root := useRootDir(t)
	mustWrite(t, filepath.Join(root, "etc", "passwd"), "# comment\n"+
		"root:x:0:0:root:/root:/bin/sh\n"+
		"builder:x:1234:1500:Build User,,,:/home/builder:/bin/sh\n")
	mustWrite(t, filepath.Join(root, "etc", "group"), "root:x:0:\n"+
		"builders:x:1500:\n"+
		"docker:x:2000:builder,other\n")

	u, err := LookupUser("builder")
	if err != nil {
		t.Fatal(err)
	}
	if u.Uid != "1234" || u.Gid != "1500" || u.HomeDir != "/home/builder" || u.Name != "Build User" {
		t.Errorf("LookupUser(builder) = %+v", u)
	}
	if u, err := LookupUser("1234"); err != nil || u.Username != "builder" {
		t.Errorf("LookupUser(1234) = %+v, %v", u, err)
	}
	if u, err := LookupUser("4242"); err != nil || u.Uid != "4242" || u.HomeDir != "/" {
		t.Errorf("LookupUser of an unknown uid = %+v, %v", u, err)
	}
	if _, err := LookupUser("nobody-here"); err == nil {
		t.Error("LookupUser of an unknown name must fail")
	}

	uid, gid, err := GetUserGroup("builder:docker", nil)
	if err != nil || uid != 1234 || gid != 2000 {
		t.Errorf("GetUserGroup(builder:docker) = %d:%d, %v", uid, gid, err)
	}

	cred, err := SyscallCredentials("builder")
	if err != nil {
		t.Fatal(err)
	}
	if cred.Uid != 1234 || cred.Gid != 1500 || !slices.Equal(cred.Groups, []uint32{1500, 2000}) {
		t.Errorf("SyscallCredentials(builder) = %+v", cred)
	}
}

func TestUserLookupsInRootDirWithoutPasswd(t *testing.T) {
	useRootDir(t)
	u, err := LookupUser("1000")
	if err != nil || u.Uid != "1000" {
		t.Errorf("LookupUser(1000) without /etc/passwd = %+v, %v", u, err)
	}
}
