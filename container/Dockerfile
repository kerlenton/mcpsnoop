# The build context contains only verified Linux release binaries and the license.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
ARG TARGETARCH
LABEL org.opencontainers.image.source="https://github.com/kerlenton/mcpsnoop" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.description="Record, replay and check MCP sessions"
COPY LICENSE /usr/share/licenses/mcpsnoop/LICENSE
COPY --chmod=0755 ${TARGETARCH}/mcpsnoop /usr/local/bin/mcpsnoop
ENV HOME=/tmp
WORKDIR /tmp
USER 65534:65534
ENTRYPOINT ["mcpsnoop"]
CMD ["--help"]
