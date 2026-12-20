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

# Docker compatibility conformance suite.
#
# Builds every case under hack/conformance/testdata with docker buildx and with the
# kaniko executor image, then compares the two images' filesystems and configs.
# Writes a compatibility matrix to $OUT_DIR/compatibility.md (and to the GitHub
# job summary when run in Actions) and exits non-zero if any case differs.
#
# Usage: hack/conformance/run.sh [case ...]
#
# Environment:
#   KANIKO_IMAGE     executor image to test (default: ghcr.io/suhdev/kaniko/executor:latest)
#   OUT_DIR          where images, logs and the matrix go (default: out/conformance)
#   BUILDX_BUILDER   buildx builder to use; it must support --output type=docker,dest=...
#                    (the docker-container driver does)
#   KANIKO_DOCKER_ARGS  extra "docker run" arguments for every executor run, such as
#                    a proxy or a CA bundle mount
#   KANIKO_FLAGS     extra executor flags for every case, such as --registry-mirror
#
# A case is a directory holding a Dockerfile, whose "# features:" comment lists
# the features it covers, and its build context. Optional files in it:
#   kaniko-docker-args  extra arguments for "docker run" of the executor
#   compare-ignore      comma-separated paths left out of the filesystem comparison
#   secrets             one ID=FILE line per secret, FILE relative to the case, passed
#                       to both builders with --secret
#   known-differences   the expected output of the comparison, for documented gaps;
#                       the case passes as long as the differences stay exactly these

set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
CASES_DIR=$ROOT/hack/conformance/testdata
OUT=${OUT_DIR:-$ROOT/out/conformance}
KANIKO_IMAGE=${KANIKO_IMAGE:-ghcr.io/suhdev/kaniko/executor:latest}

mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
(cd "$ROOT" && go build -o "$OUT/compare" ./hack/conformance/compare)

if [[ $# -gt 0 ]]; then
  cases=("$@")
else
  cases=()
  for d in "$CASES_DIR"/*/; do
    cases+=("$(basename "$d")")
  done
fi

buildx_args=()
if [[ -n "${BUILDX_BUILDER:-}" ]]; then
  buildx_args+=(--builder "$BUILDX_BUILDER")
fi

rows=()
failed=0
for c in "${cases[@]}"; do
  dir=$CASES_DIR/$c
  o=$OUT/$c
  rm -rf "$o"
  mkdir -p "$o"
  features=$(sed -n 's/^# features: //p' "$dir/Dockerfile" | sed 's/; /<br>/g')
  echo "=== $c"

  case_buildx_args=()
  case_kaniko_flags=()
  if [[ -f "$dir/secrets" ]]; then
    while IFS='=' read -r id file; do
      [[ -n "$id" ]] || continue
      case_buildx_args+=(--secret "id=$id,src=$dir/$file")
      case_kaniko_flags+=(--secret "id=$id,src=/workspace/$file")
    done <"$dir/secrets"
  fi

  result="✅ match"
  if ! docker buildx build "${buildx_args[@]}" ${case_buildx_args[@]+"${case_buildx_args[@]}"} --no-cache --pull \
      --output "type=docker,dest=$o/buildx.tar" "$dir" >"$o/buildx.log" 2>&1; then
    result="⚠️ docker buildx failed"
  else
    kaniko_args=()
    if [[ -f "$dir/kaniko-docker-args" ]]; then
      read -r -a kaniko_args <"$dir/kaniko-docker-args"
    fi
    # shellcheck disable=SC2086 # word splitting of the extra arguments is intended
    if ! docker run --rm ${KANIKO_DOCKER_ARGS:-} "${kaniko_args[@]}" \
        -v "$dir:/workspace:ro" -v "$o:/out" "$KANIKO_IMAGE" \
        --context dir:///workspace --dockerfile /workspace/Dockerfile \
        --no-push --tar-path /out/kaniko.tar --destination "conformance/$c:latest" \
        ${case_kaniko_flags[@]+"${case_kaniko_flags[@]}"} ${KANIKO_FLAGS:-} >"$o/kaniko.log" 2>&1; then
      result="❌ kaniko failed"
    else
      ignore=""
      if [[ -f "$dir/compare-ignore" ]]; then
        ignore=$(tr -d '\n' <"$dir/compare-ignore")
      fi
      if "$OUT/compare" -ignore="$ignore" "$o/buildx.tar" "$o/kaniko.tar" >"$o/diff.txt" 2>&1; then
        result="✅ match"
      elif [[ -f "$dir/known-differences" ]] && diff -q <(sort "$dir/known-differences") <(sort "$o/diff.txt") >/dev/null; then
        result="🟡 known differences"
      else
        result="❌ differs ($(wc -l <"$o/diff.txt" | tr -d ' ') differences)"
      fi
    fi
  fi
  case $result in
    ✅* | 🟡*) ;;
    *) failed=$((failed + 1)) ;;
  esac
  echo "    $result"
  # Show why a case failed in the log too; the job summary is not always at hand.
  case $result in
    ❌\ differs*) head -n 50 "$o/diff.txt" | sed 's/^/      /' ;;
    ❌\ kaniko*) tail -n 20 "$o/kaniko.log" | sed 's/^/      /' ;;
    ⚠️*) tail -n 20 "$o/buildx.log" | sed 's/^/      /' ;;
  esac
  rows+=("| \`$c\` | $features | $result |")
done

{
  echo "## kaniko conformance with docker buildx"
  echo
  echo "Kaniko image: \`$KANIKO_IMAGE\`. Generated by \`hack/conformance/run.sh\` on $(date -u +%Y-%m-%d)."
  echo
  echo "| Case | Features | Result |"
  echo "| --- | --- | --- |"
  printf '%s\n' "${rows[@]}"
  for c in "${cases[@]}"; do
    if [[ -s "$OUT/$c/diff.txt" ]] && ! grep -qx "images match" "$OUT/$c/diff.txt"; then
      echo
      echo "<details><summary>Differences in <code>$c</code></summary>"
      echo
      echo '```'
      head -n 50 "$OUT/$c/diff.txt"
      echo '```'
      echo "</details>"
    fi
  done
} >"$OUT/compatibility.md"

if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  cat "$OUT/compatibility.md" >>"$GITHUB_STEP_SUMMARY"
fi
echo
echo "Matrix written to $OUT/compatibility.md ($failed of ${#cases[@]} cases failed)"
[[ $failed -eq 0 ]]
