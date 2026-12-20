# Getting started

kaniko builds a container image from a Dockerfile without a Docker daemon.
It runs as a container, `ghcr.io/suhdev/kaniko/executor`, and needs three
things:

1. A **build context**: the directory with the Dockerfile and the files it
   copies. It can be a directory mounted into the container, or a tarball,
   Git repository, bucket or registry artifact that kaniko fetches (see
   [Build contexts](build-contexts.md)).
2. **Credentials** for the registry it pushes to, as a Docker `config.json`
   (see [Registries](registries.md#credentials-executor-login)).
3. A **destination**, `--destination registry/repository:tag`, or `--no-push`.

## Build with Docker

The quickest way to try kaniko is with Docker on your workstation. This
builds the current directory and pushes it with the credentials of your own
`docker login`:

```shell
docker run --rm \
  -v "$PWD":/workspace \
  -v "$HOME/.docker/config.json":/kaniko/.docker/config.json:ro \
  ghcr.io/suhdev/kaniko/executor:latest \
  --context dir:///workspace \
  --dockerfile Dockerfile \
  --destination ghcr.io/acme/app:dev
```

To build without pushing, replace `--destination` with `--no-push`, or save
the image with `--tar-path /workspace/image.tar` (load it with
`docker load -i image.tar`).

The output names each step as it runs, with its cache status, and ends with a
summary of how long each step took:

```text
INFO[0002] [stage 1/1] STEP 1/3: COPY go.mod go.sum ./
INFO[0002] [stage 1/1] STEP 2/3: RUN go mod download
INFO[0009] [stage 1/1] STEP 3/3: COPY . .
Build summary
STAGE  STEP  INSTRUCTION               CACHE  TIME
0      1/3   COPY go.mod go.sum ./     -      12ms
       2/3   RUN go mod download       -      6.8s
       3/3   COPY . .                  -      41ms
push: 2.3s
Time spent unpacking base images: 640ms
Time spent snapshotting: 1.1s
Build succeeded in 10.9s
```

See [Observability](observability.md) for the summary file and for tracing.

## Build in Kubernetes

Store the registry credentials as a secret of type
`kubernetes.io/dockerconfigjson`:

```shell
kubectl create secret docker-registry regcred \
  --docker-server=ghcr.io --docker-username=USER --docker-password="$TOKEN"
```

and mount it at `/kaniko/.docker`:

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: kaniko
spec:
  restartPolicy: Never
  containers:
    - name: kaniko
      image: ghcr.io/suhdev/kaniko/executor:latest
      args:
        - --context=git://github.com/acme/app.git#refs/heads/main
        - --destination=ghcr.io/acme/app:latest
        - --cache=true
      volumeMounts:
        - name: docker-config
          mountPath: /kaniko/.docker
  volumes:
    - name: docker-config
      secret:
        secretName: regcred
        items:
          - key: .dockerconfigjson
            path: config.json
```

For a context from your workstation, use `--context tar://stdin` and pipe a
`.tar.gz` into `kubectl run -i` (see
[Build contexts](build-contexts.md#using-standard-input)), or mount a volume.
The [tutorial](tutorial.md) walks through a build from a persistent volume.

Before you run builds of code you do not trust, read
[Security](security.md): kaniko is not a sandbox, and its pod should run
with the restrictions described there.

## Build in CI

Recipes for [GitHub Actions](ci/github-actions.md),
[GitLab CI](ci/gitlab-ci.md), [Tekton](ci/tekton.md),
[Argo Workflows](ci/argo-workflows.md) and
[Google Cloud Build](ci/google-cloud-build.md) are in the CI section. To run
the executor binary in another image, such as a CI agent image, use
`--root-dir` (see [Running kaniko in any image](root-dir.md)).

## Build in gVisor

Running kaniko in [gVisor](https://github.com/google/gvisor) adds a security
boundary. kaniko cannot tell that it runs in a container under gVisor, so add
`--force`:

```shell
docker run --runtime=runsc -v "$PWD":/workspace \
  ghcr.io/suhdev/kaniko/executor:latest \
  --context dir:///workspace --destination ghcr.io/acme/app:dev --force
```

## The debug image

The executor image is built from `scratch` and has no shell.
`ghcr.io/suhdev/kaniko/executor:debug` adds a busybox shell, which CI systems
that run a script in the image (such as GitLab CI) need:

```shell
docker run -it --entrypoint=/busybox/sh ghcr.io/suhdev/kaniko/executor:debug
```

## Next steps

- [Executor flags](reference/executor.md): every flag, generated from the code.
- [Layer caching](caching.md) to make rebuilds fast.
- [Dockerfile compatibility](compatibility.md) for what kaniko supports.
- [Troubleshooting](troubleshooting.md) when a build fails.
