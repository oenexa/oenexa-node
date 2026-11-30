# ─────────────────────────────────────────────────────────────────────────────
# Stage 1 — Build (pinned toolchain, reproducible output)
# ─────────────────────────────────────────────────────────────────────────────
FROM golang:1.26.11-alpine3.21 AS builder

# Version and target architecture injected by Docker Buildx / Make.
ARG VERSION=v1.0.0
ARG TARGETOS=linux
ARG TARGETARCH=amd64

ENV GOWORK=off \
    CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH}

RUN apk add --no-cache git ca-certificates

WORKDIR /src

# Download and cryptographically verify pinned dependencies.
COPY go.mod go.sum ./
RUN go mod download && go mod verify

# Copy source and build reproducible static binaries.
COPY . .
RUN go build \
      -mod=readonly \
      -trimpath \
      -ldflags="-s -w -buildid= -X github.com/oenexa/oenexa/internal/upgrade.version=${VERSION}" \
      -o /out/oenexa-node \
      ./cmd/node

RUN go build \
      -mod=readonly \
      -trimpath \
      -ldflags="-s -w -buildid= -X github.com/oenexa/oenexa/internal/upgrade.version=${VERSION}" \
      -o /out/oenexa-cli \
      ./cmd/oenexa-cli

RUN go build \
      -mod=readonly \
      -trimpath \
      -ldflags="-s -w -buildid=" \
      -o /out/healthcheck \
      ./cmd/healthcheck

# ─────────────────────────────────────────────────────────────────────────────
# Stage 2 — Runtime (scratch + CA certs for TLS)
# ─────────────────────────────────────────────────────────────────────────────
FROM scratch

# Bring in CA certificates for HTTPS.
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

# Bring in the node, CLI, and healthcheck binaries.
COPY --from=builder /out/oenexa-node /oenexa-node
COPY --from=builder /out/oenexa-cli /oenexa-cli
COPY --from=builder /out/healthcheck /healthcheck

# Default config directory.
VOLUME ["/data"]

# P2P port (TCP).
EXPOSE 8765/tcp

# JSON-RPC port.
EXPOSE 8545/tcp

# Prometheus metrics port.
EXPOSE 9090/tcp

USER 65532:65532

ENTRYPOINT ["/oenexa-node"]
CMD ["start", "--config", "/data/config.toml", "--datadir", "/data"]
