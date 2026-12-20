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
	"bufio"
	"os"
	"os/user"
	"strconv"
	"strings"

	"github.com/suhdev/kaniko/pkg/config"
)

// The user and group lookups below read /etc/passwd and /etc/group of the
// image being built. In kaniko's own root they are the files of the image,
// and the os/user package reads them. With --root-dir, os/user would read
// the files of the container kaniko runs in, so they are parsed here.

func lookupUser(name string) (*user.User, error) {
	if !config.InRootDir() {
		return user.Lookup(name)
	}
	return findPasswd(func(u *user.User) bool { return u.Username == name }, user.UnknownUserError(name))
}

func lookupUserID(id string) (*user.User, error) {
	if !config.InRootDir() {
		return user.LookupId(id)
	}
	n, err := strconv.Atoi(id)
	if err != nil {
		return nil, err
	}
	return findPasswd(func(u *user.User) bool { return u.Uid == id }, user.UnknownUserIdError(n))
}

func lookupGroup(name string) (*user.Group, error) {
	if !config.InRootDir() {
		return user.LookupGroup(name)
	}
	g, err := findGroup(func(g *dbGroup) bool { return g.name == name })
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, user.UnknownGroupError(name)
	}
	return &user.Group{Gid: g.id, Name: g.name}, nil
}

func lookupGroupID(id string) (*user.Group, error) {
	if !config.InRootDir() {
		return user.LookupGroupId(id)
	}
	g, err := findGroup(func(g *dbGroup) bool { return g.id == id })
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, user.UnknownGroupIdError(id)
	}
	return &user.Group{Gid: g.id, Name: g.name}, nil
}

// userGroupIDs returns the IDs of the primary and supplementary groups of u.
func userGroupIDs(u *user.User) ([]string, error) {
	if !config.InRootDir() {
		return groupIDs(u)
	}
	if u.Gid == "" {
		return []string{}, nil
	}
	ids := []string{u.Gid}
	_, err := findGroup(func(g *dbGroup) bool {
		for _, m := range g.members {
			if m == u.Username && g.id != u.Gid {
				ids = append(ids, g.id)
			}
		}
		return false
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return ids, nil
}

// dbGroup is an entry of /etc/group.
type dbGroup struct {
	id      string
	name    string
	members []string
}

// openImageFile opens the file at path p of the image being built.
func openImageFile(p string) (*os.File, error) {
	hostPath, err := ImagePath(p)
	if err != nil {
		return nil, err
	}
	return os.Open(hostPath)
}

func findPasswd(match func(*user.User) bool, notFound error) (*user.User, error) {
	f, err := openImageFile("/etc/passwd")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		// root:x:0:0:root:/root:/bin/bash
		parts := strings.Split(line, ":")
		if len(parts) < 7 {
			continue
		}
		if _, err := strconv.Atoi(parts[2]); err != nil {
			continue
		}
		u := &user.User{
			Username: parts[0],
			Uid:      parts[2],
			Gid:      parts[3],
			Name:     strings.SplitN(parts[4], ",", 2)[0],
			HomeDir:  parts[5],
		}
		if match(u) {
			return u, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return nil, notFound
}

func findGroup(match func(*dbGroup) bool) (*dbGroup, error) {
	f, err := openImageFile("/etc/group")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		// wheel:x:10:root,alice
		parts := strings.SplitN(line, ":", 4)
		if len(parts) < 4 {
			continue
		}
		if _, err := strconv.Atoi(parts[2]); err != nil {
			continue
		}
		g := &dbGroup{name: parts[0], id: parts[2]}
		if parts[3] != "" {
			g.members = strings.Split(parts[3], ",")
		}
		if match(g) {
			return g, nil
		}
	}
	return nil, scanner.Err()
}
