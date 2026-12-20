# Google Cloud Build

Add kaniko as a build step. Cloud Build gives the step credentials for
Artifact Registry in the same project.

```yaml
steps:
  - name: ghcr.io/suhdev/kaniko/executor:latest
    args:
      - --context=dir:///workspace
      - --dockerfile=Dockerfile
      - --destination=us-docker.pkg.dev/$PROJECT_ID/app/app:$SHORT_SHA
      - --cache=true
```

kaniko builds and pushes the image in that step, so do not list it under
`images:`.
