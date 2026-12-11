# Context: the repository root. Serves examples/ as bonded.git.
FROM alpine:3
RUN apk add --no-cache git git-daemon
ARG TARGETARCH
COPY bin/linux-${TARGETARCH}/gitserver /usr/local/bin/gitserver
COPY examples /tmp/work/examples
RUN cd /tmp/work && git init -q -b main && git add -A \
 && git -c user.name=demo -c user.email=demo@example.invalid commit -qm demo \
 && git clone -q --bare /tmp/work /srv/git/bonded.git && rm -rf /tmp/work \
 && adduser -D -u 10001 git && chown -R git /srv/git
USER 10001
ENTRYPOINT ["/usr/local/bin/gitserver"]
