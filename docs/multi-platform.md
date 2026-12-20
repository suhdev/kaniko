# Multi-platform images

kaniko can publish one image for several platforms (an image index, also
called a manifest list), so that `docker pull` and Kubernetes pick the image
for the machine they run on. There are two ways to build one:

| | One run, several platforms | Separate runs, then `executor manifest` |
| --- | --- | --- |
| How | `--custom-platform=linux/amd64,linux/arm64` | one run per platform with `--digest-file`, then `executor manifest` |
| Speed | platforms are built one after the other | runs can go in parallel, each on a native runner |
| Foreign `RUN` | needs QEMU (binfmt_misc) on the host | not needed when each runner is native |
| Good for | small images, or Dockerfiles that cross-compile | large builds, native ARM runners |

Both push an OCI image index (a Docker manifest list when every image has
Docker media types and nothing is annotated) to every `--destination`, and
write the digest of the index to `--digest-file`,
`--image-name-with-digest-file` and `--image-name-tag-with-digest-file`.

## Platforms in the Dockerfile

kaniko defines the same automatic build arguments as docker buildx for every
build:

| Argument | Example |
| --- | --- |
| `TARGETPLATFORM`, `TARGETOS`, `TARGETARCH`, `TARGETVARIANT` | `linux/arm/v7`, `linux`, `arm`, `v7` |
| `BUILDPLATFORM`, `BUILDOS`, `BUILDARCH`, `BUILDVARIANT` | the platform kaniko runs on |

As with docker, `FROM` lines can use them directly; inside a stage, declare
them with `ARG` first. A `--build-arg` of the same name wins.

`FROM --platform=...` pulls the base image of that stage for the given
platform. The common use is to compile in a stage that runs natively and only
copy the result into the image of the target platform, which avoids QEMU (and
is much faster than emulating the compiler):

```dockerfile
FROM --platform=$BUILDPLATFORM golang:1.25 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /out/app .

FROM gcr.io/distroless/static
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
```

## One run, several platforms

```shell
/kaniko/executor \
  --context=/workspace \
  --platform=linux/amd64,linux/arm64 \
  --destination=registry.example.com/app:1.0
```

`--platform` is an alias of `--custom-platform`. kaniko builds each platform
in turn, starting each from a clean filesystem, and pushes the images and an
index that holds them. `--tar-path` cannot hold an index; use
`--oci-layout-path` to write the index to disk instead.

### QEMU

kaniko does not emulate other architectures itself: a `RUN` instruction in a
stage of another architecture runs that architecture's binaries, which the
kernel can only run with a QEMU handler registered with binfmt_misc and the
`F` (fix binary) flag, so that it also works inside containers. kaniko warns
when the handler is missing. Register it once per host:

```shell
docker run --privileged --rm tonistiigi/binfmt --install arm64,arm,ppc64le,s390x
```

- GitHub Actions: add `docker/setup-qemu-action` before the build.
- Kubernetes: run the same image as a privileged DaemonSet or init job on the
  nodes; kaniko itself stays unprivileged.
- Stages that use `FROM --platform=$BUILDPLATFORM` run natively and need no
  QEMU.

Emulated builds are slow (often 5 to 20 times slower); prefer cross-compiling
or native runners for large builds.

## Separate runs, then `executor manifest`

Build each platform where it runs natively, write each digest to a file, and
merge the images into one index:

```shell
# on an amd64 runner
/kaniko/executor --destination=registry.example.com/app:1.0-amd64 \
  --digest-file=/out/amd64.digest
# on an arm64 runner, at the same time
/kaniko/executor --destination=registry.example.com/app:1.0-arm64 \
  --digest-file=/out/arm64.digest
# anywhere, once both are done
/kaniko/executor manifest --destination=registry.example.com/app:1.0 \
  --from-digest-file=/out/amd64.digest --from-digest-file=/out/arm64.digest
```

`executor manifest` takes the images as arguments (`repo:tag` or
`repo@sha256:...`), with `--from-digest-file` (a bare digest is looked up in
the repository of the first `--destination`; `name@digest` lines from
`--image-name-with-digest-file` work as they are), or both. It reads the
platform of each image from its config. An argument that is itself an index
adds each of its images, so you can also extend an existing index. It does
not build anything, so it runs in any image that contains the executor.

`--destination`, the digest-file flags, `--oci-layout-path`, `--no-push`,
`--insecure`, `--skip-tls-verify`, `--registry-certificate` and the other
registry flags work as for a build. `--annotation` takes the `index` and
`manifest-descriptor` types; the manifests of the images cannot change
without changing their digests.

### GitHub Actions

```yaml
jobs:
  build:
    strategy:
      matrix:
        include:
          - platform: linux/amd64
            runner: ubuntu-24.04
          - platform: linux/arm64
            runner: ubuntu-24.04-arm
    runs-on: ${{ matrix.runner }}
    permissions:
      contents: read
      packages: write
    steps:
      - uses: actions/checkout@v4
      - name: Build ${{ matrix.platform }}
        run: |
          mkdir -p out
          echo "{\"auths\":{\"ghcr.io\":{\"auth\":\"$(echo -n '${{ github.actor }}:${{ secrets.GITHUB_TOKEN }}' | base64 -w0)\"}}}" > config.json
          arch=${{ matrix.platform }}; arch=${arch#linux/}
          docker run --rm -v "$PWD:/workspace" -v "$PWD/config.json:/kaniko/.docker/config.json:ro" \
            ghcr.io/suhdev/kaniko/executor:latest \
            --context=/workspace --destination=ghcr.io/${{ github.repository }}:${{ github.sha }}-$arch \
            --digest-file=/workspace/out/$arch.digest --provenance --sbom
      - uses: actions/upload-artifact@v4
        with:
          name: digest-${{ strategy.job-index }}
          path: out/*.digest

  merge:
    needs: build
    runs-on: ubuntu-24.04
    permissions:
      packages: write
    steps:
      - uses: actions/download-artifact@v4
        with:
          path: out
          merge-multiple: true
      - name: Push the index
        run: |
          echo "{\"auths\":{\"ghcr.io\":{\"auth\":\"$(echo -n '${{ github.actor }}:${{ secrets.GITHUB_TOKEN }}' | base64 -w0)\"}}}" > config.json
          docker run --rm -v "$PWD/out:/out" -v "$PWD/config.json:/kaniko/.docker/config.json:ro" \
            ghcr.io/suhdev/kaniko/executor:latest manifest \
            --destination=ghcr.io/${{ github.repository }}:${{ github.sha }} \
            --from-digest-file=/out/amd64.digest --from-digest-file=/out/arm64.digest \
            --annotation=index:org.opencontainers.image.source=${{ github.server_url }}/${{ github.repository }}
```

The `multi-platform` workflow of this repository
([.github/workflows/multi-platform.yaml](https://github.com/suhdev/kaniko/blob/main/.github/workflows/multi-platform.yaml))
runs both workflows against a local registry on every change: amd64 and arm64
built in parallel and merged with `executor manifest`, and the same
Dockerfile built for both platforms in one run.

### GitLab CI

```yaml
build:
  stage: build
  parallel:
    matrix:
      - ARCH: [amd64, arm64]
  tags: ["$ARCH"]   # runners labelled with their architecture
  image:
    name: ghcr.io/suhdev/kaniko/executor:debug
    entrypoint: [""]
  script:
    - echo "{\"auths\":{\"$CI_REGISTRY\":{\"auth\":\"$(printf '%s:%s' "$CI_REGISTRY_USER" "$CI_REGISTRY_PASSWORD" | base64 | tr -d '\n')\"}}}" > /kaniko/.docker/config.json
    - /kaniko/executor --context "$CI_PROJECT_DIR" --destination "$CI_REGISTRY_IMAGE:$CI_COMMIT_SHA-$ARCH" --digest-file "$CI_PROJECT_DIR/$ARCH.digest"
  artifacts:
    paths: ["*.digest"]

manifest:
  stage: release
  needs: [build]
  image:
    name: ghcr.io/suhdev/kaniko/executor:debug
    entrypoint: [""]
  script:
    - echo "{\"auths\":{\"$CI_REGISTRY\":{\"auth\":\"$(printf '%s:%s' "$CI_REGISTRY_USER" "$CI_REGISTRY_PASSWORD" | base64 | tr -d '\n')\"}}}" > /kaniko/.docker/config.json
    - /kaniko/executor manifest --destination "$CI_REGISTRY_IMAGE:$CI_COMMIT_SHA" --from-digest-file amd64.digest --from-digest-file arm64.digest
```

## Caching

Cache keys include the platform, so one `--cache-repo` serves every platform.
Base images are cached per platform too, in memory and with `--cache-dir`.
