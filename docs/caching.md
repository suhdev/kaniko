# Layer caching

With `--cache=true`, kaniko looks up the layer of every `RUN` and `COPY`
(see `--cache-run-layers` and `--cache-copy-layers`) in a cache repository,
`--cache-repo` (a registry repository, or `oci:<path>` for a local OCI layout),
before it runs the instruction. A hit is extracted instead of run; a miss is
built and pushed to the cache. Base images can also be kept in a local
`--cache-dir` filled by the warmer.

## Cache keys

A layer is cached under the SHA-256 of its composite key: the key of the
instruction before it, extended with the inputs of this one. So a layer's key
covers every input of every instruction up to it. The inputs are:

| Input | How it enters the key | Test case in `TestCacheKeyInputs` |
| --- | --- | --- |
| Base image | The digest of the platform-specific base image, or the key of the earlier stage the stage starts `FROM`. | covered by every case |
| Platform | `--custom-platform`, when set, next to the base image digest (the digest alone does not pin `scratch`). | explicit platform |
| Instruction text | The instruction as written, flags included: `--chmod`, `--chown`, `--link`, `--from`, `--mount`, `--network`, and so on. | COPY --chmod, COPY --chown, RUN --mount options |
| `USER`, `WORKDIR`, `SHELL`, `ENV`, `LABEL`, ... | These instructions add no layer, but their text is part of the key of every later layer. | USER / WORKDIR / SHELL before a RUN |
| ONBUILD triggers | They are in the base image's config, so in its digest, and they run as instructions of the stage. | ONBUILD triggers that run in the stage |
| Build args and environment, `RUN` | Every build arg declared in scope and every environment variable, with their values, since the command can read them all. Build args that are passed but not declared are not inputs. | RUN sees every build arg in scope; environment of the base image; undeclared build args are not inputs |
| Build args and environment, other instructions | The values of the variables the instruction text refers to, such as `COPY app ${DEST}` or `COPY --chown=$UID`. | COPY destination from a build arg; COPY --chown from an environment variable; COPY ignores build args it does not refer to |
| Files from the build context | For each source: its path relative to the context, and the mode, owner and content (or link target) of every file below it, with its relative path. `.dockerignore`d files are left out. | content of a copied file; name of a file a wildcard matches; name of a file in a copied directory |
| `COPY --from` files | The same, for the files of the earlier stage or image; they reflect that stage's own inputs. | `TestCacheReusesBuilderStage` |
| Heredocs | The expanded heredoc bodies of `RUN` and `COPY`. | `TestCacheKeyCopyLink`, heredoc tests |
| `RUN --mount=type=bind` | The files the mount reads, from the context or from an earlier stage or image. | files a RUN bind mount reads from the context |
| `RUN --mount=type=secret,ssh` | Not an input: secrets never reach a cache key, as with BuildKit. | |

`COPY --link` layers are keyed without the layers below them: their key holds
only the instruction, its files, the variables it refers to and the working
directory that a relative destination is resolved against, so they stay hits
when the base image or an earlier instruction changes. A `--chown` that names
a user or group is resolved against `/etc/passwd` of the image being built, so
such a `COPY --link` is keyed like any other layer.

Keys are only about inputs, never about what an earlier instruction produced.
Like BuildKit, kaniko therefore assumes that an instruction with the same
inputs produces an equivalent layer; a `RUN` that downloads "latest" of
something is cached like any other. Use `--cache-ttl` to bound how old such a
layer can get.

## Lookups

All keys of a stage are computed first, then looked up in parallel (up to 8
at a time), and the layers of the hits start downloading in the background
(up to 4 at a time) while the base image is unpacked. A miss does not stop the
lookups after it: a later layer is a hit whenever the same inputs were built
before, for example when the layer of the missed instruction expired, failed
to push, or was built with `--cache-run-layers=false`, and for every
`COPY --link` layer. `make benchmark-cache` compares this with one lookup and
one download at a time.

## Intermediate stages

When later stages only read files from a stage, through `COPY --from` or
`RUN --mount=from`, kaniko also caches those files under the key of the whole
stage and the paths that are read. On the next build, if nothing the stage
depends on changed, that stage is not built or unpacked at all: its files are
extracted where later stages read them, and the log says
`Using cached files of stage N`. This needs `--cache-run-layers` and
`--cache-copy-layers` (the default); a stage that a later stage starts `FROM`
is still built from its cached layers.

## Expiry and pruning

`--cache-ttl` (two weeks by default) applies to every cache:

* registry and `oci:` layer caches: an entry older than the TTL, by the
  creation time of its image, is a miss and is rebuilt and pushed again;
* `--cache-dir` base images: an image older than the TTL, by the time the
  warmer downloaded it, is ignored, and the next warmer run downloads it again.

`--cache-ttl=0` keeps entries forever.

Expired entries can be removed with the warmer:

```shell
# List, then remove, base images older than a week, and leftovers of
# interrupted warmer runs.
warmer prune --cache-dir=/cache --cache-ttl=168h --dry-run
warmer prune --cache-dir=/cache --cache-ttl=168h

# Also prune a local OCI layout layer cache.
warmer prune --cache-dir=/cache --cache-repo=oci:/cache/layers --cache-ttl=168h
```

Directories in `--cache-dir`, such as the `RUN --mount=type=cache` caches
under `mounts` (pruned by `--mount-cache-max-size`), are left alone. Registry
caches are pruned with the registry's own retention policy, which can match
the cache tags (the keys are 64 hex characters).
