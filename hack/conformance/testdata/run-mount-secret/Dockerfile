# features: RUN --mount=type=secret (file, env=, target=, mode=, uid=); --secret
FROM busybox:1.37
RUN --mount=type=secret,id=token wc -c < /run/secrets/token > /token-length
RUN --mount=type=secret,id=token,env=TOKEN,required=true test -n "$TOKEN" && echo ok > /env-ok
RUN --mount=type=secret,id=token,target=/etc/app/token,mode=0444,uid=1 ls -ln /etc/app/token | awk '{print $1, $3}' > /token-mode
RUN --mount=type=secret,id=absent cat /run/secrets/absent 2>/dev/null || echo absent > /absent
