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


def _extract_uid_liveid(url: str) -> Tuple[Optional[str], Optional[str]]:
    parsed = urlparse(url)
    qs = parse_qs(parsed.query)
    uid = (qs.get("uid") or [None])[0]
    liveid = (qs.get("id") or qs.get("liveid") or [None])[0]
    if not uid:
        m = re.search(r"/(\d{5,15})", parsed.path or "")
        if m:
            uid = m.group(1)
    return (uid.strip() if uid else None), (liveid.strip() if liveid else None)


class InkeLiveAdapter(BasePlatformAdapter):
    code = "inke"
    name = "映客"
    media_type = "live"
    engine_name = "inke-native"
    version = "1.0.0"
    domains = ["inke.cn", "mlive.inke.cn", "webapi.busi.inke.cn"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        uid, liveid = _extract_uid_liveid(safe_url)
        if not uid and not liveid:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从映客链接中提取主播 UID（示例：https://mlive.inke.cn/app/hot/live?uid=123456）",
            )

        headers = {"User-Agent": PC_UA, "Referer": "https://www.inke.cn/"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                params = f"uid={uid or ''}" + (f"&id={liveid}" if liveid else "")
                r_share = impersonate_request(
                    "GET",
                    f"https://webapi.busi.inke.cn/web/live_share_pc?{params}",
                    headers=headers,
                    timeout=10.0,
                )
                data = ((json.loads(r_share.text) or {}).get("data") or {}) if (r_share.status_code == 200 and r_share.text) else {}
                media_info = data.get("media_info") if isinstance(data.get("media_info"), dict) else {}
                streamer_name = str(media_info.get("nick") or "").strip() or None
                title = str(data.get("live_name") or "").strip() or (f"{streamer_name}的映客直播" if streamer_name else None)
                portrait = media_info.get("portrait") or data.get("portrait")
                avatar_url = portrait if isinstance(portrait, str) and portrait.startswith(("http://", "https://")) else None
                status = data.get("status")
                resolved_liveid = str(data.get("liveid") or liveid or "").strip()
                resolved_uid = str(data.get("live_uid") or media_info.get("inke_id") or uid or "").strip()
                is_live = status == 1

                if not is_live:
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

                r_addr = impersonate_request(
                    "GET",
                    f"https://webapi.busi.inke.cn/mobile/Get_live_addr?uid={resolved_uid}&liveid={resolved_liveid}",
                    headers=headers,
                    timeout=10.0,
                )
                addr_data = ((json.loads(r_addr.text) or {}).get("data") or {}) if (r_addr.status_code == 200 and r_addr.text) else {}
                stream_url: Optional[str] = None
                for entry in (addr_data.get("live_addr") or []):
                    if isinstance(entry, dict):
                        u = str(entry.get("stream_addr") or entry.get("hls_stream_addr") or "").strip()
                        if u.startswith(("http://", "https://")):
                            stream_url = u
                            break

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=bool(stream_url),
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    stream_url=stream_url,
                    headers=headers,
                    engine=self.engine_name,
                    error=None if stream_url else "映客拉流地址为空",
                )
        except Exception as exc:
            logger.warning("inke live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="映客直播检测失败，请稍后重试",
            )
