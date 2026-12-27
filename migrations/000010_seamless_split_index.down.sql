DROP INDEX IF EXISTS idx_recording_sessions_one_active_per_room;
CREATE UNIQUE INDEX IF NOT EXISTS idx_recording_sessions_one_active_per_room
    ON recording_sessions(live_room_id)
    WHERE status IN ('pending', 'queued', 'running', 'retrying');
