# features: multi-stage builds; COPY --from stage; COPY --from image
FROM busybox:1.37 AS builder
RUN mkdir -p /out && echo built > /out/artifact
FROM busybox:1.37
COPY --from=builder /out/artifact /artifact
COPY --from=busybox:1.37 /bin/busybox /copied-busybox
