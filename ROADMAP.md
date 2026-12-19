# kaniko Roadmap

This fork of the archived
[GoogleContainerTools/kaniko](https://github.com/GoogleContainerTools/kaniko)
is being uplifted in ten epics, executed one at a time with one pull request
per epic. The full plan, including the problems found in the code review and
each issue's acceptance criteria, is in [docs/uplift/PLAN.md](docs/uplift/PLAN.md).
Progress is tracked in the
[epic issues](https://github.com/suhdev/kaniko/issues?q=is%3Aissue+label%3Aepic).

| # | Epic | Priority | Depends on | Tracking |
|---|------|----------|------------|----------|
| 1 | Foundation: fork identity, CI and release pipeline | P0 | none | [#2](https://github.com/suhdev/kaniko/issues/2) |
| 2 | Dependency and supply-chain modernisation | P0 | E1 | [#10](https://github.com/suhdev/kaniko/issues/10) |
| 3 | Dockerfile frontend parity: heredocs, COPY/ADD flags, fail-fast on unsupported syntax | P1 | E2 | [#16](https://github.com/suhdev/kaniko/issues/16) |
| 4 | `RUN --mount` support: secret, cache, bind, tmpfs, ssh | P1 | E3 | [#25](https://github.com/suhdev/kaniko/issues/25) |
| 5 | Snapshotting and filesystem correctness and performance | P1 | E2 | [#33](https://github.com/suhdev/kaniko/issues/33) |
| 6 | Layer caching correctness and performance | P1 | E4, E5 | [#40](https://github.com/suhdev/kaniko/issues/40) |
| 7 | Isolation: run in any image, safer root handling, rootless exploration | P2 | E5 | [#46](https://github.com/suhdev/kaniko/issues/46) |
| 8 | Multi-platform builds and image output | P2 | E6 | [#51](https://github.com/suhdev/kaniko/issues/51) |
| 9 | Registry, authentication and build-context improvements | P2 | E2 | [#56](https://github.com/suhdev/kaniko/issues/56) |
| 10 | Observability, UX and documentation | P3 | E1 | [#61](https://github.com/suhdev/kaniko/issues/61) |

## Out of scope

- Windows container builds (kaniko is Linux-only by design).
- The Docker Registry v1 API.
- `RUN --chown` (not a Docker/BuildKit feature).
