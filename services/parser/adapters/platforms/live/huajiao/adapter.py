from __future__ import annotations

import json
import logging
import re
from typing import Optional, Tuple
from urllib.parse import parse_qs, urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.impersonate import impersonate_request
from app.security import deadline_scope, redact_text, validate_external_url
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)
PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)


def _extract_huajiao_ids(url: str) -> Tuple[Optional[str], Optional[str]]:
    """Return (live_id, user_id)."""
    parsed = urlparse(url)
    path = parsed.path or ""
    qs = parse_qs(parsed.query)
    if qs.get("liveid"):
        return qs["liveid"][0].strip(), None
    m_l = re.search(r"/l/(\d+)", path)
    if m_l:
        return m_l.group(1), None
    m_u = re.search(r"/user/(\d+)", path)
    if m_u:
        return None, m_u.group(1)
    segs = [s for s in path.split("/") if s and s.isdigit()]
    if segs:
        return segs[-1], None
    return None, None


class HuajiaoLiveAdapter(BasePlatformAdapter):
    code = "huajiao"
    name = "花椒"
    media_type = "live"
    engine_name = "huajiao-native"
    version = "1.0.0"
    domains = ["huajiao.com", "h.huajiao.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        live_id, user_id = _extract_huajiao_ids(safe_url)
        if not live_id and not user_id:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从花椒链接中提取直播间 ID（示例：https://www.huajiao.com/l/123456）",
            )

        headers = {"User-Agent": PC_UA, "Referer": "https://www.huajiao.com/"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                # If a user profile URL was supplied, discover their active live_id
                if not live_id and user_id:
                    r_u = impersonate_request(
                        "GET",
                        f"https://www.huajiao.com/user/{user_id}",
                        headers=headers,
                        timeout=10.0,
                    )
                    m_lid = re.search(r"/l/(\d{6,16})", r_u.text or "")
                    if m_lid:
                        live_id = m_lid.group(1)
                    else:
                        return LiveStreamInfo(
                            platform_code=self.code,
                            room_url=safe_url,
                            is_live=False,
                            engine=self.engine_name,
                            error=None,
                        )

                r = impersonate_request(
                    "GET",
                    f"https://h.huajiao.com/api/getFeedInfo?sid=&liveid={live_id}",
                    headers=headers,
                    timeout=12.0,
                )
                if r.status_code != 200 or not r.text:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=f"花椒接口请求失败 (HTTP {r.status_code})",
                    )
                body = json.loads(r.text) or {}
                feed_wrap = ((body.get("data") or {}).get("feed")) or {}
                author = feed_wrap.get("author") if isinstance(feed_wrap.get("author"), dict) else {}
                feed = feed_wrap.get("feed") if isinstance(feed_wrap.get("feed"), dict) else {}

                streamer_name = str(author.get("nickname") or "").strip() or None
                av = author.get("avatar") or feed.get("image")
                avatar_url = av if isinstance(av, str) and av.startswith(("http://", "https://")) else None
                title = str(feed.get("title") or "").strip() or (f"{streamer_name}的花椒直播" if streamer_name else None)
                viewers = feed.get("watches") if isinstance(feed.get("watches"), int) else None

                # Find direct FLV / M3U8 pull URL in feed payload
                stream_url: Optional[str] = None
                for key in ("pull", "flv", "m3u8", "main"):
                    val = feed.get(key)
                    if isinstance(val, str) and val.startswith(("http://", "https://")) and (".flv" in val or ".m3u8" in val):
                        stream_url = val
                        break
                if not stream_url:
                    for val in feed.values():
                        if isinstance(val, str) and val.startswith(("http://", "https://")) and (".flv" in val or ".m3u8" in val):
                            stream_url = val
                            break

                is_replay = feed.get("replay_status") == 1
                is_paused = str(feed.get("paused") or "").upper() == "Y"
                is_live = bool(stream_url) and not is_replay and not is_paused

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=is_live,
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    viewer_count=viewers,
                    stream_url=stream_url if (is_live and need_stream) else None,
                    headers=headers,
                    engine=self.engine_name,
                    error=None,
                )
        except Exception as exc:
            logger.warning("huajiao live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="花椒直播检测失败，请稍后重试",
            )
