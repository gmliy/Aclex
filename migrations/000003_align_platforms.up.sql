-- Align existing deployments with the production platform set.
-- Idempotent: safe to run on fresh installs (after 000001/000002) and on
-- databases created before platforms.cookie_account and the twitter seed
-- were added to the initial migrations.

-- The API reads/writes platforms.cookie_account (health-check account label);
-- databases created from the original 000001 do not have the column.
ALTER TABLE platforms ADD COLUMN IF NOT EXISTS cookie_account TEXT;

-- X / Twitter platform, present in production but missing from the seed.
INSERT INTO platforms (code, name, category, engine, enabled, capabilities, version, health_status, domains)
VALUES
    ('twitter', 'X / Twitter', 'multi', 'yt-dlp', TRUE,
     '{"image_parse":true,"video_parse":true,"video_download":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['x.com', 'twitter.com', 't.co'])
ON CONFLICT (code) DO NOTHING;

-- Production display names. Only rename rows still carrying the old seed
-- names, so operator-customised names are left alone.
UPDATE platforms SET name = '抖音' WHERE code = 'douyin' AND name = 'Douyin';
UPDATE platforms SET name = '快手' WHERE code = 'kuaishou' AND name = 'Kuaishou';
