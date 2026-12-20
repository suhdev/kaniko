# Dockerfile compatibility

kaniko parses Dockerfiles with BuildKit's parser, so it accepts the same syntax
as `docker buildx`. This page lists which features kaniko implements and how
the result compares with an image built by `docker buildx`.

kaniko fails the build, naming the line, when a Dockerfile uses a feature
marked **error** below, because ignoring it would produce a different image.
Pass `--allow-unsupported-features` to log those as warnings and build anyway.
Features marked **warning** are ignored with a warning: the image still works,
but it can differ from a BuildKit build (for example it is larger).

## Instructions and flags

| Feature | Status | Conformance case |
| --- | --- | --- |
| `FROM`, multi-stage builds, `COPY --from=<stage or image>` | Supported | `multistage` |
| `FROM --platform`, such as `FROM --platform=$BUILDPLATFORM` | Supported: the base image is pulled for that platform. See [Multi-platform images](multi-platform.md) | |
| `TARGETPLATFORM`, `TARGETOS`, `TARGETARCH`, `TARGETVARIANT`, `BUILDPLATFORM`, `BUILDOS`, `BUILDARCH`, `BUILDVARIANT` | Supported: set for every build, used in `FROM` lines or after `ARG` | |
| `ARG`, `ENV`, `LABEL`, `WORKDIR`, `USER`, `EXPOSE`, `VOLUME`, `CMD`, `ENTRYPOINT`, `SHELL`, `HEALTHCHECK`, `STOPSIGNAL`, `ONBUILD` | Supported | `instructions` |
| `RUN` (shell and exec form) | Supported | `instructions` |
| `RUN <<EOF` heredocs, including `<<-`, quoted delimiters, several heredocs and `#!` scripts | Supported | `run-heredoc` |
| `RUN --network=default\|host` | Supported (kaniko's own network) | `run-network` |
| `RUN --network=none` | Supported; needs `CAP_SYS_ADMIN` to create a network namespace, otherwise an error (a warning with `--allow-unsupported-features`). Without `CAP_NET_ADMIN` the loopback interface stays down | `run-network` |
| `RUN --security=sandbox` | Supported | `run-network` |
| `RUN --security=insecure` | Error: kaniko has no entitlements to grant | |
| `RUN --mount=type=secret` with `--secret` | Supported, with `id`, `target`, `env`, `required`, `mode`, `uid` and `gid`. See [RUN --mount](run-mount.md) | `run-mount-secret` |
| `RUN --mount=type=ssh` with `--ssh` | Supported: forwards an agent socket or serves key files | |
| `RUN --mount=type=cache` | Supported, with `id`, `sharing`, `from`, `source`, `mode`, `uid` and `gid`. Caches persist in `--mount-cache-dir` | `run-mount-cache` |
| `RUN --mount=type=bind` | Supported, from the build context, a stage or an image, read-only or `rw` with changes discarded | `run-mount-bind` |
| `RUN --mount=type=tmpfs` | Supported; `size=` is only enforced when kaniko has `CAP_SYS_ADMIN` | `run-mount-tmpfs` |
| `RUN --device` | Error | |
| `COPY`/`ADD` with `--chmod` (octal) and `--chown` | Supported | `copy-chmod-chown` |
| `COPY`/`ADD <<EOF` heredocs, with `--chmod`/`--chown` and variable expansion | Supported | `copy-heredoc` |
| `COPY`/`ADD --parents`, including `/./` pivots | Supported | `copy-parents` |
| `COPY`/`ADD --exclude` | Supported | `copy-exclude` |
| `COPY --link` (and `ADD --link` for local files and heredocs) | Supported: the destination's symlinks are replaced instead of followed, and with `--cache` the layer's cache key does not depend on earlier layers, so it is reused when only the base image changes | `copy-link` |
| `ADD <url>` | Supported | `add-remote` |
| `ADD --checksum=<digest> <url>` | Supported; a mismatch fails the build | `add-remote` |
| `ADD --checksum` with a local source | Error, as in BuildKit | |
| `ADD <git url>#<branch, tag or commit>[:<subdir>]`, `--keep-git-dir`, `--checksum=<commit>` | Supported. Private repositories use `GIT_USERNAME`/`GIT_PASSWORD`/`GIT_TOKEN` over HTTPS or the SSH agent | `add-git` |
| `ADD <local tar>`, `--unpack` | Supported | `add-local-tar` |
| `# syntax=docker/dockerfile:<version>` | Supported (the directive is ignored; kaniko's parser is used) | |
| `# syntax=<any other frontend>` | Error: kaniko cannot run custom frontends | |

## Filesystem snapshots

| Behaviour | Status | Conformance case |
| --- | --- | --- |
| Changes are detected in every `--snapshot-mode`, including rewrites that keep the original mtime | Supported | `snapshot-links` |
| Symlinked directories in the base image (for example `/lib -> usr/lib`) are followed inside the image, never on the host | Supported | `snapshot-links` |
| Dangling symlinks and symlink loops | Supported | `snapshot-links` |
| Hardlinks within a layer and to files from earlier layers | Supported | `snapshot-links` |
| Deletions (whiteouts), including under renamed or replaced directories, and opaque whiteouts in base images | Supported | `snapshot-links` |
| A file replaced by a directory, symlink or FIFO and vice versa | Supported | `snapshot-links` |
| File capabilities (`setcap`), other extended attributes, setuid, setgid and sticky bits | Supported. `security.selinux`, `system.*` (ACLs) and overlayfs attributes are not copied | `snapshot-special-files` |
| FIFOs and device nodes | Supported; device nodes need `CAP_MKNOD` (granted by default by Docker and Kubernetes) | `snapshot-special-files` |
| `GODEBUG=fips140=only` | Supported: snapshots and cache keys only use SHA-256 | |

### Known differences

- With `ADD --chmod=<mode> <url> <dir>/`, BuildKit also gives the directory it
  creates for the destination that mode. kaniko creates it with `0755`.
- BuildKit leaves empty `/proc` and `/sys` mount points behind after a `RUN`
  in images that did not have them. kaniko does not create them.
- Without `CAP_SYS_ADMIN`, kaniko copies or moves `RUN --mount` sources into
  place instead of mounting them, so read-only bind mounts can be written to
  (the changes are discarded) and caches are not shared by concurrent builds.
  See [RUN --mount](run-mount.md#running-without-privileges).
- Appending to a file through one name of a hardlink created in an earlier
  layer changes every name in kaniko, as on any POSIX filesystem. Docker on
  overlayfs breaks the link when it copies the file up, so only the name that
  was written to changes.
- `COPY --link` is a cache optimisation in kaniko: the image is still built
  layer by layer, so a changed base image does not skip the rest of the build.

## Conformance suite

`hack/conformance/run.sh` builds every case in `hack/conformance/testdata` with
`docker buildx` and with the kaniko executor image, and compares the flattened
filesystems (type, mode, owner, link target and content) and the image configs.
The [Docker conformance workflow](https://github.com/suhdev/kaniko/blob/main/.github/workflows/conformance.yaml) runs it
nightly and on pull requests that change kaniko's code, and publishes the
matrix in the job summary.

To run it locally you need Docker with a buildx builder that can export to a
file, such as one created with `docker buildx create --driver docker-container`:

```shell
docker buildx build --load --target kaniko-executor -f deploy/Dockerfile -t kaniko-executor:dev .
KANIKO_IMAGE=kaniko-executor:dev BUILDX_BUILDER=<builder> hack/conformance/run.sh [case ...]
```

To add a case, create a directory under `hack/conformance/testdata` with a
`Dockerfile` whose `# features:` comment lists what it covers, and its build
context. See `run.sh` for the optional files a case can hold.

### Latest results

Generated with `hack/conformance/run.sh` (Docker 29.9, buildx 0.39) on 2026-12-19; the
`run-mount-*` cases on 2026-12-20, both with and without `CAP_SYS_ADMIN`; `snapshot-links`
on 2026-12-20.

| Case | Features | Result |
| --- | --- | --- |
| `add-git` | ADD git repository<br>ADD git ref<br>ADD --keep-git-dir | ✅ match |
| `add-local-tar` | ADD local tar<br>ADD --unpack=false | ✅ match |
| `add-remote` | ADD URL<br>ADD --checksum | 🟡 known differences |
| `copy-chmod-chown` | COPY --chmod<br>COPY --chown<br>ADD --chown<br>COPY directory<br>COPY wildcard | ✅ match |
| `copy-exclude` | COPY --exclude<br>ADD --exclude | ✅ match |
| `copy-heredoc` | COPY heredoc<br>COPY heredoc --chmod --chown<br>COPY heredoc variable expansion<br>COPY quoted heredoc<br>ADD heredoc | ✅ match |
| `copy-link` | COPY --link<br>ADD --link | ✅ match |
| `copy-parents` | COPY --parents<br>COPY --parents with /./ pivot | ✅ match |
| `instructions` | ENV<br>ARG<br>LABEL<br>WORKDIR<br>USER<br>EXPOSE<br>VOLUME<br>CMD<br>ENTRYPOINT<br>SHELL<br>HEALTHCHECK<br>STOPSIGNAL<br>ONBUILD<br>RUN exec form | ✅ match |
| `multistage` | multi-stage builds<br>COPY --from stage<br>COPY --from image | ✅ match |
| `run-heredoc` | RUN heredoc<br>RUN heredoc with shebang<br>RUN heredoc fed to a command<br>RUN several heredocs<br>RUN <<- tab stripping | ✅ match |
| `run-mount-bind` | RUN --mount=type=bind (context, from=stage, from=image, rw)<br>.dockerignore applies | ✅ match |
| `run-mount-cache` | RUN --mount=type=cache (id=, sharing=, uid=, mode=)<br>cache contents stay out of the image | ✅ match |
| `run-mount-secret` | RUN --mount=type=secret (file, env=, target=, mode=, uid=)<br>--secret | ✅ match |
| `run-mount-tmpfs` | RUN --mount=type=tmpfs (size=)<br>files written there stay out of the image | ✅ match |
| `run-network` | RUN --network=none<br>RUN --security=sandbox | ✅ match |
| `snapshot-links` | writes through symlinked directories<br>dangling and looping symlinks<br>hardlinks across layers<br>deletes under renamed directories<br>file/directory type changes<br>rewrites with pinned mtimes | ✅ match |
| `snapshot-special-files` | file capabilities (setcap)<br>setuid and setgid bits<br>FIFOs<br>device nodes | not run locally (needs apt); runs in CI |
