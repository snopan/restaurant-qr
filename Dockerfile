# The relay, for Coolify (or any Docker host). Secrets come from the
# QR_POS_SECRET and QR_TABLE_KEY environment variables; see deploy/coolify.md.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /relay ./cmd/relay

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -H relay
COPY --from=build /relay /usr/local/bin/relay
COPY deploy/relay.docker.json /etc/relay/relay.json
USER relay
# 7443: the POS's WebSocket (publish on the host's tailnet IP only).
# 8090: the customers' API (behind Coolify's proxy).
EXPOSE 7443 8090
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:7443/healthz || exit 1
ENTRYPOINT ["relay", "-config", "/etc/relay/relay.json"]
