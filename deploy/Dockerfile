# Copyright 2018 Google, Inc. All rights reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Base images are pinned by digest so that a commit always builds from the same
# inputs. Dependabot keeps the tags and digests up to date (.github/dependabot.yml).
# The Go version must match the toolchain directive in go.mod.
FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS golang

FROM golang AS builder
WORKDIR /src

# This arg is passed by docker buildx & contains the target CPU architecture (e.g., amd64, arm64, etc.)
ARG TARGETARCH
ARG TARGETOS

ENV GOARCH=$TARGETARCH
ENV GOOS=$TARGETOS

ENV CGO_ENABLED=0
# The go command finds its GOROOT through /proc/self/exe, which RUN commands
# don't have when kaniko builds with --root-dir and no CAP_SYS_ADMIN (as when
# it builds its own images in CI), so name it.
ENV GOROOT=/usr/local/go
ENV GOBIN=/usr/local/bin
# -trimpath and a fixed linker configuration keep the binaries reproducible.
ENV GOFLAGS="-mod=vendor -trimpath"

# Add .docker config dir, and /kaniko with world write permission (to allow
# non root runs) for the final images, which copy /rootfs.
RUN mkdir -p /kaniko/.docker /rootfs/kaniko && chmod 777 /rootfs/kaniko

COPY . .

#  dependencies https://github.com/golang/go/issues/48332

# The versions of these tools and their transitive dependencies are controlled via go.mod.
# To update the version of any tool installed here, run
#
#   go get <tool>@<commit-sha-or-tag>
#   go mod vendor
#
# Then submit a PR with the changes to `go.mod`, `go.sum`, and `vendor`.

# Get GCR credential helper
RUN go install -ldflags="-s -w" github.com/GoogleCloudPlatform/docker-credential-gcr/v2

# Get Amazon ECR credential helper
RUN go install -ldflags="-s -w" github.com/awslabs/amazon-ecr-credential-helper/ecr-login/cli/docker-credential-ecr-login

# Azure Container Registry credential helper, built from this repository
# (pkg/creds/acr). It keeps the acr-env name for existing credHelpers entries.
RUN go install -ldflags="-s -w" ./cmd/docker-credential-acr-env

# Version information stamped into the binaries. When unset, the Makefile
# derives it from git.
ARG VERSION
ARG COMMIT

RUN \
  --mount=type=cache,target=/root/.cache/go-build \
  --mount=type=cache,target=/go/pkg \
  make VERSION="${VERSION}" COMMIT="${COMMIT}" out/executor out/warmer

# CA certificates come from the digest-pinned golang image rather than a live
# `apt install`, so they only change when the pin changes.
FROM golang AS certs

# use musl busybox since it's staticly compiled on all platforms
FROM busybox:1.38-musl@sha256:d08c8fa1bd2ff48a2e28bab531d5076edf66eed42730a526557206210ebe529c AS busybox

FROM scratch AS kaniko-base-slim

LABEL org.opencontainers.image.source="https://github.com/suhdev/kaniko" \
      org.opencontainers.image.description="kaniko builds container images from a Dockerfile inside a container or Kubernetes cluster" \
      org.opencontainers.image.licenses="Apache-2.0"

# The kaniko directory with world write permission, to allow non root runs.
# Copied rather than made with a RUN command, so that the image also builds
# with kaniko itself without CAP_SYS_ADMIN (see .conduit/).
COPY --from=builder /rootfs/ /

COPY --from=certs /etc/ssl/certs/ca-certificates.crt /kaniko/ssl/certs/
COPY files/nsswitch.conf /etc/nsswitch.conf
ENV HOME /root
ENV USER root
ENV PATH /usr/local/bin:/kaniko
ENV SSL_CERT_DIR=/kaniko/ssl/certs

FROM kaniko-base-slim AS kaniko-base

COPY --from=builder --chown=0:0 /usr/local/bin/docker-credential-gcr /kaniko/docker-credential-gcr
COPY --from=builder --chown=0:0 /usr/local/bin/docker-credential-ecr-login /kaniko/docker-credential-ecr-login
COPY --from=builder --chown=0:0 /usr/local/bin/docker-credential-acr-env /kaniko/docker-credential-acr-env

COPY --from=builder /kaniko/.docker /kaniko/.docker

ENV DOCKER_CONFIG /kaniko/.docker/
ENV DOCKER_CREDENTIAL_GCR_CONFIG /kaniko/.config/gcloud/docker_credential_gcr_config.json
WORKDIR /workspace

### FINAL STAGES ###

FROM kaniko-base AS kaniko-warmer

COPY --from=builder /src/out/warmer /kaniko/warmer

ENTRYPOINT ["/kaniko/warmer"]

FROM kaniko-base AS kaniko-executor

COPY --from=builder /src/out/executor /kaniko/executor

ENTRYPOINT ["/kaniko/executor"]

FROM kaniko-executor AS kaniko-debug

ENV PATH /usr/local/bin:/kaniko:/busybox

COPY --from=builder /src/out/warmer /kaniko/warmer

COPY --from=busybox /bin /busybox
# Declare /busybox as a volume to get it automatically in the path to ignore
VOLUME /busybox

RUN ["/busybox/mkdir", "-p", "/bin"]
RUN ["/busybox/ln", "-s", "/busybox/sh", "/bin/sh"]

FROM kaniko-base-slim AS kaniko-slim

COPY --from=builder /src/out/executor /kaniko/executor

ENTRYPOINT ["/kaniko/executor"]
