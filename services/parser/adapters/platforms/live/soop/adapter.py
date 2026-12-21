from __future__ import annotations

import json
import logging
import re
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


def _extract_bjid(url: str) -> Optional[str]:
    parsed = urlparse(url)
    segs = [s for s in (parsed.path or "").split("/") if s]
    if not segs:
        return None
    if segs[0].lower() in ("station", "live") and len(segs) >= 2:
        return segs[1]
    return segs[0]


class SoopLiveAdapter(BasePlatformAdapter):
    code = "soop"
    name = "SOOP"
    media_type = "live"
    engine_name = "soop-native"
    version = "1.0.0"
    domains = ["sooplive.co.kr", "sooplive.com", "afreecatv.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        bjid = _extract_bjid(safe_url)
        if not bjid:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从 SOOP 链接中提取主播 ID",
            )

        headers = {"User-Agent": PC_UA, "Referer": f"https://play.sooplive.co.kr/{bjid}"}
        cookie_entries = parse_cookie_file_with_domains(cookie_file) if cookie_file else []

        try:
            with deadline_scope(config.parse_timeout_seconds):
                avatar_url: Optional[str] = None
                streamer_name: Optional[str] = None
                try:
                    r_st = impersonate_request(
                        "GET",
                        f"https://chapi.sooplive.co.kr/api/{bjid}/station",
                        headers=headers,
                        timeout=8.0,
                    )
                    if r_st.status_code == 200 and r_st.text:
                        st_json = json.loads(r_st.text) or {}
                        pi = str(st_json.get("profile_image") or "").strip()
                        if pi.startswith("//"):
                            pi = "https:" + pi
                        if pi.startswith(("http://", "https://")):
                            avatar_url = pi
                        station = st_json.get("station") if isinstance(st_json.get("station"), dict) else {}
                        streamer_name = str(station.get("user_nick") or "").strip() or None
                except Exception:
                    pass

                r_live = impersonate_request(
                    "POST",
                    f"https://live.sooplive.co.kr/afreeca/player_live_api.php?bjid={bjid}",
                    data={
                        "bid": bjid,
                        "bno": "",
                        "type": "live",
                        "confirm_adult": "true",
                        "player_type": "html5",
                        "mode": "landing",
                        "from_api": "0",
                        "pwd": "",
                        "stream_type": "common",
                        "quality": "HD",
                    },
                    headers=headers,
                    cookie_entries=cookie_entries or None,
                    default_cookie_domain=".sooplive.co.kr",
                    timeout=12.0,
                )
                if r_live.status_code != 200 or not r_live.text:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error=f"SOOP 接口请求失败 (HTTP {r_live.status_code})",
                    )

                ch = (json.loads(r_live.text) or {}).get("CHANNEL") or {}
                result_code = ch.get("RESULT")
                streamer_name = str(ch.get("BJNICK") or streamer_name or bjid).strip()
                title = str(ch.get("TITLE") or "").strip() or None

                if result_code != 1:
                    err_msg = None
                    if result_code == -6:
                        err_msg = "SOOP 直播间需要登录 Cookie（仅限会员/成年验证）"
                    elif result_code == -2:
                        err_msg = "SOOP 直播间需要密码"
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error=err_msg,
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

                bno = str(ch.get("BNO") or "").strip()
                rmd = str(ch.get("RMD") or "https://livestream-manager.sooplive.com").strip().rstrip("/")
                cdn = str(ch.get("CDN") or "gcp_cdn").strip()
                if not bno:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error="SOOP 直播 BNO 缺失",
                    )

                q_pref = "original" if quality in ("best", "original", "") else quality
                r_aid = impersonate_request(
                    "POST",
                    f"https://live.sooplive.co.kr/afreeca/player_live_api.php?bjid={bjid}",
                    data={
                        "bid": bjid,
                        "bno": bno,
                        "type": "aid",
                        "pwd": "",
                        "player_type": "html5",
                        "stream_type": "common",
                        "quality": q_pref,
                        "mode": "landing",
                        "from_api": "0",
                        "is_revive": "false",
                    },
                    headers=headers,
                    cookie_entries=cookie_entries or None,
                    default_cookie_domain=".sooplive.co.kr",
                    timeout=12.0,
                )
                aid = str(((json.loads(r_aid.text) or {}).get("CHANNEL") or {}).get("AID") or "").strip()
                if not aid:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error="SOOP 直播流令牌（AID）获取失败",
                    )

                assign_url = f"{rmd}/broad_stream_assign.html?return_type={cdn}&broad_key={bno}-common-{q_pref}-hls"
                r_assign = impersonate_request("GET", assign_url, headers=headers, timeout=10.0)
                view_url = str((json.loads(r_assign.text) or {}).get("view_url") or "").strip()
                stream_url = f"{view_url}?aid={aid}" if view_url else None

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
                    error=None if stream_url else "SOOP 拉流地址获取失败",
                )
        except Exception as exc:
            logger.warning("soop live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="SOOP 直播检测失败，请稍后重试",
            )
