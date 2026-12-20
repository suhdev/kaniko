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

# The version is derived from git tags (release-please creates them). It can be
# overridden, e.g. `make VERSION=v1.2.3 out/executor` (the image build does this).
GIT_VERSION := $(shell git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null)
GIT_COMMIT := $(shell git rev-parse HEAD 2>/dev/null)
GIT_SHORT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null)
ifeq ($(strip $(VERSION)),)
VERSION := $(if $(GIT_VERSION),$(GIT_VERSION),v0.0.0-dev$(if $(GIT_SHORT_COMMIT),+$(GIT_SHORT_COMMIT)))
endif
ifeq ($(strip $(COMMIT)),)
COMMIT := $(GIT_COMMIT)
endif

SHELL := /bin/bash
GOOS ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)
ORG := github.com/suhdev
PROJECT := kaniko
REGISTRY ?= ghcr.io/suhdev/kaniko

REPOPATH ?= $(ORG)/$(PROJECT)
VERSION_PACKAGE = $(REPOPATH)/pkg/version

GO_FILES := $(shell find . -type f -name '*.go' -not -path "./vendor/*")
GO_LDFLAGS := '-extldflags "-static"
GO_LDFLAGS += -X $(VERSION_PACKAGE).version=$(VERSION)
GO_LDFLAGS += -X $(VERSION_PACKAGE).commit=$(COMMIT)
GO_LDFLAGS += -w -s # Drop debugging symbols.
GO_LDFLAGS += '
GO_BUILD_FLAGS := -trimpath

EXECUTOR_PACKAGE = $(REPOPATH)/cmd/executor
WARMER_PACKAGE = $(REPOPATH)/cmd/warmer
KANIKO_PROJECT = $(REPOPATH)/kaniko
BUILD_ARG ?=

# Force using Go Modules and always read the dependencies from
# the `vendor` folder.
export GO111MODULE = on
export GOFLAGS = -mod=vendor


out/executor: $(GO_FILES)
	GOARCH=$(GOARCH) GOOS=$(GOOS) CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -ldflags $(GO_LDFLAGS) -o $@ $(EXECUTOR_PACKAGE)

out/warmer: $(GO_FILES)
	GOARCH=$(GOARCH) GOOS=$(GOOS) CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -ldflags $(GO_LDFLAGS) -o $@ $(WARMER_PACKAGE)

.PHONY: install-container-diff
install-container-diff:
	@ curl -LO https://github.com/GoogleContainerTools/container-diff/releases/download/v0.17.0/container-diff-$(GOOS)-amd64 && \
		chmod +x container-diff-$(GOOS)-amd64 && sudo mv container-diff-$(GOOS)-amd64 /usr/local/bin/container-diff

.PHONY: k3s-setup
k3s-setup:
	@ ./scripts/k3s-setup.sh

.PHONY: test
test: out/executor
	@ ./scripts/test.sh

# Filesystem, snapshot and cache-key code must not use algorithms that are
# disallowed in FIPS 140-3 mode.
FIPS_PACKAGES ?= ./pkg/snapshot/... ./pkg/util/... ./pkg/filesystem/... ./pkg/executor/...

.PHONY: test-fips
test-fips:
	GODEBUG=fips140=only go test $(FIPS_PACKAGES)

# Benchmarks snapshotting (time and peak RSS per phase) on a synthetic corpus.
BENCHMARK_FILES ?= 100000
BENCHMARK_OUT ?= out/benchmark/snapshot.json

.PHONY: benchmark-snapshot
benchmark-snapshot:
	go run ./hack/benchmark/snapshot -files $(BENCHMARK_FILES) -out $(BENCHMARK_OUT)

# Benchmarks cache lookups of a cache-hit build against a registry with
# latency, one at a time as before E6 and in parallel with prefetching.
.PHONY: benchmark-cache
benchmark-cache:
	go test -run '^$$' -bench BenchmarkCacheLookup -benchtime 5x ./pkg/executor

test-with-coverage: test
	go tool cover -html=out/coverage.out

# Regenerates the command-line reference in docs/reference from the code.
.PHONY: docs
docs:
	go run ./hack/gendocs -out docs/reference

# Builds the documentation site into site/ (needs Python 3).
.PHONY: docs-site
docs-site: docs
	python3 -m venv out/docs-venv
	out/docs-venv/bin/pip install -q -r docs/requirements.txt
	NO_MKDOCS_2_WARNING=1 out/docs-venv/bin/mkdocs build --strict --site-dir site

.PHONY: vet
vet:
	go vet ./...

# Keep the govulncheck version in sync with .github/workflows/govulncheck.yaml.
GOVULNCHECK_VERSION ?= v1.11.0

.PHONY: vulncheck
vulncheck:
	GOFLAGS= go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: check-reproducible
check-reproducible:
	./hack/check-reproducible.sh

.PHONY: lint
lint:
	@ ./hack/linter.sh

.PHONY: version
version:
	@ echo $(VERSION)


# Runs the integration suite against a local registry (localhost:5000) and a
# fake GCS server. Only Docker (and container-diff, see install-container-diff)
# is required. Set IMAGE_REPO/GCS_BUCKET to run against real infrastructure.
# Use DOCKERFILE_PATTERN or RUN to narrow down what runs, e.g.
#   make integration-test RUN=TestRun DOCKERFILE_PATTERN=Dockerfile_test_copy
.PHONY: integration-test
integration-test:
	@ ./scripts/integration-test.sh $(if $(RUN),-run "$(RUN)")

.PHONY: integration-test-run
integration-test-run:
	@ ./scripts/integration-test.sh -run "TestRun"

.PHONY: integration-test-layers
integration-test-layers:
	@ ./scripts/integration-test.sh -run "TestLayers"

.PHONY: integration-test-k8s
integration-test-k8s:
	@ ./scripts/integration-test.sh -run "TestK8s"

.PHONY: integration-test-misc
integration-test-misc:
	$(eval RUN_ARG=$(shell ./scripts/misc-integration-test.sh))
	@ ./scripts/integration-test.sh -run "$(RUN_ARG)"

.PHONY: k8s-executor-build-push
k8s-executor-build-push:
	DOCKER_BUILDKIT=1 docker build ${BUILD_ARG} --build-arg=GOARCH=$(GOARCH) --build-arg=TARGETOS=linux --build-arg=VERSION=$(VERSION) --build-arg=COMMIT=$(COMMIT) -t $(REGISTRY)/executor:latest -f deploy/Dockerfile --target kaniko-executor .
	docker push $(REGISTRY)/executor:latest


.PHONY: images
images: DOCKER_BUILDKIT=1
images:
	docker build ${BUILD_ARG} --build-arg=TARGETARCH=$(GOARCH) --build-arg=TARGETOS=linux --build-arg=VERSION=$(VERSION) --build-arg=COMMIT=$(COMMIT) -t $(REGISTRY)/executor:latest -f deploy/Dockerfile --target kaniko-executor .
	docker build ${BUILD_ARG} --build-arg=TARGETARCH=$(GOARCH) --build-arg=TARGETOS=linux --build-arg=VERSION=$(VERSION) --build-arg=COMMIT=$(COMMIT) -t $(REGISTRY)/executor:debug -f deploy/Dockerfile --target kaniko-debug .
	docker build ${BUILD_ARG} --build-arg=TARGETARCH=$(GOARCH) --build-arg=TARGETOS=linux --build-arg=VERSION=$(VERSION) --build-arg=COMMIT=$(COMMIT) -t $(REGISTRY)/executor:slim -f deploy/Dockerfile --target kaniko-slim .
	docker build ${BUILD_ARG} --build-arg=TARGETARCH=$(GOARCH) --build-arg=TARGETOS=linux --build-arg=VERSION=$(VERSION) --build-arg=COMMIT=$(COMMIT) -t $(REGISTRY)/warmer:latest -f deploy/Dockerfile --target kaniko-warmer .

.PHONY: push
push:
	docker push $(REGISTRY)/executor:latest
	docker push $(REGISTRY)/executor:debug
	docker push $(REGISTRY)/executor:slim
	docker push $(REGISTRY)/warmer:latest
