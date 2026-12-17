FROM scratch
COPY lark-cli /opt/loopforge/bin/lark-cli
USER 65534:65534
ENTRYPOINT ["/opt/loopforge/bin/lark-cli"]
