# The build stage runs natively and records where it ran; the final stage
# runs under QEMU for a foreign platform and records its own architecture.
FROM --platform=$BUILDPLATFORM busybox:1.37-musl AS build
ARG TARGETPLATFORM
ARG BUILDPLATFORM
RUN echo "build=$BUILDPLATFORM target=$TARGETPLATFORM" > /info && echo "build-uname=$(uname -m)" >> /info

FROM alpine:3.21
ARG TARGETARCH
COPY --from=build /info /info
RUN echo "uname=$(uname -m)" >> /info && echo "targetarch=$TARGETARCH" >> /info
LABEL org.opencontainers.image.title=kaniko-multi-platform-test
