FROM alpine:3.22 AS build
RUN echo "building" > /artifact && sleep 1

FROM alpine:3.22
COPY --from=build /artifact /artifact
RUN cat /artifact
