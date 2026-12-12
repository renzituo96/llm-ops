# syntax=docker/dockerfile:1

ARG DOCKER_REGISTRY_PREFIX=""

# Stage 1: Build static zero-dependency Go binary (~8MB)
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

# Stage 2: Ultra-slim runtime image (~16MB total, 0 GPU VRAM footprint)
FROM ${DOCKER_REGISTRY_PREFIX}alpine:3.20

ARG ALPINE_MIRROR=""
RUN if [ -n "${ALPINE_MIRROR}" ]; then \
      sed -i "s|dl-cdn.alpinelinux.org|${ALPINE_MIRROR}|g" /etc/apk/repositories; \
    fi && \
    apk add --no-cache ca-certificates tzdata iproute2-ss util-linux-misc

WORKDIR /app
COPY --from=builder /out/llm-guard /usr/local/bin/llm-guard

EXPOSE 9108

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- "http://127.0.0.1:${LLM_GUARD_PORT:-9108}/healthz" >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/usr/local/bin/llm-guard"]
CMD ["serve", "-config", "/etc/llm-ops/config.yaml"]
