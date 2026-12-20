# Tekton

A Task with one kaniko step builds the source of a workspace and reports the
image digest as a result, which later Tasks (signing, deploying) can use.

```yaml
apiVersion: tekton.dev/v1
kind: Task
metadata:
  name: kaniko-build
spec:
  params:
    - name: IMAGE
      description: Where to push the image, such as ghcr.io/acme/app:1.0
    - name: DOCKERFILE
      default: ./Dockerfile
    - name: CONTEXT
      default: ./
    - name: EXTRA_ARGS
      type: array
      default: []
  workspaces:
    - name: source
    - name: dockerconfig
      description: A secret with a config.json for the registry
      mountPath: /kaniko/.docker
  results:
    - name: IMAGE_DIGEST
    - name: IMAGE_URL
  steps:
    - name: build-and-push
      image: ghcr.io/suhdev/kaniko/executor:latest
      workingDir: $(workspaces.source.path)
      args:
        - --dockerfile=$(params.DOCKERFILE)
        - --context=$(workspaces.source.path)/$(params.CONTEXT)
        - --destination=$(params.IMAGE)
        - --digest-file=$(results.IMAGE_DIGEST.path)
        - --cache=true
        - $(params.EXTRA_ARGS[*])
      securityContext:
        runAsUser: 0
    - name: write-url
      image: ghcr.io/suhdev/kaniko/executor:debug
      script: |
        #!/busybox/sh
        printf '%s' "$(params.IMAGE)" > "$(results.IMAGE_URL.path)"
```

Bind the `dockerconfig` workspace to a secret whose key is `config.json`:

```yaml
workspaces:
  - name: dockerconfig
    secret:
      secretName: regcred
      items:
        - key: .dockerconfigjson
          path: config.json
```

`IMAGE_URL` and `IMAGE_DIGEST` are the results Tekton Chains reads to sign
the image and record its provenance.

The step runs as root: kaniko needs it to set file owners in the image. Read
[Security](../security.md) before running untrusted Dockerfiles.
