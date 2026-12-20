# GitLab CI

GitLab runs a job's script in the job's image, so use the debug image, which
has a shell. GitLab's predefined variables give the job credentials for the
project's container registry.

```yaml
build:
  stage: build
  image:
    name: ghcr.io/suhdev/kaniko/executor:debug
    entrypoint: [""]
  script:
    - echo "$CI_REGISTRY_PASSWORD" | /kaniko/executor login -u "$CI_REGISTRY_USER" --password-stdin "$CI_REGISTRY"
    - /kaniko/executor
      --context "dir://${CI_PROJECT_DIR}"
      --dockerfile "${CI_PROJECT_DIR}/Dockerfile"
      --destination "${CI_REGISTRY_IMAGE}:${CI_COMMIT_SHORT_SHA}"
      --cache=true
      --build-summary-file "${CI_PROJECT_DIR}/kaniko-summary.json"
  artifacts:
    when: always
    paths:
      - kaniko-summary.json
```

`entrypoint: [""]` is needed because the image's entrypoint is the executor
itself.

## Kubernetes executor

With GitLab's Kubernetes executor, the job pod runs the kaniko image like any
other build pod. Read [Security](../security.md) for the pod settings that
limit what a `RUN` command can reach, and give the pod enough ephemeral
storage for the unpacked base image.

## Multi-platform images

[Multi-platform images](../multi-platform.md#gitlab-ci) shows parallel jobs
per architecture merged with `executor manifest`.

## Behind a proxy

Set `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` as CI/CD variables; kaniko
uses them for registries, contexts and `RUN` commands.
