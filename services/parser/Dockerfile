FROM python:3.11.10-slim-bookworm
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg curl ca-certificates nodejs \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10001 aclex \
    && mkdir -p /data/storage && chown -R aclex:aclex /data/storage
# yt-dlp needs a JS runtime + EJS challenge solver for YouTube signature/n
# challenges; without it some videos return only storyboard formats.
# Node 18 from bookworm is too old for yt-dlp, so install pinned Deno.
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
RUN chown -R aclex:aclex /app
USER aclex
EXPOSE 8090
HEALTHCHECK --interval=20s --timeout=5s --retries=5 CMD curl -fsS http://127.0.0.1:8090/health || exit 1
CMD ["python", "/app/entrypoint.py"]
