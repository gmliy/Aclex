#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "[Aclex] Checking prerequisites..."
command -v docker >/dev/null 2>&1 || { echo "Error: docker is required."; exit 1; }
docker compose version >/dev/null 2>&1 || { echo "Error: docker compose plugin is required."; exit 1; }

if [ ! -f .env ]; then
  echo "[Aclex] Generating .env from .env.example with random secrets..."
  cp .env.example .env
  chmod 600 .env
  RAND_HEX() { openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
  JWT_S="$(RAND_HEX)"
  ENC_K="$(RAND_HEX)"
  PG_P="$(RAND_HEX | cut -c1-24)"
  RD_P="$(RAND_HEX | cut -c1-24)"
  INT_T="$(RAND_HEX | cut -c1-32)"
  WH_S="$(RAND_HEX)"
  ADM_P="$(RAND_HEX | cut -c1-20)"
  GRF_P="$(RAND_HEX | cut -c1-20)"

  (
    umask 077
    sed \
      -e "s|change_me_jwt_secret_at_least_32_chars_long|${JWT_S}|g" \
      -e "s|0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef|${ENC_K}|g" \
      -e "s|change_me_postgres_password|${PG_P}|g" \
      -e "s|change_me_redis_password|${RD_P}|g" \
      -e "s|change_me_internal_service_token_32chars|${INT_T}|g" \
      -e "s|^WEBHOOK_SIGNING_SECRET=$|WEBHOOK_SIGNING_SECRET=${WH_S}|g" \
      -e "s|change_me_strong_admin_password|${ADM_P}|g" \
      -e "s|change_me_grafana_password|${GRF_P}|g" \
      .env > .env.tmp
  ) && mv .env.tmp .env && chmod 600 .env
  echo "[Aclex] Created .env with randomized secrets. Review .env before production exposure."
fi

mkdir -p storage/{tmp,videos,images,audio,recordings,covers,subtitles} backups
chmod 644 migrations/*.sql deploy/redis/redis.conf.template 2>/dev/null || true
echo "[Aclex] Ensuring storage directory permissions for container UID 10001..."
if [ "$(id -u)" -eq 0 ]; then
  chown -R 10001:10001 storage
elif command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
  sudo chown -R 10001:10001 storage
else
  chmod -R u+rwX,g+rwX storage
  echo "[Aclex] Notice: could not chown storage to 10001:10001 automatically. Run 'chown -R 10001:10001 storage' (with sudo if needed) if containers report write permission errors."
fi

echo "[Aclex] Pulling prebuilt images (falls back to local build)..."
bash ./scripts/pull-or-build.sh refresh
echo "[Aclex] Installation complete. Run ./scripts/start.sh to launch."
