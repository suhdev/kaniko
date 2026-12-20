# features: file capabilities (setcap); setuid and setgid bits; FIFOs; device nodes
# File capabilities, setuid bits, FIFOs and device nodes must survive a
# snapshot and the extraction of that snapshot in a later stage.
FROM debian:12.12 AS special
# The apt and dpkg logs and the ldconfig cache hold timestamps, which differ
# between any two builds, so they are removed.
RUN apt-get update \
 && apt-get install -y --no-install-recommends libcap2-bin \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /var/log/apt/*.log /var/log/dpkg.log /var/cache/ldconfig/aux-cache
RUN cp /bin/ls /usr/local/bin/capls && setcap cap_net_raw+ep /usr/local/bin/capls \
 && cp /bin/ls /usr/local/bin/suidls && chmod 4755 /usr/local/bin/suidls \
 && mkdir /shared && chmod 2775 /shared \
 && mkfifo /fifo && mknod /devnull c 1 3

FROM special
RUN getcap /usr/local/bin/capls | grep cap_net_raw \
 && test -u /usr/local/bin/suidls \
 && test -g /shared \
 && test -p /fifo \
 && test -c /devnull \
 && echo ok > /checked
