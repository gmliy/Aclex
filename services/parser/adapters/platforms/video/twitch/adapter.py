from adapters.base import BasePlatformAdapter


class TwitchVideoAdapter(BasePlatformAdapter):
    code = 'twitch'
    name = 'Twitch'
    media_type = 'video'
    engine_name = 'yt-dlp'
    version = "1.0.0"
    domains = ['twitch.tv', 'clips.twitch.tv']
    capabilities = {'video_parse': True, 'video_download': True, 'cover': True}
