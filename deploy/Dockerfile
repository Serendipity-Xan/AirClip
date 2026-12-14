# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS builder

WORKDIR /src

# Cache module downloads
COPY server/go.mod server/go.sum ./
RUN go mod download

# Copy server source and build static binary
COPY server/ ./
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/airclip-server \
    ./cmd/airclip-server

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 airclip \
    && adduser -S -u 10001 -G airclip -h /data -s /sbin/nologin airclip \
    && mkdir -p /data \
    && chown -R airclip:airclip /data

COPY --from=builder /out/airclip-server /usr/local/bin/airclip-server

USER airclip
WORKDIR /data

ENV AIRCLIP_LISTEN=0.0.0.0:18080 \
    AIRCLIP_DATA_DIR=/data \
    AIRCLIP_MAX_OFFLINE_FILE_BYTES=52428800 \
    AIRCLIP_MAX_OFFLINE_TOTAL_BYTES=209715200 \
    AIRCLIP_OFFLINE_TTL=24h

EXPOSE 18080
VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:18080/api/v1/health || exit 1

ENTRYPOINT ["/usr/local/bin/airclip-server"]
