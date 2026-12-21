FROM golang:1.26.12-alpine3.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps/api/ ./apps/api/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aclex-api ./apps/api/cmd/api

FROM alpine:3.25.0
RUN apk add --no-cache ca-certificates tzdata wget \
    && addgroup -S -g 10001 aclex && adduser -S -G aclex -u 10001 aclex \
    && mkdir -p /data/storage && chown -R aclex:aclex /data/storage
WORKDIR /app
COPY --from=builder /out/aclex-api /app/aclex-api
USER aclex
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --retries=5 CMD wget -qO- http://127.0.0.1:8080/api/v1/system/health || exit 1
ENTRYPOINT ["/app/aclex-api"]
