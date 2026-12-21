DELETE FROM platforms
WHERE code IN (
    'weibo', 'xiaohongshu', 'pipixia',
    'yy', 'douyu', 'netease_cc', 'longzhu', 'soop',
    'pandatv', 'inke', 'huajiao', 'v6cn', 'jiuxiu'
);

ALTER TABLE live_rooms DROP COLUMN IF EXISTS avatar_url;
