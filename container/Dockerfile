# The build context contains only verified Linux release binaries and the license.
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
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
