# GitHub Actions

GitHub-hosted runners have Docker, so the simplest job runs the executor
image with `docker run`. The job's `GITHUB_TOKEN` pushes to the repository's
packages on ghcr.io.

```yaml
name: image
on:
  push:
    branches: [main]
permissions:
  contents: read
  packages: write
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - name: Build and push with kaniko
        env:
          TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: |
          mkdir -p "$RUNNER_TEMP/docker"
          auth=$(printf '%s:%s' "${{ github.actor }}" "$TOKEN" | base64 -w0)
          printf '{"auths":{"ghcr.io":{"auth":"%s"}}}' "$auth" > "$RUNNER_TEMP/docker/config.json"
          docker run --rm \
            -v "$PWD":/workspace \
            -v "$RUNNER_TEMP/docker":/kaniko/.docker:ro \
            -v "$RUNNER_TEMP":/out \
            ghcr.io/suhdev/kaniko/executor:latest \
            --context dir:///workspace \
            --destination "ghcr.io/${{ github.repository }}:${{ github.sha }}" \
            --cache=true \
            --build-summary-file /out/kaniko-summary.json
      - uses: actions/upload-artifact@v7
        if: always()
        with:
          name: kaniko-summary
          path: ${{ runner.temp }}/kaniko-summary.json
```

The repository name must be lower case for ghcr.io; use a fixed name if the
owner has capitals.

## Self-hosted runners

On a self-hosted runner without Docker, copy the executor binary into the
runner's image and build with `--root-dir`, which builds in a directory
instead of over the runner's own filesystem (see
[Running kaniko in any image](../root-dir.md)).

## Multi-platform images

Build each platform on a native runner and merge them, or build them all in
one job under QEMU: [Multi-platform images](../multi-platform.md#github-actions)
has both workflows.

## Traces

To see the build in your tracing backend, set `OTEL_EXPORTER_OTLP_ENDPOINT`
(and `OTEL_EXPORTER_OTLP_HEADERS` from a secret) with `-e` on `docker run`.
See [Observability](../observability.md#tracing).
