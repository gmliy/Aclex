#!/usr/bin/env bash
set -euo pipefail
umask 077

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f .env ]; then
  echo "[Aclex] Error: .env file not found in ${ROOT_DIR}. Run ./scripts/install.sh first." >&2
  exit 1
fi

# Parse .env as data only; never source it (values may contain $(...)).
# shellcheck disable=SC1091
source "${ROOT_DIR}/scripts/lib-env.sh"
load_env_file "${ROOT_DIR}/.env"
TS="$(date +%Y%m%d_%H%M%S)"
OUT_DIR="backups/${TS}"
mkdir -p "$OUT_DIR"

echo "[Aclex] Dumping PostgreSQL database..."
TMP_DUMP="${OUT_DIR}/postgres.sql.gz.tmp"
if ! docker compose exec -T postgres pg_dump --clean --if-exists -U "${POSTGRES_USER:-aclex}" "${POSTGRES_DB:-aclex}" | gzip > "$TMP_DUMP"; then
  rm -f "$TMP_DUMP"
  echo "[Aclex] Error: PostgreSQL backup failed." >&2
  exit 1
fi
mv "$TMP_DUMP" "${OUT_DIR}/postgres.sql.gz"
if [ -f configs/aclex.yaml ]; then
  cp configs/aclex.yaml "${OUT_DIR}/aclex.yaml"
fi
echo "[Aclex] Backup written to ${OUT_DIR}/postgres.sql.gz"
echo "[Aclex] WARNING: Securely back up .env (especially CREDENTIAL_ENCRYPTION_KEY) alongside this database dump; encrypted credentials cannot be restored without it."
echo "[Aclex] NOTE: Media files under storage/ are NOT included in this backup; copy them separately if you need them."
echo "[Aclex] Restore with: bash scripts/restore.sh ${OUT_DIR}"

# Opt-in retention only: set BACKUP_RETENTION_DAYS=N in .env to prune
# backup directories older than N days. Default (unset/0) keeps everything;
# backups are never deleted automatically without this explicit setting.
RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-0}"
if [[ "$RETENTION_DAYS" =~ ^[0-9]+$ ]] && [[ "$RETENTION_DAYS" -gt 0 ]]; then
  echo "[Aclex] Pruning backups older than ${RETENTION_DAYS} days (BACKUP_RETENTION_DAYS)..."
  find backups -mindepth 1 -maxdepth 1 -type d -mtime "+${RETENTION_DAYS}" -print -exec rm -rf {} +
fi
