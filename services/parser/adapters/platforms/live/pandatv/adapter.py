from __future__ import annotations

import json
import logging
from typing import Optional
from urllib.parse import urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import parse_cookie_file_with_domains
from app.impersonate import impersonate_request
from app.security import deadline_scope, redact_text, validate_external_url
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)
PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)


def _extract_user_id(url: str) -> Optional[str]:
    parsed = urlparse(url)
    segs = [s for s in (parsed.path or "").split("/") if s]
    if not segs:
        return None
    if len(segs) >= 3 and segs[0].lower() == "live" and segs[1].lower() == "play":
        return segs[2]
    if len(segs) >= 2 and segs[0].lower() == "channel":
        return segs[1]
    return segs[-1]


class PandaTVLiveAdapter(BasePlatformAdapter):
    code = "pandatv"
    name = "PandaTV"
    media_type = "live"
    engine_name = "pandatv-native"
    version = "1.0.0"
    domains = ["pandalive.co.kr"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        user_id = _extract_user_id(safe_url)
        if not user_id:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从 PandaTV 链接中提取主播 ID",
            )

        headers = {
            "User-Agent": PC_UA,
            "Origin": "https://www.pandalive.co.kr",
            "Referer": f"https://www.pandalive.co.kr/live/play/{user_id}",
        }
        cookie_entries = parse_cookie_file_with_domains(cookie_file) if cookie_file else []

        try:
            with deadline_scope(config.parse_timeout_seconds):
                r_play = impersonate_request(
                    "POST",
                    "https://api.pandalive.co.kr/v1/live/play",
                    data={"action": "watch", "userId": user_id},
                    headers=headers,
                    cookie_entries=cookie_entries or None,
                    default_cookie_domain=".pandalive.co.kr",
                    timeout=12.0,
                )
                body = {}
                if r_play.text:
                    try:
                        parsed_body = json.loads(r_play.text)
                        if isinstance(parsed_body, dict):
                            body = parsed_body
                    except ValueError:
                        body = {}
                if body.get("result") is True:
                    media = body.get("media") if isinstance(body.get("media"), dict) else {}
                    streamer_name = str(media.get("userNick") or user_id).strip()
                    title = str(media.get("title") or "").strip() or None
                    av = media.get("userImg") or media.get("thumbUrl")
                    avatar_url = av if isinstance(av, str) and av.startswith(("http://", "https://")) else None
                    viewers = media.get("user") if isinstance(media.get("user"), int) else None

                    playlist = body.get("PlayList") if isinstance(body.get("PlayList"), dict) else {}
                    stream_url: Optional[str] = None
                    for key in ("hls", "hls2", "hls3", "rtmp"):
                        entries = playlist.get(key)
                        if isinstance(entries, list):
                            for e in entries:
                                u = str(e.get("url") or "").strip() if isinstance(e, dict) else ""
                                if u.startswith(("http://", "https://")):
                                    stream_url = u
                                    break
                        if stream_url:
                            break
                    is_live = bool(stream_url) or bool(media.get("isLive", True))
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=is_live if not need_stream else bool(stream_url),
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        viewer_count=viewers,
                        stream_url=stream_url if need_stream else None,
                        headers=headers,
                        engine=self.engine_name,
                        error=None if (not need_stream or stream_url) else "PandaTV 拉流地址为空",
                    )

                # Inspect error or offline state; also check /v1/live search for accurate status/avatar
                err_code = str(((body.get("errorData") or {}).get("code")) or "").lower()
                err_msg_raw = str(body.get("message") or "").strip()

                # Fallback check via public /v1/member/bj for streamer nickname & avatar
                streamer_name: Optional[str] = None
                avatar_url: Optional[str] = None
                title: Optional[str] = None
                listed_live = False
                try:
                    r_list = impersonate_request(
                        "POST",
                        "https://api.pandalive.co.kr/v1/live",
                        data={"page": 1, "limit": 20, "orderBy": "hot", "search": user_id},
                        headers=headers,
                        timeout=10.0,
                    )
                    if r_list.status_code == 200 and r_list.text:
                        for item in ((json.loads(r_list.text) or {}).get("list") or []):
                            if isinstance(item, dict) and str(item.get("userId") or "").lower() == user_id.lower():
                                listed_live = True
                                streamer_name = str(item.get("userNick") or user_id).strip()
                                title = str(item.get("title") or "").strip() or None
                                av = item.get("userImg") or item.get("thumbUrl")
                                if isinstance(av, str) and av.startswith(("http://", "https://")):
                                    avatar_url = av
                                break
                except Exception:
                    pass

                if err_code == "block" or "sanctioned" in err_msg_raw.lower():
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=listed_live and not need_stream,
                        title=title,
                        streamer_name=streamer_name or user_id,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error="PandaTV 限制了当前服务器机房 IP，请配置韩国代理或有效 Cookie 后录制" if need_stream else None,
                    )

                if err_code in ("needlogin", "adult", "login"):
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=listed_live and not need_stream,
                        title=title,
                        streamer_name=streamer_name or user_id,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error="PandaTV 该直播间需要登录 Cookie（仅限会员/成年验证）",
                    )

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=False,
                    title=title,
                    streamer_name=streamer_name or user_id,
                    avatar_url=avatar_url,
                    engine=self.engine_name,
                    error=None,
                )
        except Exception as exc:
            logger.warning("pandatv live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="PandaTV 直播检测失败，请稍后重试",
            )
