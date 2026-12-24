# Multi-stage Linux build for recon-engine, recon-ctl, recon-load, and travel-adapter.
# Linux runs TigerBeetle with native io_uring (no macOS ld_classic workaround).

FROM golang:1.26-bookworm AS builder
WORKDIR /build

# 1. Core Ledger Engine module (CGO enabled for tigerbeetle-go)
COPY src/go.mod src/go.sum ./src/
RUN cd src && go mod download
COPY src/ ./src/
RUN cd src && \
    CGO_ENABLED=1 go build -o /out/recon-engine ./cmd/recon-engine && \
    CGO_ENABLED=0 go build -o /out/recon-ctl    ./cmd/recon-ctl && \
    CGO_ENABLED=0 go build -o /out/recon-load   ./cmd/recon-load

# 2. Standalone Travel Domain Adapter module
COPY adapters/travel/go.mod adapters/travel/go.sum ./adapters/travel/
RUN cd adapters/travel && go mod download
COPY adapters/travel/ ./adapters/travel/
RUN cd adapters/travel && CGO_ENABLED=0 go build -o /out/travel-adapter ./cmd/travel-adapter

# --- Runtime image ---
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*
WORKDIR /app

COPY --from=builder /out/recon-engine   /usr/local/bin/recon-engine
COPY --from=builder /out/recon-ctl      /usr/local/bin/recon-ctl
COPY --from=builder /out/recon-load     /usr/local/bin/recon-load
COPY --from=builder /out/travel-adapter /usr/local/bin/travel-adapter
COPY configs/ /app/configs/

EXPOSE 8080 8090
ENTRYPOINT ["/usr/local/bin/recon-engine"]
