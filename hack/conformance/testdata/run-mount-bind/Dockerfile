# features: RUN --mount=type=bind (context, from=stage, from=image, rw); .dockerignore applies
FROM busybox:1.37 AS builder
RUN mkdir /dist && echo built > /dist/artifact
FROM busybox:1.37
WORKDIR /app
RUN --mount=type=bind,source=src,target=/in cat /in/hello.txt > /from-context && ls /in > /listing
RUN --mount=type=bind,from=builder,source=/dist,target=/in cat /in/artifact > /from-stage
RUN --mount=type=bind,from=busybox:1.37,source=/bin/busybox,target=/opt/busybox /opt/busybox true && echo ran > /from-image
RUN --mount=type=bind,source=src,target=/in,rw echo changed > /in/hello.txt && cat /in/hello.txt > /rw-write
RUN --mount=type=bind,target=. ls > /workdir-listing
