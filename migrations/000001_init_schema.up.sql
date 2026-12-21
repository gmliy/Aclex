-- Aclex v1.0.0 Initial PostgreSQL Schema
-- Covers personal self-hosted operation with built-in multi-user, API key, quota, and metering readiness.

CREATE EXTENSION IF NOT EXISTS "pgcrypto";

-- Unified task status enum
DO $$ BEGIN
    CREATE TYPE task_status AS ENUM (
        'pending',
        'queued',
        'running',
        'retrying',
        'completed',
        'failed',
        'cancelled',
        'interrupted'
    );
EXCEPTION
    WHEN duplicate_object THEN null;
END $$;

-- Live room status enum (distinct from recording session status)
DO $$ BEGIN
    CREATE TYPE live_room_status AS ENUM (
        'unknown',
        'offline',
        'live',
        'check_failed'
    );
EXCEPTION
    WHEN duplicate_object THEN null;
END $$;

-- 1. users
CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email VARCHAR(255) NOT NULL UNIQUE,
    username VARCHAR(100) NOT NULL UNIQUE,
    password_hash VARCHAR(255) NOT NULL,
    role VARCHAR(32) NOT NULL DEFAULT 'user', -- admin, user
    membership_tier VARCHAR(32) NOT NULL DEFAULT 'personal', -- personal, pro, enterprise
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    daily_parse_quota INTEGER NOT NULL DEFAULT 1000,
    daily_download_quota INTEGER NOT NULL DEFAULT 500,
    storage_quota_bytes BIGINT NOT NULL DEFAULT 107374182400, -- 100GB default
    used_storage_bytes BIGINT NOT NULL DEFAULT 0,
    last_login_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 2. user_settings
CREATE TABLE IF NOT EXISTS user_settings (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    default_video_quality VARCHAR(64) NOT NULL DEFAULT 'best',
    default_video_format VARCHAR(32) NOT NULL DEFAULT 'mp4',
    default_audio_format VARCHAR(32) NOT NULL DEFAULT 'mp3',
    max_concurrent_downloads INTEGER NOT NULL DEFAULT 3,
    max_concurrent_recordings INTEGER NOT NULL DEFAULT 3,
    auto_download_cover BOOLEAN NOT NULL DEFAULT TRUE,
    auto_download_subtitles BOOLEAN NOT NULL DEFAULT FALSE,
    storage_backend VARCHAR(32) NOT NULL DEFAULT 'local', -- local, s3, r2
    webhook_url TEXT,
    preferences JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 3. api_keys
CREATE TABLE IF NOT EXISTS api_keys (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name VARCHAR(120) NOT NULL,
    key_prefix VARCHAR(16) NOT NULL,
    key_hash VARCHAR(128) NOT NULL UNIQUE,
    scopes TEXT[] NOT NULL DEFAULT ARRAY['read', 'write'],
    rate_limit_per_min INTEGER NOT NULL DEFAULT 60,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    last_used_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_api_keys_user_id ON api_keys(user_id);

-- 4. platforms
CREATE TABLE IF NOT EXISTS platforms (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code VARCHAR(64) NOT NULL UNIQUE, -- youtube, bilibili, douyin, etc.
    name VARCHAR(120) NOT NULL,
    category VARCHAR(32) NOT NULL, -- video, image, live, multi
    engine VARCHAR(32) NOT NULL, -- yt-dlp, gallery-dl, custom
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
    version VARCHAR(64) NOT NULL DEFAULT '1.0.0',
    health_status VARCHAR(32) NOT NULL DEFAULT 'unknown', -- healthy, degraded, unhealthy, unknown
    last_health_check_at TIMESTAMPTZ,
    last_error TEXT,
    domains TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    cookie_account TEXT -- account label detected from the configured cookie, set by health checks
);
CREATE INDEX IF NOT EXISTS idx_platforms_category ON platforms(category);

-- 5. platform_adapters
CREATE TABLE IF NOT EXISTS platform_adapters (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    platform_id UUID NOT NULL REFERENCES platforms(id) ON DELETE CASCADE,
    adapter_key VARCHAR(128) NOT NULL UNIQUE, -- video/youtube, image/pixiv, live/bilibili
    media_type VARCHAR(32) NOT NULL, -- video, image, live
    engine VARCHAR(32) NOT NULL, -- yt-dlp, gallery-dl, streamlink, custom
    version VARCHAR(64) NOT NULL DEFAULT '1.0.0',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    priority INTEGER NOT NULL DEFAULT 100,
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    health_status VARCHAR(32) NOT NULL DEFAULT 'unknown',
    last_checked_at TIMESTAMPTZ,
    last_error TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_platform_adapters_platform_id ON platform_adapters(platform_id);

-- 6. platform_credentials (AES-256-GCM encrypted payload)
CREATE TABLE IF NOT EXISTS platform_credentials (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    platform_id UUID NOT NULL REFERENCES platforms(id) ON DELETE CASCADE,
    label VARCHAR(120) NOT NULL DEFAULT 'default',
    credential_type VARCHAR(32) NOT NULL DEFAULT 'cookie', -- cookie, token, header
    encrypted_payload BYTEA NOT NULL,
    nonce BYTEA NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    expires_at TIMESTAMPTZ,
    last_verified_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, platform_id, label)
);
CREATE INDEX IF NOT EXISTS idx_platform_credentials_platform_id ON platform_credentials(platform_id);

-- 7. parse_tasks
CREATE TABLE IF NOT EXISTS parse_tasks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    batch_id UUID,
    source_url TEXT NOT NULL,
    media_kind VARCHAR(32) NOT NULL DEFAULT 'video', -- video, image, live
    platform_code VARCHAR(64),
    engine VARCHAR(32),
    status task_status NOT NULL DEFAULT 'pending',
    progress SMALLINT NOT NULL DEFAULT 0,
    retry_count INTEGER NOT NULL DEFAULT 0,
    max_retries INTEGER NOT NULL DEFAULT 3,
    worker_id VARCHAR(128),
    error_code VARCHAR(64),
    error_message TEXT,
    result_summary JSONB,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_parse_tasks_user_created ON parse_tasks(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_parse_tasks_status ON parse_tasks(status);
CREATE INDEX IF NOT EXISTS idx_parse_tasks_batch_id ON parse_tasks(batch_id);

-- 8. media_metadata
CREATE TABLE IF NOT EXISTS media_metadata (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    parse_task_id UUID NOT NULL REFERENCES parse_tasks(id) ON DELETE CASCADE,
    platform_code VARCHAR(64) NOT NULL,
    media_kind VARCHAR(32) NOT NULL, -- video, image, gallery, audio
    external_id VARCHAR(255),
    title TEXT,
    author VARCHAR(255),
    author_url TEXT,
    description TEXT,
    thumbnail_url TEXT,
    duration_seconds DOUBLE PRECISION,
    upload_date VARCHAR(32),
    resolution VARCHAR(64),
    video_codec VARCHAR(64),
    audio_codec VARCHAR(64),
    estimated_size_bytes BIGINT,
    item_count INTEGER NOT NULL DEFAULT 1,
    formats JSONB NOT NULL DEFAULT '[]'::jsonb,
    subtitles JSONB NOT NULL DEFAULT '[]'::jsonb,
    items JSONB NOT NULL DEFAULT '[]'::jsonb, -- gallery image items
    raw_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_media_metadata_parse_task_id ON media_metadata(parse_task_id);
CREATE INDEX IF NOT EXISTS idx_media_metadata_platform ON media_metadata(platform_code);

-- 9. download_tasks
CREATE TABLE IF NOT EXISTS download_tasks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    parse_task_id UUID REFERENCES parse_tasks(id) ON DELETE SET NULL,
    batch_id UUID,
    source_url TEXT NOT NULL,
    media_kind VARCHAR(32) NOT NULL DEFAULT 'video', -- video, image, audio
    platform_code VARCHAR(64),
    engine VARCHAR(32) NOT NULL DEFAULT 'yt-dlp',
    title TEXT,
    options JSONB NOT NULL DEFAULT '{}'::jsonb, -- quality, format, audio_only, subtitles, cover, original_image
    status task_status NOT NULL DEFAULT 'pending',
    progress DOUBLE PRECISION NOT NULL DEFAULT 0,
    speed_bytes_per_sec BIGINT NOT NULL DEFAULT 0,
    downloaded_bytes BIGINT NOT NULL DEFAULT 0,
    total_bytes BIGINT NOT NULL DEFAULT 0,
    eta_seconds INTEGER,
    retry_count INTEGER NOT NULL DEFAULT 0,
    max_retries INTEGER NOT NULL DEFAULT 3,
    worker_id VARCHAR(128),
    output_path TEXT,
    integrity_verified BOOLEAN NOT NULL DEFAULT FALSE,
    error_code VARCHAR(64),
    error_message TEXT,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_download_tasks_user_created ON download_tasks(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_download_tasks_status ON download_tasks(status);

-- 10. live_rooms
CREATE TABLE IF NOT EXISTS live_rooms (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    platform_code VARCHAR(64) NOT NULL,
    room_id VARCHAR(255) NOT NULL,
    room_url TEXT NOT NULL,
    streamer_name VARCHAR(255),
    room_title TEXT,
    cover_url TEXT,
    monitor_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    auto_record BOOLEAN NOT NULL DEFAULT FALSE,
    check_interval_seconds INTEGER NOT NULL DEFAULT 60,
    record_rules JSONB NOT NULL DEFAULT '{"quality":"best","format":"ts","segment_seconds":1800,"auto_remux_mp4":true}'::jsonb,
    live_status live_room_status NOT NULL DEFAULT 'unknown',
    last_checked_at TIMESTAMPTZ,
    next_check_at TIMESTAMPTZ,
    last_live_at TIMESTAMPTZ,
    last_error TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, platform_code, room_id)
);
CREATE INDEX IF NOT EXISTS idx_live_rooms_monitor ON live_rooms(monitor_enabled, next_check_at);
CREATE INDEX IF NOT EXISTS idx_live_rooms_status ON live_rooms(live_status);

-- 11. live_monitor_tasks
CREATE TABLE IF NOT EXISTS live_monitor_tasks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    live_room_id UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
    status task_status NOT NULL DEFAULT 'pending',
    detected_live_status live_room_status NOT NULL DEFAULT 'unknown',
    stream_title TEXT,
    viewer_count INTEGER,
    worker_id VARCHAR(128),
    retry_count INTEGER NOT NULL DEFAULT 0,
    error_message TEXT,
    checked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_live_monitor_tasks_room_created ON live_monitor_tasks(live_room_id, created_at DESC);

-- 12. recording_sessions (one live_room can have many historical recording sessions)
CREATE TABLE IF NOT EXISTS recording_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    live_room_id UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
    trigger_mode VARCHAR(32) NOT NULL DEFAULT 'manual', -- manual, auto
    status task_status NOT NULL DEFAULT 'pending',
    stream_title TEXT,
    stream_quality VARCHAR(64) DEFAULT 'best',
    output_format VARCHAR(32) DEFAULT 'mp4',
    segment_seconds INTEGER NOT NULL DEFAULT 1800,
    duration_seconds INTEGER NOT NULL DEFAULT 0,
    file_size_bytes BIGINT NOT NULL DEFAULT 0,
    reconnect_count INTEGER NOT NULL DEFAULT 0,
    retry_count INTEGER NOT NULL DEFAULT 0,
    max_retries INTEGER NOT NULL DEFAULT 5,
    worker_id VARCHAR(128),
    ffmpeg_pid INTEGER,
    temp_dir TEXT,
    final_media_file_id UUID,
    integrity_verified BOOLEAN NOT NULL DEFAULT FALSE,
    error_message TEXT,
    started_at TIMESTAMPTZ,
    ended_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_recording_sessions_room ON recording_sessions(live_room_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_recording_sessions_status ON recording_sessions(status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_recording_sessions_one_active_per_room ON recording_sessions(live_room_id) WHERE status IN ('pending', 'queued', 'running', 'retrying');

-- 13. media_files
CREATE TABLE IF NOT EXISTS media_files (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    media_type VARCHAR(32) NOT NULL, -- video, image, audio, recording, cover
    source_type VARCHAR(32) NOT NULL, -- download, recording, cover, subtitle
    source_task_id UUID,
    platform_code VARCHAR(64),
    source_url TEXT,
    title TEXT NOT NULL,
    file_name VARCHAR(512) NOT NULL,
    storage_backend VARCHAR(32) NOT NULL DEFAULT 'local', -- local, s3, r2
    storage_path TEXT NOT NULL,
    object_key TEXT,
    mime_type VARCHAR(128),
    file_ext VARCHAR(32),
    file_size_bytes BIGINT NOT NULL DEFAULT 0,
    sha256_hash VARCHAR(64),
    width INTEGER,
    height INTEGER,
    duration_seconds DOUBLE PRECISION,
    video_codec VARCHAR(64),
    audio_codec VARCHAR(64),
    cover_path TEXT,
    integrity_status VARCHAR(32) NOT NULL DEFAULT 'verified', -- pending, verified, failed
    upload_status VARCHAR(32) NOT NULL DEFAULT 'local_only', -- local_only, uploading, synced, upload_failed
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_media_files_user_created ON media_files(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_media_files_type ON media_files(media_type);
CREATE INDEX IF NOT EXISTS idx_media_files_sha256 ON media_files(sha256_hash);

-- 14. media_segments
CREATE TABLE IF NOT EXISTS media_segments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    recording_session_id UUID NOT NULL REFERENCES recording_sessions(id) ON DELETE CASCADE,
    segment_index INTEGER NOT NULL,
    file_name VARCHAR(512) NOT NULL,
    storage_path TEXT NOT NULL,
    file_size_bytes BIGINT NOT NULL DEFAULT 0,
    duration_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
    integrity_verified BOOLEAN NOT NULL DEFAULT FALSE,
    merged BOOLEAN NOT NULL DEFAULT FALSE,
    started_at TIMESTAMPTZ,
    ended_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (recording_session_id, segment_index)
);

-- 15. workers
CREATE TABLE IF NOT EXISTS workers (
    id VARCHAR(128) PRIMARY KEY,
    worker_type VARCHAR(64) NOT NULL, -- api, scheduler, parser, downloader, recorder, media-worker
    hostname VARCHAR(255) NOT NULL,
    version VARCHAR(64) NOT NULL DEFAULT '1.0.0',
    status VARCHAR(32) NOT NULL DEFAULT 'online', -- online, busy, degraded, offline
    active_tasks INTEGER NOT NULL DEFAULT 0,
    max_concurrency INTEGER NOT NULL DEFAULT 4,
    cpu_percent DOUBLE PRECISION DEFAULT 0,
    memory_percent DOUBLE PRECISION DEFAULT 0,
    capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
    last_heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_workers_type_status ON workers(worker_type, status);

-- 16. task_events
CREATE TABLE IF NOT EXISTS task_events (
    id BIGSERIAL PRIMARY KEY,
    task_type VARCHAR(32) NOT NULL, -- parse, download, recording, monitor, media
    task_id UUID NOT NULL,
    event_type VARCHAR(64) NOT NULL, -- status_change, progress, retry, error, log
    status task_status,
    message TEXT,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_task_events_task ON task_events(task_type, task_id, created_at DESC);

-- 17. system_logs
CREATE TABLE IF NOT EXISTS system_logs (
    id BIGSERIAL PRIMARY KEY,
    service VARCHAR(64) NOT NULL, -- api, scheduler, parser, downloader, recorder, media-worker, ffmpeg
    level VARCHAR(16) NOT NULL, -- debug, info, warn, error
    task_id UUID,
    platform_code VARCHAR(64),
    message TEXT NOT NULL,
    context JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_system_logs_created ON system_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_system_logs_service_level ON system_logs(service, level);

-- Trigger to auto-update updated_at
CREATE OR REPLACE FUNCTION update_updated_at_column()
RETURNS TRIGGER AS $$
BEGIN
    NEW.updated_at = NOW();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DO $$
DECLARE
    tbl TEXT;
BEGIN
    FOR tbl IN
        SELECT unnest(ARRAY[
            'users', 'user_settings', 'api_keys', 'platforms', 'platform_adapters',
            'platform_credentials', 'parse_tasks', 'media_metadata', 'download_tasks',
            'live_rooms', 'live_monitor_tasks', 'recording_sessions', 'media_files',
            'media_segments', 'workers'
        ])
    LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS trg_%s_updated_at ON %I;', tbl, tbl);
        EXECUTE format('CREATE TRIGGER trg_%s_updated_at BEFORE UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION update_updated_at_column();', tbl, tbl);
    END LOOP;
END $$;
