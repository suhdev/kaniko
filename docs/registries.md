# Registries: retries, mirrors and credentials

## Retries

Every network operation kaniko does against a registry (pulling base images,
cache lookups, pushing images, caches, indexes and attestations, and `oci://`
build contexts) uses one retry policy:

- Each request answered with a transient status (408, 429, 500, 502, 503,
  504, 499 or 522) is sent again, up to `--registry-retry` times (default 3).
  A registry's `Retry-After` header (seconds or an HTTP date) is honored, up
  to two minutes. Requests whose body cannot be replayed, such as a streamed
  blob upload, are restarted as a whole upload instead.
- Network errors (connection resets, timeouts, truncated responses) are
  retried with the same backoff.
- Authentication, authorization, "not found" and validation errors (401, 403,
  404, 400) are never retried: they would fail again.
- Delays start at `--retry-initial-delay` (default 1s), double after each
  retry, are capped at `--retry-max-delay` (default 30s) and carry jitter
  (between half and all of the delay), so parallel builds do not retry in
  step.

The older whole-operation retries, `--push-retry`, `--image-download-retry`
and `--image-fs-extract-retry` (all default 0), still exist and now use the
same backoff, jitter and transient-error rules. Most builds only need
`--registry-retry`.

```shell
/kaniko/executor ... --registry-retry 5 --retry-max-delay 1m
```

`--registry-retry 0` turns request retries off.

## Mirrors and registries.conf

`--registry-mirror` (mirrors for Docker Hub) and `--registry-map`
(mirrors for any registry) still work. `--registry-map` keys can now also be
a repository prefix, and `docker.io` means Docker Hub:

```shell
--registry-map docker.io/bitnami=harbor.example.com/bitnami-proxy
```

turns `bitnami/redis:7` into `harbor.example.com/bitnami-proxy/redis:7`; a key
that is just a host keeps the old behavior of prepending the target to the
whole repository path.

For anything more, write a `registries.conf` file and pass it with
`--registries-config` (or `$KANIKO_REGISTRIES_CONFIG`). kaniko reads the
`[[registry]]` part of the
[containers-registries.conf(5)](https://github.com/containers/image/blob/main/docs/containers-registries.conf.5.md)
v2 format that Podman, Buildah and CRI-O use, so one file can serve all of
them:

```toml
# Docker Hub through two pull-through caches, then Docker Hub itself.
[[registry]]
location = "docker.io"

[[registry.mirror]]
location = "harbor.example.com/dockerhub-proxy"

[[registry.mirror]]
location = "mirror.gcr.io"

# Bitnami images only from the internal registry (location rewrite, no
# fallback to Docker Hub).
[[registry]]
prefix = "docker.io/bitnami"
location = "registry.internal:5000/bitnami"
insecure = true

# Never pull from here.
[[registry]]
prefix = "quay.io/untrusted"
blocked = true
```

| Key | Meaning |
| --- | --- |
| `prefix` | Images this entry applies to: a registry host, or a host and repository path. Matching is per path component, and the longest prefix wins. Defaults to `location`. Wildcards (`*.example.com`) are not supported. |
| `location` | Where matching images are really pulled from. The part of the image name that matched `prefix` is replaced by it. |
| `insecure` | Allow plain HTTP and unverified TLS for `location`. |
| `blocked` | Refuse to pull matching images. |
| `[[registry.mirror]]` | `location` and `insecure` of a mirror. Mirrors are tried in order before `location`; a missing image or an error moves on to the next one. |

Other keys (`unqualified-search-registries`, `short-name-mode`,
`pull-from-mirror`, ...) are ignored with a warning.

Order of sources for a pull: the mirrors of the matching `registries.conf`
entry, then the `--registry-map` / `--registry-mirror` targets, then the
entry's `location` (or the image's own registry).
`--skip-default-registry-fallback` drops that last step whenever there is at
least one mirror. The warmer takes the same flags.

Mirrors and rewrites only apply to pulls. Pushes go to the `--destination`
as written.

## Credentials: `executor login`

kaniko reads registry credentials from the Docker `config.json` in
`$DOCKER_CONFIG` (`/kaniko/.docker` in the kaniko images) and from the
built-in credential helpers (GCR/GAR, ECR, ACR, GitLab CI). When none of the
helpers fit, `executor login` writes `config.json` for you instead of a
hand-made `echo '{"auths": ...}'`:

```shell
echo "$REGISTRY_TOKEN" | /kaniko/executor login -u ci --password-stdin registry.example.com
/kaniko/executor --context dir:///workspace --destination registry.example.com/app:1.0
```

- The credentials are checked against the registry first, as `docker login`
  does (`--verify=false` skips that). `--insecure-registry`,
  `--registry-certificate` and the other registry flags apply.
- `docker.io`, `index.docker.io` and `https://index.docker.io/v1/` all save
  Docker Hub credentials under the key Docker uses.
- `--config-dir` writes somewhere other than `$DOCKER_CONFIG`.
- If `config.json` names a credential helper for that registry (or a
  `credsStore`), it takes precedence and kaniko warns.
- `executor logout REGISTRY` removes them again.

Run `executor login` in the same container as the build (or share the
`config.json` directory between steps).

## Pushing to registries

kaniko uses Docker credential helpers to push images to a registry.

kaniko comes with support for GCR, Docker `config.json` and Amazon ECR, but
configuring another credential helper should allow pushing to a different
registry.

For any registry that takes a username and password or token,
`executor login` writes the Docker `config.json` for you (see
[Credentials](#credentials-executor-login)):

```shell
echo "$TOKEN" | /kaniko/executor login -u USER --password-stdin registry.example.com
```

### Pushing to Docker Hub

Get your docker registry user and password encoded in base64

    echo -n USER:PASSWORD | base64

Create a `config.json` file with your Docker registry url and the previous
generated base64 string

**Note:** Please use v1 endpoint. See #1209 for more details

```json
{
  "auths": {
    "https://index.docker.io/v1/": {
      "auth": "xxxxxxxxxxxxxxx"
    }
  }
}
```

Run kaniko with the `config.json` inside `/kaniko/.docker/config.json`

```shell
docker run -ti --rm -v `pwd`:/workspace -v `pwd`/config.json:/kaniko/.docker/config.json:ro ghcr.io/suhdev/kaniko/executor:latest --dockerfile=Dockerfile --destination=yourimagename
```

### Pushing to Google GCR

To create a credentials to authenticate to Google Cloud Registry, follow these
steps:

1. Create a
   [service account](https://console.cloud.google.com/iam-admin/serviceaccounts)
   or in the Google Cloud Console project you want to push the final image to
   with `Storage Admin` permissions.
2. Download a JSON key for this service account
3. (optional) Rename the key to `kaniko-secret.json`, if you don't rename, you
   have to change the name used the command(in the volume part)
4. Run the container adding the path in GOOGLE_APPLICATION_CREDENTIALS env var

```shell
docker run -ti --rm -e GOOGLE_APPLICATION_CREDENTIALS=/kaniko/config.json \
-v `pwd`:/workspace -v `pwd`/kaniko-secret.json:/kaniko/config.json:ro ghcr.io/suhdev/kaniko/executor:latest \
--dockerfile=Dockerfile --destination=yourimagename
```

### Pushing to GCR using Workload Identity

If you have enabled Workload Identity on your GKE cluster then you can use the
workload identity to push built images to GCR without adding a
`GOOGLE_APPLICATION_CREDENTIALS` in your kaniko pod specification.

Learn more on how to
[enable](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity#enable_on_cluster)
and
[migrate existing apps](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity#migrate_applications_to)
to workload identity.

To authenticate using workload identity you need to run the kaniko pod using the
Kubernetes Service Account (KSA) bound to Google Service Account (GSA) which has
`Storage.Admin` permissions to push images to Google Container registry.

Please follow the detailed steps
[here](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity#authenticating_to)
to create a Kubernetes Service Account, Google Service Account and create an IAM
policy binding between the two to allow the Kubernetes Service account to act as
the Google service account.

To grant the Google Service account the right permission to push to GCR, run the
following GCR command

```
gcloud projects add-iam-policy-binding $PROJECT \
  --member=serviceAccount:[gsa-name]@${PROJECT}.iam.gserviceaccount.com \
  --role=roles/storage.objectAdmin
```

Please ensure, kaniko pod is running in the namespace and with a Kubernetes
Service Account.

### Pushing to Amazon ECR

The Amazon ECR
[credential helper](https://github.com/awslabs/amazon-ecr-credential-helper) is
built into the kaniko executor image.

1. Configure credentials

   1. You can use instance roles when pushing to ECR from a EC2 instance or from
      EKS, by
      [configuring the instance role permissions](https://docs.aws.amazon.com/AmazonECR/latest/userguide/ECR_on_EKS.html)
      (the AWS managed policy
      `EC2InstanceProfileForImageBuilderECRContainerBuilds` provides broad
      permissions to upload ECR images and may be used as configuration
      baseline). Additionally, set `AWS_SDK_LOAD_CONFIG=true` as environment
      variable within the kaniko pod. If running on an EC2 instance with an
      instance profile, you may also need to set
      `AWS_EC2_METADATA_DISABLED=true` for kaniko to pick up the correct
      credentials.

   2. Or you can create a Kubernetes secret for your `~/.aws/credentials` file
      so that credentials can be accessed within the cluster. To create the
      secret, run:
      `shell kubectl create secret generic aws-secret --from-file=<path to .aws/credentials> `

The Kubernetes Pod spec should look similar to this, with the args parameters
filled in. Note that `aws-secret` volume mount and volume are only needed when
using AWS credentials from a secret, not when using instance roles.

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: kaniko
spec:
  containers:
    - name: kaniko
      image: ghcr.io/suhdev/kaniko/executor:latest
      args:
        - "--dockerfile=<path to Dockerfile within the build context>"
        - "--context=s3://<bucket name>/<path to .tar.gz>"
        - "--destination=<aws_account_id.dkr.ecr.region.amazonaws.com/my-repository:my-tag>"
      volumeMounts:
        # when not using instance role
        - name: aws-secret
          mountPath: /root/.aws/
  restartPolicy: Never
  volumes:
    # when not using instance role
    - name: aws-secret
      secret:
        secretName: aws-secret
```

### Pushing to Azure Container Registry

kaniko authenticates to Azure Container Registry (`*.azurecr.io`,
`*.azurecr.cn`, `*.azurecr.us`) with Microsoft Entra ID. It gets an Entra ID
token with the
[Azure Identity library](https://learn.microsoft.com/azure/developer/go/sdk/authentication/credential-chains#defaultazurecredential-overview)
and exchanges it for an ACR refresh token. This is built into the executor, so
no `config.json` is needed for ACR registries.

Credentials are discovered in this order:

1. A service principal from the environment: `AZURE_TENANT_ID`,
   `AZURE_CLIENT_ID` and either `AZURE_CLIENT_SECRET` or
   `AZURE_CLIENT_CERTIFICATE_PATH`.
2. Workload identity: `AZURE_TENANT_ID`, `AZURE_CLIENT_ID` and
   `AZURE_FEDERATED_TOKEN_FILE`, as set by the AKS workload identity webhook.
   An inline token in `AZURE_FEDERATED_TOKEN` is also accepted.
3. A managed identity (set `AZURE_CLIENT_ID` to choose a user-assigned one).
4. The Azure CLI, if it is installed and logged in.

For sovereign clouds, the cloud is inferred from the registry domain, or set
`AZURE_ENVIRONMENT` to `AzureChinaCloud` or `AzureUSGovernmentCloud`.

The same logic is also shipped as the `docker-credential-acr-env` binary in the
image (it replaces the unmaintained helper of the same name, so existing
configurations keep working). You only need it if you want to route ACR
explicitly through a credential helper, for example:

```json
{ "credHelpers": { "mycr.azurecr.io": "acr-env" } }
```

You can mount the config as a configMap:

```shell
kubectl create configmap docker-config --from-file=<path to config.json>
```

To use a service principal, create a Kubernetes secret with the environment
variables and expose them to the builder container:

```
AZURE_CLIENT_ID=<clientID>
AZURE_CLIENT_SECRET=<clientSecret>
AZURE_TENANT_ID=<tenantId>
```

The Kubernetes Pod spec should look similar to this, with the args parameters
filled in:

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: kaniko
spec:
  containers:
    - name: kaniko
      image: ghcr.io/suhdev/kaniko/executor:latest
      args:
        - "--dockerfile=<path to Dockerfile within the build context>"
        - "--context=gs://<GCS bucket>/<path to .tar.gz>"
        - "--destination=<gcr.io/$PROJECT/$IMAGE:$TAG>"
      volumeMounts:
        - name: kaniko-secret
          mountPath: /secret
      env:
        - name: GOOGLE_APPLICATION_CREDENTIALS
          value: /secret/kaniko-secret.json
  restartPolicy: Never
  volumes:
    - name: kaniko-secret
      secret:
        secretName: kaniko-secret
```

This example pulls the build context from a GCS bucket. To use a local directory
build context, you could consider using configMaps to mount in small build
contexts.

### Pushing to JFrog Container Registry or to JFrog Artifactory

Kaniko can be used with both
[JFrog Container Registry](https://www.jfrog.com/confluence/display/JFROG/JFrog+Container+Registry)
and JFrog Artifactory.

Get your JFrog Artifactory registry user and password encoded in base64

    echo -n USER:PASSWORD | base64

Create a `config.json` file with your Artifactory Docker local registry URL and
the previous generated base64 string

```json
{
  "auths": {
    "artprod.company.com": {
      "auth": "xxxxxxxxxxxxxxx"
    }
  }
}
```

For example, for Artifactory cloud users, the docker registry should be:
`<company>.<local-repository-name>.io`.

Run kaniko with the `config.json` inside `/kaniko/.docker/config.json`

    docker run -ti --rm -v `pwd`:/workspace -v `pwd`/config.json:/kaniko/.docker/config.json:ro ghcr.io/suhdev/kaniko/executor:latest --dockerfile=Dockerfile --destination=yourimagename

After the image is uploaded, using the JFrog CLI, you can
[collect](https://www.jfrog.com/confluence/display/CLI/CLI+for+JFrog+Artifactory#CLIforJFrogArtifactory-PushingDockerImagesUsingKaniko)
and
[publish](https://www.jfrog.com/confluence/display/CLI/CLI+for+JFrog+Artifactory#CLIforJFrogArtifactory-PublishingBuild-Info)
the build information to Artifactory and trigger
[build vulnerabilities scanning](https://www.jfrog.com/confluence/display/JFROG/Declarative+Pipeline+Syntax#DeclarativePipelineSyntax-ScanningBuildswithJFrogXray)
using JFrog Xray.

To collect and publish the image's build information using the Jenkins
Artifactory plugin, see instructions for
[scripted pipeline](https://www.jfrog.com/confluence/display/JFROG/Scripted+Pipeline+Syntax#ScriptedPipelineSyntax-UsingKaniko)
and
[declarative pipeline](https://www.jfrog.com/confluence/display/JFROG/Declarative+Pipeline+Syntax#DeclarativePipelineSyntax-UsingKaniko).
