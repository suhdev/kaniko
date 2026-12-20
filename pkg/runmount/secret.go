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

package runmount

import (
	"fmt"
	"os"
	"path"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/util"
)

// secretID returns the id of a secret mount. Like BuildKit, it falls back to
// source= and then to the base name of the target.
func secretID(m *instructions.Mount) string {
	return firstOf(m.CacheID, m.Source, path.Base(m.Target))
}

// secret writes the secret to target and, with env=, adds it to the
// environment of the command. The file is removed on Close, so it is never
// in a layer; the value is never logged or added to a cache key.
func (s *Session) secret(m *instructions.Mount, target string) error {
	id := secretID(m)
	src, ok := s.cfg.Secrets[id]
	if !ok {
		if m.Required {
			return fmt.Errorf("secret %q is required but was not given; pass it with --secret id=%s,src=<file> or --secret id=%s,env=<variable>", id, id, id)
		}
		logrus.Infof("RUN --mount=type=secret: secret %q was not given, so it is not mounted", id)
		return nil
	}
	data, err := src.read()
	if err != nil {
		return fmt.Errorf("reading secret %q: %w", id, err)
	}
	if m.Env != nil {
		name := firstOf(*m.Env, id)
		s.env = append(s.env, name+"="+string(data))
	}
	if target == "" {
		return nil
	}

	target, err = s.prepare(target, kindNone, true)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o400)
	if m.Mode != nil {
		mode = os.FileMode(*m.Mode)
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	return chownChmod(target, m, mode)
}

// chownChmod applies the uid=, gid= and mode= options of m to path, which
// default to root and defaultMode.
func chownChmod(path string, m *instructions.Mount, defaultMode os.FileMode) error {
	uid, gid := 0, 0
	if m.UID != nil {
		uid = int(*m.UID)
	}
	if m.GID != nil {
		gid = int(*m.GID)
	}
	if err := util.Lchown(path, uid, gid); err != nil {
		return err
	}
	mode := defaultMode
	if m.Mode != nil {
		mode = os.FileMode(*m.Mode)
	}
	return os.Chmod(path, mode)
}
