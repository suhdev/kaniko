# features: RUN --network=none; RUN --security=sandbox
FROM busybox:1.37
RUN --network=none tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' ' > /interfaces-none
RUN --security=sandbox true
