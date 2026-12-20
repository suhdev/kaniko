# features: COPY --link; ADD --link
FROM busybox:1.37
RUN mkdir -p /target && ln -s /target /link
COPY --link file.txt /linked/
ADD --link file.txt /added-linked/
COPY --link --chmod=600 file.txt /link-chmod.txt
