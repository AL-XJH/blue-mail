# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS build
WORKDIR /src/apps/api
COPY apps/api/go.mod apps/api/go.sum ./
# Keep modules in the layer: registry cache does not persist cache mounts.
RUN go mod download
COPY apps/api ./
ARG TARGETOS
ARG TARGETARCH
# Resolve shared dependencies once and let Go schedule both links in one build.
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/ ./cmd/server ./cmd/backup

FROM debian:trixie-slim
RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \
    --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
    rm -f /etc/apt/apt.conf.d/docker-clean && \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl tzdata
WORKDIR /app
COPY --from=build /out/server /usr/local/bin/blue-mail-api
COPY --from=build /out/backup /usr/local/bin/blue-mail-backup
COPY --chmod=755 deploy/all-in-one/healthcheck.sh /usr/local/bin/blue-mail-healthcheck
EXPOSE 8080 465 587
HEALTHCHECK --interval=10s --timeout=5s --start-period=20s --retries=6 \
  CMD ["/usr/local/bin/blue-mail-healthcheck", "--api-only"]
CMD ["blue-mail-api"]
