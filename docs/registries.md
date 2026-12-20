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
