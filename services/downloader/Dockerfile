FROM python:3.11.10-slim-bookworm
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates nodejs \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10001 aclex \
    && mkdir -p /data/storage && chown -R aclex:aclex /data/storage
WORKDIR /app
COPY services/downloader/requirements.txt ./
RUN pip install --no-cache-dir -r requirements.txt
COPY services/downloader/ ./
RUN chown -R aclex:aclex /app
USER aclex
CMD ["python", "-m", "app.main"]
