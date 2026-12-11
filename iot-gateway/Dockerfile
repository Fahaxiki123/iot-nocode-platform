# syntax=docker/dockerfile:1
FROM golang:1.22-alpine AS builder

WORKDIR /src

COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

# Run V1.2 Appendix protocol & receipt state machine unit tests during image build, then compile static binary
RUN CGO_ENABLED=0 go test ./internal/protocol ./internal/receipt ./internal/api && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/iot-gateway ./cmd/gateway

FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata wget && \
    mkdir -p /app/data /app/public

WORKDIR /app

COPY --from=builder /out/iot-gateway /app/iot-gateway

ENV TZ=Asia/Shanghai \
    HTTP_ADDR=:8090 \
    INGRESS_ADDR=:9100 \
    PUBLIC_DIR=/app/public \
    WAL_DIR=/app/data

EXPOSE 8090 9100 9100/udp

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8090/api/v1/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/iot-gateway"]
