# features: RUN --mount=type=cache (id=, sharing=, uid=, mode=); cache contents stay out of the image
FROM busybox:1.37
RUN --mount=type=cache,target=/var/cache/app echo cached > /var/cache/app/file
RUN --mount=type=cache,target=/var/cache/app cat /var/cache/app/file > /from-cache
RUN --mount=type=cache,id=other,target=/var/cache/app,sharing=locked ls /var/cache/app > /other-cache
RUN --mount=type=cache,target=/home/user/.cache,uid=1000,mode=0700 ls -lnd /home/user/.cache | awk '{print $1, $3}' > /cache-owner
