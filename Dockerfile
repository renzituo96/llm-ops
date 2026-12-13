# syntax=docker/dockerfile:1

ARG DOCKER_REGISTRY_PREFIX=""

# Stage 1: Build static zero-dependency Go binary (~6MB)
FROM ${DOCKER_REGISTRY_PREFIX}golang:1.22-alpine AS builder

ARG VERSION=dev
WORKDIR /src

COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/llm-guard \
    ./cmd/llm-guard

# Stage 2: Minimal glibc runtime (full compatibility with host nvidia-smi & rocm-smi, 0 GPU VRAM)
FROM ${DOCKER_REGISTRY_PREFIX}debian:bookworm-slim

ARG DEBIAN_MIRROR=""
RUN if [ -n "${DEBIAN_MIRROR}" ]; then \
      sed -i "s|deb.debian.org|${DEBIAN_MIRROR}|g; s|security.debian.org|${DEBIAN_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
      sed -i "s|deb.debian.org|${DEBIAN_MIRROR}|g; s|security.debian.org|${DEBIAN_MIRROR}|g" /etc/apt/sources.list 2>/dev/null || true; \
    fi && \
    apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates tzdata iproute2 util-linux curl && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY --from=builder /out/llm-guard /usr/local/bin/llm-guard

EXPOSE 9108

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD curl -fsS "http://127.0.0.1:${LLM_GUARD_PORT:-9108}/healthz" >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/llm-guard"]
CMD ["serve", "-config", "/etc/llm-ops/config.yaml"]
