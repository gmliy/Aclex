from __future__ import annotations

from abc import ABC
from typing import Dict, List, Optional
from urllib.parse import urlparse

from engines.gallerydl.engine import GalleryDlEngine
from engines.ytdlp.engine import YtDlpEngine
from schemas.models import LiveStreamInfo, ParseResult


class BasePlatformAdapter(ABC):
    """Base contract for every modular platform adapter (video, image, or live)."""

    code: str = "generic"
    name: str = "Generic"
    media_type: str = "video"  # video, image, live
    engine_name: str = "yt-dlp"
    version: str = "1.0.0"
    domains: List[str] = []
    capabilities: Dict[str, bool] = {}

    def __init__(self, ytdlp: YtDlpEngine, gallerydl: GalleryDlEngine) -> None:
        self.ytdlp = ytdlp
        self.gallerydl = gallerydl

    def matches(self, url: str) -> bool:
        if not self.domains or "*" in self.domains:
            return False
        try:
            host = (urlparse(url).hostname or "").rstrip(".").lower()
        except ValueError:
            return False
        if not host:
            return False
        return any(host == d.rstrip(".").lower() or host.endswith("." + d.rstrip(".").lower()) for d in self.domains)

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        if self.media_type == "image":
            return self.gallerydl.parse_images(url, platform_code=self.code, cookie_file=cookie_file)
        return self.ytdlp.parse_video(url, platform_code=self.code, cookie_file=cookie_file)

    # Adapters that rotate through a multi-account cookie pool set this to
    # True and accept the cookie_files keyword; others keep the single-cookie
    # contract and the caller transparently falls back to the newest cookie.
    cookie_pool: bool = False

    def check_live(
        self,
        room_url: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
        need_stream: bool = True,
        cookie_files: Optional[List[str]] = None,
    ) -> LiveStreamInfo:
        if cookie_file is None and cookie_files:
            cookie_file = cookie_files[0]
        return self.ytdlp.extract_live_stream(
            room_url=room_url,
            platform_code=self.code,
            quality=quality,
            cookie_file=cookie_file,
        )

    def health_check(self) -> Dict[str, object]:
        engine_ok = (
            self.gallerydl.binary_path() is not None
            if self.engine_name == "gallery-dl"
            else self.ytdlp.binary_path() is not None
        )
        return {
            "code": self.code,
            "media_type": self.media_type,
            "engine": self.engine_name,
            "version": self.version,
            "healthy": engine_ok,
            "capabilities": self.capabilities,
        }
