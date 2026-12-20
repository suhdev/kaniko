# Limitations

What kaniko does not do, and what to do instead.

## Platform

- **Linux images only.** kaniko unpacks images into a Linux filesystem and
  runs `RUN` with Linux syscalls; Windows containers are not supported.
- **Registry v2 only.** The v1 Registry API was retired by every major
  registry ([Docker's deprecation notice](https://www.docker.com/blog/registry-v1-api-deprecation/)).
- **Other architectures need emulation.** `RUN` instructions of another
  platform run under QEMU, which must be registered on the node; see
  [Multi-platform images](multi-platform.md).

## Isolation

- **kaniko is not a sandbox.** `RUN` commands run as root in kaniko's own
  container, with its credentials and network. Untrusted Dockerfiles need the
  pod restrictions in [Security](security.md).
- **It builds over its own root filesystem by default**, so the executor
  only works in the kaniko image. To run it in another image (a CI agent, for
  example), use `--root-dir`: see [Running kaniko in any image](root-dir.md).
- **Root inside the container is expected.** Builds without root work only
  in limited cases: see [Rootless builds](rootless.md).

## Dockerfile

- kaniko implements the features listed in
  [Dockerfile compatibility](compatibility.md) and fails, naming each one,
  on those it cannot build as `docker buildx` would, unless
  `--allow-unsupported-features` is set.
- `RUN --mount` mounts are emulated by copying when kaniko lacks
  `CAP_SYS_ADMIN`; see [RUN --mount](run-mount.md) for the differences.
- `RUN --security=insecure` and `RUN --device` are not supported: kaniko
  has no entitlements to grant. `RUN --network=none` needs `CAP_SYS_ADMIN`.
- There is no `RUN --chown` in Docker or BuildKit either; use `USER` or
  `COPY --chown`.

## Builds

- **Platforms are built one after another** in one run. Build them in
  parallel jobs on native runners and merge them with `executor manifest` to
  save time.
- **One build per container at a time.** kaniko owns its container's
  filesystem while it builds; use `--cleanup` when a container runs several
  builds in sequence.
- **No build daemon or shared cache server.** Layer caches live in a registry
  repository (or an OCI layout); base images can be kept in a `--cache-dir`
  filled by the warmer. See [Layer caching](caching.md).
