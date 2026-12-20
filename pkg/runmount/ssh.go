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
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/sirupsen/logrus"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/suhdev/kaniko/pkg/util"
)

// ssh serves the SSH agent given with --ssh on a socket at target. A forwarded
// agent socket is proxied, and key files are served by an agent of kaniko's
// own. The first SSH mount also sets SSH_AUTH_SOCK, as in BuildKit.
func (s *Session) ssh(m *instructions.Mount, target string, first bool) error {
	id := firstOf(m.CacheID, DefaultSSHID)
	src, ok := s.cfg.SSH[id]
	if !ok {
		if m.Required {
			return fmt.Errorf("SSH agent %q is required but was not given; pass it with --ssh %s=<socket or key file>", id, id)
		}
		logrus.Infof("RUN --mount=type=ssh: SSH agent %q was not given, so it is not mounted", id)
		return nil
	}
	handler, err := sshHandler(src)
	if err != nil {
		return fmt.Errorf("SSH agent %q: %w", id, err)
	}

	target, err = s.prepare(target, kindNone, true)
	if err != nil {
		return err
	}
	l, err := net.Listen("unix", target)
	if err != nil {
		return err
	}
	srv := &agentServer{listener: l, handler: handler, conns: map[net.Conn]struct{}{}}
	s.onClose(srv.close)
	if err := chownChmod(target, m, 0o600); err != nil {
		return err
	}
	srv.wg.Add(1)
	go srv.serve()
	if first {
		s.env = append(s.env, "SSH_AUTH_SOCK="+util.ContainerPath(target))
	}
	return nil
}

// sshHandler returns a function that serves one agent connection from src.
func sshHandler(src SSHSource) (func(net.Conn), error) {
	if len(src.Paths) == 1 {
		fi, err := os.Stat(src.Paths[0])
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSocket != 0 {
			sock := src.Paths[0]
			return func(c net.Conn) { proxy(c, sock) }, nil
		}
	}
	keyring := agent.NewKeyring()
	for _, p := range src.Paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		key, err := ssh.ParseRawPrivateKey(data)
		if err != nil {
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				return nil, fmt.Errorf("%s is protected by a passphrase; load it into an ssh-agent and pass the agent socket instead", p)
			}
			return nil, fmt.Errorf("reading private key %s: %w", p, err)
		}
		if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			return nil, fmt.Errorf("adding key %s: %w", p, err)
		}
	}
	return func(c net.Conn) {
		// ServeAgent returns when the connection ends, always with an error.
		if err := agent.ServeAgent(keyring, c); !errors.Is(err, io.EOF) {
			logrus.Debugf("SSH agent connection: %v", err)
		}
	}, nil
}

// proxy forwards an agent connection to the agent at sock.
func proxy(c net.Conn, sock string) {
	upstream, err := net.Dial("unix", sock)
	if err != nil {
		logrus.Warnf("RUN --mount=type=ssh: connecting to the SSH agent: %v", err)
		return
	}
	defer upstream.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, upstream); done <- struct{}{} }()
	<-done
}

type agentServer struct {
	listener net.Listener
	handler  func(net.Conn)
	wg       sync.WaitGroup
	mu       sync.Mutex
	conns    map[net.Conn]struct{}
}

func (a *agentServer) serve() {
	defer a.wg.Done()
	for {
		c, err := a.listener.Accept()
		if err != nil {
			return
		}
		a.mu.Lock()
		a.conns[c] = struct{}{}
		a.mu.Unlock()
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			defer func() {
				c.Close()
				a.mu.Lock()
				delete(a.conns, c)
				a.mu.Unlock()
			}()
			a.handler(c)
		}()
	}
}

// close stops the agent and closes the connections that are still open, for
// example of a background process that the command left behind.
func (a *agentServer) close() error {
	err := a.listener.Close()
	a.mu.Lock()
	for c := range a.conns {
		c.Close()
	}
	a.mu.Unlock()
	a.wg.Wait()
	return err
}
