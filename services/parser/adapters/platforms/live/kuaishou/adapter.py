from __future__ import annotations

import hashlib
from collections import OrderedDict
import json
import logging
import re
import secrets
import threading
import time
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import urljoin, urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import build_cookie_jar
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
INITIAL_STATE_RE = re.compile(r"window\.__INITIAL_STATE__\s*=\s*(\{.*?\});\s*(?:\(function|</script>)", re.S)
LIVE_AUTH_COOKIE_KEYS = {
    "kuaishou.live.bfb1s",
    "kuaishou.live.web_st",
    "kuaishou.live.web_ph",
    "kuaishou.live.web.at",
    "kuaishou.server.web_st",
    "kuaishou.server.web_ph",
    "passToken",
}

# Module-level single-flight lock, pacing, and short-TTL caches to prevent
# live_monitor -> auto_record double-fetches and concurrent room bursts from triggering Kuaishou WAF.
_KS_FETCH_LOCK = threading.Lock()
_KS_LAST_FETCH_TS = 0.0
_KS_RATE_LIMIT_UNTIL = 0.0
_KS_RATE_LIMIT_ERROR: Optional[str] = None
_KS_RATE_LIMIT_COOKIE_SIG: Optional[str] = None
_KS_MIN_INTERVAL_SECONDS = 4.0
_KS_ANON_RATE_LIMIT_COOLDOWN = 25.0
_KS_AUTH_WAF_COOLDOWN = 60.0
# How long to deprioritize the anonymous session after it gets IP-level
# rate-limited ("请求过快", errorType type 2). The user's authenticated live
# cookie usually keeps working, so checks should go cookie-first meanwhile.
_KS_ANON_BLOCKED_TTL = 1800.0
_KS_ANON_BLOCKED_UNTIL = 0.0
# Caches are bounded LRU and keyed by cookie signature: an authenticated
# room state (which embeds stream URLs minted for that user's cookie) must
# never be served to another user, and neither cache may grow without limit.
_KS_CACHE_LOCK = threading.Lock()
_KS_STATE_CACHE: "OrderedDict[Tuple[str, str], Tuple[float, Dict[str, Any]]]" = OrderedDict()
_KS_STATE_CACHE_TTL = 30.0
_KS_STATE_CACHE_MAX = 128
_KS_PRINCIPAL_CACHE: "OrderedDict[Tuple[str, str], Tuple[float, str]]" = OrderedDict()
_KS_PRINCIPAL_CACHE_TTL = 3600.0
_KS_PRINCIPAL_CACHE_MAX = 512


def _ks_cache_get(cache, key, ttl):
    now = time.monotonic()
    with _KS_CACHE_LOCK:
        cached = cache.get(key)
        if cached is None:
            return None
        if now - cached[0] >= ttl:
            cache.pop(key, None)
            return None
        cache.move_to_end(key)
        return cached[1]


def _ks_cache_put(cache, key, value, max_entries):
    with _KS_CACHE_LOCK:
        cache[key] = (time.monotonic(), value)
        cache.move_to_end(key)
        while len(cache) > max_entries:
            cache.popitem(last=False)


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _parse_live_cookies(cookie_file: Optional[str]) -> Tuple[Dict[str, str], bool]:
    """Parse cookie file scoped for live.kuaishou.com and detect if live-site auth cookies are present."""
    cookies: Dict[str, str] = {}
    has_live_auth = False
    if not cookie_file:
        return cookies, has_live_auth
    try:
        with open(cookie_file, "r", encoding="utf-8", errors="ignore") as f:
            content = f.read().strip()
    except OSError:
        return cookies, has_live_auth
    if not content:
        return cookies, has_live_auth

    parsed_netscape = False
    domain_ranks: Dict[str, int] = {}
    for line in content.splitlines():
        line = line.strip()
        if not line:
            continue
        if line[:10].lower() == "#httponly_":
            line = line[10:]
        elif line.startswith("#"):
            continue
        parts = line.split("\t")
        if len(parts) >= 7:
            parsed_netscape = True
            raw_domain = parts[0].strip().lower()
            domain = raw_domain.lstrip(".")
            name, val = parts[5].strip(), parts[6].strip()
            if not name:
                continue
            # Keep only cookies that apply to live.kuaishou.com (exclude www.kuaishou.com-only cookies).
            # Prefer more specific domains (live.kuaishou.com > .live.kuaishou.com > .kuaishou.com)
            # so a parent-domain `did` from .kuaishou.com never overwrites live.kuaishou.com's `did`.
            if domain in ("kuaishou.com", "live.kuaishou.com"):
                if raw_domain == "live.kuaishou.com":
                    rank = 3
                elif domain == "live.kuaishou.com":
                    rank = 2
                else:
                    rank = 1
                if rank >= domain_ranks.get(name, 0):
                    cookies[name] = val
                    domain_ranks[name] = rank
                if name in LIVE_AUTH_COOKIE_KEYS or (
                    domain == "live.kuaishou.com" and name not in ("did", "didv", "ktrace-context")
                ):
                    has_live_auth = True
    if parsed_netscape:
        return cookies, has_live_auth

    for pair in content.split(";"):
        if "=" in pair:
            k, v = pair.split("=", 1)
            name = k.strip()
            if name:
                cookies[name] = v.strip()
                if name in LIVE_AUTH_COOKIE_KEYS:
                    has_live_auth = True
    return cookies, has_live_auth


def _select_kuaishou_stream(live_stream: Dict[str, Any], quality: str = "best") -> Optional[str]:
    if not isinstance(live_stream, dict):
        return None
    play_urls = live_stream.get("playUrls") or {}
    # Prefer h264 over hevc for broadest FFmpeg/player compatibility
    for codec_key in ("h264", "hevc"):
        codec_block = play_urls.get(codec_key)
        if not isinstance(codec_block, dict):
            continue
        adapt = codec_block.get("adaptationSet") or {}
        reps = adapt.get("representation") or []
        if isinstance(reps, list) and reps:
            q_lower = (quality or "best").strip().lower()
            if q_lower and q_lower != "best":
                for rep in reps:
                    if isinstance(rep, dict) and q_lower in str(rep.get("name") or "").lower():
                        u = rep.get("url")
                        if isinstance(u, str) and u.startswith("http"):
                            return u
            # Sort by bitrate descending
            valid_reps = [r for r in reps if isinstance(r, dict) and isinstance(r.get("url"), str) and r["url"].startswith("http")]
            if valid_reps:
                valid_reps.sort(key=lambda r: int(r.get("bitrate") or 0), reverse=True)
                return valid_reps[0]["url"]

    for fallback_key in ("hlsPlayUrl", "url"):
        u = live_stream.get(fallback_key)
        if isinstance(u, str) and u.startswith("http"):
            return u
    return None


class KuaishouLiveAdapter(BasePlatformAdapter):
    code = "kuaishou"
    name = "Kuaishou Live"
    media_type = "live"
    engine_name = "kuaishou-native"
    version = "1.1.0"
    domains = ["live.kuaishou.com", "kuaishou.com", "v.kuaishou.com", "c.kuaishou.com"]
    capabilities = {"live_status": True, "live_record": True, "cookie_recommended": True}

    def _resolve_principal_id(
        self, client: httpx.Client, url: str, cookie_sig: str = "anon"
    ) -> Optional[str]:
        cache_key = (cookie_sig or "anon", hashlib.sha256(url.encode("utf-8")).hexdigest()[:16])
        cached_pid = _ks_cache_get(_KS_PRINCIPAL_CACHE, cache_key, _KS_PRINCIPAL_CACHE_TTL)
        if cached_pid:
            return cached_pid

        parsed = urlparse(url)
        host = (parsed.hostname or "").lower()

        # Follow short link v.kuaishou.com -> c.kuaishou.com/fw/user/<id> or live.kuaishou.com/u/<id>
        resolved_url = url
        if host == "v.kuaishou.com" or host.endswith(".v.kuaishou.com"):
            r = request_capped(client, "GET", url, max_bytes=65536, truncate=True, headers={"User-Agent": MOBILE_UA})
            loc = r.headers.get("location")
            if loc:
                # Validate the redirect target before trusting/requesting it (SSRF).
                resolved_url = validate_external_url(urljoin(url, loc), allow_private=config.allow_private_urls)
            else:
                r2 = get_with_validated_redirects(client, url, allow_private=config.allow_private_urls, headers={"User-Agent": MOBILE_UA})
                resolved_url = str(r2.url)
            parsed = urlparse(resolved_url)

        path = parsed.path or ""
        for pat in (
            r"/u/([A-Za-z0-9_\-]+)",
            r"/profile/([A-Za-z0-9_\-]+)",
            r"/fw/user/([A-Za-z0-9_\-]+)",
            r"/fw/live/([A-Za-z0-9_\-]+)",
            r"/user/([A-Za-z0-9_\-]+)",
        ):
            m = re.search(pat, path)
            if m:
                pid = m.group(1)
                _ks_cache_put(_KS_PRINCIPAL_CACHE, cache_key, pid, _KS_PRINCIPAL_CACHE_MAX)
                return pid
        return None

    def _fetch_live_state(
        self,
        principal_id: str,
        headers: Dict[str, str],
        cookie_candidates: List[Dict[str, str]],
        has_live_auth: bool = False,
        cookie_sig: str = "",
    ) -> Tuple[Optional[Dict[str, Any]], Optional[str]]:
        """Fetch live.kuaishou.com room __INITIAL_STATE__ with single-flight caching, pacing, and WAF cooldown."""
        global _KS_LAST_FETCH_TS, _KS_RATE_LIMIT_UNTIL, _KS_RATE_LIMIT_ERROR, _KS_RATE_LIMIT_COOKIE_SIG
        global _KS_ANON_BLOCKED_UNTIL

        state_key = (cookie_sig or "anon", principal_id)
        # Fast-path cache check before acquiring lock
        cached_state = _ks_cache_get(_KS_STATE_CACHE, state_key, _KS_STATE_CACHE_TTL)
        if cached_state is not None:
            return cached_state, None

        # Single-flight lock wait is bounded by the caller's deadline: a
        # queue of room checks must not park this thread for minutes.
        remaining = deadline_remaining()
        if remaining is not None and remaining <= 0:
            return None, "快手直播检测超时，请稍后重试"
        acquired = _KS_FETCH_LOCK.acquire(timeout=remaining if remaining is not None else -1)
        if not acquired:
            return None, "快手直播检测排队超时，请稍后重试"
        try:
            # Double-check cache after acquiring single-flight lock (deduplicates concurrent room checks & monitor->record)
            now = time.monotonic()
            cached_state = _ks_cache_get(_KS_STATE_CACHE, state_key, _KS_STATE_CACHE_TTL)
            if cached_state is not None:
                return cached_state, None

            # If the user updated their cookie, clear any previous cooldown immediately.
            if cookie_sig != _KS_RATE_LIMIT_COOKIE_SIG:
                _KS_RATE_LIMIT_UNTIL = 0.0
                _KS_RATE_LIMIT_ERROR = None
                _KS_RATE_LIMIT_COOKIE_SIG = cookie_sig

            # Avoid hammering live.kuaishou.com during an active WAF/rate-limit cooldown window.
            if now < _KS_RATE_LIMIT_UNTIL and _KS_RATE_LIMIT_ERROR:
                return None, _KS_RATE_LIMIT_ERROR

            last_error: Optional[str] = None
            for idx, cand_cookies in enumerate(cookie_candidates):
                # Enforce minimum spacing between upstream live.kuaishou.com requests to avoid IP rate-limiting
                wait_sec = _KS_MIN_INTERVAL_SECONDS - (time.monotonic() - _KS_LAST_FETCH_TS)
                if wait_sec > 0:
                    remaining = deadline_remaining()
                    if remaining is not None:
                        if remaining <= 0:
                            return None, "快手直播检测超时，请稍后重试"
                        wait_sec = min(wait_sec, remaining)
                    time.sleep(wait_sec)
                    remaining = deadline_remaining()
                    if remaining is not None and remaining <= 0:
                        return None, "快手直播检测超时，请稍后重试"
                _KS_LAST_FETCH_TS = time.monotonic()

                r = None
                try:
                    # Use Chrome TLS impersonation (curl_cffi) so live.kuaishou.com does not
                    # fingerprint Python's httpx TLS handshake and trigger WAF/captcha.
                    r = impersonate_request(
                        "GET",
                        f"https://live.kuaishou.com/u/{principal_id}",
                        headers={"Referer": "https://live.kuaishou.com/"},
                        cookies=cand_cookies or None,
                        default_cookie_domain=".kuaishou.com",
                        timeout=20.0,
                        retry_statuses=(429, 502, 503, 504),
                    )
                except Exception as exc:
                    logger.warning("kuaishou live page request failed: %s", redact_text(str(exc)))
                    last_error = "快手直播页请求失败，请稍后重试"
                    continue

                if r is None or r.status_code != 200:
                    code = r.status_code if r is not None else "unknown"
                    last_error = f"快手直播页请求失败 (HTTP {code})"
                    continue

                m = INITIAL_STATE_RE.search(r.text)
                if not m:
                    last_error = "未能解析快手直播页状态（可能需要配置有效快手 Cookie 或触发了风控验证）"
                    continue

                try:
                    raw_json = re.sub(r":\s*undefined\b", ":null", m.group(1))
                    state = json.loads(raw_json)
                except Exception:
                    last_error = "快手直播页状态 JSON 解析失败"
                    continue

                play_list = (state.get("liveroom") or {}).get("playList") or []
                if play_list and isinstance(play_list[0], dict):
                    err_type = play_list[0].get("errorType")
                    if isinstance(err_type, dict) and err_type.get("title"):
                        err_title = str(err_type.get("title") or "").strip()
                        err_code = err_type.get("type")
                        # Kuaishou returns errorType.type == 22 ("错误代码22", "浏览其他内容") when
                        # a streamer is currently offline (not streaming). Treat this as a clean
                        # offline state instead of a WAF error or cooldown.
                        if err_code == 22 or err_title == "错误代码22":
                            _KS_RATE_LIMIT_UNTIL = 0.0
                            _KS_RATE_LIMIT_ERROR = None
                            _ks_cache_put(_KS_STATE_CACHE, state_key, state, _KS_STATE_CACHE_MAX)
                            return state, None

                        is_captcha = err_code == 400002 or "滑块" in err_title or "验证" in err_title
                        # If an authenticated cookie triggered slider captcha (400002), try the
                        # remaining candidate (anonymous Chrome session) before failing.
                        if is_captcha and idx + 1 < len(cookie_candidates):
                            last_error = f"快手触发人机验证（{err_title}），已自动尝试匿名检测"
                            continue

                        if err_code == 2 or "过快" in err_title:
                            last_error = f"快手请求过快（{err_title}），请将检测间隔调大至 60 秒以上"
                            # Anonymous request hit IP-level rate limiting. If a
                            # user-supplied cookie is available as the next candidate,
                            # keep trying: the authenticated session usually still
                            # works. Only short-circuit when this was the last
                            # candidate. Remember the block so later checks go
                            # cookie-first instead of burning the anonymous request.
                            if not cand_cookies:
                                _KS_ANON_BLOCKED_UNTIL = time.monotonic() + _KS_ANON_BLOCKED_TTL
                            if idx + 1 < len(cookie_candidates):
                                continue
                            _KS_RATE_LIMIT_UNTIL = time.monotonic() + _KS_ANON_RATE_LIMIT_COOLDOWN
                        elif not has_live_auth:
                            last_error = (
                                f"快手直播站风控限流（{err_title}）：请在浏览器登录 https://live.kuaishou.com 后导出 Cookie 并保存"
                            )
                            _KS_RATE_LIMIT_UNTIL = time.monotonic() + _KS_ANON_RATE_LIMIT_COOLDOWN
                        elif is_captcha:
                            last_error = (
                                f"快手触发人机验证（{err_title}）：请在浏览器打开 live.kuaishou.com 完成滑块验证后重新导出 Cookie，"
                                "或检查当前服务器 IP 是否触发风控"
                            )
                            _KS_RATE_LIMIT_UNTIL = time.monotonic() + _KS_AUTH_WAF_COOLDOWN
                        else:
                            last_error = (
                                f"快手风控限流（{err_title}），请重新登录 live.kuaishou.com 导出 Cookie 或将检测间隔调大至 120 秒以上"
                            )
                            _KS_RATE_LIMIT_UNTIL = time.monotonic() + _KS_AUTH_WAF_COOLDOWN
                        _KS_RATE_LIMIT_ERROR = last_error
                        _KS_RATE_LIMIT_COOKIE_SIG = cookie_sig
                        return None, last_error

                _KS_RATE_LIMIT_UNTIL = 0.0
                _KS_RATE_LIMIT_ERROR = None
                _ks_cache_put(_KS_STATE_CACHE, state_key, state, _KS_STATE_CACHE_MAX)
                return state, None

            return None, last_error
        finally:
            _KS_FETCH_LOCK.release()

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        # Total deadline across resolve + status + stream requests/retries.
        with deadline_scope(config.parse_timeout_seconds):
            return self._check_live_inner(room_url, quality=quality, cookie_file=cookie_file)

    def _check_live_inner(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None
    ) -> LiveStreamInfo:
        cleaned_url = _extract_url(room_url)
        safe_url = validate_external_url(cleaned_url, allow_private=config.allow_private_urls)
        live_cookies, has_live_auth = _parse_live_cookies(cookie_file)
        cookie_sig = (
            hashlib.sha256(
                json.dumps(sorted(live_cookies.items()), ensure_ascii=False).encode("utf-8")
            ).hexdigest()[:16]
            if has_live_auth and live_cookies
            else "anon"
        )
        headers = {"User-Agent": PC_UA, "Referer": "https://live.kuaishou.com/"}

        try:
            with httpx.Client(
                follow_redirects=False,
                timeout=httpx.Timeout(15.0, connect=10.0),
                headers=headers,
            ) as resolve_client:
                principal_id = self._resolve_principal_id(resolve_client, safe_url, cookie_sig=cookie_sig)
            if not principal_id:
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=False,
                    engine=self.engine_name,
                    error="无法从快手链接中提取主播 ID，请使用快手直播间或主播主页分享链接",
                )

            # Try anonymous Chrome session first for public live rooms (avoids
            # flagged/captcha'd cookies), and fall back to authenticated live cookies
            # if anonymous fetch fails. If the anonymous session was recently
            # IP-rate-limited by Kuaishou ("请求过快"), go cookie-first instead so
            # checks keep working on the authenticated session.
            cookie_candidates: List[Dict[str, str]] = [{}]
            if has_live_auth and live_cookies:
                cookie_candidates.append(live_cookies)
            if time.monotonic() < _KS_ANON_BLOCKED_UNTIL and len(cookie_candidates) > 1:
                cookie_candidates.reverse()

            state, err_msg = self._fetch_live_state(
                principal_id, headers, cookie_candidates, has_live_auth=has_live_auth, cookie_sig=cookie_sig
            )
            if state is None:
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=False,
                    engine=self.engine_name,
                    error=err_msg or "未能解析快手直播页状态",
                )

            play_list = (state.get("liveroom") or {}).get("playList") or []
            if not play_list or not isinstance(play_list[0], dict):
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=False,
                    engine=self.engine_name,
                    error=None,
                )

            item = play_list[0]
            author = item.get("author") or {}
            streamer_name = author.get("name")
            avatar_url = author.get("avatar") or author.get("headurl") or author.get("headerUrl")
            if isinstance(avatar_url, str) and not avatar_url.startswith(("http://", "https://")):
                avatar_url = None
            live_stream = item.get("liveStream") or {}
            is_living = bool(item.get("isLiving"))
            caption = live_stream.get("caption") or (f"{streamer_name}的快手直播" if streamer_name else None)

            if not is_living:
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=False,
                    title=caption,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    engine=self.engine_name,
                    error=None,
                )

            stream_url = _select_kuaishou_stream(live_stream, quality)
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=bool(stream_url),
                title=caption,
                streamer_name=streamer_name,
                avatar_url=avatar_url,
                stream_url=stream_url,
                headers={"User-Agent": PC_UA, "Referer": f"https://live.kuaishou.com/u/{principal_id}"},
                engine=self.engine_name,
                error=None if stream_url else "快手直播流地址为空（可能需要有效 Cookie）",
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
