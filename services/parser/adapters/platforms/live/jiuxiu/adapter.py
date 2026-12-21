from __future__ import annotations

import json
import logging
import re
from typing import Optional
from urllib.parse import urlparse

import httpx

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
ARTIST_RE = re.compile(r'MPT\.Config\("objArtist",\s*(\{.*?\})\);')


def _extract_rid(url: str) -> Optional[str]:
    parsed = urlparse(url)
    segs = [s for s in (parsed.path or "").split("/") if s]
    for s in reversed(segs):
        if s.isdigit():
            return s
    return None


class JiuxiuLiveAdapter(BasePlatformAdapter):
    code = "jiuxiu"
    name = "九秀"
    media_type = "live"
    engine_name = "jiuxiu-native"
    version = "1.0.0"
    domains = ["9xiu.com", "m.9xiu.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        rid = _extract_rid(safe_url)
        if not rid:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从九秀链接中提取房间号（示例：https://www.9xiu.com/598598）",
            )

        headers = {"User-Agent": PC_UA, "Referer": f"https://www.9xiu.com/{rid}"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                streamer_name: Optional[str] = None
                avatar_url: Optional[str] = None

                r_page = impersonate_request(
                    "GET",
                    f"https://www.9xiu.com/{rid}",
                    headers=headers,
                    timeout=12.0,
                )
                if r_page.status_code == 200 and r_page.text:
                    m_art = ARTIST_RE.search(r_page.text)
                    if m_art:
                        try:
                            art = json.loads(m_art.group(1))
                            base = art.get("baseInfo") if isinstance(art.get("baseInfo"), dict) else {}
                            streamer_name = str(base.get("nickname") or "").strip() or None
                            av = base.get("headimage120") or base.get("headimage")
                            if isinstance(av, str) and av.startswith(("http://", "https://")):
                                avatar_url = av
                        except ValueError:
                            pass

                # Probe active FLV lines (TX CDN first, then QN CDN)
                candidates = [
                    f"https://videodowntx.9xiu.com/9xiu/{rid}.flv",
                    f"https://live-flv-qn.9xiu.com/9xiu/{rid}.flv",
                ]
                stream_url: Optional[str] = None
                with httpx.Client(timeout=httpx.Timeout(8.0, connect=4.0), headers=headers, follow_redirects=False) as client:
                    for cand in candidates:
                        try:
                            with client.stream("GET", cand) as rs:
                                ct = (rs.headers.get("content-type") or "").lower()
                                if rs.status_code == 200 and ("flv" in ct or "octet-stream" in ct or not ct):
                                    # Read first 4 bytes to confirm genuine FLV header ('FLV')
                                    chunk = next(rs.iter_bytes(chunk_size=16), b"")
                                    if chunk.startswith(b"FLV"):
                                        stream_url = cand
                                        break
                        except Exception:
                            continue

                is_live = bool(stream_url)
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=is_live,
                    title=f"{streamer_name}的九秀直播" if streamer_name else None,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    stream_url=stream_url if (is_live and need_stream) else None,
                    headers=headers,
                    engine=self.engine_name,
                    error=None,
                )
        except Exception as exc:
            logger.warning("jiuxiu live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="九秀直播检测失败，请稍后重试",
            )
