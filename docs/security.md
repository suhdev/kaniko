# kaniko security model and deployment guidance

kaniko builds images without a Docker daemon, but **it is not a sandbox**. A
Dockerfile is a program: its `RUN` commands run with the privileges kaniko has,
inside kaniko's container. Treat a kaniko build like running the Dockerfile's
commands yourself, as root, in that container.

This page says what kaniko does and does not isolate, and how to deploy it.
To report a vulnerability, see [SECURITY.md](https://github.com/suhdev/kaniko/blob/main/SECURITY.md).

## What kaniko isolates

| Concern | Without `--root-dir` | With `--root-dir` |
| --- | --- | --- |
| Base image files overwriting kaniko's executor, credential helpers and certificates in `/kaniko` | Prevented: `/kaniko` is never written by unpacking, also not through symbolic links in the image | Prevented: the image is unpacked elsewhere |
| `COPY`/`ADD` into `/kaniko` | Refused with an error | Not possible: `/kaniko` of the image is inside the root directory |
| `RUN` commands changing `/kaniko` | Detected: the build fails when the executor, a credential helper or a certificate changed | Not possible: the command is chrooted into the root directory |
| Symbolic links in the image leading outside of it | n/a (the image is the root) | Resolved inside the root directory for every path kaniko writes |
| The image kaniko runs in (for example a CI agent) | Overwritten: only use the kaniko image | Untouched |
| Files of an earlier build in the same container | Removed before the next build | Removed before the next build |
| Secrets from `RUN --mount=type=secret` and `--ssh` | Never in a layer, a cache key or the logs (see [run-mount.md](run-mount.md)) | Same |

## What kaniko does not isolate

- **`RUN` commands run as root in kaniko's container**, with its capabilities,
  network, service account token and mounted volumes. A malicious Dockerfile
  can read anything kaniko can read, including registry credentials in
  `/kaniko/.docker/config.json`, cloud metadata endpoints and Kubernetes API
  tokens, and can send it anywhere the network allows.
- **chroot is not a security boundary.** `--root-dir` keeps a build from
  clobbering the image it runs in by accident; a root process can leave a
  chroot. It does not protect the host or kaniko's credentials from a
  malicious build.
- **The build can tamper with its own output.** Detection of changes to
  kaniko's files covers the executor, credential helpers and certificates, not
  every file kaniko reads, and a malicious `RUN` command can change what later
  steps of the same build see.
- **Untrusted base images** run their code in `RUN` commands and `ONBUILD`
  triggers with the same privileges. Pin base images by digest.

So: **do not run untrusted Dockerfiles with credentials you care about, or
outside a sandbox you trust.**

## Recommended deployment

### Kubernetes

Run each build in its own short-lived pod, so that nothing outlives a build:

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: kaniko
spec:
  restartPolicy: Never
  automountServiceAccountToken: false   # builds do not need the Kubernetes API
  hostUsers: false                       # user namespace: root in the pod is not root on the node
  # runtimeClassName: gvisor             # see "Stronger isolation" below
  containers:
    - name: kaniko
      image: ghcr.io/suhdev/kaniko/executor:latest
      args: ["--context=git://github.com/example/app.git", "--destination=registry.example.com/app:1.0"]
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: ["ALL"]
          # What unpacking images and running RUN commands as other users needs.
          add: ["CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID", "SETFCAP", "FSETID", "MKNOD", "SYS_CHROOT", "KILL"]
        seccompProfile:
          type: RuntimeDefault
      resources:
        limits: {cpu: "2", memory: 4Gi, ephemeral-storage: 20Gi}
      volumeMounts:
        - name: docker-config
          mountPath: /kaniko/.docker
          readOnly: true
  volumes:
    - name: docker-config
      secret:
        secretName: registry-push-credentials
        items: [{key: .dockerconfigjson, path: config.json}]
```

- **User namespaces (`hostUsers: false`)** are the most effective single
  setting: kaniko keeps root inside the pod, but it maps to an unprivileged user
  on the node, so a container escape does not give node root. They are generally
  available from Kubernetes 1.36 and need a container runtime and kernel that
  support them (see the Kubernetes documentation on
  [user namespaces](https://kubernetes.io/docs/concepts/workloads/pods/user-namespaces/)).
  Device nodes in base images cannot be created in a user namespace; kaniko
  skips them with a warning.
- **Do not run kaniko privileged**, and do not add `SYS_ADMIN` unless a
  feature needs it: kaniko then uses copies instead of mounts for
  `RUN --mount` (see [run-mount.md](run-mount.md)), and `RUN --network=none`
  needs `--allow-unsupported-features`. Some images need more capabilities
  than the list above (for example `NET_BIND_SERVICE`, `SYS_PTRACE` for some
  test suites, `AUDIT_WRITE` for `useradd` on some distributions); add them one
  at a time.
- **Scope registry credentials** to push access on the repositories the build
  needs, and prefer short-lived tokens (workload identity, OIDC) to static
  keys. Mount them read-only.
- **Restrict egress** with a NetworkPolicy to the registries and package
  mirrors the build needs. This also blocks cloud metadata endpoints.
- **Limit resources**, including `ephemeral-storage`: the whole image is
  unpacked on the pod's disk.
- The Pod Security Standards' `restricted` profile requires running as non-root,
  which kaniko cannot do. Use the `baseline` profile for build namespaces, and
  keep them separate from other workloads.

### Stronger isolation for untrusted builds

For builds of Dockerfiles you do not control, put a real sandbox around kaniko:

- **gVisor** (`runtimeClassName: gvisor`): kaniko runs on gVisor's user-space
  kernel, so system calls of `RUN` commands never reach the node's kernel. kaniko
  needs no special support; I/O heavy builds are slower.
- **Kata Containers** (`runtimeClassName: kata`): each pod runs in a lightweight
  virtual machine with its own kernel. Give the VM enough memory for the
  unpacked image when its root filesystem is in memory.
- A dedicated node pool (taints and tolerations) for build pods, so that a
  compromised build cannot reach other workloads' pods on the same node.

### CI systems

- In GitLab CI, GitHub Actions or Jenkins, prefer the kaniko image as the job
  image. When the job must run in another image, copy the executor in and use
  `--root-dir` (see [root-dir.md](root-dir.md)).
- Give the job only the registry credentials it pushes with. Do not run builds
  of merge requests from forks with credentials of the main repository.
- Use a fresh container for every build when the CI system allows it. When
  several builds share one container, kaniko removes the files of the earlier
  build first, but anything a `RUN` command left elsewhere (for example in a
  mounted volume) stays.

## Secrets

- Pass secrets with `--secret` and `RUN --mount=type=secret`, and SSH keys with
  `--ssh` and `RUN --mount=type=ssh`. They are never written to a layer, a cache
  key or the logs. Do not pass secrets with `--build-arg`: build arguments end
  up in the image history and in cache keys.
- The files kaniko writes for secret mounts are removed before the snapshot.
  A `RUN` command can still copy a secret it can read into the image; review
  Dockerfiles that use secrets.
- `--cache-repo` holds layers of every cached `RUN` command. Give it the same
  access control as the images built from it.

## Supply chain

- Pin the kaniko image by digest, and verify its signature (see
  [Verifying kaniko images](#verifying-kaniko-images)).
- Pin base images by digest, and use `--reproducible` to make builds
  comparable.

## Verifying kaniko images

Images published by this fork are signed keylessly with
[cosign](https://github.com/sigstore/cosign) using the GitHub Actions OIDC
identity of the release workflow, so there is no public key to distribute.

```shell
cosign verify ghcr.io/suhdev/kaniko/executor:latest \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/suhdev/kaniko/\.github/workflows/(images|release)\.yaml@refs/(heads/main|tags/v.*)$'
```

Each image also carries:

- an SPDX SBOM attestation, signed with the same identity:
  `cosign verify-attestation --type spdxjson <same flags as above> ghcr.io/suhdev/kaniko/executor:latest`
- a SLSA build provenance attestation:
  `gh attestation verify oci://ghcr.io/suhdev/kaniko/executor:latest --repo suhdev/kaniko`
- BuildKit SBOM and provenance attestations:
  `docker buildx imagetools inspect ghcr.io/suhdev/kaniko/executor:latest --format '{{ json .SBOM }}'`

Release binaries (`executor-linux-<arch>`, `warmer-linux-<arch>`) are attached to
each [GitHub release](https://github.com/suhdev/kaniko/releases) with a
`checksums.txt` and can be verified with
`gh attestation verify <file> --repo suhdev/kaniko`.

Images published by upstream (`gcr.io/kaniko-project/*`, up to v1.24.0) were
signed with a different key and are not covered by this fork.
