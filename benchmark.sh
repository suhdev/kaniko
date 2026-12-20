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

set -e
# Snapshot benchmark: time and peak RSS of each snapshot phase on a synthetic
# corpus. Needs only Go. See hack/benchmark/snapshot.
make -C "$(dirname "$0")" benchmark-snapshot

# End-to-end build benchmark (integration/benchmark_fs) against the local
# registry the integration suite starts. Needs Docker.
if [ "${E2E:-false}" = "true" ]; then
  BENCHMARK=true "$(dirname "$0")/scripts/integration-test.sh" -run TestSnapshotBenchmark
fi
