from __future__ import annotations

from typing import Optional

from adapters.base import BasePlatformAdapter
from schemas.models import ParseResult


class TwitterVideoAdapter(BasePlatformAdapter):
    code = "twitter"
    name = "X / Twitter"
    media_type = "video"
    engine_name = "yt-dlp"
    version = "1.0.0"
    domains = ["x.com", "twitter.com", "t.co"]
    capabilities = {
        "video_parse": True,
        "video_download": True,
        "image_parse": True,
        "cookie_recommended": True,
    }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        try:
            return self.ytdlp.parse_video(url, platform_code=self.code, cookie_file=cookie_file)
        except Exception as video_exc:
            # If the tweet contains images instead of video, fall back to gallery-dl automatically.
            try:
                return self.gallerydl.parse_images(url, platform_code=self.code, cookie_file=cookie_file)
            except Exception:
                raise video_exc
