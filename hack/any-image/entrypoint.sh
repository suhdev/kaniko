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

# Runs the kaniko executor with --root-dir, and fails when the build changed
# any file of the image this script runs in.
set -eu

ROOT_DIR=${KANIKO_ROOT_DIR:-/build-root}

# Lists every file of this image with its mode, owner, size and modification
# time, leaving out kaniko's own directories and mounts such as the build
# context. / itself is left out too: kaniko creates its directories there.
fingerprint() {
  rootdev=$(stat -c %d /)
  find / -mindepth 1 -xdev \( -path "$ROOT_DIR" -o -path /kaniko -o -path /tmp \) -prune -o -print \
    | LC_ALL=C sort | while IFS= read -r f; do
      [ "$(stat -c %d "$f")" = "$rootdev" ] || continue
      stat -c '%n %f %u:%g %s %Y' "$f"
    done | sha256sum
}

before=$(fingerprint)
status=0
/usr/local/bin/kaniko-executor --root-dir="$ROOT_DIR" "$@" || status=$?
after=$(fingerprint)
if [ "$before" != "$after" ]; then
  echo "kaniko changed files of the image it runs in" >&2
  exit 1
fi
exit "$status"
