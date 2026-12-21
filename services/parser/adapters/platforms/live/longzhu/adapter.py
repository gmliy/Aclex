from __future__ import annotations

import json
import logging
import re
from typing import Optional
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


def _extract_room_id(url: str) -> Optional[str]:
    parsed = urlparse(url)
    qs = parse_qs(parsed.query)
    for key in ("roomId", "roomid", "id"):
        if qs.get(key) and qs[key][0].strip():
            return qs[key][0].strip()
    segs = [s for s in (parsed.path or "").split("/") if s]
    for s in reversed(segs):
        if s.isdigit():
            return s
    return segs[-1] if segs else None


class LongzhuLiveAdapter(BasePlatformAdapter):
    code = "longzhu"
    name = "龙珠"
    media_type = "live"
    engine_name = "longzhu-native"
    version = "1.0.0"
    domains = ["longzhu.com", "star.longzhu.com", "y.longzhu.com", "m.longzhu.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        raw_url = room_url.strip()
        room_id = _extract_room_id(raw_url)
        # Legacy star.longzhu.com / y.longzhu.com domains no longer resolve in DNS; normalize to www.longzhu.com
        parsed_raw = urlparse(raw_url)
        if (parsed_raw.hostname or "").lower() in ("star.longzhu.com", "y.longzhu.com", "m.longzhu.com") and room_id:
            raw_url = f"https://www.longzhu.com/live/{room_id}"
        safe_url = validate_external_url(raw_url, allow_private=config.allow_private_urls)
        room_id = room_id or _extract_room_id(safe_url)
        if not room_id:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从龙珠链接中提取房间号",
            )

        headers = {
            "User-Agent": PC_UA,
            "Origin": "https://www.longzhu.com",
            "Referer": "https://www.longzhu.com/",
        }
        try:
            with deadline_scope(config.parse_timeout_seconds):
                r = impersonate_request(
                    "GET",
                    f"https://lzapi.kuaiqiuzhibo.com/room-biz/room/detail?roomId={room_id}",
                    headers=headers,
                    timeout=12.0,
                )
                if r.status_code != 200 or not r.text:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=f"龙珠房间查询失败 (HTTP {r.status_code})",
                    )
                body = json.loads(r.text) or {}
                data = body.get("data")
                if body.get("code") != 200 or not isinstance(data, dict):
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=str(body.get("message") or "龙珠房间不存在或暂未开播"),
                    )

                ua = (data.get("anchorData") or {}).get("userAccount") or {}
                streamer_name = str(ua.get("nickname") or "").strip() or None
                av = ua.get("avatar")
                avatar_url = av if isinstance(av, str) and av.startswith(("http://", "https://")) else None

                live_data = data.get("liveData") if isinstance(data.get("liveData"), dict) else {}
                title = str(live_data.get("liveTitle") or "").strip() or None
                is_live = live_data.get("liveStatus") == 1

                stream_url: Optional[str] = None
                pull_data = data.get("pullStreamData") if isinstance(data.get("pullStreamData"), dict) else {}
                for tier in ("original", "lhd", "hd", "sd"):
                    entry = pull_data.get(tier)
                    if isinstance(entry, dict):
                        u = str(entry.get("flvUrl") or entry.get("m3u8Url") or "").strip()
                        if u.startswith(("http://", "https://")):
                            stream_url = u
                            break
                if not stream_url:
                    for entry in pull_data.values():
                        if isinstance(entry, dict):
                            u = str(entry.get("flvUrl") or entry.get("m3u8Url") or "").strip()
                            if u.startswith(("http://", "https://")):
                                stream_url = u
                                break
                # Longzhu injects 1 obfuscation character at index 6 of the 32-char auth_key MD5 (len == 33).
                if stream_url and "auth_key=" in stream_url and "-" in stream_url:
                    prefix, tail = stream_url.rsplit("-", 1)
                    if len(tail) == 33 and tail.isalnum():
                        stream_url = f"{prefix}-{tail[:6]}{tail[7:]}"

                live_ok = bool(is_live and stream_url) if need_stream else bool(is_live)
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=live_ok,
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    stream_url=stream_url if (live_ok and need_stream) else None,
                    headers=headers,
                    engine=self.engine_name,
                    error=None,
                )
        except Exception as exc:
            logger.warning("longzhu live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="龙珠直播检测失败，请稍后重试",
            )
