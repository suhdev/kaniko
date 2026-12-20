# features: COPY --parents; COPY --parents with /./ pivot
FROM busybox:1.37
COPY --parents src/*/b/*.txt src/c /keep/
COPY --parents ./src/./a/b/one.txt /pivot/
COPY --parents top.txt /top/
