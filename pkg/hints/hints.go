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

// Package hints turns the errors that most often end a build into advice
// on how to fix them. Each hint has an ID that is also the anchor of its
// section in docs/troubleshooting.md.
package hints

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"syscall"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/suhdev/kaniko/pkg/dockerfile"
)

// DocsURL is where the troubleshooting guide is published.
const DocsURL = "https://github.com/suhdev/kaniko/blob/main/docs/troubleshooting.md"

// Hint is advice for one kind of failure.
type Hint struct {
	// ID names the failure, and is the anchor of its section in the
	// troubleshooting guide.
	ID string
	// Text says what to do.
	Text string
}

// URL is the link to the section of the troubleshooting guide about h.
func (h Hint) URL() string {
	return DocsURL + "#" + h.ID
}

// The IDs of the hints, in the order they are tried.
const (
	UnsupportedFeatures  = "unsupported-dockerfile-features"
	RegistryUnauthorized = "registry-unauthorized"
	RegistryDenied       = "registry-denied"
	ImageNotFound        = "image-not-found"
	RateLimited          = "rate-limited"
	TLSFailure           = "tls-certificate"
	NetworkFailure       = "network-unreachable"
	DiskFull             = "disk-full"
	ExecFormat           = "exec-format-error"
	PermissionDenied     = "permission-denied"
	CommandNotFound      = "run-command-not-found"
	OutOfMemory          = "run-killed"
	RunFailed            = "run-failed"
	FileNotFound         = "file-not-found"
)

type matcher struct {
	id    string
	match func(error) bool
	text  func(error) string
}

func fixed(s string) func(error) string { return func(error) string { return s } }

var matchers = []matcher{
	{UnsupportedFeatures, func(err error) bool {
		var u *dockerfile.UnsupportedFeaturesError
		return errors.As(err, &u)
	}, fixed("The Dockerfile uses features kaniko cannot build the way docker buildx does. " +
		"See docs/compatibility.md for what is supported, rewrite the instructions listed above, " +
		"or pass --allow-unsupported-features to build anyway.")},
	{RegistryUnauthorized, func(err error) bool {
		return registryStatus(err, http.StatusUnauthorized, transport.UnauthorizedErrorCode) ||
			containsAny(err, "authentication required", "no basic auth credentials")
	}, fixed("The registry did not accept kaniko's credentials. Mount a Docker config.json at " +
		"/kaniko/.docker/config.json (or set DOCKER_CONFIG), run `executor login` in a step before " +
		"the build, or check that the credential helper for this registry is configured and its token has not expired.")},
	{RegistryDenied, func(err error) bool {
		return registryStatus(err, http.StatusForbidden, transport.DeniedErrorCode)
	}, fixed("The registry refused access to this repository. Check its name in --destination and " +
		"--cache-repo; check kaniko has credentials for the registry at all (some registries, such as ghcr.io, " +
		"answer DENIED rather than UNAUTHORIZED without them) and that they may push there; and on registries " +
		"such as ECR create the repository first: they do not create it on push.")},
	{ImageNotFound, func(err error) bool {
		return registryStatus(err, http.StatusNotFound, transport.ManifestUnknownErrorCode, transport.NameUnknownErrorCode)
	}, fixed("An image was not found. Check the name and tag of the FROM image (and of COPY --from images); " +
		"for --custom-platform builds check the image is published for that platform. Some registries answer " +
		"\"not found\" for private images when kaniko has no credentials for them.")},
	{RateLimited, func(err error) bool {
		return registryStatus(err, http.StatusTooManyRequests, transport.TooManyRequestsErrorCode) ||
			containsAny(err, "toomanyrequests")
	}, fixed("The registry is rate limiting kaniko. Log in to it (anonymous pulls from Docker Hub have the " +
		"lowest limits), pull through a mirror with --registry-mirror, warm a --cache-dir, or raise " +
		"--registry-retry and --retry-max-delay to wait longer between tries.")},
	{TLSFailure, isTLSError, fixed("TLS verification of the registry failed. Add its CA with " +
		"--registry-certificate host=/path/to/ca.crt, or, for a registry you trust on a private network, " +
		"use --skip-tls-verify-registry host (or --insecure-registry host for plain HTTP).")},
	{NetworkFailure, isNetworkError, fixed("kaniko could not reach a host. Check DNS and that the build pod " +
		"can reach the registry; behind a proxy set HTTP_PROXY, HTTPS_PROXY and NO_PROXY on the executor " +
		"container. Flaky networks are retried with --registry-retry.")},
	{DiskFull, func(err error) bool { return errors.Is(err, syscall.ENOSPC) },
		fixed("The disk is full. kaniko unpacks the base image and keeps snapshots in the container's " +
			"filesystem and under /kaniko: give the pod more ephemeral storage (or a larger emptyDir), use a " +
			"smaller base image, pass --cleanup between builds, and keep --cache-dir on a volume with room.")},
	{ExecFormat, func(err error) bool {
		return errors.Is(err, syscall.ENOEXEC) || containsAny(err, "exec format error")
	}, fixed("A RUN command is for another CPU architecture. Building for another platform needs QEMU " +
		"registered with binfmt_misc on the node (for example `docker run --privileged --rm " +
		"tonistiigi/binfmt --install all`), or run the build on a node of that architecture. See docs/multi-platform.md.")},
	{PermissionDenied, func(err error) bool {
		return errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, fs.ErrPermission)
	}, fixed("Permission denied. kaniko must run as root inside its container to set file owners; check " +
		"the pod's securityContext (runAsUser: 0) and that mounted volumes are writable. To run without root, " +
		"build into a directory with --root-dir (see docs/root-dir.md and docs/rootless.md).")},
	{CommandNotFound, func(err error) bool { return exitCode(err) == 127 },
		fixed("A RUN command exited with code 127: the program was not found in the image. Install it in an " +
			"earlier step, check PATH (set with ENV), and remember that a stage built FROM scratch or a distroless image has no shell.")},
	{OutOfMemory, func(err error) bool { return exitCode(err) == 137 },
		fixed("A RUN command was killed (exit code 137), usually by the out-of-memory killer. Raise the memory " +
			"limit of the build container or make the command use less memory.")},
	{RunFailed, func(err error) bool { return exitCode(err) > 0 },
		fixed("A RUN command failed; its output is above this message. Its exit code is kaniko's exit code. " +
			"The build summary shows which step it was.")},
	{FileNotFound, func(err error) bool { return errors.Is(err, fs.ErrNotExist) },
		fixed("A file was not found. Paths in COPY and ADD are relative to --context (and --context-sub-path), " +
			"and files listed in .dockerignore are left out of the context; --dockerfile is relative to the " +
			"context unless it is absolute.")},
}

// For returns the hint for err, if one fits.
func For(err error) (Hint, bool) {
	if err == nil {
		return Hint{}, false
	}
	for _, m := range matchers {
		if m.match(err) {
			return Hint{ID: m.id, Text: m.text(err)}, true
		}
	}
	return Hint{}, false
}

// IDs returns the ID of every hint.
func IDs() []string {
	ids := make([]string, len(matchers))
	for i, m := range matchers {
		ids[i] = m.id
	}
	return ids
}

// registryStatus reports whether err is a registry error with HTTP status
// code status or one of codes.
func registryStatus(err error, status int, codes ...transport.ErrorCode) bool {
	var terr *transport.Error
	if !errors.As(err, &terr) {
		return false
	}
	if terr.StatusCode == status {
		return true
	}
	for _, d := range terr.Errors {
		for _, c := range codes {
			if d.Code == c {
				return true
			}
		}
	}
	return false
}

func isTLSError(err error) bool {
	var (
		unknownAuthority x509.UnknownAuthorityError
		hostname         x509.HostnameError
		invalid          x509.CertificateInvalidError
		verify           *tls.CertificateVerificationError
		header           tls.RecordHeaderError
	)
	return errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.As(err, &verify) || errors.As(err, &header) ||
		containsAny(err, "x509: certificate", "server gave HTTP response to HTTPS client")
}

func isNetworkError(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return true
	}
	var nerr net.Error
	return errors.As(err, &nerr) && nerr.Timeout()
}

func exitCode(err error) int {
	var eerr *exec.ExitError
	if !errors.As(err, &eerr) {
		return -1
	}
	if ws, ok := eerr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		// As a shell reports it.
		return 128 + int(ws.Signal())
	}
	return eerr.ExitCode()
}

func containsAny(err error, subs ...string) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range subs {
		if strings.Contains(msg, strings.ToLower(s)) {
			return true
		}
	}
	return false
}
