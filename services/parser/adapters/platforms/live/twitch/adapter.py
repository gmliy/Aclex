from __future__ import annotations

import logging
import re
from typing import Optional
from urllib.parse import urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.security import request_capped, validate_external_url
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)

# Twitch's public web client ID, the same one the twitch.tv frontend sends
# for anonymous GraphQL reads. Status checks need no account or cookie.
_WEB_CLIENT_ID = "kimne78kx3ncx6brgo4mv6wki5h1ko"
_GQL_URL = "https://gql.twitch.tv/gql"
_GQL_QUERY = (
    "query($login:String!){user(login:$login)"
    "{displayName profileImageURL(width:150) stream{id title viewersCount type}}}"
)
_LOGIN_RE = re.compile(r"^[A-Za-z0-9_]{3,25}$")
_RESERVED_PATHS = {
    "videos", "clips", "directory", "settings", "subscriptions",
    "inventory", "wallet", "drops", "search", "following", "friends",
}


def extract_login(room_url: str) -> Optional[str]:
    """Channel login from a twitch.tv/<login> URL, else None."""
    try:
        parsed = urlparse(room_url or "")
    except ValueError:
        return None
    host = (parsed.hostname or "").lower()
    if host != "twitch.tv" and not host.endswith(".twitch.tv"):
        return None
    segments = [s for s in (parsed.path or "").split("/") if s]
    if not segments:
        return None
    login = segments[0]
    if login.lower() in _RESERVED_PATHS or not _LOGIN_RE.match(login):
        return None
    return login


def parse_gql_user(payload: object) -> Optional[dict]:
    """Live status from a GQL user payload, or None when inconclusive."""
    if not isinstance(payload, dict):
        return None
    data = payload.get("data")
    if not isinstance(data, dict) or "user" not in data:
        return None
    user = data.get("user")
    if user is None:
        # Unknown login: conclusively not live.
        return {"is_live": False, "title": None, "streamer_name": None, "viewer_count": None}
    if not isinstance(user, dict):
        return None
    stream = user.get("stream")
    if not isinstance(stream, dict):
        return {
            "is_live": False,
            "title": None,
            "streamer_name": user.get("displayName"),
            "avatar_url": user.get("profileImageURL"),
            "viewer_count": None,
        }
    viewers = stream.get("viewersCount")
    return {
        "is_live": True,
        "title": stream.get("title"),
        "streamer_name": user.get("displayName"),
        "avatar_url": user.get("profileImageURL"),
        "viewer_count": viewers if isinstance(viewers, int) else None,
    }


class TwitchLiveAdapter(BasePlatformAdapter):
    code = 'twitch'
    name = 'Twitch Live'
    media_type = 'live'
    engine_name = 'yt-dlp'
    version = "1.1.0"
    domains = ['twitch.tv']
    capabilities = {'live_status': True, 'live_record': True}

    def check_live(
        self,
        room_url: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
        need_stream: bool = True,
    ) -> LiveStreamInfo:
        # Recording needs the stream URL, which only yt-dlp provides.
        # Status monitoring uses Twitch's GraphQL API (~0.3s) instead of
        # a full yt-dlp extraction (~2.2s).
        if need_stream:
            info = super().check_live(room_url, quality=quality, cookie_file=cookie_file)
            if not info.avatar_url:
                light = self._check_live_lightweight(room_url)
                if light and light.avatar_url:
                    info.avatar_url = light.avatar_url
            return info
        info = self._check_live_lightweight(room_url)
        if info is not None:
            return info
        logger.info("twitch lightweight live check inconclusive, falling back to yt-dlp")
        return super().check_live(room_url, quality=quality, cookie_file=cookie_file)

    def _check_live_lightweight(self, room_url: str) -> Optional[LiveStreamInfo]:
        try:
            safe_url = validate_external_url(room_url, allow_private=config.allow_private_urls)
            login = extract_login(safe_url)
            if not login:
                return None
            with httpx.Client(timeout=httpx.Timeout(10.0, connect=5.0)) as client:
                response = request_capped(
                    client,
                    "POST",
                    _GQL_URL,
                    max_bytes=65536,
                    json={"query": _GQL_QUERY, "variables": {"login": login}},
                    headers={"Client-ID": _WEB_CLIENT_ID, "Content-Type": "application/json"},
                )
            if response.status_code != 200:
                return None
            parsed = parse_gql_user(response.json())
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
                engine="twitch-gql",
                error=None,
            )
        except Exception:
            logger.info("twitch lightweight live check failed, falling back to yt-dlp", exc_info=True)
            return None
