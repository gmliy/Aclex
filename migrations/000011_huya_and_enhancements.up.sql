-- Aclex v0.4.0: add Huya live platform seed and live_monitor_tasks retention index.
-- Idempotent so both fresh installs and upgrades succeed cleanly.

INSERT INTO platforms (code, name, category, engine, enabled, capabilities, version, health_status, domains)
VALUES
    ('huya', '虎牙', 'live', 'huya-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['huya.com', 'www.huya.com', 'm.huya.com'])
ON CONFLICT (code) DO NOTHING;

CREATE INDEX IF NOT EXISTS idx_live_monitor_tasks_checked_at
    ON live_monitor_tasks(checked_at);
