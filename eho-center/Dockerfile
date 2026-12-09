# syntax=docker/dockerfile:1

FROM golang:1.27 AS builder

ARG VERSION=dev

# SQLCipher is compiled from the vendored C amalgamation and needs a C toolchain.
RUN apt-get update \
    && apt-get install -y --no-install-recommends gcc libc6-dev ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# Static linking keeps the runtime image independent of glibc. The frontend and
# ministry certificates are embedded into the binary with go:embed.
RUN CGO_ENABLED=1 go build -buildvcs=false -trimpath -tags netgo,osusergo \
    -ldflags "-s -w -linkmode external -extldflags '-static' -X main.version=${VERSION}" \
    -o /out/eho-center .

FROM alpine:3.25

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 10001 -S app \
    && adduser -u 10001 -S -G app -H -h /app app \
    && mkdir -p /app/db \
    && chown -R app:app /app

WORKDIR /app
COPY --from=builder --chown=app:app /out/eho-center /app/eho-center

USER app

# UploadFile создаёт временные файлы через os.CreateTemp("") → TMPDIR=/tmp.
ENV LISTEN_ADDR=0.0.0.0:3000 \
    DB_PATH=/app/db/eho.db \
    TMPDIR=/tmp \
    TZ=UTC

EXPOSE 3000
VOLUME ["/app/db"]
STOPSIGNAL SIGTERM

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:3000/healthz" || exit 1

ENTRYPOINT ["/app/eho-center"]
