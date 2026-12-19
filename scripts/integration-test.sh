#!/bin/bash
# Copyright 2018 Google LLC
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

# Runs the integration tests.
#
# By default everything runs locally and only Docker is required:
#   - images are pushed to a local registry (registry:2 on localhost:5000)
#   - bucket build contexts use a fake GCS server (fsouza/fake-gcs-server)
#
# Environment variables:
#   IMAGE_REPO          image repository to push to (default: localhost:5000/kaniko-test).
#                       When it is not on localhost no local registry is started.
#   GCS_BUCKET          bucket for bucket-context tests. Defaults to a bucket on the
#                       fake GCS server in local mode; set to "" to skip those tests.
#   STORAGE_EMULATOR_HOST  fake GCS endpoint (default: localhost:4443 in local mode).
#   DOCKERFILE_PATTERN  only build Dockerfiles matching this glob.
#
# Extra arguments are passed to `go test`, e.g. -run TestRun.

set -e

REGISTRY_PORT="${REGISTRY_PORT:-5000}"
FAKE_GCS_PORT="${FAKE_GCS_PORT:-4443}"

function start_local_registry {
  # Reuse a registry that is already listening (e.g. the one k3s-setup.sh deploys).
  if curl -sf "http://localhost:${REGISTRY_PORT}/v2/" >/dev/null; then
    return 0
  fi
  if ! docker start registry >/dev/null 2>&1; then
    docker run --name registry -d -p "${REGISTRY_PORT}:5000" registry:2
  fi
  for _ in $(seq 1 30); do
    curl -sf "http://localhost:${REGISTRY_PORT}/v2/" >/dev/null && return 0
    sleep 1
  done
  echo "local registry did not become ready" >&2
  return 1
}

function start_fake_gcs_server {
  if ! docker start fake-gcs-server >/dev/null 2>&1; then
    docker run -d --name fake-gcs-server -p "${FAKE_GCS_PORT}:4443" \
      fsouza/fake-gcs-server -scheme http -public-host "localhost:${FAKE_GCS_PORT}"
  fi
  for _ in $(seq 1 30); do
    curl -sf "http://localhost:${FAKE_GCS_PORT}/storage/v1/b" >/dev/null && return 0
    sleep 1
  done
  echo "fake GCS server did not become ready" >&2
  return 1
}

function create_fake_gcs_bucket {
  local bucket="$1"
  curl -sf -X POST -H 'Content-Type: application/json' \
    -d "{\"name\": \"${bucket}\"}" \
    "http://localhost:${FAKE_GCS_PORT}/storage/v1/b" >/dev/null || true
}

IMAGE_REPO="${IMAGE_REPO:-localhost:${REGISTRY_PORT}/kaniko-test}"

docker version

if [[ "${IMAGE_REPO}" == localhost:* || "${IMAGE_REPO}" == 127.0.0.1:* ]]; then
  echo "Using local registry at localhost:${REGISTRY_PORT}"
  start_local_registry

  if [[ -z "${GCS_BUCKET+x}" ]]; then
    echo "Using fake GCS server at localhost:${FAKE_GCS_PORT}"
    start_fake_gcs_server
    create_fake_gcs_bucket kaniko-test-bucket
    GCS_BUCKET="gs://kaniko-test-bucket"
    export STORAGE_EMULATOR_HOST="${STORAGE_EMULATOR_HOST:-localhost:${FAKE_GCS_PORT}}"
  fi
fi

echo "Running integration tests..."
make out/executor
make out/warmer

FLAGS=(
  "--timeout=50m"
)

if [[ -n $DOCKERFILE_PATTERN ]]; then
  FLAGS+=("--dockerfiles-pattern=$DOCKERFILE_PATTERN")
fi

FLAGS+=(
  "--bucket=${GCS_BUCKET}"
  "--repo=${IMAGE_REPO}"
)

go test ./integration/... "${FLAGS[@]}" "$@"
