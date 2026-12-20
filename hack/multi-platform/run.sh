#!/usr/bin/env bash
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

# End-to-end test of multi-platform builds (docs/multi-platform.md) against a
# local registry:
#
#  1. "parallel": linux/amd64 and linux/arm64 are built by two executor runs
#     at the same time, each writing --digest-file, and `executor manifest`
#     merges them into one index.
#  2. "single": one run with --platform linux/amd64,linux/arm64.
#
# Both images carry provenance and SBOM attestations, and the verify tool
# checks the index, the platform of every image (its RUN ran as that
# architecture, under QEMU when foreign), annotations and referrers.
#
# Needs docker, and QEMU registered with binfmt_misc for the foreign platform
# (docker/setup-qemu-action, or: docker run --privileged --rm
# tonistiigi/binfmt --install arm64).
#
# Environment:
#   KANIKO_IMAGE        executor image (default: ghcr.io/suhdev/kaniko/executor:latest)
#   OUT_DIR             logs and digest files (default: out/multi-platform)
#   REGISTRY_PORT       port of the local registry (default: 5000)
#   KANIKO_DOCKER_ARGS  extra "docker run" arguments for every executor run
#   KANIKO_FLAGS        extra executor flags, such as --registry-mirror

set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
KANIKO_IMAGE=${KANIKO_IMAGE:-ghcr.io/suhdev/kaniko/executor:latest}
OUT_DIR=$(mkdir -p "${OUT_DIR:-out/multi-platform}" && cd "${OUT_DIR:-out/multi-platform}" && pwd)
PORT=${REGISTRY_PORT:-5000}
REG=localhost:${PORT}
CTX=${ROOT}/hack/multi-platform/testdata
read -r -a DOCKER_ARGS <<< "${KANIKO_DOCKER_ARGS:-}"
read -r -a FLAGS <<< "${KANIKO_FLAGS:-}"

registry=kaniko-mp-registry-$$
docker run -d --rm --name "$registry" -p "${PORT}:5000" registry:2 >/dev/null
trap 'docker rm -f "$registry" >/dev/null 2>&1 || true' EXIT
for _ in $(seq 30); do
  curl -sf "http://${REG}/v2/" >/dev/null && break
  sleep 1
done

kaniko() {
  docker run --rm --network host ${DOCKER_ARGS[@]+"${DOCKER_ARGS[@]}"} \
    -v "${CTX}:/workspace:ro" -v "${OUT_DIR}:/out" \
    "$KANIKO_IMAGE" "$@" ${FLAGS[@]+"${FLAGS[@]}"}
}

echo "== parallel builds, then executor manifest"
pids=()
for arch in amd64 arm64; do
  kaniko --context=/workspace --platform="linux/${arch}" --insecure \
    --destination="${REG}/mp:parallel-${arch}" --digest-file="/out/${arch}.digest" \
    --provenance --sbom > "${OUT_DIR}/parallel-${arch}.log" 2>&1 &
  pids+=($!)
done
for i in "${!pids[@]}"; do
  if ! wait "${pids[$i]}"; then
    echo "build $i failed:"; tail -n 50 "${OUT_DIR}"/parallel-*.log; exit 1
  fi
done
kaniko manifest --insecure --destination="${REG}/mp:parallel" \
  --from-digest-file=/out/amd64.digest --from-digest-file=/out/arm64.digest \
  --annotation=index:org.opencontainers.image.title=parallel \
  --digest-file=/out/parallel-index.digest 2>&1 | tee "${OUT_DIR}/manifest.log"

echo "== one run for two platforms"
kaniko --context=/workspace --platform=linux/amd64,linux/arm64 --insecure \
  --destination="${REG}/mp:single" --digest-file=/out/single-index.digest \
  --annotation=index:org.opencontainers.image.title=single \
  --provenance=max --sbom 2>&1 | tee "${OUT_DIR}/single.log"

echo "== verify"
cd "$ROOT"
go run ./hack/multi-platform/verify -attestations -index-annotation org.opencontainers.image.title=parallel \
  "${REG}/mp:parallel" linux/amd64 linux/arm64
go run ./hack/multi-platform/verify -attestations -index-annotation org.opencontainers.image.title=single \
  "${REG}/mp:single" linux/amd64 linux/arm64
for f in parallel-index single-index; do
  test -s "${OUT_DIR}/${f}.digest" || { echo "${f}.digest is empty"; exit 1; }
done

# The arm64 image runs and reports its architecture.
docker run --rm --platform linux/arm64 "${REG}/mp:single" cat /info

if command -v oras >/dev/null; then
  oras discover --plain-http --format tree --platform linux/arm64 "${REG}/mp:single"
fi
echo "multi-platform end-to-end test passed"
