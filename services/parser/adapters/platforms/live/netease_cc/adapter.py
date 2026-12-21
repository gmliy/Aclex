from __future__ import annotations

import json
import logging
import re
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


def _extract_ccid(url: str) -> Optional[str]:
    parsed = urlparse(url)
    segs = [s for s in (parsed.path or "").split("/") if s]
    for s in segs:
        if s.isdigit():
            return s
    m = re.search(r"(\d{4,12})", parsed.path or "")
    return m.group(1) if m else None


class NeteaseCCLiveAdapter(BasePlatformAdapter):
    code = "netease_cc"
    name = "网易CC"
    media_type = "live"
    engine_name = "netease-cc-native"
    version = "1.0.0"
    domains = ["cc.163.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        ccid = _extract_ccid(safe_url)
        if not ccid:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从网易CC链接中提取房间号（格式：https://cc.163.com/<房间号>/）",
            )

        headers = {"User-Agent": PC_UA, "Referer": f"https://cc.163.com/{ccid}/"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                r_anc = impersonate_request(
                    "GET",
                    f"https://api.cc.163.com/v1/activitylives/anchor/lives?anchor_ccid={ccid}",
                    headers=headers,
                    timeout=10.0,
                )
                channel_id: Optional[str] = None
                streamer_name: Optional[str] = None
                if r_anc.status_code == 200 and r_anc.text:
                    data_map = (json.loads(r_anc.text) or {}).get("data") or {}
                    entry = data_map.get(ccid) if isinstance(data_map, dict) else None
                    if not isinstance(entry, dict) and isinstance(data_map, dict) and data_map:
                        entry = next(iter(data_map.values()))
                    if isinstance(entry, dict):
                        cid = entry.get("channel_id")
                        if cid:
                            channel_id = str(cid)
                        streamer_name = str(entry.get("nickname") or "").strip() or None

                if not channel_id:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        streamer_name=streamer_name,
                        engine=self.engine_name,
                        error=None,
                    )

                r_ch = impersonate_request(
                    "GET",
                    f"https://cc.163.com/live/channel/?channelids={channel_id}",
                    headers=headers,
                    timeout=10.0,
                )
                items = ((json.loads(r_ch.text) or {}).get("data") or []) if r_ch.status_code == 200 else []
                if not items or not isinstance(items[0], dict):
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        streamer_name=streamer_name,
                        engine=self.engine_name,
                        error=None,
                    )

                ch = items[0]
                streamer_name = str(ch.get("nickname") or streamer_name or "").strip() or None
                title = str(ch.get("title") or "").strip() or None
                purl = ch.get("purl")
                avatar_url = purl if isinstance(purl, str) and purl.startswith(("http://", "https://")) else None
                viewers = ch.get("visitor") if isinstance(ch.get("visitor"), int) else None
                stream_url = str(ch.get("sharefile") or ch.get("m3u8") or "").strip() or None
                if stream_url and not stream_url.startswith(("http://", "https://")):
                    stream_url = None
                is_live = bool(stream_url)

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
            logger.warning("netease_cc live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="网易CC直播检测失败，请稍后重试",
            )
