#!/usr/bin/env bash
# Restore a PostgreSQL backup created by scripts/backup.sh.
# Usage: bash scripts/restore.sh backups/<timestamp>
#
# Backups taken by current backup.sh use pg_dump --clean --if-exists, so
# they can be restored over an existing database. Older backups without
# --clean only restore cleanly into an empty database.
# This OVERWRITES the current database contents. It does not restore
# media files under storage/ or .env; restore those separately.
# The .env in place must carry the same CREDENTIAL_ENCRYPTION_KEY as when
# the backup was taken, otherwise stored platform credentials stay unreadable.
set -euo pipefail
umask 077

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

BACKUP_DIR="${1:-}"
if [[ -z "$BACKUP_DIR" ]]; then
  echo "Usage: bash scripts/restore.sh backups/<timestamp>" >&2
  echo "Available backups:" >&2
  ls -1 backups 2>/dev/null >&2 || echo "  (none)" >&2
  exit 1
fi
DUMP="${BACKUP_DIR}/postgres.sql.gz"
if [[ ! -f "$DUMP" ]]; then
  echo "[Aclex] Error: ${DUMP} not found." >&2
  exit 1
fi
if ! gzip -t "$DUMP" 2>/dev/null; then
  echo "[Aclex] Error: ${DUMP} is not a valid gzip file; refusing to restore." >&2
  exit 1
fi
if [[ ! -f .env ]]; then
  echo "[Aclex] Error: .env not found. Restore .env first (it must match the backup's encryption key)." >&2
  exit 1
fi

echo "[Aclex] WARNING: this will overwrite the current Aclex database with ${DUMP}."
echo "[Aclex] Media files (storage/) and .env are NOT restored by this script."
echo "[Aclex] Tip: run 'bash scripts/backup.sh' first if the current database still matters."
read -r -p "Type RESTORE to continue, anything else aborts: " CONFIRM || CONFIRM=""
if [[ "$CONFIRM" != "RESTORE" ]]; then
  echo "[Aclex] Aborted; database untouched."
  exit 1
fi

echo "[Aclex] Starting PostgreSQL..."
docker compose up -d --wait postgres

echo "[Aclex] Restoring database from ${DUMP}..."
# Credentials come from the postgres container's own environment, so no
# .env parsing (and no sourcing) is needed here.
gzip -dc "$DUMP" | docker compose exec -T postgres \
  sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"'

echo "[Aclex] Restore complete. Restart the stack to pick up restored data:"
echo "  docker compose up -d"
echo "  bash scripts/health-check.sh"
