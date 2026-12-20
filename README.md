# kaniko - Build images in Kubernetes

[![Unit tests](https://github.com/suhdev/kaniko/actions/workflows/unit-tests.yaml/badge.svg)](https://github.com/suhdev/kaniko/actions/workflows/unit-tests.yaml)
[![Lint](https://github.com/suhdev/kaniko/actions/workflows/lint.yaml/badge.svg)](https://github.com/suhdev/kaniko/actions/workflows/lint.yaml)
[![Integration tests](https://github.com/suhdev/kaniko/actions/workflows/integration-tests.yaml/badge.svg)](https://github.com/suhdev/kaniko/actions/workflows/integration-tests.yaml)
[![Build images](https://github.com/suhdev/kaniko/actions/workflows/images.yaml/badge.svg)](https://github.com/suhdev/kaniko/actions/workflows/images.yaml)

> [!NOTE]
> This is a maintained fork of
> [GoogleContainerTools/kaniko](https://github.com/GoogleContainerTools/kaniko),
> which was archived in June 2025. It is **not** an official Google product and
> is not affiliated with Google.

![kaniko logo](logo/Kaniko-Logo.png)

kaniko builds container images from a Dockerfile, inside a container or a
Kubernetes cluster, without a Docker daemon. It runs each instruction in
userspace and snapshots the filesystem after each one, so it can build where
a daemon cannot run safely, such as an ordinary Kubernetes pod or a CI job.

```shell
docker run --rm -v "$PWD":/workspace \
  -v "$HOME/.docker/config.json":/kaniko/.docker/config.json:ro \
  ghcr.io/suhdev/kaniko/executor:latest \
  --context dir:///workspace --destination ghcr.io/acme/app:dev
```

## Documentation

The documentation is in [docs/](docs/index.md), and is published as a site
with `mkdocs` (see [Building the docs](#building-the-docs)).

| | |
| --- | --- |
| Start | [Getting started](docs/getting-started.md) · [Tutorial](docs/tutorial.md) |
| CI recipes | [GitHub Actions](docs/ci/github-actions.md) · [GitLab CI](docs/ci/gitlab-ci.md) · [Tekton](docs/ci/tekton.md) · [Argo Workflows](docs/ci/argo-workflows.md) · [Google Cloud Build](docs/ci/google-cloud-build.md) |
| Guides | [Build contexts](docs/build-contexts.md) · [Layer caching](docs/caching.md) · [Registries](docs/registries.md) · [RUN --mount](docs/run-mount.md) · [Multi-platform images](docs/multi-platform.md) · [Annotations and attestations](docs/attestations.md) · [Running kaniko in any image](docs/root-dir.md) · [Rootless builds](docs/rootless.md) · [Security](docs/security.md) · [Observability](docs/observability.md) |
| Reference | [Executor flags](docs/reference/executor.md) · [Warmer flags](docs/reference/warmer.md) · [Flag notes](docs/reference/flag-notes.md) · [Dockerfile compatibility](docs/compatibility.md) |
| Help | [Troubleshooting](docs/troubleshooting.md) · [Limitations](docs/limitations.md) |

The flag reference is generated from the code by `make docs`, and a unit
test fails when it is out of date.

## About this fork

This is a maintained fork of
[GoogleContainerTools/kaniko](https://github.com/GoogleContainerTools/kaniko),
which was archived in June 2025. It is **not** an official Google product and
is not affiliated with Google.

- **Images:** `ghcr.io/suhdev/kaniko/executor` (tags `latest`, `vX.Y.Z`,
  `debug`, `slim` and their versioned forms) and
  `ghcr.io/suhdev/kaniko/warmer` (also on Docker Hub as `kaniko-executor`
  and `kaniko-warmer` once the repository's `DOCKERHUB_NAMESPACE` variable
  is set), for `linux/amd64`, `linux/arm64`,
  `linux/s390x` and `linux/ppc64le`, signed with cosign and carrying SBOM and
  provenance attestations ([verifying them](docs/security.md#verifying-kaniko-images)).
- **Migrating from upstream:** replace `gcr.io/kaniko-project/executor` with
  `ghcr.io/suhdev/kaniko/executor` and `gcr.io/kaniko-project/warmer` with
  `ghcr.io/suhdev/kaniko/warmer`. Flags and behavior are unchanged unless the
  [CHANGELOG](CHANGELOG.md) says otherwise. The first fork release is v1.25.0.
- **Go module:** `github.com/suhdev/kaniko`.
- **Support policy:** only the latest minor release receives fixes, including
  security fixes. Report bugs and feature requests as
  [GitHub issues](https://github.com/suhdev/kaniko/issues) and
  vulnerabilities privately as described in [SECURITY.md](SECURITY.md).
- **Roadmap:** see [ROADMAP.md](ROADMAP.md) and the
  [uplift plan](docs/uplift/PLAN.md).

## Building the docs

```shell
make docs        # regenerate docs/reference from the code
make docs-site   # build the site into site/ (needs Python)
```

## Contributing

See [DEVELOPMENT.md](DEVELOPMENT.md) and [CONTRIBUTING.md](CONTRIBUTING.md).
