FROM golang:1.27 AS builder

RUN apt-get update && apt-get install -y gcc libc6-dev

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .

RUN CGO_ENABLED=1 go build -ldflags '-linkmode external -extldflags "-static"' -o /myapp .

FROM alpine:latest
RUN apk --no-cache add ca-certificates

WORKDIR /app
RUN mkdir -p /app/db
COPY --from=builder /myapp /app/myapp
COPY --from=builder /app/ministry_certs.pem /app/ministry_certs.pem

ENTRYPOINT ["/app/myapp"]
