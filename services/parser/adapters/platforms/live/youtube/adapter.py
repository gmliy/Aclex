from __future__ import annotations

import json
import logging
import re
from typing import Any, Optional
from urllib.parse import urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import PLATFORM_COOKIE_DOMAINS, build_cookie_jar, parse_cookie_file_with_domains
from app.security import get_with_validated_redirects, validate_external_url
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

# The watch page is ~1.3MB; the live markers sit well inside this cap.
_PAGE_MAX_BYTES = 4_000_000
_INITIAL_DATA_RE = re.compile(r"var ytInitialData\s*=\s*")


def _find_renderer(node: Any, key: str) -> Optional[dict]:
    """Depth-first search for the first dict stored under ``key``."""
    if isinstance(node, dict):
        value = node.get(key)
        if isinstance(value, dict):
            return value
        for child in node.values():
            found = _find_renderer(child, key)
            if found is not None:
                return found
    elif isinstance(node, list):
        for child in node:
            found = _find_renderer(child, key)
            if found is not None:
                return found
    return None


def _runs_text(node: Any) -> Optional[str]:
    if isinstance(node, dict):
        runs = node.get("runs")
        if isinstance(runs, list):
            text = "".join(str(r.get("text") or "") for r in runs if isinstance(r, dict)).strip()
            if text:
                return text
        simple = node.get("simpleText")
        if isinstance(simple, str) and simple.strip():
            return simple.strip()
    return None


def parse_live_page(html: str) -> Optional[dict]:
    """Extract live status from a YouTube watch/channel page.

    Returns {"is_live", "title", "streamer_name", "viewer_count"}, or None
    when the page carries no usable ytInitialData (consent wall, bot check,
    layout change) so the caller can fall back to yt-dlp.
    """
    match = _INITIAL_DATA_RE.search(html or "")
    if not match:
        return None
    try:
        data, _ = json.JSONDecoder().raw_decode(html[match.end():])
    except (ValueError, RecursionError):
        return None
    if not isinstance(data, dict):
        return None

    primary = _find_renderer(data, "videoPrimaryInfoRenderer")
    if primary is None:
        # A normal channel page (offline @handle/live) has initial data
        # but no watch primary-info renderer.
        return {"is_live": False, "title": None, "streamer_name": None, "viewer_count": None}

    view_count = _find_renderer(primary, "videoViewCountRenderer") or {}
    is_live = view_count.get("isLive") is True
    viewer_count = None
    raw_count = view_count.get("originalViewCount")
    if isinstance(raw_count, str) and raw_count.isdigit():
        viewer_count = int(raw_count)

    secondary = _find_renderer(data, "videoSecondaryInfoRenderer") or {}
    owner = _find_renderer(secondary, "videoOwnerRenderer") or {}
    streamer_name = _runs_text(owner.get("title"))
    avatar_url = None
    thumbs = (owner.get("thumbnail") or {}).get("thumbnails")
    if isinstance(thumbs, list) and thumbs:
        last_thumb = thumbs[-1]
        if isinstance(last_thumb, dict) and isinstance(last_thumb.get("url"), str):
            avatar_url = last_thumb["url"].strip() or None

    return {
        "is_live": is_live,
        "title": _runs_text(primary.get("title")),
        "streamer_name": streamer_name,
        "avatar_url": avatar_url,
        "viewer_count": viewer_count if is_live else None,
    }


class YouTubeLiveAdapter(BasePlatformAdapter):
    code = 'youtube'
    name = 'YouTube Live'
    media_type = 'live'
    engine_name = 'yt-dlp'
    version = "1.1.0"
    domains = ['youtube.com', 'youtu.be']
    capabilities = {'live_status': True, 'live_record': True}

    def check_live(
        self,
        room_url: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
        need_stream: bool = True,
    ) -> LiveStreamInfo:
        # Recording needs the stream URL, which only yt-dlp provides.
        # Status monitoring does not: a plain page fetch answers
        # live/offline in ~1s instead of a 6-8s yt-dlp extraction.
        if need_stream:
            return super().check_live(room_url, quality=quality, cookie_file=cookie_file)
        info = self._check_live_lightweight(room_url, cookie_file=cookie_file)
        if info is not None:
            return info
        logger.info("youtube lightweight live check inconclusive, falling back to yt-dlp")
        return super().check_live(room_url, quality=quality, cookie_file=cookie_file)

    def _check_live_lightweight(
        self, room_url: str, cookie_file: Optional[str] = None
    ) -> Optional[LiveStreamInfo]:
        try:
            safe_url = validate_external_url(room_url, allow_private=config.allow_private_urls)
            host = (urlparse(safe_url).hostname or "").lower()
            if host != "youtube.com" and not host.endswith(".youtube.com"):
                return None
            cookies = build_cookie_jar(
                parse_cookie_file_with_domains(cookie_file),
                PLATFORM_COOKIE_DOMAINS["youtube"],
            )
            with httpx.Client(
                follow_redirects=False,
                timeout=httpx.Timeout(15.0, connect=8.0),
                headers={"User-Agent": PC_UA, "Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8"},
                cookies=cookies,
            ) as client:
                response = get_with_validated_redirects(
                    client,
                    safe_url,
                    allow_private=config.allow_private_urls,
                    max_bytes=_PAGE_MAX_BYTES,
                )
            if response.status_code != 200:
                return None
            final_host = (urlparse(str(response.url)).hostname or "").lower()
            if final_host != "youtube.com" and not final_host.endswith(".youtube.com"):
                # Consent wall or other interstitial: not conclusive.
                return None
            parsed = parse_live_page(response.text)
            if parsed is None:
                return None
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=bool(parsed["is_live"]),
                title=parsed["title"],
                streamer_name=parsed["streamer_name"],
                avatar_url=parsed.get("avatar_url"),
                viewer_count=parsed["viewer_count"],
                engine="youtube-page",
                error=None,
            )
        except Exception:
            logger.info("youtube lightweight live check failed, falling back to yt-dlp", exc_info=True)
            return None
