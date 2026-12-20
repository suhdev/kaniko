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
	"fmt"
	"os/exec"
	"runtime"
	"slices"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// AllowUnsupportedFeatures mirrors the executor's --allow-unsupported-features
// flag for checks that can only happen while a command runs.
var AllowUnsupportedFeatures bool

// unshareNetwork is replaced in tests.
var unshareNetwork = unshareNetworkNamespace

func runNetworkMode(cmdRun *instructions.RunCommand) instructions.NetworkMode {
	// GetNetwork only works on commands produced by the buildkit parser.
	if !slices.Contains(cmdRun.FlagsUsed, "network") {
		return instructions.NetworkDefault
	}
	return instructions.GetNetwork(cmdRun)
}

// startCommand starts cmd. With RUN --network=none the command starts in a new
// network namespace that only has a loopback interface, as in BuildKit. The
// default and host modes both use kaniko's own network.
func startCommand(cmd *exec.Cmd, mode instructions.NetworkMode) error {
	return explainExecFormat(startCommandIn(cmd, mode))
}

// explainExecFormat adds a hint to the error of a binary of another
// architecture that the kernel cannot run.
func explainExecFormat(err error) error {
	if err != nil && errors.Is(err, unix.ENOEXEC) {
		return fmt.Errorf("%w: the command is a binary of another architecture than this machine's; "+
			"register QEMU with binfmt_misc to run it, or build this stage with FROM --platform=$BUILDPLATFORM "+
			"(see docs/multi-platform.md)", err)
	}
	return err
}

func startCommandIn(cmd *exec.Cmd, mode instructions.NetworkMode) error {
	if mode != instructions.NetworkNone {
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("starting command: %w", err)
		}
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		// The namespace is created for this OS thread only, and the child
		// inherits it when it is forked from the thread. The thread is never
		// unlocked, so the Go runtime discards it, with its namespace, once
		// this goroutine returns.
		runtime.LockOSThread()
		if err := unshareNetwork(); err != nil {
			errCh <- err
			return
		}
		if err := cmd.Start(); err != nil {
			errCh <- fmt.Errorf("starting command: %w", err)
			return
		}
		errCh <- nil
	}()
	err := <-errCh
	if err == nil || cmd.Process != nil {
		return err
	}
	if !errors.Is(err, unix.EPERM) {
		return fmt.Errorf("RUN --network=none: %w", err)
	}
	if !AllowUnsupportedFeatures {
		return fmt.Errorf("RUN --network=none needs permission to create a network namespace "+
			"(CAP_SYS_ADMIN), which kaniko does not have here; grant it, or pass "+
			"--allow-unsupported-features to run the command with network access: %w", err)
	}
	logrus.Warn("RUN --network=none: no permission to create a network namespace; running the command with network access")
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting command: %w", err)
	}
	return nil
}

// unshareNetworkNamespace moves the calling thread into a new network namespace
// and brings its loopback interface up.
func unshareNetworkNamespace() error {
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("creating network namespace: %w", err)
	}
	// Bringing the interface up needs CAP_NET_ADMIN, which containers often lack.
	// The command is isolated from the network either way, so only warn.
	if err := loopbackUp(); err != nil {
		logrus.Warnf("RUN --network=none: the loopback interface stays down: %v", err)
	}
	return nil
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("opening socket: %w", err)
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return fmt.Errorf("reading flags: %w", err)
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("setting flags: %w", err)
	}
	return nil
}
