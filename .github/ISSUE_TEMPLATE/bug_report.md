---
name: Bug report
about: Report a bug in kaniko
labels: bug
---

**Actual behavior**
A clear and concise description of what the bug is.

**Expected behavior**
A clear and concise description of what you expected to happen.

**To Reproduce**
Steps to reproduce the behavior:
1. ...
2. ...

**Additional Information**
- Dockerfile
  Please provide either the Dockerfile you're trying to build or one that can reproduce this error.
- Build Context
  Please provide or clearly describe any files needed to build the Dockerfile (ADD/COPY commands)
- kaniko image, fully qualified with digest (e.g. `ghcr.io/suhdev/kaniko/executor:v1.25.0@sha256:...`),
  and the output of `/kaniko/executor version`
- The full executor command line / flags

**Triage Notes for the Maintainers**

| **Description** | **Yes/No** |
|----------------|---------------|
| Does the build work with `docker build` but not with kaniko? | <ul><li>- [ ] </li></ul>|
| Is this error seen when you use the `--cache` flag? | <ul><li>- [ ] </li></ul>|
| Is your Dockerfile a multistage Dockerfile? | <ul><li>- [ ] </li></ul>|
| Did this work with an earlier kaniko version (which)? | <ul><li>- [ ] </li></ul>|
