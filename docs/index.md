# kaniko

kaniko builds container images from a Dockerfile, inside a container or a
Kubernetes cluster, without a Docker daemon. It runs each instruction of the
Dockerfile in userspace and snapshots the filesystem after each one, so it
can build where a daemon cannot run safely, such as an ordinary Kubernetes
pod or a CI job.

This is a maintained fork of
[GoogleContainerTools/kaniko](https://github.com/GoogleContainerTools/kaniko),
which was archived in June 2025. It is not an official Google product.

## Start here

- [Getting started](getting-started.md): build your first image with Docker
  or in Kubernetes.
- CI recipes: [GitHub Actions](ci/github-actions.md),
  [GitLab CI](ci/gitlab-ci.md), [Tekton](ci/tekton.md),
  [Argo Workflows](ci/argo-workflows.md),
  [Google Cloud Build](ci/google-cloud-build.md).
- [Executor flags](reference/executor.md) and
  [warmer flags](reference/warmer.md), generated from the code, with
  [notes and examples](reference/flag-notes.md) for the flags that need them.
- [Troubleshooting](troubleshooting.md) and [Limitations](limitations.md).

## Images

| Image | Tags |
| --- | --- |
| `ghcr.io/suhdev/kaniko/executor` | `latest`, `vX.Y.Z`, `debug`, `vX.Y.Z-debug`, `slim`, `vX.Y.Z-slim` |
| `ghcr.io/suhdev/kaniko/warmer` | `latest`, `vX.Y.Z` |

Images are built for `linux/amd64`, `linux/arm64`, `linux/s390x` and
`linux/ppc64le` (no `ppc64le` for `debug`), signed keylessly with cosign, and
carry SBOM and provenance attestations: see
[Verifying kaniko images](security.md#verifying-kaniko-images). Every commit
to `main` is also published as `<git sha>`, `<git sha>-debug` and
`<git sha>-slim`.

**Coming from upstream?** Replace `gcr.io/kaniko-project/executor` with
`ghcr.io/suhdev/kaniko/executor` and `gcr.io/kaniko-project/warmer` with
`ghcr.io/suhdev/kaniko/warmer`. Flags and behavior are unchanged unless the
[changelog](https://github.com/suhdev/kaniko/blob/main/CHANGELOG.md) says
otherwise.

## How kaniko works

The executor image extracts the filesystem of the base image (the `FROM`
image) into its own root, or into `--root-dir`. It then runs the
instructions of the Dockerfile one by one; after each one it snapshots the
filesystem in userspace and appends a layer of the changed files to the
image, and updates the image config. At the end it pushes the image, or
saves it as a tarball or OCI layout.

![Demo](demo.gif)

## Similar tools

[BuildKit](https://github.com/moby/buildkit) (with `buildctl` or
`docker buildx`) and [Buildah](https://github.com/containers/buildah) also
build images without a Docker daemon. BuildKit runs `RUN` instructions in
nested containers, which needs seccomp and AppArmor relaxed when it runs in
a container itself, and supports more Dockerfile features. Buildah follows
a fork-exec model and also builds without a Dockerfile. kaniko creates no
nested containers, which is why it runs in an unprivileged pod, at the cost
of the isolation described in [Security](security.md).

## Support

Only the latest minor release receives fixes, including security fixes.
Report bugs and feature requests as
[GitHub issues](https://github.com/suhdev/kaniko/issues), and
vulnerabilities privately as
[SECURITY.md](https://github.com/suhdev/kaniko/blob/main/SECURITY.md)
describes. To contribute, see
[DEVELOPMENT.md](https://github.com/suhdev/kaniko/blob/main/DEVELOPMENT.md).

Video: [Kaniko - Building Container Images In Kubernetes Without Docker](https://youtu.be/EgwVQN6GNJg).
