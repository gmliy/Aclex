FROM golang:1.26.12-alpine3.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps/api/ ./apps/api/
COPY apps/recorder/ ./apps/recorder/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aclex-recorder ./apps/recorder/cmd/recorder

FROM alpine:3.25.1
RUN apk add --no-cache ca-certificates tzdata ffmpeg \
    && addgroup -S -g 10001 aclex && adduser -S -G aclex -u 10001 aclex \
    && mkdir -p /data/storage && chown -R aclex:aclex /data/storage
WORKDIR /app
COPY --from=builder /out/aclex-recorder /app/aclex-recorder
USER aclex
ENTRYPOINT ["/app/aclex-recorder"]
