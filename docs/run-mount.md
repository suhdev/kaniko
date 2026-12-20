# RUN --mount

kaniko supports every mount type of `RUN --mount` that `docker buildx`
supports: `secret`, `ssh`, `cache`, `bind` and `tmpfs`, with the same options.
Nothing a mount puts in place ends up in the image: kaniko removes the mount
before it takes the layer's snapshot, puts back whatever the mount covered,
removes the directories it created for the target, and keeps the modification
time of the directory it changed.

```dockerfile
# syntax=docker/dockerfile:1
FROM golang:1.27 AS build
WORKDIR /src
RUN --mount=type=bind,target=. \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    --mount=type=secret,id=netrc,target=/root/.netrc \
    --mount=type=ssh \
    go build -o /out/app ./cmd/app

FROM gcr.io/distroless/static
RUN --mount=type=bind,from=build,source=/out,target=/in cp /in/app /app
```

```shell
/kaniko/executor --context dir:///workspace --destination registry/app \
  --secret id=netrc,src=/secrets/netrc \
  --ssh default=/secrets/id_ed25519
```

## Running without privileges

The default kaniko pod has no `CAP_SYS_ADMIN`, so kaniko cannot create mounts.
It then puts mounts in place with plain file operations, which needs no
privileges:

| Type | With `CAP_SYS_ADMIN` | Without |
| --- | --- | --- |
| `bind`, read-only (default) | Read-only bind mount | Copy, whose changes are discarded |
| `bind`, `rw` | Copy, whose changes are discarded | Copy, whose changes are discarded |
| `cache` | Bind mount | The cache directory is moved into place and back (copied if `--mount-cache-dir` is on another filesystem) |
| `tmpfs` | tmpfs, with `size=` | An empty directory |
| `secret` | A file at the target | A file at the target |
| `ssh` | A socket at the target | A socket at the target |

Without privileges, a read-only bind mount can still be written to (the
changes are discarded), `size=` of a tmpfs is not enforced, and a cache can
only be used by one build at a time, whatever its `sharing=` mode. A bind
mount of the build context leaves out the files that `.dockerignore` excludes,
as in BuildKit.

## Secrets

`--secret` takes the same values as `docker buildx build --secret`:

- `--secret id=npmrc,src=/path/to/file` reads the secret from a file.
- `--secret id=token,env=GITHUB_TOKEN` reads it from an environment variable
  of the executor.
- `--secret id=TOKEN` reads it from the environment variable `TOKEN` if it is
  set, and from the file `TOKEN` otherwise.

`RUN --mount=type=secret,id=<id>` puts the secret at `/run/secrets/<id>`, or
at `target=`, readable only by root unless `mode=`, `uid=` and `gid=` say
otherwise. With `env=<VARIABLE>` it is also, or with no target only, passed
in that environment variable. A secret that was not given is skipped, unless
the mount has `required=true`, which fails the build.

kaniko never logs secret values and never adds them to cache keys, so
changing a secret does not invalidate cached layers, as in BuildKit.

## SSH

`--ssh` takes the same values as `docker buildx build --ssh`:

- `--ssh default` forwards the agent at `$SSH_AUTH_SOCK`.
- `--ssh default=/path/to/agent.sock` forwards that agent.
- `--ssh github=/path/to/id_ed25519,/path/to/other_key` serves those keys
  with an agent of kaniko's own. Keys must not have a passphrase; load such
  keys into an agent and forward it instead.

`RUN --mount=type=ssh` serves the agent with `id=default`, or with `id=`, on a
socket at `/run/buildkit/ssh_agent.<n>` or `target=`, and the first SSH mount
of a command sets `SSH_AUTH_SOCK`. For example, to clone a private
repository:

```dockerfile
RUN mkdir -p ~/.ssh && ssh-keyscan github.com >> ~/.ssh/known_hosts
RUN --mount=type=ssh git clone git@github.com:org/private.git
```

In Kubernetes, mount a Secret that holds a deploy key and pass its path with
`--ssh default=/secrets/ssh/id_ed25519`.

## Caches

Each cache is a directory under `--mount-cache-dir`. It defaults to the
`mounts` directory under `--cache-dir` (`/cache/mounts`) when that directory
exists, which is usually a volume, and to `/kaniko/mount-cache` otherwise. Caches are named by
`id=`, which defaults to the target, and are shared by every stage and
Dockerfile that uses the same id, as in BuildKit. A new cache gets `mode=`,
`uid=` and `gid=` (root and `0755` by default), and is filled with
`source=` of the stage or image named by `from=`, if given.

Caches only last as long as the directory that holds them. To keep them
between builds, mount a volume, such as a Kubernetes PersistentVolumeClaim,
at `--mount-cache-dir`. Builds that share the volume lock each cache while
they use it: `sharing=locked` waits for the cache, `sharing=private` gets a
new, empty cache when it is in use, and `sharing=shared` (the default) shares
it when kaniko can create mounts and waits otherwise.

`--mount-cache-max-size=10GB` deletes the least recently used caches after
each build until they fit in that size. Caches in use by another build are
kept.

## Bind mounts and the layer cache

A bind mount of the build context or of another stage or image adds the files
it reads to the command's cache key, so changing them runs the command again
with `--cache`. A `from=` stage is built, and the files the mount reads are
kept, like those of `COPY --from`, also with `--skip-unused-stages`. Cache,
tmpfs, secret and SSH mounts do not change the cache key, as in BuildKit.
