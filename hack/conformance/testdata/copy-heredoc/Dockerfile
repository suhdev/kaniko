# features: COPY heredoc; COPY heredoc --chmod --chown; COPY heredoc variable expansion; COPY quoted heredoc; ADD heredoc
FROM busybox:1.37
ENV NAME=world
COPY <<EOT /expanded
hello $NAME
EOT
COPY <<"EOT" /literal
hello $NAME
EOT
COPY --chmod=755 --chown=1234:5678 <<EOT /usr/local/bin/hello
#!/bin/sh
echo hello
EOT
COPY <<one <<two /multi/
first
one
second
two
ADD <<EOT /added
added
EOT
