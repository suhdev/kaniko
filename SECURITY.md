# Security Policy

## Supported versions

Only the latest minor release of this fork (`ghcr.io/suhdev/kaniko/*`) receives
security fixes. Images published by the archived upstream project
(`gcr.io/kaniko-project/*`, v1.24.0 and earlier) are no longer maintained;
please migrate to this fork's images.

## Reporting a vulnerability

Please **do not** open a public issue for security problems.

Report vulnerabilities privately through GitHub's
[private vulnerability reporting](https://github.com/suhdev/kaniko/security/advisories/new)
("Report a vulnerability" on the repository's Security tab). Include:

- the affected version or image digest,
- a description of the issue and its impact,
- steps or a Dockerfile to reproduce it.

You should receive an acknowledgement within 5 working days. We coordinate the
fix and disclosure through a GitHub Security Advisory and credit reporters who
wish to be credited.

## Verifying releases

Release images are signed keylessly with cosign and carry SBOM and provenance
attestations. See
[Verifying Signed Kaniko Images](docs/security.md#verifying-kaniko-images).
