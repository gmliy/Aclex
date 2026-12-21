-- Rollback initial seeded platform adapters and platform definitions

DELETE FROM platform_adapters
WHERE adapter_key IN (
    'video/youtube', 'video/bilibili', 'video/douyin', 'video/kuaishou', 'video/tiktok', 'video/twitch', 'video/generic',
    'image/instagram', 'image/pinterest', 'image/pixiv', 'image/generic',
    'live/douyin', 'live/bilibili', 'live/kuaishou', 'live/twitch', 'live/youtube'
);

DELETE FROM platforms
WHERE code IN (
    'youtube', 'bilibili', 'douyin', 'kuaishou', 'tiktok',
    'twitch', 'twitter', 'instagram', 'pinterest', 'pixiv', 'generic'
);
