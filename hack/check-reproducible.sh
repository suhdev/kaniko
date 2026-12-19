#!/bin/bash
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

# Builds an image target of deploy/Dockerfile twice from scratch (no cache) and
# checks that both builds produce the same image digest.
#
# Usage: hack/check-reproducible.sh [target] [platform]
#   target   defaults to kaniko-executor
#   platform defaults to linux/amd64
#
# Needs docker with buildx. A docker-container builder named kaniko-repro is
# created if it does not exist, because the default docker driver cannot write
# OCI archives with rewritten timestamps.
set -euo pipefail

TARGET="${1:-kaniko-executor}"
PLATFORM="${2:-linux/amd64}"
BUILDER="${BUILDER:-kaniko-repro}"

cd "$(git rev-parse --show-toplevel)"

if ! docker buildx inspect "${BUILDER}" >/dev/null 2>&1; then
  docker buildx create --name "${BUILDER}" --driver docker-container >/dev/null
fi

SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)"
export SOURCE_DATE_EPOCH
VERSION="$(make --no-print-directory version)"
COMMIT="$(git rev-parse HEAD)"

out="$(mktemp -d)"
trap 'rm -rf "${out}"' EXIT

digest() {
  # The OCI layout's index.json lists the image manifest.
  tar -xOf "$1" index.json | python3 -c 'import json,sys; print(json.load(sys.stdin)["manifests"][0]["digest"])'
}

for i in 1 2; do
  echo "Build ${i} of ${TARGET} for ${PLATFORM}..." >&2
  docker buildx build \
    --builder "${BUILDER}" \
    --no-cache \
    --platform "${PLATFORM}" \
    --target "${TARGET}" \
    --build-arg "VERSION=${VERSION}" \
    --build-arg "COMMIT=${COMMIT}" \
    --provenance=false \
    --sbom=false \
    --output "type=oci,dest=${out}/image${i}.tar,rewrite-timestamp=true" \
    --file deploy/Dockerfile \
    . >&2
done

d1="$(digest "${out}/image1.tar")"
d2="$(digest "${out}/image2.tar")"
echo "build 1: ${d1}"
echo "build 2: ${d2}"
if [[ "${d1}" != "${d2}" ]]; then
  echo "FAIL: ${TARGET} is not reproducible" >&2
  exit 1
fi
echo "OK: ${TARGET} is reproducible"
