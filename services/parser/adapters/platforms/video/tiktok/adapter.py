from adapters.base import BasePlatformAdapter


class TikTokVideoAdapter(BasePlatformAdapter):
    code = 'tiktok'
    name = 'TikTok'
    media_type = 'video'
    engine_name = 'yt-dlp'
    version = "1.0.0"
    domains = ['tiktok.com', 'vm.tiktok.com']
    capabilities = {'video_parse': True, 'video_download': True, 'audio_extract': True, 'cover': True}
