# kaniko fork uplift plan

_Status: proposed, December 2026. Tracking: GitHub issues labelled `epic` in this repository._

## Context

This repository is a fork of `GoogleContainerTools/kaniko`, which Google archived in June 2025 at v1.24.0. Since then the code has received no dependency updates, security fixes or features. Community forks (Chainguard's, `osscontainertools/kaniko`) exist, which confirms both the demand and the shape of the work: keep dependencies current, fix long-standing correctness bugs, and close the Dockerfile feature gap with BuildKit.

The goal of this plan is to turn the fork into a maintained, releasable kaniko that addresses every known limitation documented upstream (README 'Known Issues' and 'Limitations' sections), the most requested upstream issues, and the gaps found while reviewing the code.

## What the code review found

- **Builds and tests pass locally** on Go 1.24 (`go build ./...`, `go test ./pkg/... ./cmd/...`), so the codebase is a healthy starting point.
- **CI is broken for a fork.** `unit-tests.yaml` pins Go 1.22 while `go.mod` requires 1.24; `images.yaml` publishes to `gcr.io/kaniko-project` and signs with a GCP KMS key the fork cannot use; golangci-lint is pinned to v1.51.1.
- **Module path** is still `github.com/GoogleContainerTools/kaniko`.
- **Dependencies are frozen at May 2025**: buildkit 0.22, docker 28.1, containerd 1.7, deprecated Azure `go-autorest`, unmaintained `golang/mock`, `pkg/errors`, `godirwalk`, and the unmaintained ACR credential helper.
- **Dockerfile features are parsed then silently ignored.** buildkit's `instructions` package exposes `RUN --mount`, heredoc `Files`, `COPY --link/--parents/--exclude`, `ADD --checksum`, git `ADD` and `--keep-git-dir`, but `pkg/commands` never reads them. Builds succeed and produce wrong images.
- **Snapshotting** (`pkg/snapshot/snapshot.go`) walks and hashes the whole filesystem after every RUN, using mtime-based change detection with documented races. Hashing uses highwayhash/md5, which blocks FIPS mode.
- **Caching** (`pkg/executor/build.go`, `stageBuilder.optimize`) stops looking up the cache after the first miss (`stopCache`) and probes sequentially.
- **Isolation**: base images are unpacked into kaniko's own root, so kaniko only works in its official image (README Known Issues).
- **Multi-arch** requires external manifest-tool; there is no index creation, annotation or attestation support.

## Principles

- **One epic per PR, one epic at a time**, in the order below. Each epic leaves `main` releasable.
- **Docker compatibility is the spec.** New behaviour is verified against `docker buildx` output in integration tests.
- **Never silently ignore** a Dockerfile feature: implement it or fail with a clear error.
- **Default behaviour stays compatible**; riskier changes ship behind flags first.

## Epics in execution order

| # | Epic | Priority | Depends on | Tracking |
|---|------|----------|------------|----------|
| 1 | E1: Foundation: fork identity, CI and release pipeline | P0 | none |  |
| 2 | E2: Dependency and supply-chain modernisation | P0 | E1 |  |
| 3 | E3: Dockerfile frontend parity: heredocs, COPY/ADD flags, fail-fast on unsupported syntax | P1 | E2 |  |
| 4 | E4: RUN --mount support: secret, cache, bind, tmpfs, ssh | P1 | E3 |  |
| 5 | E5: Snapshotting and filesystem correctness and performance | P1 | E2 |  |
| 6 | E6: Layer caching correctness and performance | P1 | E4, E5 |  |
| 7 | E7: Isolation: run in any image, safer root handling, rootless exploration | P2 | E5 |  |
| 8 | E8: Multi-platform builds and image output | P2 | E6 |  |
| 9 | E9: Registry, authentication and build-context improvements | P2 | E2 |  |
| 10 | E10: Observability, UX and documentation | P3 | E1 |  |

E5 (snapshotting) and E9 (registry/contexts) only depend on E2, so they could move earlier if priorities change; E6 (caching) deliberately comes after E4 and E5 because mount specs and snapshot hashing both feed cache keys.

### 1. E1: Foundation: fork identity, CI and release pipeline 

**Priority:** P0 · **Depends on:** none

**Why:** Upstream was archived in June 2025 and its automation targets Google-owned infrastructure (gcr.io/kaniko-project, a GCP KMS cosign key, GCS buckets). The unit-test workflow pins Go 1.22 while go.mod requires Go 1.24, so CI cannot pass as-is. Nothing else can ship safely until the fork builds, tests and publishes under its own name.

**Issues:**

1. **Rename Go module path to github.com/suhdev/kaniko**   
   go.mod still declares `github.com/GoogleContainerTools/kaniko`. Rewrite the module path and every import (including vendor/modules.txt, Makefile ldflags, hack scripts and docs) so the fork can be consumed with `go install` / `go get` and so version stamping points at this repo.  
   _Done when:_ `go build ./...` and `go test ./...` pass with the new path; `grep -r GoogleContainerTools/kaniko --include=*.go` returns nothing outside vendor/; `executor version` reports the fork's version string.
2. **Fix unit-test workflow and pin toolchain from go.mod**   
   `.github/workflows/unit-tests.yaml` uses `go-version: '1.22'` while go.mod needs 1.24. Switch to `go-version-file: go.mod`, update pinned actions (checkout v4+, setup-go v5+), and run `make test` plus `go vet` on every PR.  
   _Done when:_ Unit-test workflow is green on main and on PRs; Go version comes from go.mod, not a hard-coded value.
3. **Upgrade linting to golangci-lint v2 and gate PRs on it**   
   `hack/linter.sh` installs golangci-lint v1.51.1 (2023). Move to golangci-lint v2 with a checked-in `.golangci.yml`, fix or explicitly suppress findings, and add a lint job to CI.  
   _Done when:_ `make lint` runs golangci-lint v2 locally and in CI; Lint job is required on PRs.
4. **Make integration tests self-contained (local registry, no GCP)**   
   Integration tests rely on Google-hosted test images/buckets and a docker-in-docker setup. Run them against a local `registry:2` (and a MinIO/fake-GCS for bucket contexts), compare against `docker buildx` output, and allow running a subset locally with one make target.  
   _Done when:_ `make integration-test` runs end-to-end with only Docker available; No test requires GCP credentials; Integration workflow is green in GitHub Actions.
5. **Publish images to ghcr.io with keyless signing, SBOM and provenance**   
   `images.yaml` pushes to gcr.io/kaniko-project and signs with a GCP KMS key. Publish executor, debug, slim and warmer images to `ghcr.io/suhdev/kaniko/*` for amd64/arm64/s390x/ppc64le, sign keylessly with cosign (GitHub OIDC), attach SPDX SBOMs and SLSA provenance, and replace `cosign.pub`.  
   _Done when:_ Tagged release produces multi-arch images on ghcr.io; `cosign verify` with the GitHub OIDC identity succeeds; SBOM and provenance attestations are attached.
6. **Release automation and changelog**   
   Replace `hack/release.sh` / go-github v17 release-notes tooling with release-please or goreleaser driven by conventional commits. Tag v1.25.0 as the first fork release.  
   _Done when:_ A merged release PR creates a tag, GitHub release, binaries and images; CHANGELOG.md is generated.
7. **Refresh README, governance and security policy for the fork**   
   README opens with the archive notice and points users to gcr.io images. Update README, MAINTAINERS, SECURITY.md (private vulnerability reporting), CONTRIBUTING, ROADMAP (replace the 2024 roadmap with this plan) and issue templates.  
   _Done when:_ README describes the fork, its images and its support policy; SECURITY.md has a working disclosure path.

### 2. E2: Dependency and supply-chain modernisation 

**Priority:** P0 · **Depends on:** E1

**Why:** Dependencies are frozen at the 1.24.0 release (May 2025): buildkit 0.22, docker 28.1, containerd 1.7, deprecated Azure go-autorest, unmaintained golang/mock, pkg/errors and godirwalk. Every month adds CVEs. A modern buildkit is also a prerequisite for newer Dockerfile syntax in E3/E4.

**Issues:**

1. **Upgrade Go toolchain and all direct dependencies**   
   Bump to the latest stable Go and update go-containerregistry, buildkit, docker/moby, containerd (v2), cloud SDKs (GCS, S3, Azure Blob), go-git, cobra/pflag, x/* modules. Re-vendor and fix API breakages.  
   _Done when:_ `go list -m -u all` shows no direct dependency more than one minor behind; Unit and integration suites pass.
2. **Replace deprecated libraries (golang/mock, pkg/errors, godirwalk, go-autorest)**   
   Move mocks to `go.uber.org/mock`, replace `github.com/pkg/errors` with stdlib `errors`/`fmt.Errorf(%w)`, replace `karrick/godirwalk` with `io/fs.WalkDir`, and move Azure auth to `azidentity`.  
   _Done when:_ None of the four libraries remain in go.mod; Error messages and wrapping behaviour are preserved (errors.Is/As work).
3. **Refresh bundled credential helpers**   
   The image bundles docker-credential-gcr, ecr-login and the unmaintained `chrismellard/docker-credential-acr-env`. Update GCR/ECR helpers and replace the ACR helper with a maintained option (or built-in azidentity-based keychain).  
   _Done when:_ All three registries authenticate in integration tests or documented manual tests; No archived/unmaintained helper is bundled.
4. **Add govulncheck, image CVE scanning and dependency update automation**   
   Run `govulncheck ./...` on PRs, scan published images with Trivy/Grype (replace the nightly scan targeting gcr.io), and configure Dependabot/Renovate with grouped updates for gomod, actions and Docker.  
   _Done when:_ govulncheck job fails PRs on reachable vulnerabilities; Nightly image scan opens/updates an issue on findings.
5. **Harden base images and build reproducibility**   
   Pin base images by digest in deploy/Dockerfile, build with `-trimpath`, set SOURCE_DATE_EPOCH, and make the executor image byte-for-byte reproducible.  
   _Done when:_ Two builds of the same commit produce identical image digests.

### 3. E3: Dockerfile frontend parity: heredocs, COPY/ADD flags, fail-fast on unsupported syntax 

**Priority:** P1 · **Depends on:** E2

**Why:** kaniko parses Dockerfiles with buildkit's parser but silently ignores many parsed fields: RUN/COPY heredocs (`Files`), `COPY --link/--parents/--exclude`, `ADD --checksum`, `ADD <git url>`/`--keep-git-dir`, `RUN --network/--security`. Silent ignoring produces wrong images, which is the worst failure mode.

**Issues:**

1. **Fail fast on unsupported Dockerfile flags and syntax**   
   Add a validation pass after `instructions.Parse` that errors (with line numbers) on any parsed flag or feature kaniko does not implement, with an opt-out `--allow-unsupported-features` that downgrades to warnings.  
   _Done when:_ A Dockerfile using any unimplemented feature fails with a clear message; Table-driven tests cover every field kaniko does not implement.
2. **Support heredocs in RUN**   
   Implement `RUN <<EOF` (including multiple heredocs, `<<-` tab stripping, shebang-interpreted scripts and variable expansion rules matching BuildKit).  
   _Done when:_ Integration tests compare heredoc RUN output with docker buildx; Cache keys include heredoc content.
3. **Support heredocs in COPY and ADD**   
   Implement inline file creation via `COPY <<EOF /path` including `--chmod/--chown`.  
   _Done when:_ Files created by heredoc COPY match docker buildx byte-for-byte, including mode and owner.
4. **Support COPY/ADD --parents and --exclude**   
   Implement `--parents` (preserve source directory structure) and `--exclude` patterns.  
   _Done when:_ Behaviour matches BuildKit for globbed and multi-source copies.
5. **Support COPY --link semantics**   
   Accept `--link` and produce an independent layer that does not depend on the destination's prior contents (no symlink-following into lower layers), so the layer can be cached and reused across base image changes.  
   _Done when:_ `COPY --link` layers are cache-hit after only the base image changes.
6. **Support ADD --checksum, ADD git sources and --keep-git-dir**   
   Verify remote ADD downloads against `--checksum=sha256:...`; support `ADD https://...git#ref` and `git@...` sources (with `--keep-git-dir`), reusing the existing go-git integration.  
   _Done when:_ Checksum mismatch fails the build; Git ADD with branch, tag and commit refs works.
7. **Support RUN --network=none|host and document RUN --security**   
   `--network=none` can be honoured by running the command in a new network namespace when permitted; otherwise fail clearly. `--security=insecure` is not applicable to kaniko and should error explicitly.  
   _Done when:_ `RUN --network=none curl ...` fails as in BuildKit when namespaces are available.
8. **Docker compatibility conformance suite**   
   Build a corpus of Dockerfiles exercising every instruction and flag, build each with docker buildx and kaniko, and diff the resulting filesystems and configs with container-diff/crane in CI.  
   _Done when:_ Conformance job runs nightly and publishes a compatibility matrix in docs.

### 4. E4: RUN --mount support: secret, cache, bind, tmpfs, ssh 

**Priority:** P1 · **Depends on:** E3

**Why:** `RUN --mount` is one of the most requested missing features upstream. Today mounts are parsed and dropped, so secrets end up baked into layers via build args and package caches cannot be shared between builds.

**Issues:**

1. **Mount framework: materialise mounts around RUN and exclude them from snapshots**   
   Add a mount manager that sets up mount targets before a RUN, tears them down after, and adds them to the snapshot ignore list so their contents never land in a layer. Works without privileges by copying/linking into place when bind mounts are not available.  
   _Done when:_ Mount targets are absent from the resulting layer; Works in the default unprivileged kaniko pod.
2. **RUN --mount=type=secret with --secret flag**   
   Add `--secret id=...,src=...|env=...` executor flags and support `type=secret` (id, target, env, required, mode, uid, gid). Secrets must never be logged or cached.  
   _Done when:_ Secret content is not present in any layer or in cache keys; `required=true` fails when the secret is missing.
3. **RUN --mount=type=cache with persistent cache storage**   
   Support `type=cache` (id, target, sharing, from, source, mode, uid, gid) backed by a directory under `--cache-dir`, optionally persisted to a volume/PVC, with a size cap and locking for `sharing=locked`.  
   _Done when:_ Second build of a pip/npm/go Dockerfile reuses the cache dir; Cache contents never appear in layers.
4. **RUN --mount=type=bind (from context or stage)**   
   Support binding files from the build context or a previous stage/image read-only (or rw with discard).  
   _Done when:_ `--mount=type=bind,from=builder,source=/out,target=/in` works.
5. **RUN --mount=type=tmpfs**   
   Provide an empty scratch dir for the command, removed afterwards and excluded from the snapshot.  
   _Done when:_ Files written under the tmpfs target are not in the layer.
6. **RUN --mount=type=ssh with --ssh flag**   
   Support SSH agent forwarding via `--ssh default=$SSH_AUTH_SOCK` or key files.  
   _Done when:_ `git clone git@...` inside RUN works with a forwarded agent.
7. **Include mount definitions in cache keys correctly**   
   Cache keys must include mount specs (but not secret contents) so changing a bind source invalidates the layer.  
   _Done when:_ Changing a bind-mounted context file causes a cache miss; changing a secret value does not leak into the key.

### 5. E5: Snapshotting and filesystem correctness and performance 

**Priority:** P1 · **Depends on:** E2

**Why:** Every RUN triggers a full filesystem walk and hash, making large builds slow and memory-hungry. The README documents mtime races that can drop changes (`--snapshot-mode=time`) or produce non-deterministic layers. Upstream has a long tail of symlink, hardlink, whiteout, xattr and ownership bugs, and kaniko overwrites its own root filesystem.

**Issues:**

1. **Benchmark harness for snapshot and build performance**   
   Turn `benchmark.sh` / `integration/benchmark_fs` into a reproducible benchmark (large node_modules, apt installs, many small files) tracked in CI to measure time and peak RSS.  
   _Done when:_ Benchmarks run with one command and publish results per PR (on demand).
2. **Eliminate mtime races in snapshot change detection**   
   Combine mtime, ctime, size, inode and (when needed) content hash so that changes made within the mtime granularity are never missed, and identical-content rewrites do not create spurious layers.  
   _Done when:_ Regression tests that modify files within the same second pass reliably; README 'mtime and snapshotting' limitation is removed.
3. **Parallel and incremental filesystem scanning**   
   Parallelise the walk/hash in `scanFullFilesystem`, skip ignore-listed trees early, and reuse previous scan results for unchanged directories. Reduce LayeredMap memory by storing compact hashes.  
   _Done when:_ >=2x faster snapshots on the benchmark corpus; Peak RSS reduced measurably on large images.
4. **Correct symlink, hardlink and whiteout handling**   
   Audit and fix symlinked parent directories, hardlinks across layers, opaque whiteouts and deletions under renamed directories; add property-based tests against docker output.  
   _Done when:_ All known upstream symlink/whiteout reproducer Dockerfiles produce docker-identical results.
5. **Preserve xattrs, file capabilities and special files**   
   Ensure `security.capability` and other xattrs, setuid/setgid bits, device nodes and FIFOs round-trip through extraction and snapshots.  
   _Done when:_ `setcap` in a RUN survives into the final image.
6. **FIPS-friendly hashing option**   
   Replace highwayhash/md5 with SHA-256 (or make it selectable) so kaniko works under `GODEBUG=fips140=only`.  
   _Done when:_ All snapshot modes work with fips140=only.

### 6. E6: Layer caching correctness and performance 

**Priority:** P1 · **Depends on:** E4, E5

**Why:** Caching stops at the first miss (`stopCache` in `stageBuilder.optimize`), cache keys miss inputs in some multi-stage, ARG and ONBUILD cases, and lookups are sequential. Users see both wrong cache hits and unnecessary misses.

**Issues:**

1. **Audit and fix composite cache key inputs**   
   Ensure cache keys include every input: build args actually referenced, `COPY --from` stage digests, ONBUILD triggers, USER/WORKDIR/SHELL, `--chmod/--chown`, platform, and mount specs. Add tests for each.  
   _Done when:_ Documented list of cache key inputs with a test per input.
2. **Resume cache lookups after a miss where safe**   
   After a cache miss, later commands whose keys can still be computed deterministically should still be looked up instead of forcing a rebuild of every following layer.  
   _Done when:_ A Dockerfile with an early changed RUN still gets hits for independent later COPY --link layers.
3. **Parallel cache probing and layer prefetch**   
   Probe the cache repository for all candidate keys in parallel and prefetch hit layers concurrently.  
   _Done when:_ Cache-hit builds are measurably faster on the benchmark.
4. **Cache multi-stage intermediate stages and COPY --from inputs**   
   Allow cache hits for whole intermediate stages so unchanged builder stages are not rebuilt.  
   _Done when:_ Rebuild with only the final stage changed reuses builder stage layers.
5. **Cache retention and garbage collection**   
   Make `--cache-ttl` reliable for remote and local caches and add a `warmer`/`cache prune` command for `--cache-dir`.  
   _Done when:_ Expired cache entries are ignored and can be pruned.

### 7. E7: Isolation: run in any image, safer root handling, rootless exploration 

**Priority:** P2 · **Depends on:** E5

**Why:** kaniko unpacks base images directly into its own container root, which is why it only works in the official image and can overwrite tools in CI agent images (README 'Known Issues'). Multiple builds in one container need `--cleanup` and are fragile.

**Issues:**

1. **Build inside a dedicated root directory (--root-dir)**   
   Add an option to unpack and build inside a configurable directory and execute RUN commands via chroot (when CAP_SYS_CHROOT is available) so kaniko can run inside arbitrary images such as Jenkins/GitLab agents without clobbering them.  
   _Done when:_ kaniko binary copied into an ubuntu/jenkins image builds correctly without overwriting the host image; Default behaviour unchanged when the flag is not set.
2. **Protect kaniko's own files and make cleanup reliable**   
   Ensure /kaniko, credential helpers and certs can never be overwritten by base image contents, and make consecutive builds in one container produce identical results to fresh-container builds.  
   _Done when:_ Two sequential builds in one container match two fresh-container builds.
3. **Spike: rootless/user-namespace execution**   
   Investigate running as non-root using user namespaces (newuidmap) and document feasibility, limits and a follow-up design.  
   _Done when:_ Design doc committed under docs/ with a go/no-go recommendation.
4. **Document threat model and secure deployment guidance**   
   Document what kaniko does and does not isolate, recommended pod security settings, gVisor/Kata usage and secret handling.  
   _Done when:_ docs/security.md published and linked from README.

### 8. E8: Multi-platform builds and image output 

**Priority:** P2 · **Depends on:** E6

**Why:** kaniko builds one platform per run and the README tells users to stitch manifests together with manifest-tool. There is no first-class way to publish a multi-arch index, attach attestations or set OCI annotations.

**Issues:**

1. **`kaniko manifest` / `push --index` to assemble multi-arch indexes**   
   Add a subcommand that merges per-arch digests (from `--digest-file`s or tags) into an OCI image index and pushes it, replacing manifest-tool in the docs.  
   _Done when:_ CI example builds amd64+arm64 in parallel and pushes one index.
2. **Multiple --platform targets in one invocation**   
   Accept `--platform linux/amd64,linux/arm64`, building each sequentially (using binfmt/QEMU when the arch is not native) and pushing an index.  
   _Done when:_ Single run produces a valid multi-arch index.
3. **OCI annotations and labels on manifests and indexes**   
   Add `--annotation` support (manifest and index level) and default org.opencontainers.image.* annotations.  
   _Done when:_ Annotations visible via `crane manifest`.
4. **Optional SBOM and provenance attestations for built images**   
   Generate SLSA provenance (from build inputs) and optionally an SBOM, attached via OCI referrers.  
   _Done when:_ `cosign verify-attestation` / `oras discover` show attestations.

### 9. E9: Registry, authentication and build-context improvements 

**Priority:** P2 · **Depends on:** E2

**Why:** Users regularly hit auth and retry issues against ECR/ACR/GAR/Harbor, mirror fallbacks, and limited build contexts (no S3-compatible endpoints configuration parity, shallow git, submodules, OCI contexts).

**Issues:**

1. **Robust retries with backoff for pull, push and cache operations**   
   Unify `--push-retry`, `--image-download-retry` and friends into a consistent backoff policy with jitter and respect for 429/Retry-After.  
   _Done when:_ Fault-injection tests show transient 5xx/429 recovered.
2. **Registry mirror and auth improvements**   
   Support per-registry mirrors with path prefixes, `registries.conf`-style config, and a `kaniko login` command that writes docker config.  
   _Done when:_ Mirror fallback and login covered by integration tests.
3. **Git context: shallow clones, submodules, auth options**   
   Improve `git://` contexts with depth, submodule recursion, token/SSH auth and subdirectory selection.  
   _Done when:_ Private repo with submodules builds via git context.
4. **S3-compatible and OCI artifact build contexts**   
   Expose endpoint/region/path-style options for S3-compatible stores and add `oci://` contexts pulled from a registry artifact.  
   _Done when:_ MinIO and OCI-artifact contexts covered by tests.

### 10. E10: Observability, UX and documentation 

**Priority:** P3 · **Depends on:** E1

**Why:** Logs are hard to follow in CI, there is no build timing breakdown beyond the debug profiler, and docs are one very long README that still references Google infrastructure.

**Issues:**

1. **Structured progress output and build summary**   
   Show step N/M with timing, cache hit/miss per step and a final summary table; keep JSON log format stable.  
   _Done when:_ Build summary printed at the end with per-step timing and cache status.
2. **OpenTelemetry tracing (opt-in)**   
   Emit spans for stages, commands, snapshot, cache and push via OTLP when an endpoint is configured.  
   _Done when:_ Traces visible in a local Jaeger in a documented example.
3. **Actionable error messages**   
   Audit common failures (auth, unsupported syntax, disk full, permission denied) and add remediation hints.  
   _Done when:_ Top 10 failure modes have tested, actionable messages.
4. **Split documentation into a docs site**   
   Move the README reference material into structured docs (getting started, CI recipes for GitHub/GitLab/Tekton/Argo, flags reference generated from cobra, limitations).  
   _Done when:_ Flags reference is generated and cannot drift from code.

## Explicitly out of scope

- **Windows container builds.** kaniko's design (unpack into its own root, Linux syscalls, Linux whiteouts) is fundamentally Linux-only. Supporting Windows would be a separate project. Keep documented as unsupported.
- **Docker Registry v1 API.** Registry v1 has been deprecated and removed from Docker Hub and all major registries since 2015-2019. Not worth supporting.
- **`RUN --chown`.** This is not a Docker/BuildKit feature, so there is nothing to be compatible with. Remove the misleading README section instead.

## How the work is run

- Each epic is executed in its own working thread and lands as a single pull request that closes all of the epic's issues.
- An epic starts only after the previous epic's PR has merged.
- Each PR must keep unit, lint and integration CI green and update docs for any user-visible change.
