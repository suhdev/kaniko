# Build contexts

`--context` takes a local directory or one of these prefixes:

| Source | Prefix | Example |
| --- | --- | --- |
| Local directory | `dir://` | `dir:///workspace` |
| Local tar.gz or stdin | `tar://` | `tar:///ctx.tar.gz`, `tar://stdin` |
| GCS | `gs://` | `gs://bucket/path/context.tar.gz` |
| S3 or S3-compatible | `s3://` | `s3://bucket/path/context.tar.gz` |
| Azure Blob Storage | `https://` | `https://acct.blob.core.windows.net/container/context.tar.gz` |
| Plain HTTPS tar.gz | `https://` | `https://example.com/context.tar.gz` |
| Git | `git://` | `git://github.com/acme/app.git#refs/heads/main:docker` |
| Registry (OCI image or artifact) | `oci://` | `oci://ghcr.io/acme/app-context:1.0` |

`--context-sub-path` selects a directory inside any of them.

## Git

```
git://<host>/<repo>[#<ref or commit>[#<commit>]][:<subdir>]
```

- `#refs/heads/main`, `#refs/tags/v1`, `#refs/pull/12/head` or a commit hash
  select what to check out; a second `#<commit>` checks out a commit on that
  ref. `--git branch=<name>` names a branch or tag.
- `:<subdir>` (Docker's syntax) uses a directory of the repository as the
  context, for example `#refs/heads/main:services/api`. It cannot leave the
  repository.
- `--git depth=1` makes a shallow clone, and shallow submodules. Depth is
  ignored when a commit hash is requested, since that needs history.
- `--git recurse-submodules=true` checks out submodules (also after checking
  out a commit), with the same credentials as the repository.
- `--git single-branch=true`, `--git insecure-skip-tls=true` as before.

### Credentials

HTTPS (the default; `GIT_PULL_METHOD=http` for plain HTTP):

| Setting | Meaning |
| --- | --- |
| `GIT_TOKEN` | Token sent as the username (GitHub). With `GIT_USERNAME` set and no `GIT_PASSWORD`, sent as the password instead (GitLab: `GIT_USERNAME=oauth2`, Bitbucket). |
| `GIT_USERNAME` / `GIT_PASSWORD` | Basic auth. |
| `--git token-file=<file>` or `GIT_TOKEN_FILE` | A file holding the token, such as a mounted Kubernetes secret. The username is `GIT_USERNAME`, else `x-access-token`. |

SSH (`GIT_PULL_METHOD=ssh`): the context can be `git://github.com/acme/app.git`
or scp-style `git://git@github.com:acme/app.git`; the user defaults to `git`.

| Setting | Meaning |
| --- | --- |
| `--git ssh-key=<file>` or `GIT_SSH_KEY` | Private key; `GIT_SSH_KEY_PASSPHRASE` if it is encrypted. Without one, the agent at `SSH_AUTH_SOCK` is used. |
| `--git known-hosts=<file>` or `GIT_SSH_KNOWN_HOSTS` | Host keys to trust. Defaults to `SSH_KNOWN_HOSTS` or `~/.ssh/known_hosts`; kaniko refuses to connect without one. |
| `GIT_SSH_INSECURE_IGNORE_HOST_KEY=true` | Skip the host key check (not recommended). |

```shell
/kaniko/executor \
  --context git://git@github.com:acme/app.git#refs/heads/main:docker \
  --git depth=1 --git recurse-submodules=true \
  --git ssh-key=/secrets/deploy_key --git known-hosts=/secrets/known_hosts \
  --destination registry.example.com/app:1.0
# with GIT_PULL_METHOD=ssh in the environment
```

## S3 and S3-compatible stores

Credentials come from the AWS SDK as usual (environment, profiles, IRSA,
instance roles). For MinIO, Ceph RGW, Cloudflare R2, Wasabi and similar:

| Flag | Environment fallback | Meaning |
| --- | --- | --- |
| `--s3-endpoint` | `S3_ENDPOINT` | Endpoint URL, such as `http://minio:9000`. |
| `--s3-region` | `AWS_REGION` | Region to sign for. Defaults to `us-east-1` with a custom endpoint. |
| `--s3-force-path-style` | `S3_FORCE_PATH_STYLE=true` | `endpoint/bucket/key` addressing, which most S3-compatible stores need. |

```shell
/kaniko/executor --context s3://contexts/app.tar.gz \
  --s3-endpoint http://minio.minio.svc:9000 --s3-force-path-style \
  --destination registry.example.com/app:1.0
```

## OCI images and artifacts in a registry

`oci://<image reference>` pulls the context from a registry, with the same
credentials, mirrors, retries and TLS flags as base images. Every layer or
blob that is a tar archive (plain, gzip or zstd) is extracted in order; any
other blob is written as a file named by its
`org.opencontainers.image.title` annotation. Entries that would land outside
the context are refused.

Two ways to publish one:

```shell
# An image whose only layer is the context:
tar -C app -czf context.tar.gz .
crane append -f context.tar.gz -t registry.example.com/app-context:1.0

# An ORAS artifact:
oras push registry.example.com/app-context:1.0 \
  context.tar.gz:application/vnd.oci.image.layer.v1.tar+gzip

/kaniko/executor --context oci://registry.example.com/app-context:1.0 ...
```

Note that `oras push ref ./dir` stores the directory under its own name, so
use `--context-sub-path dir` with such an artifact.

When the reference is an index, the platform of the build (the first
`--custom-platform`) is used.
