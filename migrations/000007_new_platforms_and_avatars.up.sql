-- Add live_rooms.avatar_url and register new parse & live platforms.
-- Idempotent: safe on both fresh installs and existing databases.

ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS avatar_url TEXT;

INSERT INTO platforms (code, name, category, engine, enabled, capabilities, version, health_status, domains)
VALUES
    -- New video/image/live-photo parse platforms
    ('weibo', '微博', 'multi', 'weibo-native', TRUE,
     '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cover":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['weibo.com', 'm.weibo.cn', 'weibo.cn', 'video.weibo.com']),
    ('xiaohongshu', '小红书', 'multi', 'xiaohongshu-native', TRUE,
     '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cover":true,"cookie_recommended":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['xiaohongshu.com', 'xhslink.com']),
    ('pipixia', '皮皮虾', 'multi', 'pipixia-native', TRUE,
     '{"video_parse":true,"video_download":true,"image_parse":true,"image_download":true,"gallery":true,"original_image":true,"cover":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['pipix.com', 'h5.pipix.com', 'share.pipix.com']),

    -- New live recording platforms
    ('yy', 'YY直播', 'live', 'yy-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['yy.com', 'wap.yy.com']),
    ('douyu', '斗鱼', 'live', 'douyu-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['douyu.com', 'm.douyu.com', 'yuba.douyu.com']),
    ('netease_cc', '网易CC', 'live', 'netease-cc-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['cc.163.com']),
    ('longzhu', '龙珠', 'live', 'longzhu-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['longzhu.com', 'star.longzhu.com', 'y.longzhu.com', 'm.longzhu.com']),
    ('soop', 'SOOP', 'live', 'soop-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['sooplive.co.kr', 'sooplive.com', 'afreecatv.com']),
    ('pandatv', 'PandaTV', 'live', 'pandatv-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['pandalive.co.kr']),
    ('inke', '映客', 'live', 'inke-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['inke.cn', 'mlive.inke.cn']),
    ('huajiao', '花椒', 'live', 'huajiao-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['huajiao.com', 'h.huajiao.com']),
    ('v6cn', '六间房', 'live', 'v6cn-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['6.cn', 'v.6.cn', 'm.6.cn']),
    ('jiuxiu', '九秀', 'live', 'jiuxiu-native', TRUE,
     '{"live_status":true,"live_record":true}'::jsonb,
     '1.0.0', 'healthy', ARRAY['9xiu.com', 'm.9xiu.com'])
ON CONFLICT (code) DO UPDATE SET
    name = EXCLUDED.name,
    category = EXCLUDED.category,
    engine = EXCLUDED.engine,
    capabilities = EXCLUDED.capabilities,
    domains = EXCLUDED.domains;
