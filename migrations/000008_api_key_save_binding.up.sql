-- Per-key Shortcuts save binding + parse-only scope support.
-- save_to: '' = follow the owner's global Shortcuts auto-save setting,
-- 'none' = phone only, otherwise local/openlist/r2/s3/default.
-- save_dir: bound OpenList directory or object-storage prefix ('' = default).
-- Idempotent: safe on both fresh installs and existing databases.

ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS save_to TEXT NOT NULL DEFAULT '';
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS save_dir TEXT NOT NULL DEFAULT '';
