#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

# 1) Back up the database before changing anything. If the backup fails
#    (e.g. the stack is stopped), abort instead of updating blind.
#    Set ACLEX_SKIP_BACKUP=1 only if you already have a fresh backup.
if [[ "${ACLEX_SKIP_BACKUP:-}" == "1" ]]; then
  echo "[Aclex] WARNING: ACLEX_SKIP_BACKUP=1, skipping pre-update backup."
else
  echo "[Aclex] Backing up database before update..."
  if ! bash ./scripts/backup.sh; then
    echo "[Aclex] Error: pre-update backup failed; update aborted." >&2
    echo "[Aclex] Start the stack first (docker compose up -d), or set ACLEX_SKIP_BACKUP=1 if you already have a backup." >&2
    exit 1
  fi
fi

echo "[Aclex] Rebuilding and rolling out updated containers..."
chmod 644 migrations/*.sql deploy/redis/redis.conf.template 2>/dev/null || true
docker compose pull postgres redis

# 2) Apply every migration in order. All migrations are idempotent
#    (IF NOT EXISTS / ON CONFLICT DO NOTHING), so re-running the full set
#    on an existing database is safe and new migrations actually reach
#    long-lived deployments instead of only fresh installs.
docker compose up -d --wait postgres
for migration in migrations/*.up.sql; do
  echo "[Aclex] Applying migration ${migration}..."
  docker compose exec -T postgres \
    sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
    < "$migration"
done

ACLEX_BUILD_ARGS="--no-cache" bash ./scripts/pull-or-build.sh refresh
docker compose up -d --wait --remove-orphans
./scripts/health-check.sh
