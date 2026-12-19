# Releasing kaniko

Releases are automated with
[release-please](https://github.com/googleapis/release-please) and the
[Release workflow](.github/workflows/release.yaml).

## How it works

1. Pull requests are squash-merged into `main` with a
   [Conventional Commits](https://www.conventionalcommits.org/) title
   (see [CONTRIBUTING.md](CONTRIBUTING.md#commit-messages)).
2. On every push to `main`, release-please opens or updates a release pull
   request titled `chore(main): release X.Y.Z`. It bumps
   [`.release-please-manifest.json`](.release-please-manifest.json) and adds the
   new section to [CHANGELOG.md](CHANGELOG.md).
3. Merging the release pull request makes release-please create the `vX.Y.Z`
   tag and the GitHub release. The same workflow run then:
   - builds `executor` and `warmer` binaries for linux/amd64, arm64, s390x and
     ppc64le, attaches them with `checksums.txt` to the release and records
     build provenance attestations;
   - calls the [image workflow](.github/workflows/images.yaml), which builds and
     pushes `ghcr.io/suhdev/kaniko/executor` (`vX.Y.Z`, `latest`,
     `vX.Y.Z-debug`, `debug`, `vX.Y.Z-slim`, `slim`) and
     `ghcr.io/suhdev/kaniko/warmer` (`vX.Y.Z`, `latest`), signs them keylessly
     with cosign and attaches SBOM and provenance attestations.

Versions are derived from git tags; `make version` prints the version that
`make out/executor` will stamp into the binary, and `executor version` prints it
at runtime.

## One-time repository setup

- **Settings > Actions > General**: allow GitHub Actions to create and approve
  pull requests (needed by release-please), and enable workflows on the fork.
- **Settings > Branches**: protect `main` and require the `Unit tests`,
  `Lint` and `Integration tests` checks.
- **Packages**: after the first image push, make the `kaniko/executor` and
  `kaniko/warmer` packages public.
- **Settings > Code security**: enable private vulnerability reporting
  (see [SECURITY.md](SECURITY.md)).

## First fork release

`release-please-config.json` sets `"release-as": "1.25.0"` so that the first
release of the fork is v1.25.0, and `bootstrap-sha` so that only commits made
after the fork was taken over appear in the changelog. **Remove `release-as`
in the release pull request for v1.25.0** (or right after it merges), otherwise
release-please keeps proposing 1.25.0.

## Re-publishing a release

If publishing failed, run the Release workflow manually (Actions > Release >
Run workflow) with the existing tag, e.g. `v1.25.0`. It rebuilds and
re-uploads the binaries and images for that tag.
