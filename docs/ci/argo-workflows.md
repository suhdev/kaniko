# Argo Workflows

A WorkflowTemplate that clones nothing itself: kaniko fetches the Git
context, builds it and pushes the image.

```yaml
apiVersion: argoproj.io/v1alpha1
kind: WorkflowTemplate
metadata:
  name: kaniko-build
spec:
  entrypoint: build
  arguments:
    parameters:
      - name: repo
        value: github.com/acme/app.git
      - name: revision
        value: refs/heads/main
      - name: image
        value: ghcr.io/acme/app:latest
  volumes:
    - name: docker-config
      secret:
        secretName: regcred
        items:
          - key: .dockerconfigjson
            path: config.json
  templates:
    - name: build
      container:
        image: ghcr.io/suhdev/kaniko/executor:latest
        args:
          - --context=git://{{workflow.parameters.repo}}#{{workflow.parameters.revision}}
          - --destination={{workflow.parameters.image}}
          - --cache=true
          - --build-summary-file=/tmp/kaniko-summary.json
        volumeMounts:
          - name: docker-config
            mountPath: /kaniko/.docker
        resources:
          requests:
            ephemeral-storage: 4Gi
      outputs:
        artifacts:
          - name: build-summary
            path: /tmp/kaniko-summary.json
            optional: true
```

For a private repository, add a token with `GIT_TOKEN` or
`--git token-file=...`, or use SSH; see
[Build contexts](../build-contexts.md#git).

When the workflow already checked out the source into a volume, mount it and
use `--context=dir:///workspace` instead.

To trace builds, set `OTEL_EXPORTER_OTLP_ENDPOINT` in the container's `env`;
see [Observability](../observability.md#tracing).
