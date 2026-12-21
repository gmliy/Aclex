from __future__ import annotations

import json
import logging
import re
import time
from typing import Optional
from urllib.parse import urlparse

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


def _extract_sid(url: str) -> Optional[str]:
    parsed = urlparse(url)
    segs = [s for s in (parsed.path or "").split("/") if s]
    for s in segs:
        if s.isdigit():
            return s
    m = re.search(r"/(\d{4,12})", parsed.path or "")
    return m.group(1) if m else None


class YYLiveAdapter(BasePlatformAdapter):
    code = "yy"
    name = "YY直播"
    media_type = "live"
    engine_name = "yy-native"
    version = "1.0.0"
    domains = ["yy.com", "wap.yy.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        sid = _extract_sid(safe_url)
        if not sid:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从 YY 链接中提取房间号（格式：https://www.yy.com/<房间号>）",
            )

        headers = {"User-Agent": PC_UA, "Referer": f"https://www.yy.com/{sid}/{sid}"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                streamer_name: Optional[str] = None
                title: Optional[str] = None
                avatar_url: Optional[str] = None
                viewers: Optional[int] = None

                r_info = impersonate_request(
                    "GET",
                    f"https://www.yy.com/api/liveInfoDetail/{sid}/{sid}/0",
                    headers=headers,
                    timeout=10.0,
                )
                if r_info.status_code == 200 and r_info.text:
                    info_data = (json.loads(r_info.text) or {}).get("data") or {}
                    if isinstance(info_data, dict):
                        streamer_name = str(info_data.get("name") or "").strip() or None
                        title = str(info_data.get("desc") or "").strip() or None
                        av = info_data.get("avatar") or info_data.get("thumb2") or info_data.get("thumb")
                        if isinstance(av, str) and av.startswith(("http://", "https://")):
                            avatar_url = av
                        if isinstance(info_data.get("users"), int):
                            viewers = info_data["users"]

                seq = int(time.time() * 1000)
                payload = {
                    "head": {
                        "seq": seq,
                        "appidstr": "0",
                        "bidstr": "121",
                        "cidstr": sid,
                        "sidstr": sid,
                        "uid64": 0,
                        "client_type": 108,
                        "client_ver": "5.11.0-alpha.4",
                        "stream_sys_ver": 1,
                        "app": "yylive_web",
                        "playersdk_ver": "5.11.0-alpha.4",
                        "thundersdk_ver": "0",
                        "streamsdk_ver": "5.11.0-alpha.4",
                    },
                    "client_attribute": {
                        "client": "web",
                        "model": "web0",
                        "cpu": "",
                        "graphics_card": "",
                        "os": "chrome",
                        "osversion": "0",
                        "vsdk_version": "",
                        "app_identify": "",
                        "app_version": "",
                        "business": "",
                        "width": "1920",
                        "height": "1080",
                        "scale": "",
                        "client_type": 8,
                        "h265": 0,
                    },
                    "avp_parameter": {
                        "version": 1,
                        "client_type": 8,
                        "service_type": 0,
                        "imsi": 0,
                        "send_time": int(time.time()),
                        "line_seq": -1,
                        "gear": 4,
                        "ssl": 1,
                        "stream_format": 0,
                    },
                }
                r_st = impersonate_request(
                    "POST",
                    f"https://stream-manager.yy.com/v3/channel/streams?uid=0&cid={sid}&sid={sid}&appid=0&sequence={seq}&encode=json",
                    data=json.dumps(payload),
                    headers={**headers, "Content-Type": "application/json"},
                    timeout=12.0,
                )
                stream_url: Optional[str] = None
                if r_st.status_code == 200 and r_st.text:
                    body = json.loads(r_st.text) or {}
                    lines = (body.get("avp_info_res") or {}).get("stream_line_addr") or {}
                    if isinstance(lines, dict):
                        for v in lines.values():
                            if isinstance(v, dict):
                                u = ((v.get("cdn_info") or {}).get("url") or "").strip()
                                if u.startswith(("http://", "https://")):
                                    stream_url = u
                                    break

                is_live = bool(stream_url)
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=is_live,
                    title=title or (f"{streamer_name}的YY直播" if streamer_name else None),
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    viewer_count=viewers,
                    stream_url=stream_url if (is_live and need_stream) else None,
                    headers=headers,
                    engine=self.engine_name,
                    error=None,
                )
        except Exception as exc:
            logger.warning("yy live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="YY 直播状态检测失败，请稍后重试",
            )
