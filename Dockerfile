# 多阶段构建：纯 Go SQLite 驱动，无需 cgo
FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY cmd/litepay-db/ ./cmd/litepay-db/
COPY cmd/litepay-cancel-sync/ ./cmd/litepay-cancel-sync/
COPY internal/ ./internal/
COPY ui/ ./ui/
RUN sh ui/check-assets.sh
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/ . ./cmd/litepay-db ./cmd/litepay-cancel-sync

# Export standalone tools for existing host-side maintenance jobs.
FROM scratch AS tools
COPY --from=builder /out/litepay-db /out/litepay-cancel-sync /

FROM alpine:3.22@sha256:4bcff63911fcb4448bd4fdacec207030997caf25e9bea4045fa6c8c44de311d1
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 litepay \
    && adduser -S -D -H -u 10001 -G litepay litepay \
    && mkdir -p /app/data \
    && chown -R litepay:litepay /app \
    && chmod 0700 /app/data
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=builder --chown=litepay:litepay --chmod=0755 /out/ /app/
COPY --chown=litepay:litepay --chmod=0400 config.production.yaml /app/config.yaml
VOLUME ["/app/data"]
EXPOSE 8080
USER 10001:10001
# Docker can inject proxy variables. Probe the gateway on this container's loopback.
HEALTHCHECK --interval=30s --timeout=3s --retries=3 CMD ["wget", "-Y", "off", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/healthz"]
ENTRYPOINT ["/app/litepay"]
CMD ["-config", "/app/config.yaml"]
