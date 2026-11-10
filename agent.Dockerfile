# Minimal runtime agent image. Build the binary first:
#   CGO_ENABLED=0 GOWORK=off go build -trimpath -tags=unembed,agent \
#     -ldflags "-s -w -X main.version=$VERSION" -o nginx-ui-agent ./cmd/agent
#
# The agent must share the nginx file and process namespace. In a container
# deployment mount the nginx configuration/log/certificate directories and use
# a shared PID namespace (for example `pid: host` for a sidecar).
FROM scratch

COPY nginx-ui-agent /nginx-ui-agent
COPY agent.example.ini /etc/nginx-ui-agent/agent.ini

EXPOSE 9001
ENTRYPOINT ["/nginx-ui-agent", "--config", "/etc/nginx-ui-agent/agent.ini"]
