# features: RUN heredoc; RUN heredoc with shebang; RUN heredoc fed to a command; RUN several heredocs; RUN <<- tab stripping
FROM busybox:1.37
ENV GREETING=hello
RUN <<EOT
echo "$GREETING from heredoc" > /plain
echo second line >> /plain
EOT
RUN <<EOT
#!/bin/sh -e
echo "shebang $(basename $0)" > /shebang
EOT
RUN cat > /fed <<EOT
fed $GREETING
EOT
RUN cat > /first <<ONE && cat > /second <<TWO
first
ONE
second
TWO
RUN <<-EOT
	echo tabs > /tabs
	EOT
