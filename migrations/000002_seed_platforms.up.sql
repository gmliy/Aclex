-- Seed initial supported platform definitions and adapters (idempotent)

INSERT INTO platforms (code, name, category, engine, enabled, capabilities, version, health_status, domains)
VALUES
    ('youtube', 'YouTube', 'multi', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"audio_extract":true,"subtitles":true,"cover":true,"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['youtube.com', 'youtu.be', 'music.youtube.com']),
    ('bilibili', 'Bilibili', 'multi', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"audio_extract":true,"subtitles":true,"cover":true,"live_status":true,"live_record":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['bilibili.com', 'b23.tv', 'live.bilibili.com']),
    ('douyin', '抖音', 'multi', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"cover":true,"live_status":true,"live_record":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['douyin.com', 'v.douyin.com', 'live.douyin.com']),
    ('kuaishou', '快手', 'multi', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"cover":true,"live_status":true,"live_record":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['kuaishou.com', 'live.kuaishou.com']),
    ('tiktok', 'TikTok', 'video', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"audio_extract":true,"cover":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['tiktok.com', 'vm.tiktok.com']),
    ('twitch', 'Twitch', 'multi', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['twitch.tv', 'clips.twitch.tv']),
    ('twitter', 'X / Twitter', 'multi', 'yt-dlp', TRUE,
     '{"image_parse":true,"video_parse":true,"video_download":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['x.com', 'twitter.com', 't.co']),
    ('instagram', 'Instagram', 'image', 'gallery-dl', TRUE,
     '{"image_parse":true,"image_download":true,"gallery":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['instagram.com']),
    ('pinterest', 'Pinterest', 'image', 'gallery-dl', TRUE,
     '{"image_parse":true,"image_download":true,"gallery":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['pinterest.com', 'pin.it']),
    ('pixiv', 'Pixiv', 'image', 'gallery-dl', TRUE,
     '{"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['pixiv.net']),
    ('generic', 'Generic Extractor', 'multi', 'yt-dlp', TRUE,
     '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['*'])
ON CONFLICT (code) DO NOTHING;

INSERT INTO platform_adapters (platform_id, adapter_key, media_type, engine, version, enabled, priority)
SELECT id, 'video/' || code, 'video', 'yt-dlp', '1.0.0', TRUE, 10
FROM platforms WHERE code IN ('youtube', 'bilibili', 'douyin', 'kuaishou', 'tiktok', 'twitch', 'generic')
ON CONFLICT (adapter_key) DO NOTHING;

INSERT INTO platform_adapters (platform_id, adapter_key, media_type, engine, version, enabled, priority)
SELECT id, 'image/' || code, 'image', 'gallery-dl', '1.0.0', TRUE, 10
FROM platforms WHERE code IN ('instagram', 'pinterest', 'pixiv', 'generic')
ON CONFLICT (adapter_key) DO NOTHING;

INSERT INTO platform_adapters (platform_id, adapter_key, media_type, engine, version, enabled, priority)
SELECT id, 'live/' || code, 'live', 'yt-dlp', '1.0.0', TRUE, 10
FROM platforms WHERE code IN ('douyin', 'bilibili', 'kuaishou', 'twitch', 'youtube')
ON CONFLICT (adapter_key) DO NOTHING;
