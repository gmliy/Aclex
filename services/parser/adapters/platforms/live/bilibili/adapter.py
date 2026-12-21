from __future__ import annotations

import logging
import re
from typing import Optional
from urllib.parse import urljoin, urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import PLATFORM_COOKIE_DOMAINS, build_cookie_jar, parse_cookie_file_with_domains
from app.security import (
    deadline_remaining,
    deadline_scope,
    get_with_validated_redirects,
    redact_text,
    request_capped,
    validate_external_url,
)
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)
MOBILE_UA = (
    "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) "
    "AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)
URL_RE = re.compile(r"https?://[^\s<>\"']+")


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _cookie_jar(cookie_file: Optional[str]) -> httpx.Cookies:
    """Domain-bound jar: cookies only ever go to bilibili.com hosts, never
    to a b23.tv short link or wherever it redirects."""
    return build_cookie_jar(
        parse_cookie_file_with_domains(cookie_file), PLATFORM_COOKIE_DOMAINS["bilibili"]
    )


class BilibiliLiveAdapter(BasePlatformAdapter):
    code = "bilibili"
    name = "Bilibili Live"
    media_type = "live"
    engine_name = "bilibili-native"
    version = "1.2.0"
    domains = ["live.bilibili.com", "b23.tv", "bili2233.cn", "space.bilibili.com", "m.bilibili.com", "bilibili.com"]
    capabilities = {"live_status": True, "live_record": True, "cookie_recommended": True}

    def _resolve_room_id(self, client: httpx.Client, url: str) -> Optional[str]:
        parsed = urlparse(url)
        host = (parsed.hostname or "").lower()

        # Follow short links (b23.tv / bili2233.cn) to real target URL
        if host in ("b23.tv", "bili2233.cn") or host.endswith(".b23.tv") or host.endswith(".bili2233.cn"):
            r = request_capped(client, "GET", url, max_bytes=65536, truncate=True, headers={"User-Agent": MOBILE_UA})
            loc = r.headers.get("location")
            if loc:
                # Validate the redirect target before trusting/requesting it (SSRF).
                url = validate_external_url(urljoin(url, loc), allow_private=config.allow_private_urls)
            else:
                r2 = get_with_validated_redirects(client, url, allow_private=config.allow_private_urls, headers={"User-Agent": MOBILE_UA})
                url = str(r2.url)
            parsed = urlparse(url)
            host = (parsed.hostname or "").lower()

        path = parsed.path or ""

        # Direct live.bilibili.com/<room_id>
        if host == "live.bilibili.com" or host.endswith(".live.bilibili.com"):
            m = re.search(r"/(\d+)", path)
            if m:
                return m.group(1)

        # User space URL: space.bilibili.com/<mid> or m.bilibili.com/space/<mid>
        is_space_host = host == "space.bilibili.com" or host.endswith(".space.bilibili.com")
        m_space = re.search(r"/(?:space/)?(\d+)", path) if (is_space_host or "/space/" in path) else None
        if m_space:
            mid = m_space.group(1)
            r_old = get_with_validated_redirects(client, 
                "https://api.live.bilibili.com/room/v1/Room/getRoomInfoOld",
                params={"mid": mid},
                allow_private=config.allow_private_urls,
            )
            if r_old.status_code == 200:
                rdata = (r_old.json() or {}).get("data") or {}
                roomid = rdata.get("roomid")
                if roomid and int(roomid) > 0:
                    return str(roomid)
            return None

        # Fallback numeric path segment
        m_any = re.search(r"/(\d+)", path)
        return m_any.group(1) if m_any else None

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        # Total deadline across resolve + status + stream requests/retries.
        with deadline_scope(config.parse_timeout_seconds):
            return self._check_live_inner(room_url, quality=quality, cookie_file=cookie_file, need_stream=need_stream)

    def _check_live_inner(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        cleaned_url = _extract_url(room_url)
        safe_url = validate_external_url(cleaned_url, allow_private=config.allow_private_urls)
        cookies = _cookie_jar(cookie_file)
        headers = {"User-Agent": PC_UA, "Referer": "https://live.bilibili.com/"}

        try:
            with httpx.Client(
                follow_redirects=False,
                timeout=httpx.Timeout(20.0, connect=10.0),
                headers=headers,
                cookies=cookies,
            ) as client:
                raw_room_id = self._resolve_room_id(client, safe_url)
                if not raw_room_id:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error="无法从 Bilibili 链接中提取直播间号（或该 UP 主尚未开通直播间）",
                    )

                room_headers = {"User-Agent": PC_UA, "Referer": f"https://live.bilibili.com/{raw_room_id}"}
                r = get_with_validated_redirects(
                    client,
                    "https://api.live.bilibili.com/room/v1/Room/get_info",
                    params={"room_id": raw_room_id},
                    headers=room_headers,
                    allow_private=config.allow_private_urls,
                )
                r.raise_for_status()
                body = r.json() or {}
                if body.get("code") != 0 or not isinstance(body.get("data"), dict):
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=str(body.get("message") or body.get("msg") or "Bilibili 直播间信息获取失败"),
                    )
                data = body["data"]
                real_room_id = str(data.get("room_id") or raw_room_id)
                uid = data.get("uid")
                title = data.get("title")
                live_status = data.get("live_status")
                online = data.get("online") if isinstance(data.get("online"), int) else None

                streamer_name: Optional[str] = None
                avatar_url: Optional[str] = None
                if uid:
                    try:
                        ru = get_with_validated_redirects(
                            client,
                            "https://api.live.bilibili.com/live_user/v1/Master/info",
                            params={"uid": str(uid)},
                            headers=room_headers,
                            allow_private=config.allow_private_urls,
                        )
                        if ru.status_code == 200:
                            uinfo = ((ru.json() or {}).get("data") or {}).get("info") or {}
                            if isinstance(uinfo, dict):
                                streamer_name = uinfo.get("uname")
                                face = uinfo.get("face")
                                if isinstance(face, str) and face.startswith(("http://", "https://")):
                                    avatar_url = face
                    except Exception:
                        pass

                if live_status != 1:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        viewer_count=online,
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
                        viewer_count=online,
                        headers={"User-Agent": PC_UA, "Referer": f"https://live.bilibili.com/{real_room_id}"},
                        engine=self.engine_name,
                        error=None,
                    )

                rp = get_with_validated_redirects(
                    client,
                    "https://api.live.bilibili.com/xlive/web-room/v2/index/getRoomPlayInfo",
                    params={
                        "room_id": real_room_id,
                        "protocol": "0,1",
                        "format": "0,1,2",
                        "codec": "0,1",
                        "qn": "10000",
                        "platform": "web",
                        "ptype": "8",
                        "dolby": "5",
                        "panorama": "1",
                    },
                    headers=room_headers,
                    allow_private=config.allow_private_urls,
                )
                rp.raise_for_status()
                pdata = (rp.json() or {}).get("data") or {}
                streams = ((pdata.get("playurl_info") or {}).get("playurl") or {}).get("stream") or []

                stream_url: Optional[str] = None
                candidates = []
                for st in streams:
                    proto = st.get("protocol_name") or ""
                    for fmt in st.get("format") or []:
                        fmt_name = fmt.get("format_name") or ""
                        for codec in fmt.get("codec") or []:
                            base_url = codec.get("base_url") or ""
                            for uinfo in codec.get("url_info") or []:
                                host_u = uinfo.get("host") or ""
                                extra = uinfo.get("extra") or ""
                                if host_u and base_url:
                                    full = f"{host_u}{base_url}{extra}"
                                    prio = 0 if (proto == "http_stream" and fmt_name == "flv") else (1 if fmt_name == "ts" else 2)
                                    candidates.append((prio, full))
                if candidates:
                    candidates.sort(key=lambda x: x[0])
                    stream_url = candidates[0][1]

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=bool(stream_url),
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    viewer_count=online,
                    stream_url=stream_url,
                    headers={"User-Agent": PC_UA, "Referer": f"https://live.bilibili.com/{real_room_id}"},
                    engine=self.engine_name,
                    error=None if stream_url else "Bilibili 直播流地址为空",
                )
        except Exception as exc:
            logger.warning("live stream check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="直播流获取失败，请稍后重试",
            )
