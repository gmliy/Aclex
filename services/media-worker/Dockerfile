FROM python:3.11.10-slim-bookworm
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10001 aclex \
    && mkdir -p /data/storage && chown -R aclex:aclex /data/storage
WORKDIR /app
COPY services/media-worker/requirements.txt ./
RUN pip install --no-cache-dir -r requirements.txt
COPY services/media-worker/ ./
RUN chown -R aclex:aclex /app
USER aclex
CMD ["python", "-m", "app.main"]
