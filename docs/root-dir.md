# Running kaniko in any image with `--root-dir`

By default kaniko unpacks the base image straight into the root of its own
container and runs `RUN` commands there. That only works in the kaniko image:
in any other image (a Jenkins or GitLab CI agent, a general purpose build
image) the base image overwrites the tools of that image, and `--cleanup` then
deletes them.

With `--root-dir` kaniko builds in a directory of its own instead:

```shell
/usr/local/bin/executor --root-dir=/build-root \
  --context dir:///workspace --destination registry.example.com/app:1.0
```

- The base image is unpacked into the root directory, and every path of the
  image (the destinations of `COPY` and `ADD`, `WORKDIR`, `VOLUME`, `RUN --mount`
  targets, `USER` lookups in `/etc/passwd` and `/etc/group`) is resolved inside
  it. Symbolic links in the image, such as `/lib -> /usr/lib`, are followed as if
  the root directory were `/`, so no link in the image leads out of it.
- `RUN` commands run chrooted into the root directory (`chroot(2)`, which needs
  `CAP_SYS_CHROOT`; Docker and Kubernetes grant it to root containers by
  default).
- Nothing outside of the root directory and the kaniko directory (`/kaniko`, or
  `--kaniko-dir`) is changed, so kaniko's own files, its credential helpers and
  certificates are out of reach of the build.

The images are the same as the ones built in kaniko's own root: the conformance
suite runs every case both ways (see [Conformance](#conformance)).

## Using it

Copy the executor into the image, together with CA certificates if the image
has none:

```dockerfile
FROM jenkins/inbound-agent:latest
USER root
COPY --from=ghcr.io/suhdev/kaniko/executor:latest /kaniko/executor /usr/local/bin/kaniko-executor
COPY --from=ghcr.io/suhdev/kaniko/executor:latest /kaniko/ssl/certs/ /usr/local/share/kaniko/certs/
ENV SSL_CERT_DIR=/usr/local/share/kaniko/certs
```

and run it with `--root-dir`. The directory:

- must be an absolute path, and must not contain, or be inside, the kaniko
  directory;
- is created when it does not exist, and must be empty when the build starts
  (a `lost+found` directory is allowed, so it can be the root of a volume);
- holds the whole filesystem of the image while the build runs, so it needs as
  much space as the unpacked image. A volume such as a Kubernetes `emptyDir`
  works well.

`--cleanup` empties the root directory at the end of the build, also after a
failure. Without it the filesystem is kept for inspection, and the next build
in the same container with the same `--root-dir` removes it first.

kaniko must still run as root (uid 0) in the container: unpacking an image
creates files owned by many users, and `RUN` commands run as the image's
`USER`. See [rootless.md](rootless.md) for running without root.

## What `RUN` commands get

A container runtime gives every container `/proc`, `/sys`, `/dev`,
`/etc/hosts`, `/etc/hostname` and `/etc/resolv.conf`. kaniko gives the same to
`RUN` commands in the root directory:

| Path | With `CAP_SYS_ADMIN` | Without it (the default for unprivileged pods) |
| --- | --- | --- |
| `/proc` | a new proc filesystem, or kaniko's own `/proc` | missing |
| `/sys` | kaniko's own `/sys` | missing |
| `/dev` | kaniko's own `/dev` | `null`, `zero`, `full`, `random`, `urandom`, `tty` (needs `CAP_MKNOD`), `fd`, `stdin`, `stdout`, `stderr`, `shm/`, `pts/` |
| `/etc/hosts`, `/etc/hostname`, `/etc/resolv.conf` | copies of kaniko's own | copies of kaniko's own |

The mounts only exist while a `RUN` command runs; they are made slaves of
kaniko's own mounts, so removing them never affects kaniko's container. Like
the mounts of a container, these paths are never part of a layer, and they
are left out when a stage's files are copied with `COPY --from`.

Mounting also needs a security profile that allows it: Docker's default
AppArmor profile denies every mount, even with `CAP_SYS_ADMIN`, so run such a
container with `--security-opt apparmor=unconfined` (or a profile that allows
these mounts) when `RUN` commands need `/proc`.

Without `/proc`, some tools fail (for example anything that reads
`/proc/self/exe` or `/proc/cpuinfo`). Grant `CAP_SYS_ADMIN` when you need it,
or build in kaniko's own root instead.

## Differences from building in kaniko's own root

- Running outside of a container needs no `--force`: the build cannot change
  anything outside of the root directory. `RUN` commands still run as root on
  that machine, though; chroot is not a security boundary (see
  [security.md](security.md)).
- `--ignore-path` and `--ignore-var-run` are paths of the image, and so are
  taken inside the root directory.
- Mounts of kaniko's container are only ignored when they are inside the root
  directory. A volume mounted at, say, `/workspace` no longer hides `/workspace`
  of the image.

## Conformance

`hack/any-image` builds an Ubuntu image with the executor copied in, whose
entrypoint runs the executor with `--root-dir` and fails when the build changed
any file of the Ubuntu image. The conformance workflow runs every case of
`hack/conformance` with it, next to the kaniko image.
