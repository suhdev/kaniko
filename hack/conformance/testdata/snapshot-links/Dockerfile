# features: writes through symlinked directories; dangling and looping symlinks; hardlinks across layers; deletes under renamed directories; file/directory type changes; rewrites with pinned mtimes
# Symlink, hardlink, rename and whiteout cases that used to produce layers
# different from Docker's. The second stage extracts the first stage's
# layers again and checks the result.
FROM debian:12.12 AS links
# Writing through a symlinked directory, then replacing the symlink.
RUN mkdir -p /data/real && ln -s real /data/link && echo a > /data/link/through-link
RUN rm /data/link && mkdir /data/link && echo b > /data/link/f
# Dangling symlinks and symlink loops must not drop the rest of the layer.
RUN ln -s /nonexistent /dangling && ln -s loop1 /loop2 && ln -s loop2 /loop1 && echo after > /after-loop
# Hardlinks within a layer, and a new link to a file from an earlier layer.
RUN echo x > /hl-a && ln /hl-a /hl-b
RUN ln /hl-a /hl-c
# Deletions under renamed directories, and a directory recreated empty.
RUN mkdir -p /ren/a/b && echo 1 > /ren/a/b/f && echo 2 > /ren/a/g
RUN mv /ren/a /ren/c && rm /ren/c/g
RUN rm -rf /ren && mkdir /ren && echo new > /ren/only
# A file replaced by a directory and a directory replaced by a file.
RUN echo f > /swap1 && mkdir -p /swap2/sub
RUN rm /swap1 && mkdir /swap1 && rm -rf /swap2 && echo f > /swap2
# Contents rewritten with the original mtime, as cp -p and tar do.
RUN echo old > /pinned && touch -d @1000000000 /pinned
RUN echo new > /pinned && touch -d @1000000000 /pinned

FROM links
RUN test "$(cat /data/real/through-link)" = a \
 && test ! -L /data/link && test "$(cat /data/link/f)" = b && test ! -e /data/real/f \
 && test -L /dangling && test -L /loop1 && test -f /after-loop \
 && test "$(cat /hl-b)" = x && test "$(cat /hl-c)" = x \
 && test "$(ls /ren)" = only \
 && test -d /swap1 && test -f /swap2 \
 && test "$(cat /pinned)" = new \
 && echo ok > /checked
