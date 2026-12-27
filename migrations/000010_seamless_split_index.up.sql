-- Allow background finalizing chunks (ended_at IS NOT NULL) to coexist with
-- an active capturing recording session (ended_at IS NULL) for seamless rolling splits.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_indexes
        WHERE schemaname = current_schema()
          AND indexname = 'idx_recording_sessions_one_active_per_room'
          AND indexdef NOT LIKE '%ended_at IS NULL%'
    ) THEN
        DROP INDEX idx_recording_sessions_one_active_per_room;
    END IF;
    CREATE UNIQUE INDEX IF NOT EXISTS idx_recording_sessions_one_active_per_room
        ON recording_sessions(live_room_id)
        WHERE status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL;
END $$;
