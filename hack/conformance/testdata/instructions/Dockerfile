# features: ENV; ARG; LABEL; WORKDIR; USER; EXPOSE; VOLUME; CMD; ENTRYPOINT; SHELL; HEALTHCHECK; STOPSIGNAL; ONBUILD; RUN exec form
FROM busybox:1.37
ARG VERSION=1.0
ENV APP_VERSION=${VERSION} PATH=/app/bin:$PATH
LABEL org.example.version=${VERSION} org.example.name="conformance"
WORKDIR /app/sub
RUN ["/bin/sh", "-c", "echo exec-form > /app/exec"]
RUN echo "$APP_VERSION" > version
SHELL ["/bin/sh", "-ec"]
RUN echo shell > /app/shell
EXPOSE 8080/tcp 53/udp
VOLUME /data
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=3s CMD true
ONBUILD RUN echo triggered
USER 1000:1000
ENTRYPOINT ["/bin/sh", "-c"]
CMD ["echo hi"]
