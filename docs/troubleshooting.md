# Troubleshooting

When a build fails, kaniko prints the error and, for the failures below, a
`hint:` line that says what to do and links to the section of this page. The
build summary printed before it shows which step failed.

```text
error building image: error building stage: failed to execute command: exit status 127
hint: A RUN command exited with code 127: the program was not found in the image. ...
      More: https://github.com/suhdev/kaniko/blob/main/docs/troubleshooting.md#run-command-not-found
```

Run with `--verbosity debug` for more detail, and see
[Observability](observability.md) for traces of where a build spends its time.

<a id="unsupported-dockerfile-features"></a>
## The Dockerfile uses unsupported features

kaniko fails before building when the Dockerfile uses a feature it cannot
build the way `docker buildx` does (each is listed with its line). Check
[Dockerfile compatibility](compatibility.md), rewrite those instructions, or
pass `--allow-unsupported-features` to build anyway, ignoring them.

<a id="registry-unauthorized"></a>
## The registry asks for credentials (401 Unauthorized)

kaniko found no credentials for the registry, or the registry rejected them.

- Mount a Docker `config.json` at `/kaniko/.docker/config.json`, or point
  `DOCKER_CONFIG` at the directory that holds it.
- Or run `executor login` in an earlier step of the same container (see
  [Registries](registries.md#credentials-executor-login)).
- For ECR, GCR/Artifact Registry and ACR, check that the cloud identity of
  the pod (IRSA, Workload Identity, Entra ID) is set up: see
  [Pushing to registries](registries.md#pushing-to-registries).
- Tokens expire: a CI token copied into a secret long ago may no longer work.

<a id="registry-denied"></a>
## The registry refuses access (403 Denied)

The registry refused access to the repository.

- Check kaniko has credentials for the registry at all: some registries,
  such as ghcr.io, answer `DENIED` rather than `UNAUTHORIZED` to anonymous
  requests (see [above](#registry-unauthorized)).
- Give the credentials write access to the repository of `--destination`, and to
  `--cache-repo` when caching is on.
- Check the repository name for typos.
- ECR and some other registries do not create a repository on the first
  push: create it first.

<a id="image-not-found"></a>
## An image is not found (MANIFEST_UNKNOWN, NAME_UNKNOWN)

- Check the name and tag in `FROM` and in `COPY --from=<image>`.
- With `--custom-platform`, check the image is published for that platform.
- Registries often answer "not found" instead of "unauthorized" for private
  images: check kaniko has credentials for the base image's registry too.

<a id="rate-limited"></a>
## The registry rate limits kaniko (429 Too Many Requests)

- Log in to the registry: anonymous Docker Hub pulls have the lowest limits.
- Pull through a mirror with `--registry-mirror` or a
  [registries.conf](registries.md#mirrors-and-registriesconf).
- Keep base images in a `--cache-dir` filled by the warmer.
- kaniko retries 429 answers, honoring `Retry-After`; raise
  `--registry-retry` and `--retry-max-delay` to wait longer.

<a id="tls-certificate"></a>
## TLS certificate errors (x509)

The registry's certificate is not trusted.

- Add the CA that signed it: `--registry-certificate my.registry=/certs/ca.crt`.
- For a registry you trust on a private network,
  `--skip-tls-verify-registry my.registry` skips verification, and
  `--insecure-registry my.registry` uses plain HTTP.
- "server gave HTTP response to HTTPS client" means the registry only speaks
  HTTP: use `--insecure-registry`.

<a id="network-unreachable"></a>
## kaniko cannot reach a host

DNS lookups failed, the connection was refused or it timed out.

- Check that the build pod can reach the registry (network policies, egress
  firewalls).
- Behind a proxy, set `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` on the
  executor container.
- Transient failures are retried `--registry-retry` times.

<a id="disk-full"></a>
## No space left on device

kaniko unpacks the base image into its container's filesystem, keeps a copy
of each stage's files under `/kaniko`, and writes every layer before pushing
it.

- Give the pod more ephemeral storage, or mount a larger `emptyDir`.
- Use a smaller base image, or fewer stages that copy large trees.
- Pass `--cleanup` when one container runs several builds.
- Keep `--cache-dir` and `--mount-cache-dir` on volumes with room, and cap
  `RUN --mount=type=cache` with `--mount-cache-max-size`.

<a id="exec-format-error"></a>
## exec format error

A `RUN` command is a binary for another CPU architecture, which happens when
`--custom-platform` names another platform. Register QEMU with binfmt_misc
on the node:

```shell
docker run --privileged --rm tonistiigi/binfmt --install all
```

or build on a node of that architecture and merge the images with
`executor manifest`. See [Multi-platform images](multi-platform.md).

<a id="permission-denied"></a>
## Permission denied

kaniko runs as root inside its container: it sets file owners and modes as
the Dockerfile asks.

- Check the pod's `securityContext` does not set `runAsUser` to another user,
  and that mounted volumes are writable.
- Some hardened runtimes drop capabilities kaniko needs (`CHOWN`, `DAC_OVERRIDE`,
  `FOWNER`, `SETUID`, `SETGID`); see [Security](security.md).
- To build without root, see [Rootless builds](rootless.md) and
  [Running kaniko in any image](root-dir.md).

<a id="run-command-not-found"></a>
## A RUN command was not found (exit code 127)

The shell could not find the program.

- Install it in an earlier step, or check it is in `PATH` (set with `ENV`).
- Images built `FROM scratch` and distroless images have no `/bin/sh`: use
  the exec form, `RUN ["/app", "--flag"]`, or a base image with a shell.

<a id="run-killed"></a>
## A RUN command was killed (exit code 137)

The command was killed with `SIGKILL`, almost always by the out-of-memory
killer. Raise the memory limit of the build container, or make the command
use less memory (fewer parallel jobs, for example).

<a id="run-failed"></a>
## A RUN command failed

The command's own output, above the error, says why. kaniko exits with the
command's exit code, and the build summary marks the step as `FAILED`.

<a id="file-not-found"></a>
## A file was not found

- Paths in `COPY` and `ADD` are relative to the build context, `--context`
  (and `--context-sub-path`).
- Files listed in `.dockerignore` are not in the context.
- `--dockerfile` is relative to the context unless it is absolute.
- For a context in a bucket or Git repository, check the archive or
  repository has the file at that path.

## Other problems

- [Limitations](limitations.md) lists what kaniko does not do.
- Report bugs as [GitHub issues](https://github.com/suhdev/kaniko/issues),
  with the output of `--verbosity debug` and the build summary.
