#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f .env ]; then
  echo "Error: .env not found. Run ./scripts/install.sh first."
  exit 1
fi

mkdir -p storage/{tmp,videos,images,audio,recordings,covers,subtitles}
chmod 644 migrations/*.sql deploy/redis/redis.conf.template 2>/dev/null || true
if [ "$(id -u)" -eq 0 ]; then
  chown -R 10001:10001 storage
elif command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
  sudo chown -R 10001:10001 storage
fi

bash ./scripts/pull-or-build.sh ensure
docker compose up -d --remove-orphans
echo "[Aclex] Services started. Checking health..."
sleep 5
./scripts/health-check.sh || true
