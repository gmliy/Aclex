from adapters.base import BasePlatformAdapter


class YouTubeVideoAdapter(BasePlatformAdapter):
    code = 'youtube'
    name = 'YouTube'
    media_type = 'video'
    engine_name = 'yt-dlp'
    version = "1.0.0"
    domains = ['youtube.com', 'youtu.be', 'music.youtube.com']
    capabilities = {'video_parse': True, 'video_download': True, 'audio_extract': True, 'subtitles': True, 'cover': True}
