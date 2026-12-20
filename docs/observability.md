# Observability

kaniko reports a build in three ways: a log line for every step, a summary
at the end, and, when you ask for them, OpenTelemetry traces.

## Step logs

Each instruction is logged as it starts, with its stage, its number and
whether its layer comes from the [layer cache](caching.md):

```text
INFO[0000] [stage 1/2 build] STEP 1/2: RUN go build -o /app ./cmd/app
INFO[0031] [stage 2/2] STEP 1/1: COPY --from=build /app /app (cached)
```

With `--verbosity debug`, the time each step took is logged when it ends.

With `--log-format json`, the message of a step is still the bare
instruction, as in earlier releases, and the step is described in fields:

```json
{"level":"info","msg":"RUN go build -o /app ./cmd/app","stage":0,"step":1,"steps":2,"cache":"miss","time":"..."}
```

`cache` is `hit` when the layer came from the cache, `miss` when the cache
was searched and the step ran, and absent when the cache does not apply
(caching is off, or the instruction only changes the image config).

## Build summary

At the end of a build, successful or not, kaniko prints a table of every
step with its cache status and time, the time of the push, and totals:

```text
Build summary
STAGE    STEP  INSTRUCTION                       CACHE  TIME
0 build  1/2   COPY . .                          miss   210ms
         2/2   RUN go build -o /app ./cmd/app    miss   31.2s
1        1/1   COPY --from=build /app /app       -      18ms
push: 4.1s
Time spent unpacking base images: 1.2s
Time spent snapshotting: 2.4s
Layer cache: 0 hit(s), 2 miss(es)
Build succeeded in 38.7s
```

Phases of the whole build that took under 10ms are left out of the table.
A failed step is marked `FAILED`. Stages whose files were
[taken from the cache](caching.md#intermediate-stages) show as one line.
With `--log-format json`, the summary is one log entry with a `summary`
field. `--build-summary=false` turns it off.

`--build-summary-file PATH` also writes the summary as JSON, for CI systems
to keep or to compare builds:

```json
{
  "seconds": 38.7,
  "stages": [
    {
      "index": 0,
      "name": "build",
      "seconds": 31.5,
      "steps": [
        {"number": 2, "total": 2, "instruction": "RUN go build -o /app ./cmd/app",
         "cache": "miss", "seconds": 31.2,
         "phases": [{"name": "snapshot", "seconds": 1.9}]}
      ]
    }
  ],
  "phases": [{"name": "push", "seconds": 4.1}],
  "cacheHits": 0,
  "cacheMisses": 2
}
```

## Tracing

kaniko sends OpenTelemetry traces over OTLP when an endpoint is configured
with the standard environment variables. Nothing is sent, and nothing is
set up, without one.

| Variable | Meaning |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Collector base URL, such as `http://otel-collector:4318`. Traces go to `/v1/traces` under it. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | Full URL for traces only; wins over the one above. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` (the default) or `grpc` (port 4317). |
| `OTEL_EXPORTER_OTLP_HEADERS` | Headers such as `authorization=Bearer ...`. |
| `OTEL_EXPORTER_OTLP_INSECURE`, `OTEL_EXPORTER_OTLP_CERTIFICATE` | TLS settings of the exporter. |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | Name the service (default `kaniko`) and add attributes such as the pipeline ID. |
| `OTEL_SDK_DISABLED=true` | Turns tracing off. |
| `TRACEPARENT` | A W3C trace context. The build's trace becomes part of that trace, so a CI pipeline that traces its jobs shows the build under its step. |

A build is one trace:

```text
kaniko build                         (destinations, Dockerfile, context)
├── check push permissions
├── platform linux/amd64
│   ├── fetch extra stages           (base images of COPY --from=<image>)
│   ├── stage 1/2 build
│   │   ├── cache lookup
│   │   ├── unpack base filesystem
│   │   ├── COPY . .
│   │   │   └── snapshot
│   │   └── RUN go build -o /app ./cmd/app
│   │       ├── snapshot
│   │       └── push cache layer
│   └── stage 2/2
│       └── ...
└── push
```

Spans carry the stage, step number, cache status (`kaniko.step.cache`) and
platform as attributes, and failed spans carry the error.

### Example: traces in Jaeger

[`examples/tracing`](https://github.com/suhdev/kaniko/tree/main/examples/tracing)
runs Jaeger and a kaniko build that sends its trace to it:

```shell
cd examples/tracing
docker compose up --abort-on-container-exit kaniko
```

Open <http://localhost:16686>, pick the `kaniko-example` service and open
the trace. Stop Jaeger with `docker compose down`.

In Kubernetes, point the executor at your collector:

```yaml
env:
  - name: OTEL_EXPORTER_OTLP_ENDPOINT
    value: http://otel-collector.observability:4318
```

## Benchmark file and profiling

Two older tools remain for kaniko developers:

- `BENCHMARK_FILE=/path/file.json` writes the time spent in each internal
  category (unpacking, each command, snapshotting, pushing) as JSON, or
  uploads it when the path is a `gs://` URL.
- `STACKLOG_PATH=/path/file.slog` records stack samples with
  [Slow Jam](https://github.com/google/slowjam), for finding where kaniko
  itself spends time; see
  [`examples/pod-build-profile.yaml`](https://github.com/suhdev/kaniko/blob/main/examples/pod-build-profile.yaml).
