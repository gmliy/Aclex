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


def _extract_rid(url: str) -> Optional[str]:
    parsed = urlparse(url)
    qs = parse_qs(parsed.query)
    if qs.get("rid") and qs["rid"][0].strip().isdigit():
        return qs["rid"][0].strip()
    segs = [s for s in (parsed.path or "").split("/") if s]
    for s in reversed(segs):
        if s.isdigit():
            return s
    return None


class V6CNLiveAdapter(BasePlatformAdapter):
    code = "v6cn"
    name = "六间房"
    media_type = "live"
    engine_name = "v6cn-native"
    version = "1.0.0"
    domains = ["6.cn", "v.6.cn", "m.6.cn"]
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
                error="无法从六间房链接中提取房间号（示例：https://v.6.cn/670374）",
            )

        headers = {"User-Agent": PC_UA, "Referer": f"https://v.6.cn/{rid}"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                r = impersonate_request(
                    "GET",
                    f"https://v.6.cn/coop/mobile/index.php?padapi=coop-mobile-inroom.php&av=3.0&encpass=&logiuid=&rid={rid}",
                    headers=headers,
                    timeout=12.0,
                )
                if r.status_code != 200 or not r.text:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=f"六间房接口请求失败 (HTTP {r.status_code})",
                    )
                body = json.loads(r.text) or {}
                content = body.get("content") if isinstance(body.get("content"), dict) else {}
                roominfo = content.get("roominfo") if isinstance(content.get("roominfo"), dict) else {}
                liveinfo = content.get("liveinfo") if isinstance(content.get("liveinfo"), dict) else {}

                streamer_name = str(roominfo.get("alias") or "").strip() or None
                title = str(liveinfo.get("title") or "").strip() or (f"{streamer_name}的六间房直播" if streamer_name else None)
                av = roominfo.get("picuser") or liveinfo.get("pospic") or liveinfo.get("spredPic")
                avatar_url = av if isinstance(av, str) and av.startswith(("http://", "https://")) else None

                flvtitle = str(liveinfo.get("flvtitle") or "").strip()
                if not flvtitle and isinstance(liveinfo.get("content"), dict):
                    c1 = liveinfo["content"].get("1")
                    if isinstance(c1, dict):
                        flvtitle = str(c1.get("flvtitle") or "").strip()

                if not flvtitle:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error=None,
                    )

                if not need_stream:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=True,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        headers=headers,
                        engine=self.engine_name,
                        error=None,
                    )

                uid = str(liveinfo.get("rioUid") or liveinfo.get("rid") or "").strip()
                if not uid and flvtitle.startswith("v") and "-" in flvtitle:
                    uid = flvtitle[1:].split("-", 1)[0]

                watch_host = "wlive.6rooms.com"
                if uid:
                    try:
                        r_rio = impersonate_request(
                            "GET",
                            f"https://rio.6rooms.com/live/?s={uid}",
                            headers=headers,
                            timeout=8.0,
                        )
                        m_ip = re.search(r"<watchip>([^<]+)</watchip>", r_rio.text or "")
                        if m_ip and m_ip.group(1).strip():
                            watch_host = m_ip.group(1).strip()
                    except Exception:
                        pass

                stream_url = f"https://{watch_host}/httpflv/{flvtitle}.flv"
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=True,
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    stream_url=stream_url,
                    headers=headers,
                    engine=self.engine_name,
                    error=None,
                )
        except Exception as exc:
            logger.warning("v6cn live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="六间房直播检测失败，请稍后重试",
            )
