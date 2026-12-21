FROM golang:1.26.12-alpine3.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps/api/ ./apps/api/
COPY apps/scheduler/ ./apps/scheduler/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aclex-scheduler ./apps/scheduler/cmd/scheduler

FROM alpine:3.25.1
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 aclex && adduser -S -G aclex -u 10001 aclex \
    && mkdir -p /data/storage && chown -R aclex:aclex /data/storage
WORKDIR /app
COPY --from=builder /out/aclex-scheduler /app/aclex-scheduler
USER aclex
ENTRYPOINT ["/app/aclex-scheduler"]
