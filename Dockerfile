# Aclex Unified All-in-One Multi-Arch Image (ghcr.io/gmliy/aclex)
# Serves api (+ embedded scheduler + static Web UI), parser (+ embedded media-worker),
# and recorder from a single shared image across 5 Compose containers.

FROM node:20.18.0-alpine3.20 AS web-builder
WORKDIR /web
COPY apps/web/package.json apps/web/package-lock.json* ./
RUN npm ci || npm install --no-audit --no-fund
COPY apps/web/ ./
RUN apk add --no-cache python3 py3-pillow \
 && python3 scripts/generate-icons.py
ARG NEXT_PUBLIC_API_URL=""
ENV NEXT_PUBLIC_API_URL=${NEXT_PUBLIC_API_URL}
RUN npm run build

FROM golang:1.26.12-alpine3.25 AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps/api/ ./apps/api/
COPY apps/recorder/ ./apps/recorder/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aclex-api ./apps/api/cmd/api \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aclex-recorder ./apps/recorder/cmd/recorder

FROM python:3.11.10-slim-bookworm
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    WEB_STATIC_DIR=/app/web
RUN apt-get update && apt-get install -y --no-install-recommends \
      ffmpeg curl ca-certificates tzdata fonts-dejavu-core \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10001 aclex \
    && mkdir -p /data/storage /app/web && chown -R aclex:aclex /data/storage /app

# yt-dlp needs a JS runtime + EJS challenge solver for YouTube signature/n
# challenges; install pinned Deno (multi-arch amd64/arm64).
ARG DENO_VERSION=2.9.9
ARG TARGETARCH
RUN case "${TARGETARCH:-amd64}" in \
      amd64) DENO_ARCH=x86_64-unknown-linux-gnu ;; \
      arm64) DENO_ARCH=aarch64-unknown-linux-gnu ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/denoland/deno/releases/download/v${DENO_VERSION}/deno-${DENO_ARCH}.zip" -o /tmp/deno.zip \
    && python3 -c "import zipfile; zipfile.ZipFile('/tmp/deno.zip').extractall('/usr/local/bin')" \
    && chmod +x /usr/local/bin/deno && rm /tmp/deno.zip && deno --version

WORKDIR /app
COPY services/parser/requirements.txt ./
RUN pip install --no-cache-dir -r requirements.txt
COPY services/parser/ ./
COPY services/media-worker/ ./media_worker_svc/

# Fast-changing application binaries and static Web UI as final layers
COPY --from=go-builder /out/aclex-api /usr/local/bin/aclex-api
COPY --from=go-builder /out/aclex-recorder /usr/local/bin/aclex-recorder
COPY --from=web-builder --chown=aclex:aclex /web/out /app/web

RUN chown -R aclex:aclex /app
USER aclex
EXPOSE 8080 8090
HEALTHCHECK --interval=20s --timeout=5s --retries=5 CMD curl -fsS http://127.0.0.1:8090/health || exit 1
CMD ["python", "/app/entrypoint.py"]
