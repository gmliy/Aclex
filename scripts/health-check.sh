#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ -f .env ]; then
  # Parse .env as data only; never source it (values may contain $(...)).
  # shellcheck disable=SC1091
  source "${ROOT_DIR}/scripts/lib-env.sh"
  load_env_file "${ROOT_DIR}/.env"
fi

API_PORT="${API_PORT:-8080}"
WEB_PORT="${WEB_PORT:-3000}"
API_URL="${API_URL:-http://127.0.0.1:${API_PORT}}"
WEB_URL="${WEB_URL:-http://127.0.0.1:${WEB_PORT}}"

echo "[Aclex] Checking API health (${API_URL}/api/v1/system/health)..."
curl -fsS "${API_URL}/api/v1/system/health" | head -c 300
echo ""

echo "[Aclex] Checking Web console (${WEB_URL})..."
curl -fsSI "${WEB_URL}" | head -n 1

if command -v docker >/dev/null 2>&1; then
  echo "[Aclex] Container status:"
  docker compose ps
fi
