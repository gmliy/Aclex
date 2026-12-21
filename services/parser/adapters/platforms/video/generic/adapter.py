from adapters.base import BasePlatformAdapter


class GenericVideoAdapter(BasePlatformAdapter):
    code = 'generic'
    name = 'Generic Video'
    media_type = 'video'
    engine_name = 'yt-dlp'
    version = "1.0.0"
    domains = ['*']
    capabilities = {'video_parse': True, 'video_download': True}
