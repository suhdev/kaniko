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

## Preparing a context

kaniko's build context is very similar to the build context you would send your
Docker daemon for an image build; it represents a directory containing a
Dockerfile which kaniko will use to build your image. For example, a `COPY`
command in your Dockerfile should refer to a file in the build context.

You will need to store your build context in a place that kaniko can access.
Right now, kaniko supports these storage solutions:

- GCS Bucket
- S3 Bucket
- Azure Blob Storage
- Local Directory
- Local Tar
- Standard Input
- Git Repository
- OCI image or artifact in a registry

_Note about Local Directory: this option refers to a directory within the kaniko
container. If you wish to use this option, you will need to mount in your build
context into the container as a directory._

_Note about Local Tar: this option refers to a tar gz file within the kaniko
container. If you wish to use this option, you will need to mount in your build
context into the container as a file._

_Note about Standard Input: the only Standard Input allowed by kaniko is in
`.tar.gz` format._

If using a GCS or S3 bucket, you will first need to create a compressed tar of
your build context and upload it to your bucket. Once running, kaniko will then
download and unpack the compressed tar of the build context before starting the
image build.

To create a compressed tar, you can run:

```shell
tar -C <path to build context> -zcvf context.tar.gz .
```

Then, copy over the compressed tar into your bucket. For example, we can copy
over the compressed tar to a GCS bucket with gsutil:

```shell
gsutil cp context.tar.gz gs://<bucket name>
```

When running kaniko, use the `--context` flag with the appropriate prefix to
specify the location of your build context:

| Source             | Prefix                                                                | Example                                                                       |
| ------------------ | --------------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Local Directory    | dir://[path to a directory in the kaniko container]                   | `dir:///workspace`                                                            |
| Local Tar Gz       | tar://[path to a .tar.gz in the kaniko container]                     | `tar:///path/to/context.tar.gz`                                               |
| Standard Input     | tar://[stdin]                                                         | `tar://stdin`                                                                 |
| GCS Bucket         | gs://[bucket name]/[path to .tar.gz]                                  | `gs://kaniko-bucket/path/to/context.tar.gz`                                   |
| S3 Bucket          | s3://[bucket name]/[path to .tar.gz]                                  | `s3://kaniko-bucket/path/to/context.tar.gz`                                   |
| Azure Blob Storage | https://[account].[azureblobhostsuffix]/[container]/[path to .tar.gz] | `https://myaccount.blob.core.windows.net/container/path/to/context.tar.gz`    |
| Git Repository     | git://[repository url][#reference][#commit-id][:subdir]               | `git://github.com/acme/myproject.git#refs/heads/mybranch#<desired-commit-id>` |
| Registry           | oci://[image or artifact reference]                                   | `oci://ghcr.io/acme/myproject-context:1.0`                                    |

If you don't specify a prefix, kaniko will assume a local directory. For
example, to use a GCS bucket called `kaniko-bucket`, you would pass in
`--context=gs://kaniko-bucket/path/to/context.tar.gz`.

## Using Azure Blob Storage

If you are using Azure Blob Storage for context file, you will need to pass
[Azure Storage Account Access Key](https://docs.microsoft.com/en-us/azure/storage/common/storage-configure-connection-string?toc=%2fazure%2fstorage%2fblobs%2ftoc.json)
as an environment variable named `AZURE_STORAGE_ACCESS_KEY` through Kubernetes
Secrets

## Using Private Git Repository

You can use `Personal Access Tokens` for Build Contexts from Private
Repositories from
[GitHub](https://blog.github.com/2012-09-21-easier-builds-and-deployments-using-git-over-https-and-oauth/).

You can either pass this in as part of the git URL (e.g.,
`git://TOKEN@github.com/acme/myproject.git#refs/heads/mybranch`) or using the
environment variable `GIT_TOKEN`.

You can also pass `GIT_USERNAME` and `GIT_PASSWORD` (password being the token)
if you want to be explicit about the username.

Shallow clones (`--git depth=1`), a context subdirectory (`#ref:subdir`),
token files, SSH keys and submodules of private repositories are described in
[docs/build-contexts.md](build-contexts.md#git).

## Using Standard Input

If running kaniko and using Standard Input build context, you will need to add
the docker or kubernetes `-i, --interactive` flag. Once running, kaniko will
then get the data from `STDIN` and create the build context as a compressed tar.
It will then unpack the compressed tar of the build context before starting the
image build. If no data is piped during the interactive run, you will need to
send the EOF signal by yourself by pressing `Ctrl+D`.

Complete example of how to interactively run kaniko with `.tar.gz` Standard
Input data, using docker:

```shell
echo -e 'FROM alpine \nRUN echo "created from standard input"' > Dockerfile | tar -cf - Dockerfile | gzip -9 | docker run \
  --interactive -v $(pwd):/workspace ghcr.io/suhdev/kaniko/executor:latest \
  --context tar://stdin \
  --destination=<registry/repository:tag>
```

Complete example of how to interactively run kaniko with `.tar.gz` Standard
Input data, using Kubernetes command line with a temporary container and
completely dockerless:

```shell
echo -e 'FROM alpine \nRUN echo "created from standard input"' > Dockerfile | tar -cf - Dockerfile | gzip -9 | kubectl run kaniko \
--rm --stdin=true \
--image=ghcr.io/suhdev/kaniko/executor:latest --restart=Never \
--overrides='{
  "apiVersion": "v1",
  "spec": {
    "containers": [
      {
        "name": "kaniko",
        "image": "ghcr.io/suhdev/kaniko/executor:latest",
        "stdin": true,
        "stdinOnce": true,
        "args": [
          "--dockerfile=Dockerfile",
          "--context=tar://stdin",
          "--destination=ghcr.io/acme/app:latest"
        ],
        "volumeMounts": [
          {
            "name": "cabundle",
            "mountPath": "/kaniko/ssl/certs/"
          },
          {
            "name": "docker-config",
            "mountPath": "/kaniko/.docker/"
          }
        ]
      }
    ],
    "volumes": [
      {
        "name": "cabundle",
        "configMap": {
          "name": "cabundle"
        }
      },
      {
        "name": "docker-config",
        "configMap": {
          "name": "docker-config"
        }
      }
    ]
  }
}'
```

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
