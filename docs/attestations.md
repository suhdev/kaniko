# Annotations and attestations

## Annotations

`--annotation` adds OCI annotations, with the syntax of
`docker buildx build --annotation`:

```shell
--annotation org.opencontainers.image.title=app                 # image manifest
--annotation index:org.opencontainers.image.description=...      # image index
--annotation manifest-descriptor:com.example.tier=web            # entries of the index
--annotation 'manifest[linux/arm64]:com.example.note=arm only'   # one platform
--annotation manifest,index:org.opencontainers.image.source=https://github.com/acme/app
```

| Type | Goes on |
| --- | --- |
| `manifest` (the default) | the manifest of each built image |
| `index` | the image index of a multi-platform build or of `executor manifest` |
| `manifest-descriptor` | the entry of each image in the index |

A `[os/arch]` after the type limits a `manifest` or `manifest-descriptor`
annotation to the image of that platform. A build of one platform pushes no
index, so it ignores `index` and `manifest-descriptor` annotations with a
warning. `crane manifest` and `oras manifest fetch` show the annotations.

Annotations need OCI media types. kaniko keeps the media types of the base
image, so when the base image has Docker media types and `--annotation` asks
for manifest annotations, kaniko converts the manifest, config and layer
media types to OCI (the layers themselves do not change).

### Default annotations

Unless `--default-annotations=false` is set, kaniko annotates OCI image
manifests with:

| Annotation | Value |
| --- | --- |
| `org.opencontainers.image.created` | the creation time in the image config (the epoch with `--reproducible`) |
| `org.opencontainers.image.base.name` | the base image of the final stage, as the Dockerfile names it |
| `org.opencontainers.image.base.digest` | the digest of that base image for the platform |
| `org.opencontainers.image.*` labels | every OCI label the build sets with `LABEL` or `--label` (labels inherited unchanged from the base image are left out) |

The annotations that the base image's own manifest carries describe the base
image (its source and version), so kaniko drops them, as docker buildx does.
With `--default-annotations=false` kaniko neither adds annotations nor drops
the inherited ones, as before.

## Attestations

`--provenance` and `--sbom` attach in-toto attestations to every pushed image
(each platform image of a multi-platform build) as
[OCI referrers](https://github.com/opencontainers/distribution-spec/blob/main/spec.md#listing-referrers).
Each attestation is a separate OCI artifact: an image manifest with
`artifactType` `application/vnd.in-toto+json`, the empty config, one layer
holding the in-toto statement, a `subject` pointing at the image, and the
annotation `in-toto.io/predicate-type`. On registries without the referrers
API, kaniko keeps the list in the `sha256-<digest>` fallback tag, as the OCI
distribution spec describes. With `--no-push` no attestations are made.

```shell
$ oras discover registry.example.com/app:1.0 --platform linux/arm64
registry.example.com/app@sha256:f5cb...
└── application/vnd.in-toto+json
    ├── sha256:2f49...
    │   └── in-toto.io/predicate-type: https://slsa.dev/provenance/v1
    └── sha256:5656...
        └── in-toto.io/predicate-type: https://spdx.dev/Document
$ oras pull registry.example.com/app@sha256:2f49... -o provenance/
```

The attestations are not signed: kaniko holds no signing key. To sign them,
let your pipeline attest the pushed digest with its own identity, for example
`cosign attest --type slsaprovenance1 --predicate predicate.json IMAGE@DIGEST`
with the predicate taken from kaniko's statement, or sign the referrer
manifests with `cosign sign` / `notation sign`. Then
`cosign verify-attestation` checks them.

### Provenance v1

`--provenance` (same as `--provenance=min`) or `--provenance=max` adds a
[SLSA v1 provenance](https://slsa.dev/spec/v1.0/provenance) statement
(`predicateType` `https://slsa.dev/provenance/v1`). Its `buildType` is
`https://github.com/suhdev/kaniko/blob/main/docs/attestations.md#provenance-v1`,
which means:

| Field | Content |
| --- | --- |
| `externalParameters.dockerfile` | the `--dockerfile` value |
| `externalParameters.context` | the `--context` value, with credentials removed from URLs |
| `externalParameters.target` | `--target`, if set |
| `externalParameters.platform` | the platform of the image |
| `externalParameters.buildArgNames` | `min`: the names of the `--build-arg`s |
| `externalParameters.buildArgs` | `max`: the `--build-arg`s with their values |
| `externalParameters.labels` | the `--label`s |
| `internalParameters` | `snapshotMode`, `reproducible`, `singleSnapshot`, `cache` |
| `resolvedDependencies` | the Dockerfile (`file:` URI with its sha256), a remote build context (with its commit for `git://...#ref:<commit>`), and every image the build pulled: base images and `COPY --from`/`RUN --mount=from` images, as `pkg:docker/<name>@<tag>?platform=<platform>` with their digests |
| `runDetails.builder` | `https://github.com/suhdev/kaniko` and the kaniko version |
| `runDetails.metadata` | start and finish time, and the CI run URL as `invocationId` (GitHub Actions, GitLab CI or Jenkins) |

Build arguments often carry tokens, so `min` records only their names; use
`max` only when their values are not secret. Secrets passed with `--secret`
are never recorded.

### SBOM

`--sbom` adds an [SPDX 2.3](https://spdx.github.io/spdx-spec/v2.3/) document
(`predicateType` `https://spdx.dev/Document`) that lists the OS packages
installed in the image: Debian and Ubuntu packages from the dpkg database
(including the `status.d` files of distroless images) and Alpine packages
from the apk database, each with its package URL (`pkg:deb/...`,
`pkg:apk/...`), version, architecture, source package, supplier and, for
apk, its license. The distribution comes from `/etc/os-release`.

kaniko reads the packages from the layers of the built image, so the SBOM
also covers packages that the base image installed. It does not list
language packages (Go modules, npm, pip and so on) or RPM databases; to
include those, run a scanner such as `syft` on the pushed image and attach
its output with `oras attach` or `cosign attest`.

The SBOM takes its creation time from the image config, so a
`--reproducible` image gets a reproducible SBOM.
