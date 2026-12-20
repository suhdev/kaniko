# Development

This doc explains the development workflow so you can get started
[contributing](CONTRIBUTING.md) to Kaniko!

## Getting started

First you will need to setup your GitHub account and create a fork:

1. Create [a GitHub account](https://github.com/join)
1. Setup [GitHub access via
   SSH](https://help.github.com/articles/connecting-to-github-with-ssh/)
1. [Create and checkout a repo fork](#checkout-your-fork)

Once you have those, you can iterate on kaniko:

1. [Run your instance of kaniko](README.md#running-kaniko)
1. [Verifying kaniko builds](#verifying-kaniko-builds)
1. [Run kaniko tests](#testing-kaniko)

When you're ready, you can [create a PR](#creating-a-pr)!

## Checkout your fork

kaniko uses Go modules (module path `github.com/suhdev/kaniko`) with a vendored
`vendor/` directory, so it can be cloned anywhere. The Go version is taken from
`go.mod`.

1. Create your own [fork of this
  repo](https://help.github.com/articles/fork-a-repo/)
2. Clone it to your machine:

  ```shell
  git clone git@github.com:${YOUR_GITHUB_USERNAME}/kaniko.git
  cd kaniko
  git remote add upstream git@github.com:suhdev/kaniko.git
  git remote set-url --push upstream no_push
  ```

## Verifying kaniko builds

Images built with kaniko should be no different from images built elsewhere.
While you iterate on kaniko, you can verify images built with kaniko by:

1. Build the image using another system, such as `docker build`
2. Use [`container-diff`](https://github.com/GoogleContainerTools/container-diff) to diff the images

## Testing kaniko

kaniko has both [unit tests](#unit-tests) and [integration tests](#integration-tests).

Please note that the tests require a Linux machine - use Vagrant to quickly set
up the test environment needed if you work with macOS or Windows.

### Unit Tests

The unit tests live with the code they test and can be run with:

```shell
make test   # unit tests, boilerplate and gofmt checks
make vet    # go vet
```

### Lint Checks

Linting uses [golangci-lint v2](https://golangci-lint.run/) with the
configuration in [`.golangci.yaml`](.golangci.yaml). The pinned version is
installed into `hack/bin` on first use:

```shell
make lint
```

To fix any `gofmt` issues, you can simply run `gofmt` with `-w` flag like this

```shell
find . -name "*.go" | grep -v vendor/ | xargs gofmt -l -s -w
```

### Dependencies and supply chain

* Dependencies are vendored. After changing `go.mod`, run `go mod tidy` and
  `go mod vendor`; CI fails if `vendor/` is out of sync. Dependabot opens
  grouped weekly updates for Go modules, GitHub Actions and the base images.
* `make vulncheck` runs [govulncheck](https://go.dev/doc/tutorial/govulncheck).
  CI runs it on every PR and fails if the code reaches a known vulnerability.
  The published images are scanned nightly with Trivy, and findings are
  tracked in a single issue labelled `image-vulnerabilities`.
* Mocks are generated with [`go.uber.org/mock`](https://github.com/uber-go/mock):
  `go generate ./pkg/mocks/...`, then restore the license header.
* Base images in `deploy/Dockerfile` are pinned by digest, and the images are
  built reproducibly: `make check-reproducible` builds the executor twice from
  scratch with `SOURCE_DATE_EPOCH` set to the commit time and checks that the
  two image digests match. It needs Docker with buildx.

### Integration tests

The integration tests live in [`integration`](./integration). They build each
Dockerfile in `integration/dockerfiles` with both `docker build` and kaniko and
compare the results with
[`container-diff`](https://github.com/GoogleContainerTools/container-diff#installation)
(`make install-container-diff`).

By default they run entirely on your machine and only need Docker:

* images are pushed to a local registry (`registry:2` on `localhost:5000`),
* bucket build contexts use a fake GCS server
  ([fsouza/fake-gcs-server](https://github.com/fsouza/fake-gcs-server) on
  `localhost:4443`, exposed to kaniko via `STORAGE_EMULATOR_HOST`).

Both containers are started automatically by `scripts/integration-test.sh`.
The suite compares against the classic builder, so set `DOCKER_BUILDKIT=0`:

```shell
export DOCKER_BUILDKIT=0
make integration-test                                   # everything (TestK8s is skipped without a cluster)
make integration-test RUN=TestRun DOCKERFILE_PATTERN='Dockerfile_test_add*'
make integration-test-run                               # TestRun only
make integration-test-layers                            # TestLayers only
make integration-test-misc                              # everything else
make k3s-setup k8s-executor-build-push integration-test-k8s   # needs k3s
```

The same targets run in GitHub Actions on every pull request
(`.github/workflows/integration-tests.yaml`).

#### Running against real infrastructure

Set `IMAGE_REPO` to push somewhere other than the local registry, and
`GCS_BUCKET` to use a real bucket (or `GCS_BUCKET=` to skip bucket tests). For
GCR/GCS you need `gcloud auth login` and
`gcloud auth application-default login`.

```shell
IMAGE_REPO=gcr.io/my-project GCS_BUCKET=gs://my-bucket make integration-test
```

You can also run tests with `go test` directly:

```shell
go test ./integration -v --repo localhost:5000/kaniko-test -run TestLayers/test_layer_Dockerfile_test_copy
```

### Benchmarking

#### Snapshot benchmark

`make benchmark-snapshot` measures the time and peak RSS of each snapshot
phase (initial scan, no change, small change, a large `npm install`-like
change) for every snapshot mode on a synthetic corpus of small, medium and
large files. It only needs Go:

```shell
make benchmark-snapshot BENCHMARK_FILES=100000
go run ./hack/benchmark/snapshot compare base.json out/benchmark/snapshot.json
```

On a pull request, add the `benchmark` label (or run the "Benchmarks"
workflow by hand) to compare the pull request with its base branch; the
results are in the job summary.

#### Cache benchmark

`make benchmark-cache` measures the cache lookups of a cache-hit build: 16
cached layers of 2 MiB in an in-process registry that adds 20 ms to every
request. `sequential` looks up and downloads one layer at a time, as kaniko
did before; `parallel` is the current lookup with background prefetching.
The `benchmark` label runs it too.

#### Build benchmarks

The goal is for Kaniko to be at least as fast at building Dockerfiles as Docker is, and to that end, we've built
in benchmarking to check the speed of not only each full run, but also how long each step of each run takes. To turn
on benchmarking, just set the `BENCHMARK_FILE` environment variable, and kaniko will output all the benchmark info
of each run to that file location.

```shell
docker run -v $(pwd):/workspace -v ~/.config:/root/.config \
-e BENCHMARK_FILE=/workspace/benchmark_file \
ghcr.io/suhdev/kaniko/executor:latest \
--dockerfile=<path to Dockerfile> --context=/workspace \
--destination=gcr.io/my-repo/my-image
```
Additionally, the integration tests can output benchmarking information to a `benchmarks` directory under the
`integration` directory if the `BENCHMARK` environment variable is set to `true.`

```shell
BENCHMARK=true go test -v --bucket $GCS_BUCKET --repo $IMAGE_REPO
```

#### Benchmarking your GCB runs
If you are GCB builds are slow, you can check which phases in kaniko are bottlenecks or taking more time.
To do this, add "BENCHMARK_ENV" to your cloudbuild.yaml like this.
```shell script
steps:
- name: 'ghcr.io/suhdev/kaniko/executor:latest'
  args:
  - --build-arg=NUM=${_COUNT}
  - --no-push
  - --snapshot-mode=redo
  env:
  - 'BENCHMARK_FILE=gs://$PROJECT_ID/gcb/benchmark_file'
```
You can download the file `gs://$PROJECT_ID/gcb/benchmark_file` using `gsutil cp` command.

## Creating a PR

When you have changes you would like to propose to kaniko, you will need to:

1. Give the pull request a [Conventional Commits](https://www.conventionalcommits.org/)
   title (see [CONTRIBUTING.md](CONTRIBUTING.md#commit-messages)); it becomes the
   squash commit and the changelog entry.
1. Describe what issue you are fixing and how you are fixing it
   (include references to [issue numbers](https://help.github.com/articles/closing-issues-using-keywords/)
   if appropriate)
1. [Create a pull request](https://help.github.com/articles/creating-a-pull-request-from-a-fork/)

### Reviews

Each PR must be reviewed by a maintainer and pass the required checks (unit
tests, lint and integration tests). See [RELEASE.md](RELEASE.md) for how
releases are cut.
