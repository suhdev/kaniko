# features: COPY --exclude; ADD --exclude
FROM busybox:1.37
COPY --exclude=*.md app /top-level-only/
COPY --exclude=**/*.md app /recursive/
COPY --exclude=docs app /no-docs/
ADD --exclude=*.c app /added/
