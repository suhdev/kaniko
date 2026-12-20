# features: RUN --mount=type=tmpfs (size=); files written there stay out of the image
FROM busybox:1.37
RUN mkdir /scratch && echo kept > /scratch/kept
RUN --mount=type=tmpfs,target=/scratch,size=1m echo temp > /scratch/temp && ls /scratch > /tmpfs-listing
RUN --mount=type=tmpfs,target=/new/scratch touch /new/scratch/x
