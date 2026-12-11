# syntax=docker/dockerfile:1
FROM golang:1.22-alpine AS builder

WORKDIR /src

COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

# Verify ALL packages with go vet + go test ./... during image build, then compile static Linux binary
RUN CGO_ENABLED=0 go vet ./... && \
    CGO_ENABLED=0 go test ./... && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/iot-gateway ./cmd/gateway

FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata wget && \
    addgroup -S iot && \
    adduser -S iot -G iot && \
    mkdir -p /app/data /app/public && \
    chown -R iot:iot /app

WORKDIR /app

COPY --from=builder --chown=iot:iot /out/iot-gateway /app/iot-gateway

ENV TZ=Asia/Shanghai \
    HTTP_ADDR=:8090 \
    INGRESS_ADDR=:9100 \
    PUBLIC_DIR=/app/public \
    WAL_DIR=/app/data

USER iot

EXPOSE 8090 9100 9100/udp

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8090/api/v1/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/iot-gateway"]
