#!/bin/sh
# Copyright 2026 Google LLC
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

# Builds kaniko's four images (executor, debug, slim, warmer) from
# deploy/Dockerfile and, when TAG is set, pushes them to $REGISTRY.
#
# Stock kaniko can't build these images: it never snapshots its own
# directory, /kaniko, which is where the images keep everything. So this
# compiles the executor from the checkout and runs it with --kaniko-dir
# under /tmp/conduit, which makes /kaniko an ordinary path of the image.
# (--root-dir would be neater, but its RUN commands get no /dev/null without
# CAP_MKNOD, which neither Conduit's containers nor MicroVMs have, and the go
# command needs it.)
#
# kaniko builds in the root of this container, as the kaniko image does: it
# replaces the container's files with each image it builds, except for the
# ignored paths below. So after the first build only the shell already
# running this script, its builtins, and the files under /tmp/conduit, /in and
# /out are left to use. kaniko-debug is built last, so the container ends up
# with its busybox shell for whatever runs after this script.
#
# Environment:
#   SRC        the checkout (read-only)
#   VERSION    version stamped into the binaries
#   COMMIT     commit stamped into the binaries
#   TAG        tag to push (`<commit>` or `v1.2.3`); unset or empty: push nothing
#   FLOATING   `true`: also push latest, debug and slim (releases)
#   REGISTRY   e.g. registry.digitalocean.com/studyhut
#   DOCR_CREDS registry credentials `<user>:<password>`, or a file holding them
#   OUT        directory for the pushed digests
set -eu

work=/tmp/conduit/kaniko-images
rm -rf "$work" /tmp/conduit/kaniko-dir
mkdir -p "$work" "$OUT"
cp -R "$SRC" "$work/src"

# Trust the run's egress proxy, when it has a CA of its own.
cp /etc/ssl/certs/ca-certificates.crt "$work/ca.crt"
if [ -f /etc/conduit/ca.pem ]; then cat /etc/conduit/ca.pem >> "$work/ca.crt"; fi
export SSL_CERT_FILE="$work/ca.crt"

echo "== compiling the executor ($VERSION)"
(cd "$work/src" && GOFLAGS="-mod=vendor -trimpath" make VERSION="$VERSION" COMMIT="$COMMIT" out/executor)
executor="$work/executor"
cp "$work/src/out/executor" "$executor"
"$executor" version

push=false
if [ -n "${TAG:-}" ]; then
  push=true
  creds="$DOCR_CREDS"
  if [ -f "$creds" ]; then creds=$(cat "$creds"); fi
  host="${REGISTRY%%/*}"
  # In the kaniko directory: when /kaniko exists (left by the previous
  # build), the executor moves it there and points DOCKER_CONFIG at
  # <kaniko dir>/.docker.
  mkdir -p /tmp/conduit/kaniko-dir/.docker
  printf '{"auths":{"%s":{"auth":"%s"}}}\n' "$host" "$(printf %s "$creds" | base64 -w0)" > /tmp/conduit/kaniko-dir/.docker/config.json
  export DOCKER_CONFIG=/tmp/conduit/kaniko-dir/.docker
fi

# build <target> <repo> <versioned tag> [floating tag]
build() {
  target=$1 repo=$2 tag=$3 floating=${4:-}
  echo "== building $target"
  set -- --kaniko-dir=/tmp/conduit/kaniko-dir \
    --ignore-path /conduit --ignore-path /in --ignore-path /out \
    --ignore-path /tmp/conduit --ignore-path /run/secrets --ignore-path /etc/conduit \
    --context "dir://$work/src" --dockerfile "$work/src/deploy/Dockerfile" \
    --target "$target" --custom-platform linux/amd64 \
    --build-arg TARGETOS=linux --build-arg TARGETARCH=amd64 \
    --build-arg VERSION="$VERSION" --build-arg COMMIT="$COMMIT" \
    --registry-mirror mirror.gcr.io
  if [ "$push" = true ]; then
    set -- "$@" --destination "$REGISTRY/$repo:$tag" --digest-file "$OUT/$target"
    if [ "${FLOATING:-false}" = true ] && [ -n "$floating" ]; then
      set -- "$@" --destination "$REGISTRY/$repo:$floating"
    fi
  else
    set -- "$@" --no-push
  fi
  "$executor" "$@"
  if [ "$push" = true ]; then
    # The digest file has no trailing newline, so `read` reports EOF.
    read -r digest < "$OUT/$target" || true
    echo "pushed $REGISTRY/$repo:$tag@$digest"
  fi
}

build kaniko-executor kaniko-executor "${TAG:-}" latest
build kaniko-slim kaniko-executor "${TAG:-}-slim" slim
build kaniko-warmer kaniko-warmer "${TAG:-}" latest
build kaniko-debug kaniko-executor "${TAG:-}-debug" debug
