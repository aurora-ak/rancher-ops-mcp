# Build stage
FROM golang:1.26.0-alpine AS builder

WORKDIR /build

RUN apk add --no-cache bash make

ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_DATE=unknown

# Copy go mod files first for better caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Reuse the shared build contract instead of duplicating ldflags in Docker.
RUN make build BUILD_DATE="${BUILD_DATE}" VERSION="${VERSION}" COMMIT="${GIT_COMMIT}"

# Final stage
FROM cgr.dev/chainguard/wolfi-base:latest AS runtime

# Create non-root user and writable audit directory.
RUN adduser -D -s /bin/sh rancher \
    && mkdir -p /app/logs \
    && chown -R rancher /app

WORKDIR /app

USER rancher

# Keep published ports reachable from outside the container.
ENV RANCHER_MCP_LISTEN=0.0.0.0

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/rancher-ops-mcp"]

# Release image
FROM runtime AS goreleaser-release

# This target expects a prebuilt rancher-ops-mcp binary in the Docker context.
COPY rancher-ops-mcp /usr/local/bin/rancher-ops-mcp

# Local image
FROM runtime AS local

# This target is the supported direct docker build path from the repository root.
COPY --from=builder /build/bin/rancher-ops-mcp /usr/local/bin/rancher-ops-mcp

# Dev image
FROM local AS dev
