# Flag notes and examples

This page explains the executor flags that need more than a line. The
complete list, with types and defaults, is the
[executor reference](executor.md), which is generated from the code. A test
checks that every flag named here still exists.

## Flag `--allow-unsupported-features`

kaniko fails a build whose Dockerfile uses a feature it does not implement,
such as `RUN --security=insecure`, and names each one with its line number,
because ignoring them would build a different image than `docker buildx`. Set
this flag to log them as warnings and build anyway. Features that only change
how the image is built are always just warnings.
See [Dockerfile compatibility](../compatibility.md).

## Flag `--build-arg`

This flag allows you to pass in ARG values at build time, similarly to Docker.
You can set it multiple times for multiple arguments.

Note that passing values that contain spaces is not natively supported - you
need to ensure that the IFS is set to null before your executor command. You can
set this by adding `export IFS=''` before your executor call. See the following
example

```bash
export IFS=''
/kaniko/executor --build-arg "MY_VAR='value with spaces'" ...
```

## Flag `--cache`

Set this flag as `--cache=true` to opt into caching with kaniko.

## Flag `--cache-dir`

Set this flag to specify a local directory cache for base images. Defaults to
`/cache`.

_This flag must be used in conjunction with the `--cache=true` flag._

## Flag `--cache-repo`

Set this flag to specify a remote repository that will be used to store cached
layers.

If this flag is not provided, a cache repo will be inferred from the
`--destination` flag. If `--destination=ghcr.io/acme/app`, then cached
layers will be stored in `ghcr.io/acme/app/cache`.

_This flag must be used in conjunction with the `--cache=true` flag._

## Flag `--cache-copy-layers`

Set this flag to cache copy layers.

## Flag `--cache-run-layers`

Set this flag to cache run layers (default=true).

## Flag `--cache-ttl duration`

How long cache entries stay valid, as a duration such as `6h` or `168h`.
Older layers in `--cache-repo` and base images in `--cache-dir` are ignored.
`0` keeps entries forever. Defaults to two weeks.

## Flag `--cleanup`

Set this flag to clean the filesystem at the end of the build, also when the
build fails. Without it, the next build in the same container deletes the
filesystem the previous one left behind before it starts, so that a build
always gives the same result as in a fresh container.

## Flag `--compressed-caching`

Set this to false in order to prevent tar compression for cached layers. This
will increase the runtime of the build, but decrease the memory usage especially
for large builds. Try to use `--compressed-caching=false` if your build fails
with an out of memory error. Defaults to true.

## Flag `--context-sub-path`

Set a sub path within the given `--context`.

Its particularly useful when your context is, for example, a git repository, and
you want to build one of its subfolders instead of the root folder.

## Flag `--custom-platform`

Builds for another platform than the host, like `docker buildx build
--platform`. The value has the form `os/arch[/variant]`, such as
`--custom-platform=linux/arm64` or `--custom-platform=linux/arm/v7`; the
variant is recorded in the image config and in the index. `--platform` is an
alias.

A comma-separated list, such as `--custom-platform=linux/amd64,linux/arm64`,
builds each platform in turn and pushes one multi-platform image index to
each `--destination`; the digest files then hold the digest of the index. See
[Multi-platform images](../multi-platform.md).

kaniko pulls base images for the platform and sets `TARGETPLATFORM`,
`TARGETOS`, `TARGETARCH`, `TARGETVARIANT` and the `BUILD*` variants as docker
does; stages can use `FROM --platform=$BUILDPLATFORM`. _This is not
virtualization: `RUN` instructions of a foreign architecture need QEMU
registered with binfmt_misc on the host (kaniko warns when it is missing)._

## Flag `--annotation`

Adds an annotation to the image, as `docker buildx build --annotation`
does: `[type:]key=value`, where type is `manifest` (the default), `index` or
`manifest-descriptor`, optionally limited to one platform as in
`manifest[linux/arm64]:key=value`. Set it repeatedly for multiple
annotations. See [Annotations and attestations](../attestations.md).

## Flag `--default-annotations`

Set this flag to `false` to stop kaniko from adding
`org.opencontainers.image.created`, `org.opencontainers.image.base.name`,
`org.opencontainers.image.base.digest` and the `org.opencontainers.image.*`
labels that the build sets as annotations of OCI image manifests (and from
dropping the manifest annotations of the base image). Defaults to `true`.

## Flag `--provenance`

Attaches a SLSA v1 provenance attestation to each pushed image as an OCI
referrer. `--provenance` or `--provenance=min` records the build inputs with
the names of build arguments only; `--provenance=max` also records their
values. See [Annotations and attestations](../attestations.md).

## Flag `--sbom`

Attaches an SPDX SBOM of the OS packages (dpkg and apk) of each pushed image
as an OCI referrer.

## Flag `--digest-file`

Set this flag to specify a file in the container. This file will receive the
digest of a built image. This can be used to automatically track the exact image
built by kaniko.

For example, setting the flag to `--digest-file=/dev/termination-log` will write
the digest to that file, which is picked up by Kubernetes automatically as the
`{{.state.terminated.message}}` of the container.

## Flag `--dockerfile`

Path to the dockerfile to be built. (default "Dockerfile")

## Flag `--force`

Force building outside of a container

## Flag `--git`

Options for a `git://` build context, as `key=value`; set the flag repeatedly.
Keys: `branch`, `single-branch`, `recurse-submodules`, `insecure-skip-tls`,
`depth` (shallow clone), `ssh-key`, `known-hosts` and `token-file`. See
[docs/build-contexts.md](../build-contexts.md#git).

## Flag `--image-name-with-digest-file`

Specify a file to save the image name w/ digest of the built image to.

## Flag `--image-name-tag-with-digest-file`

Specify a file to save the image name w/ image tag and digest of the built image
to.

## Flag `--kaniko-dir`

The directory kaniko keeps its own files and build state in (default
`/kaniko`, or the `KANIKO_DIR` environment variable). It is created when it
does not exist. When it is not `/kaniko`, the contents of `/kaniko` are moved
there first.

## Flag `--insecure`

Set this flag if you want to push images to a plain HTTP registry. It is
supposed to be used for testing purposes only and should not be used in
production!

## Flag `--insecure-pull`

Set this flag if you want to pull images from a plain HTTP registry. It is
supposed to be used for testing purposes only and should not be used in
production!

## Flag `--insecure-registry`

You can set `--insecure-registry <registry-name>` to use plain HTTP requests
when accessing the specified registry. It is supposed to be used for testing
purposes only and should not be used in production! You can set it multiple
times for multiple registries.

## Flag `--label`

Set this flag as `--label key=value` to set some metadata to the final image.
This is equivalent as using the `LABEL` within the Dockerfile.

## Flag `--log-format`

Set this flag as `--log-format=<text|color|json>` to set the log format.
Defaults to `color`.

## Flag `--log-timestamp`

Set this flag as `--log-timestamp=<true|false>` to add timestamps to
`<text|color>` log format. Defaults to `false`.

## Flag `--mount-cache-dir`

Set this flag to the directory that holds the caches of
`RUN --mount=type=cache`. Defaults to the `mounts` directory under
`--cache-dir` when that directory exists, and to `/kaniko/mount-cache`
otherwise. Mount a volume there to keep the caches between builds. See
[RUN --mount](../run-mount.md#caches).

## Flag `--mount-cache-max-size`

Set this flag, such as `--mount-cache-max-size=10GB`, to delete the least
recently used caches of `RUN --mount=type=cache` after the build until they fit
in that size. Unlimited by default.

## Flag `--no-push`

Set this flag if you only want to build the image, without pushing to a
registry. This can also be defined through `KANIKO_NO_PUSH` environment
variable.

NOTE: this will still push cache layers to the repo, to disable pushing cache layers use `--no-push-cache`

## Flag `--no-push-cache`

Set this flag if you do not want to push cache layers to a
registry.  Can be used in addition to `--no-push` to push no layers to a registry.

## Flag `--oci-layout-path`

Set this flag to specify a directory in the container where the OCI image layout
of a built image will be placed. This can be used to automatically track the
exact image built by kaniko.

For example, to surface the image digest built in a
[Tekton task](https://github.com/tektoncd/pipeline/blob/v0.6.0/docs/resources.md#surfacing-the-image-digest-built-in-a-task),
this flag should be set to match the image resource `outputImageDir`.

_Note: Depending on the built image, the media type of the image manifest might
be either `application/vnd.oci.image.manifest.v1+json` or
`application/vnd.docker.distribution.manifest.v2+json`._

## Flag `--push-ignore-immutable-tag-errors`

Set this boolean flag to `true` if you want the Kaniko process to exit with
success when a push error related to tag immutability occurs.

This is useful for example if you have parallel builds pushing the same tag
and do not care which one actually succeeds.

Defaults to `false`.

## Flag `--push-retry`

Set this flag to the number of retries that should happen for the push of an
image to a remote destination. Defaults to `0`. Each registry request is
already retried on transient errors (see `--registry-retry`); this retries the
whole push, with the same backoff.

## Flag `--registry-retry`

Number of retries for each registry request that fails with a transient error
(HTTP 408, 429, 5xx or a network error), honoring `Retry-After`. Defaults to
`3`; `0` disables it. `--retry-initial-delay` (default `1s`) and
`--retry-max-delay` (default `30s`) shape the exponential backoff, with
jitter, of every kaniko retry. See [docs/registries.md](../registries.md).

## Flag `--registries-config`

Path of a `registries.conf` file (the `[[registry]]` part of the
containers-registries.conf v2 format) with per-registry mirrors, repository
path prefixes, location rewrites, insecure and blocked registries. Defaults to
`$KANIKO_REGISTRIES_CONFIG`. See [docs/registries.md](../registries.md).

## Flag `--registry-certificate`

Set this flag to provide a certificate for TLS communication with a given
registry.

Expected format is `my.registry.url=/path/to/the/certificate.cert`

## Flag `--registry-client-cert`

Set this flag to provide a certificate/key pair for mutual TLS (mTLS)
communication with a given
[registry that requires mTLS](https://docs.docker.com/engine/security/certificates/)
for authentication.

Expected format is
`my.registry.url=/path/to/client/cert.crt,/path/to/client/key.key`

## Flag `--registry-map`

Set this flag if you want to remap registries references. Usefull for air gap
environement for example. You can use this flag more than once, if you want to
set multiple mirrors for a given registry. You can mention several remap in a
single flag too, separated by semi-colon. If an image is not found on the first
mirror, Kaniko will try the next mirror(s), and at the end fallback on the
original registry.

Registry maps can also be defined through `KANIKO_REGISTRY_MAP` environment
variable.

Expected format is
`original-registry=remapped-registry[;another-reg=another-remap[;...]]` for
example.

Note that you **can** specify a URL with scheme for this flag. Some valid options
are:

- `index.docker.io=mirror.gcr.io`
- `gcr.io=127.0.0.1`
- `quay.io=192.168.0.1:5000`
- `index.docker.io=docker-io.mirrors.corp.net;index.docker.io=mirror.gcr.io;gcr.io=127.0.0.1`
  will try `docker-io.mirrors.corp.net` then `mirror.gcr.io` for
  `index.docker.io` and `127.0.0.1` for `gcr.io`
- `docker.io=harbor.provate.io/theproject`
- `docker.io/bitnami=harbor.example.com/bitnami-proxy` (a repository prefix:
  `bitnami/redis` is pulled as `harbor.example.com/bitnami-proxy/redis`)

## Flag `--registry-mirror`

Set this flag if you want to use a registry mirror instead of the default
`index.docker.io`. You can use this flag more than once, if you want to set
multiple mirrors. If an image is not found on the first mirror, Kaniko will try
the next mirror(s), and at the end fallback on the default registry.

Mirror can also be defined through `KANIKO_REGISTRY_MIRROR` environment
variable.

Expected format is `mirror.gcr.io` or `mirror.gcr.io/path` for example.

Note that you **can** specify a URL with scheme for this flag. Some valid options
are:

- `mirror.gcr.io`
- `127.0.0.1`
- `192.168.0.1:5000`
- `mycompany-docker-virtual.jfrog.io`
- `harbor.provate.io/theproject`

## Flag `--skip-default-registry-fallback`

Set this flag if you want the build process to fail if none of the mirrors
listed in flag [registry-mirror](#flag-registry-mirror) can pull some image.
This should be used with mirrors that implements a whitelist or some image
restrictions.

If [registry-mirror](#flag-registry-mirror) is not set or is empty, this flag
is ignored.

## Flag `--s3-endpoint`, `--s3-region`, `--s3-force-path-style`

Endpoint, region and path-style addressing for `s3://` build contexts in
S3-compatible stores such as MinIO, Ceph or Cloudflare R2. They default to
`$S3_ENDPOINT`, the AWS SDK region and `$S3_FORCE_PATH_STYLE`. See
[docs/build-contexts.md](../build-contexts.md#s3-and-s3-compatible-stores).

## Flag `--reproducible`

Set this flag to strip timestamps out of the built image and make it
reproducible.

## Flag `--root-dir`

Build the image in this directory instead of in kaniko's own root (`/`). The
base image is unpacked there and `RUN` commands run chrooted into it, so the
executor can run in any image, such as a CI agent image, without overwriting
it, and the build cannot reach kaniko's own files. The directory must be empty
or missing. See [Running kaniko in any image](../root-dir.md).

## Flag `--single-snapshot`

This flag takes a single snapshot of the filesystem at the end of the build, so
only one layer will be appended to the base image.

## Flag `--skip-push-permission-check`

Set this flag to skip push permission check. This can be useful to delay Kanikos
first request for delayed network-policies.

## Flag `--skip-tls-verify`

Set this flag to skip TLS certificate validation when pushing to a registry. It
is supposed to be used for testing purposes only and should not be used in
production!

## Flag `--skip-tls-verify-pull`

Set this flag to skip TLS certificate validation when pulling from a registry.
It is supposed to be used for testing purposes only and should not be used in
production!

## Flag `--skip-tls-verify-registry`

You can set `--skip-tls-verify-registry <registry-name>` to skip TLS certificate
validation when accessing the specified registry. It is supposed to be used for
testing purposes only and should not be used in production! You can set it
multiple times for multiple registries.

## Flag `--secret`

Set this flag to give `RUN --mount=type=secret` a secret, in the same format as
`docker buildx build --secret`: `id=npmrc,src=/path/to/file` or
`id=token,env=VARIABLE`. Set it repeatedly for multiple secrets. Secrets are
never written to a layer, logged or added to a cache key. See
[RUN --mount](../run-mount.md#secrets).

## Flag `--ssh`

Set this flag to give `RUN --mount=type=ssh` an SSH agent, in the same format as
`docker buildx build --ssh`: `default` forwards `$SSH_AUTH_SOCK`,
`default=/path/to/agent.sock` forwards that agent, and
`default=/path/to/key[,/path/to/key]` serves those keys. See
[RUN --mount](../run-mount.md#ssh).

## Flag `--skip-unused-stages`

This flag builds only used stages if defined to `true`. Otherwise it builds by
default all stages, even the unnecessary ones until it reaches the target stage
/ end of Dockerfile

## Flag `--snapshot-mode`

You can set the `--snapshot-mode=<full (default), redo, time>` flag to set how
kaniko will snapshot the filesystem.

All modes detect every change. Besides the modification time, kaniko compares
each file's inode change time (ctime), which the kernel updates on every
write, `chmod`, `chown`, xattr change or rename and which cannot be set from
user space, so changes are found even when a tool restores the original mtime
(`cp -p`, `tar`, `SOURCE_DATE_EPOCH`). After every snapshot kaniko waits for
the filesystem clock to tick, so a file changed by the next command can never
keep the timestamps that were recorded for it. Snapshots are taken by walking
the filesystem in parallel, and file contents are only read when they are
needed.

- `--snapshot-mode=full` additionally compares the contents, symlink target
  and extended attributes of files whose only difference is the ctime or the
  inode, so that no-op changes (such as `chmod` to the same mode, or rewriting
  a file with identical bytes and mtime) are left out of the layer.
- `--snapshot-mode=redo` compares the mtime, ctime, inode, size, mode, owner
  uid and gid.
- `--snapshot-mode=time` compares the mtime, ctime and inode.

Snapshotting only uses SHA-256, so kaniko works with `GODEBUG=fips140=only`.

## Flag `--tar-path`

Set this flag as `--tar-path=<path>` to save the image as a tarball at path. You
need to set `--destination` as well (for example `--destination=image`). If you
want to save the image as tarball only you also need to set `--no-push`.

## Flag `--target`

Set this flag to indicate which build stage is the target build stage.

## Flag `--use-new-run`

Using this flag enables an experimental implementation of the Run command which
does not rely on snapshotting at all. In this approach, in order to compute
which files were changed, a marker file is created before executing the Run
command. Then the entire filesystem is walked (takes ~1-3 seconds for 700Kfiles)
to find all files whose ModTime is greater than the marker file. With this new
run command implementation, the total build time is reduced seeing performance
improvements in the range of ~75%. This new run mode trades off
accuracy/correctness in some cases (potential for missed files in a "snapshot")
for improved performance by avoiding the full filesystem snapshots.

## Flag `--verbosity`

Set this flag as `--verbosity=<panic|fatal|error|warn|info|debug|trace>` to set
the logging level. Defaults to `info`.

## Flag `--ignore-var-run`

Ignore /var/run when taking image snapshot. Set it to false to preserve
/var/run/\* in destination image. (Default true).

## Flag `--ignore-path`

Set this flag as `--ignore-path=<path>` to ignore path when taking an image
snapshot. Set it multiple times for multiple ignore paths.

## Flag `--image-fs-extract-retry`

Set this flag to the number of retries that should happen for the extracting an
image filesystem. Defaults to `0`.

## Flag `--image-download-retry`

Set this flag to the number of retries that should happen when downloading the
remote image. Consecutive retries occur with exponential backoff and an initial
delay of 1 second. Defaults to 0`.
