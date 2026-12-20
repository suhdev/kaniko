# Spike: running kaniko without root (user namespaces)

Status: investigation for [#49](https://github.com/suhdev/kaniko/issues/49).
Recommendation: **no-go for a kaniko-managed rootless mode now; go for
documenting and testing Kubernetes user namespaces (`hostUsers: false`)**,
with a follow-up design below should demand for the former appear.

## Why kaniko needs root today

kaniko runs as uid 0 in its container because a build must:

1. create files owned by arbitrary users and groups when it unpacks base
   images and runs `COPY --chown` (`chown(2)` needs `CAP_CHOWN`);
2. write files regardless of their permissions (`CAP_DAC_OVERRIDE`,
   `CAP_FOWNER`), set file capabilities (`CAP_SETFCAP`) and setuid bits;
3. run `RUN` commands as the image's `USER` (`setuid(2)`/`setgid(2)`), and as
   root by default, so that `apt-get install` and friends work;
4. with `--root-dir`, `chroot(2)` into the root directory (`CAP_SYS_CHROOT`).

A non-root kaniko today can only build images whose files all belong to the
user kaniko runs as, and whose `RUN` commands need no root. Since E5,
`chown` failures are tolerated when kaniko is not root, so such builds work,
but most real Dockerfiles are not like that.

## Options

### A. Kubernetes user namespaces (`hostUsers: false`)

The kubelet starts the pod in a user namespace: uid 0 in the pod is mapped to
an unprivileged uid range on the node, and the container's capabilities only
apply to resources owned by that namespace. kaniko runs unchanged, as "root".

- Feasibility: user namespaces for pods are generally available in Kubernetes
  1.36 (April 2026). They need a container runtime and kernel with idmapped
  mount support.
- What works: everything kaniko does with the default capabilities: unpacking
  and `chown` to any uid in 0-65535, `RUN` as any user, `chroot` for
  `--root-dir`.
- Limits: device nodes cannot be created (kaniko skips them with a warning);
  uids above 65535 in images cannot be represented; mounts (`RUN --mount` with
  real bind mounts, `RUN --network=none`) need `CAP_SYS_ADMIN` in the pod's
  user namespace, which is safe to grant there but still requires a policy
  exception in most clusters.
- Effort for kaniko: none in code. Documentation (done in
  [security.md](security.md)) and a CI job on a cluster with user namespaces
  enabled.

### B. kaniko creates its own user namespace (rootless mode)

kaniko starts as a regular user, re-executes itself in a new user namespace
with `newuidmap`/`newgidmap` mapping a subordinate uid/gid range from
`/etc/subuid` and `/etc/subgid`, and builds as uid 0 inside it, the way
rootless BuildKit (`rootlesskit`) and Buildah do.

- Feasibility on Kubernetes: creating a user namespace from inside a container
  is blocked by the default seccomp profile (`unshare`/`clone` with
  `CLONE_NEWUSER`) on many distributions, and AppArmor's default profile and
  `kernel.apparmor_restrict_unprivileged_userns` (Ubuntu 23.10+) block it on
  others. Rootless BuildKit's Kubernetes examples therefore run with
  `seccompProfile: Unconfined` and `appArmorProfile: Unconfined`. Mounting
  `/proc` in the nested namespace also needs `procMount: Unmasked`. Each of
  these loosens the pod's sandbox more than A does.
- `newuidmap` and `newgidmap` are setuid binaries; the kaniko image would need
  them (shadow-utils), a non-root user, and `/etc/subuid` entries. A setuid
  binary in the image works against `allowPrivilegeEscalation: false`, which
  most hardened policies require. Without them only a single uid can be mapped,
  which brings back the limits of a non-root kaniko.
- Effort for kaniko: a re-exec entry point that sets up the namespace and
  passes errors back, a fallback to a single-uid mapping, file ownership
  handling for the build context and output tarballs owned by the outer user,
  and CI on several kernels. Estimated at 2-3 weeks of work plus ongoing
  maintenance for kernel and distribution differences.

### C. Fake root (no namespaces)

Record ownership and modes in kaniko instead of applying them to the disk
(`fakeroot`-style), and write them into the layer tarballs. This works for
unpacking and `COPY`, but not for `RUN` commands, which see the real owners
and cannot switch users. It would be a large change to the snapshotter for a
partial result: no-go.

## Recommendation

- **No-go for B and C now.** In the environments kaniko targets (unprivileged
  Kubernetes pods, CI runners), B needs exactly the seccomp and AppArmor
  relaxations that make it weaker than A, and C cannot run `RUN` commands.
- **Go for A**: recommend `hostUsers: false` as the primary hardening in
  [security.md](security.md) (done), and add a CI job that runs the conformance
  suite in a pod with user namespaces once a kind/minikube setup with
  Kubernetes 1.36 and a suitable runtime is available in GitHub Actions.
- Re-evaluate B if users ask for rootless kaniko outside Kubernetes, for
  example on CI runners that already allow unprivileged user namespaces.

## Follow-up design (option B), if it is picked up

1. `executor --rootless`: when not uid 0, kaniko re-executes
   `/proc/self/exe` with `CLONE_NEWUSER | CLONE_NEWNS`, after the parent maps
   uid/gid 0..65535 with `newuidmap`/`newgidmap` from the caller's subordinate
   ranges, or maps only the caller's uid to 0 when there are none (and warns
   that `chown` to other users becomes a no-op).
2. Inside the namespace kaniko builds with `--root-dir` (a directory the
   caller owns), so nothing outside of it needs to be writable, and mounts
   `/proc` and binds `/dev` for `RUN` commands in its own mount namespace.
3. Output files (`--tar-path`, `--digest-file`, `--oci-layout-path`) are
   written by the outer process, or chowned back to the caller, so they are
   not owned by a subordinate uid.
4. Tests: unit tests for the uid mapping logic; an integration job that runs
   the conformance suite as a non-root user on a GitHub runner with
   unprivileged user namespaces allowed.
