# features: COPY --chmod; COPY --chown; ADD --chown; COPY directory; COPY wildcard
FROM busybox:1.37
COPY --chmod=640 file.txt /chmod.txt
COPY --chown=1000:1000 dir /owned/
ADD --chown=2000:3000 file.txt /added.txt
COPY *.txt /wildcard/
