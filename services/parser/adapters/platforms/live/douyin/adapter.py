from __future__ import annotations

import json
import logging
import re
from typing import Any, Dict, Optional, Tuple
from urllib.parse import parse_qs, urljoin, urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import PLATFORM_COOKIE_DOMAINS, build_cookie_jar, parse_cookie_file_with_domains
from app.impersonate import impersonate_request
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
PACE_F_RE = re.compile(r'self\.__pace_f\.push\(\[1,"(.*?)"\]\)', re.S)


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _cookie_jar(cookie_file: Optional[str]) -> httpx.Cookies:
    """Domain-bound jar: cookies only ever go to douyin.com hosts, never
    to iesdouyin.com/amemv.com API hosts or a redirect target."""
    return build_cookie_jar(
        parse_cookie_file_with_domains(cookie_file), PLATFORM_COOKIE_DOMAINS["douyin"]
    )


def _parse_viewer_count(room: Dict[str, Any]) -> Optional[int]:
    stats = room.get("room_view_stats") or {}
    val = stats.get("display_value")
    if isinstance(val, int):
        return val
    raw = str(room.get("user_count_str") or "").strip()
    if raw.isdigit():
        return int(raw)
    return None


def _select_stream_url(stream_url: Dict[str, Any], quality: str = "best") -> Optional[str]:
    if not isinstance(stream_url, dict):
        return None
    flv_map = stream_url.get("flv_pull_url") or {}
    hls_map = stream_url.get("hls_pull_url_map") or {}
    q_upper = (quality or "best").strip().upper()
    pref_order = ["ORIGIN", "FULL_HD1", "HD1", "SD1", "SD2"]
    if q_upper and q_upper != "BEST":
        pref_order = [q_upper] + [k for k in pref_order if k != q_upper]

    for pool in (flv_map, hls_map):
        if isinstance(pool, dict):
            for key in pref_order:
                u = pool.get(key)
                if isinstance(u, str) and u.startswith("http"):
                    return u
            for u in pool.values():
                if isinstance(u, str) and u.startswith("http"):
                    return u

    for fallback_key in ("hls_pull_url", "rtmp_pull_url"):
        u = stream_url.get(fallback_key)
        if isinstance(u, str) and u.startswith("http"):
            return u
    return None


def _extract_room_info_from_html(html: str) -> Optional[Dict[str, Any]]:
    decoder = json.JSONDecoder()
    for ch in PACE_F_RE.findall(html):
        if "roomInfo" not in ch or ("id_str" not in ch and "stream_url" not in ch and "anchor" not in ch):
            continue
        try:
            decoded = json.loads('"' + ch + '"')
        except Exception:
            decoded = ch.replace('\\"', '"').replace("\\\\", "\\")
        start = 0
        while True:
            idx = decoded.find('"roomInfo":{', start)
            if idx < 0:
                break
            obj_start = idx + len('"roomInfo":')
            try:
                obj, _ = decoder.raw_decode(decoded, obj_start)
                if isinstance(obj, dict) and isinstance(obj.get("room"), dict) and obj["room"].get("id_str"):
                    return obj
            except Exception:
                pass
            start = obj_start
    # Fallback: match raw JSON roomInfo outside __pace_f if Douyin changes hydration format
    idx = (html or "").find('"roomInfo":{"room":')
    if idx >= 0:
        try:
            obj, _ = decoder.raw_decode(html, idx + len('"roomInfo":'))
            if isinstance(obj, dict) and isinstance(obj.get("room"), dict) and obj["room"].get("id_str"):
                return obj
        except Exception:
            pass
    return None


class DouyinLiveAdapter(BasePlatformAdapter):
    code = "douyin"
    name = "Douyin Live"
    media_type = "live"
    engine_name = "douyin-native"
    version = "1.1.0"
    domains = ["live.douyin.com", "douyin.com", "v.douyin.com", "iesdouyin.com", "webcast.amemv.com"]
    capabilities = {"live_status": True, "live_record": True, "cookie_recommended": False}

    def _resolve_target(
        self, client: httpx.Client, url: str
    ) -> Tuple[Optional[str], Optional[str], Optional[str]]:
        """Return (web_rid, room_id, fallback_nickname) from any Douyin URL."""
        parsed = urlparse(url)
        host = (parsed.hostname or "").lower()
        path = parsed.path or ""

        # Short link v.douyin.com -> read Location header directly without downloading target HTML
        if host == "v.douyin.com" or host.endswith(".v.douyin.com"):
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

        # Direct live.douyin.com/<web_rid>
        if host == "live.douyin.com":
            segs = [s for s in path.split("/") if s]
            if segs:
                return segs[0], None, None

        # Mobile live room reflow link: webcast.amemv.com/douyin/webcast/reflow/<room_id>
        m_reflow = re.search(r"/webcast/reflow/(\d+)", path)
        if m_reflow:
            return None, m_reflow.group(1), None

        # User profile URL: iesdouyin.com/share/user/<sec_uid> or douyin.com/user/<sec_uid>
        m_user = re.search(r"/(?:share/)?user/([A-Za-z0-9_\-]+)", path)
        sec_uid = m_user.group(1) if m_user else (parse_qs(parsed.query).get("sec_uid") or [None])[0]
        if sec_uid:
            r_info = get_with_validated_redirects(
                client,
                "https://www.iesdouyin.com/web/api/v2/user/info/",
                params={"sec_uid": sec_uid},
                headers={"User-Agent": MOBILE_UA},
                allow_private=config.allow_private_urls,
            )
            if r_info.status_code == 200:
                ui = (r_info.json() or {}).get("user_info") or {}
                nickname = ui.get("nickname")
                unique_id = str(ui.get("unique_id") or "").strip()
                short_id = str(ui.get("short_id") or "").strip()
                rid = unique_id if unique_id and unique_id != "0" else (short_id if short_id and short_id != "0" else None)
                if rid:
                    return rid, None, nickname
                return None, None, nickname

        # Fallback: numeric room_id in query string
        qs_room = (parse_qs(parsed.query).get("room_id") or [None])[0]
        if qs_room and str(qs_room).isdigit():
            return None, str(qs_room), None

        return None, None, None

    def _check_via_reflow(
        self, client: httpx.Client, room_id: str, orig_url: str, quality: str
    ) -> Optional[LiveStreamInfo]:
        r = get_with_validated_redirects(
            client,
            "https://webcast.amemv.com/webcast/room/reflow/info/",
            params={"type_id": "0", "live_id": "1", "room_id": room_id, "app_id": "1128"},
            headers={"User-Agent": MOBILE_UA},
            allow_private=config.allow_private_urls,
        )
        if r.status_code != 200:
            return None
        payload = r.json() or {}
        room = (payload.get("data") or {}).get("room")
        if not isinstance(room, dict):
            return None
        owner = room.get("owner") or {}
        avatar_url: Optional[str] = None
        if isinstance(owner, dict):
            for av_key in ("avatar_thumb", "avatar_medium", "avatar_large"):
                av = owner.get(av_key)
                if isinstance(av, dict):
                    urls = [u for u in (av.get("url_list") or []) if isinstance(u, str) and u.startswith("http")]
                    if urls:
                        avatar_url = urls[0]
                        break
        status = room.get("status")
        is_live = status == 2
        stream_url = _select_stream_url(room.get("stream_url") or {}, quality) if is_live else None
        return LiveStreamInfo(
            platform_code=self.code,
            room_url=orig_url,
            is_live=bool(is_live and stream_url),
            title=room.get("title"),
            streamer_name=owner.get("nickname"),
            avatar_url=avatar_url,
            viewer_count=_parse_viewer_count(room),
            stream_url=stream_url,
            headers={"User-Agent": PC_UA, "Referer": "https://live.douyin.com/"},
            engine=self.engine_name,
            error=None,
        )

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        # Total deadline across resolve + status + stream requests. A live
        # check is repeated on the room's interval, so cap it well below the
        # parse timeout: a stalled Douyin response should fail fast and let
        # the next scheduled check retry instead of occupying a worker.
        with deadline_scope(min(config.parse_timeout_seconds, 35)):
            return self._check_live_inner(room_url, quality=quality, cookie_file=cookie_file, need_stream=need_stream)

    def _check_live_inner(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        cleaned_url = _extract_url(room_url)
        safe_url = validate_external_url(cleaned_url, allow_private=config.allow_private_urls)
        cookies = _cookie_jar(cookie_file)

        try:
            with httpx.Client(
                follow_redirects=False,
                timeout=httpx.Timeout(15.0, connect=8.0),
                headers={"User-Agent": PC_UA, "Referer": "https://live.douyin.com/"},
                cookies=cookies,
            ) as client:
                web_rid, reflow_room_id, fallback_nickname = self._resolve_target(client, safe_url)

                if reflow_room_id and not web_rid:
                    reflow_info = self._check_via_reflow(client, reflow_room_id, safe_url, quality)
                    if reflow_info is not None:
                        return reflow_info

                if not web_rid:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        streamer_name=fallback_nickname,
                        engine=self.engine_name,
                        error="无法从该抖音链接解析出直播间号，请使用 live.douyin.com/房间号 或主播分享链接",
                    )

                # Ensure ttwid cookie exists for live.douyin.com so it returns full SSR roomInfo
                has_douyin_ttwid = any(
                    c.name == "ttwid" and ((c.domain or "").lstrip(".").lower() == "douyin.com" or (c.domain or "").lstrip(".").lower().endswith(".douyin.com"))
                    for c in client.cookies.jar
                )
                if not has_douyin_ttwid:
                    try:
                        get_with_validated_redirects(client, "https://live.douyin.com/", allow_private=config.allow_private_urls)
                    except (httpx.TimeoutException, httpx.ConnectError):
                        pass

                # Retry once on transient TLS handshake / read timeout (common on overseas routes),
                # falling back to curl_cffi Chrome TLS if Python OpenSSL stalls on handshake.
                r_live = None
                last_exc: Optional[Exception] = None
                for attempt in range(2):
                    try:
                        r_live = get_with_validated_redirects(client, f"https://live.douyin.com/{web_rid}", allow_private=config.allow_private_urls)
                        break
                    except (httpx.TimeoutException, httpx.ConnectError, httpx.RemoteProtocolError) as exc:
                        last_exc = exc
                        rem = deadline_remaining()
                        if attempt == 1 or (rem is not None and rem < 4.0):
                            break
                if r_live is None:
                    rem = deadline_remaining()
                    if rem is None or rem >= 4.0:
                        try:
                            cookie_entries = parse_cookie_file_with_domains(cookie_file) if cookie_file else None
                            r_live = impersonate_request(
                                "GET",
                                f"https://live.douyin.com/{web_rid}",
                                headers={"Referer": "https://live.douyin.com/"},
                                cookie_entries=cookie_entries or None,
                                default_cookie_domain=".douyin.com",
                                timeout=12.0,
                                retry_statuses=(429, 502, 503, 504),
                            )
                        except Exception as imp_exc:
                            last_exc = imp_exc
                if r_live is None:
                    assert last_exc is not None
                    raise last_exc
                if r_live.status_code != 200:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        streamer_name=fallback_nickname,
                        engine=self.engine_name,
                        error=f"抖音直播页请求失败 (HTTP {r_live.status_code})",
                    )

                room_info = _extract_room_info_from_html(r_live.text)
                if not room_info:
                    lower_html = (r_live.text or "").lower()
                    hit_waf = "验证码" in r_live.text or ("ttwid" in lower_html and len(r_live.text) < 20000) or ("verify" in lower_html and "captcha" in lower_html)
                    # If user cookies triggered Douyin anti-bot verification, retry once anonymously with a fresh ttwid.
                    if hit_waf and cookie_file:
                        try:
                            with httpx.Client(
                                follow_redirects=False,
                                timeout=httpx.Timeout(12.0, connect=6.0),
                                headers={"User-Agent": PC_UA, "Referer": "https://live.douyin.com/"},
                            ) as anon_client:
                                try:
                                    get_with_validated_redirects(anon_client, "https://live.douyin.com/", allow_private=config.allow_private_urls)
                                except (httpx.TimeoutException, httpx.ConnectError):
                                    pass
                                r_anon = get_with_validated_redirects(anon_client, f"https://live.douyin.com/{web_rid}", allow_private=config.allow_private_urls)
                                if r_anon.status_code == 200:
                                    anon_info = _extract_room_info_from_html(r_anon.text)
                                    if anon_info:
                                        room_info = anon_info
                                        hit_waf = False
                        except Exception:
                            pass
                    if not room_info:
                        if hit_waf:
                            return LiveStreamInfo(
                                platform_code=self.code,
                                room_url=safe_url,
                                is_live=False,
                                streamer_name=fallback_nickname,
                                engine=self.engine_name,
                                error="抖音触发风控验证，请更新抖音 Cookie 后重试",
                            )
                        # Room page loaded without active roomInfo -> streamer is offline or room closed
                        return LiveStreamInfo(
                            platform_code=self.code,
                            room_url=safe_url,
                            is_live=False,
                            streamer_name=fallback_nickname,
                            engine=self.engine_name,
                            error=None,
                        )

                room = room_info.get("room") or {}
                anchor = room_info.get("anchor") or room.get("owner") or {}
                avatar_url: Optional[str] = None
                if isinstance(anchor, dict):
                    for av_key in ("avatar_thumb", "avatar_medium", "avatar_large"):
                        av = anchor.get(av_key)
                        if isinstance(av, dict):
                            urls = [u for u in (av.get("url_list") or []) if isinstance(u, str) and u.startswith("http")]
                            if urls:
                                avatar_url = urls[0]
                                break
                status = room.get("status")
                is_live = status == 2
                stream_url = _select_stream_url(room.get("stream_url") or {}, quality) if is_live else None
                live_ok = bool(is_live) if not need_stream else bool(is_live and stream_url)
                err_msg = None
                if is_live and need_stream and not stream_url:
                    err_msg = "抖音直播中但未获取到拉流地址，请检查抖音 Cookie 是否有效"

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=live_ok,
                    title=room.get("title"),
                    streamer_name=anchor.get("nickname") or fallback_nickname,
                    avatar_url=avatar_url,
                    viewer_count=_parse_viewer_count(room),
                    stream_url=stream_url,
                    headers={"User-Agent": PC_UA, "Referer": "https://live.douyin.com/"},
                    engine=self.engine_name,
                    error=err_msg,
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
