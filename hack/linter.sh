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

# Runs golangci-lint v2 with the repository configuration (.golangci.yaml).
# The version is pinned here and in .github/workflows/lint.yaml; keep them in sync.

set -e -o pipefail

GOLANGCI_LINT_VERSION="${GOLANGCI_LINT_VERSION:-v2.16.0}"

DIR=$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )
BIN=${DIR}/bin
LINTER="${BIN}/golangci-lint-${GOLANGCI_LINT_VERSION}"

if [ ! -x "${LINTER}" ]; then
	echo "Installing golangci-lint ${GOLANGCI_LINT_VERSION}"
	mkdir -p "${BIN}"
	# Install outside of the vendored module so the linter's own dependencies
	# do not need to be vendored.
	GOFLAGS= GOBIN="${BIN}" go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}"
	mv "${BIN}/golangci-lint" "${LINTER}"
fi

cd "${DIR}/.."
"${LINTER}" run "$@"
