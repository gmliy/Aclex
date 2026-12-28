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
# Round-robin cursor across authenticated cookies so multi-account pools spread
# traffic evenly instead of burning one account to rate-limit before rotating.
_KS_RR_CURSOR = 0
# Per-cookie (cookie signature -> cooldown-until timestamp) WAF cooldowns, so
# one rate-limited account never poisons the whole pool. Keyed by the hash of
# that account's live cookies; "anon" means the cookieless Chrome session.
_KS_COOLDOWN_BY_COOKIE: "Dict[str, float]" = {}
# How long a single authenticated cookie stays benched after "请求过快".
_KS_COOKIE_COOLDOWN_SECONDS = 600.0
# How long a single cookie stays benched after triggering slider captcha (400002)
# so monitor polls stop hammering an account that needs manual verification.
_KS_CAPTCHA_COOLDOWN_SECONDS = 900.0
# Per-cookie block set when *that* account triggers slider captcha (400002).
_KS_COOKIE_CAPTCHA_UNTIL: "Dict[str, float]" = {}
# Legacy IP-level block for the anonymous session (when no usable cookie at all).
_KS_ANON_BLOCKED_UNTIL = 0.0
_KS_ANON_BLOCKED_TTL = 1800.0
_KS_MIN_INTERVAL_SECONDS = 4.0
_KS_ANON_RATE_LIMIT_COOLDOWN = 25.0
_KS_AUTH_WAF_COOLDOWN = 60.0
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


def _ks_room_missing(item: Dict[str, Any]) -> bool:
    """True when live.kuaishou.com reports errorType 22 with no author identity.

    A real streamer page always carries a populated ``author`` block (name/id)
    even when offline (errorType is null or 22 with author data). When the
    /u/<id> target does not exist — a numeric app UID pasted instead of the
    streamer's principal ID / share link, or a deleted account — Kuaishou
    returns errorType 22 together with an empty author block. Without this
    distinction such rooms are silently reported "offline" forever and the
    user never learns the ID is wrong.
    """
    if not isinstance(item, dict) or item.get("isLiving"):
        return False
    err = item.get("errorType")
    if not isinstance(err, dict) or err.get("type") != 22:
        return False
    author = item.get("author")
    if not isinstance(author, dict):
        return True
    return not (str(author.get("name") or "").strip() or str(author.get("id") or "").strip())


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


def get_cookie_pool_status(labeled_cookie_files: List[Tuple[str, str]]) -> Dict[str, Any]:
    """Return a non-sensitive per-account cooldown & captcha status snapshot
    for the user's Kuaishou live cookie pool.
    """
    now = time.monotonic()
    items: List[Dict[str, Any]] = []
    active_count = 0
    cooldown_count = 0
    captcha_count = 0
    for label, cf in labeled_cookie_files:
        ck, has_auth = _parse_live_cookies(cf)
        if not has_auth or not ck:
            items.append(
                {
                    "label": label,
                    "has_live_auth": False,
                    "status": "no_live_auth",
                    "cooldown_remaining_seconds": 0,
                    "captcha_remaining_seconds": 0,
                }
            )
            continue
        sig = hashlib.sha256(
            json.dumps(sorted(ck.items()), ensure_ascii=False).encode("utf-8")
        ).hexdigest()[:16]
        cap_rem = max(0, int(_KS_COOKIE_CAPTCHA_UNTIL.get(sig, 0.0) - now))
        cd_rem = max(0, int(_KS_COOLDOWN_BY_COOKIE.get(sig, 0.0) - now))
        if cap_rem > 0:
            status = "captcha_cooldown"
            captcha_count += 1
        elif cd_rem > 0:
            status = "rate_limit_cooldown"
            cooldown_count += 1
        else:
            status = "active"
            active_count += 1
        items.append(
            {
                "label": label,
                "has_live_auth": True,
                "status": status,
                "cooldown_remaining_seconds": max(cd_rem, cap_rem),
                "captcha_remaining_seconds": cap_rem,
            }
        )
    anon_rem = max(0, int(_KS_ANON_BLOCKED_UNTIL - now))
    return {
        "total": len(items),
        "active": active_count,
        "rate_limited": cooldown_count,
        "captcha_blocked": captcha_count,
        "anon_blocked_remaining_seconds": anon_rem,
        "accounts": items,
    }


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
    # Rotate through every user-supplied live cookie when one account is
    # rate-limited ("请求过快") instead of burning a single session.
    cookie_pool: bool = True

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

    def _cookie_cooldown_until(self, cookie_sig: str, now: float) -> float:
        """Return the cooldown-until timestamp for a single cookie signature (including captcha & anon blocks)."""
        until = max(
            _KS_COOLDOWN_BY_COOKIE.get(cookie_sig, 0.0),
            _KS_COOKIE_CAPTCHA_UNTIL.get(cookie_sig, 0.0),
        )
        if cookie_sig == "anon":
            until = max(until, _KS_ANON_BLOCKED_UNTIL)
        return until

    def _mark_cookie_cooldown(self, cookie_sig: str, seconds: float) -> None:
        """Bench a single cookie so later checks skip it until it cools down."""
        global _KS_ANON_BLOCKED_UNTIL
        now = time.monotonic()
        until = now + seconds
        _KS_COOLDOWN_BY_COOKIE[cookie_sig] = max(_KS_COOLDOWN_BY_COOKIE.get(cookie_sig, 0.0), until)
        if cookie_sig == "anon":
            _KS_ANON_BLOCKED_UNTIL = max(_KS_ANON_BLOCKED_UNTIL, until)
        # Keep the dicts from growing without bound.
        stale = [k for k, v in _KS_COOLDOWN_BY_COOKIE.items() if v <= now]
        for k in stale:
            _KS_COOLDOWN_BY_COOKIE.pop(k, None)
        stale_cap = [k for k, v in _KS_COOKIE_CAPTCHA_UNTIL.items() if v <= now]
        for k in stale_cap:
            _KS_COOKIE_CAPTCHA_UNTIL.pop(k, None)

    def _fetch_live_state(
        self,
        principal_id: str,
        headers: Dict[str, str],
        cookie_candidates: List[Tuple[str, Dict[str, str], bool]],
    ) -> Tuple[Optional[Dict[str, Any]], Optional[str]]:
        """Fetch live.kuaishou.com room __INITIAL_STATE__ with single-flight pacing,
        round-robin distribution across authenticated cookies, and per-cookie WAF cooldown.

        ``cookie_candidates`` is a list of ``(cookie_sig, cookies, has_live_auth)``
        tuples. Authenticated cookies are rotated round-robin so traffic spreads
        evenly across the pool instead of hammering a single account; any cookie
        that returns ``请求过快`` (errorType 2) or slider captcha (400002) is
        benched per-signature, and the anonymous session is also subject to
        cooldown when rate-limited so we never flood live.kuaishou.com after
        every account is already benched.
        """
        global _KS_LAST_FETCH_TS, _KS_ANON_BLOCKED_UNTIL, _KS_RR_CURSOR

        # Fast-path cache check per (cookie, room) before acquiring the lock.
        now = time.monotonic()
        for cookie_sig, _, _ in cookie_candidates:
            state_key = (cookie_sig, principal_id)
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
            # Double-check per-cookie cache after acquiring single-flight lock
            # (deduplicates concurrent room checks & monitor->record).
            now = time.monotonic()
            for cookie_sig, _, _ in cookie_candidates:
                state_key = (cookie_sig, principal_id)
                cached_state = _ks_cache_get(_KS_STATE_CACHE, state_key, _KS_STATE_CACHE_TTL)
                if cached_state is not None:
                    return cached_state, None

            # Drop any candidate (authenticated OR anonymous) currently in cooldown.
            active_auth = [
                (sig, ck, auth)
                for sig, ck, auth in cookie_candidates
                if sig != "anon" and now >= self._cookie_cooldown_until(sig, now)
            ]
            active_anon = [
                (sig, ck, auth)
                for sig, ck, auth in cookie_candidates
                if sig == "anon" and now >= self._cookie_cooldown_until(sig, now)
            ]
            # Round-robin across active authenticated cookies so requests spread
            # evenly across the pool; keep anon strictly as last resort.
            if len(active_auth) > 1:
                offset = _KS_RR_CURSOR % len(active_auth)
                active_auth = active_auth[offset:] + active_auth[:offset]
            active_candidates = active_auth + active_anon
            if not active_candidates:
                # Every cookie (including anon) is benched; report how long until
                # the earliest one recovers without sending another request.
                earliest = min(
                    (self._cookie_cooldown_until(sig, now) for sig, _, _ in cookie_candidates),
                    default=now,
                )
                wait = max(0.0, earliest - now)
                return (
                    None,
                    f"全部快手 Cookie 均处于限流冷却中，约 {int(wait)} 秒后自动恢复，建议将检测间隔调大至 120 秒以上",
                )

            if active_auth:
                _KS_RR_CURSOR = (_KS_RR_CURSOR + 1) % 1_000_000

            last_error: Optional[str] = None
            for idx, (cookie_sig, cand_cookies, has_live_auth) in enumerate(active_candidates):
                # Enforce minimum spacing between upstream live.kuaishou.com requests
                # to avoid IP rate-limiting across cookie rotation.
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

                state_key = (cookie_sig, principal_id)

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
                            _ks_cache_put(_KS_STATE_CACHE, state_key, state, _KS_STATE_CACHE_MAX)
                            return state, None

                        is_captcha = err_code == 400002 or "滑块" in err_title or "验证" in err_title
                        # Slider captcha on one account: bench that cookie and try the rest.
                        if is_captcha:
                            _KS_COOKIE_CAPTCHA_UNTIL[cookie_sig] = time.monotonic() + _KS_CAPTCHA_COOLDOWN_SECONDS
                            self._mark_cookie_cooldown(cookie_sig, _KS_CAPTCHA_COOLDOWN_SECONDS)
                            remaining_cands = len(active_candidates) - (idx + 1)
                            logger.warning(
                                "kuaishou cookie %s triggered captcha (code=%s), benching %.0fs (remaining=%d)",
                                cookie_sig[:8],
                                err_code,
                                _KS_CAPTCHA_COOLDOWN_SECONDS,
                                remaining_cands,
                            )
                            if idx + 1 < len(active_candidates):
                                last_error = f"快手触发人机验证（{err_title}），已自动切换到下一个 Cookie"
                                continue
                            last_error = (
                                f"快手触发人机验证（{err_title}）：请在浏览器打开 live.kuaishou.com 完成滑块验证，"
                                "或检查当前服务器 IP 是否触发风控"
                            )
                            return None, last_error

                        if err_code == 2 or "过快" in err_title:
                            # Bench THIS cookie only, keep rotating to the next account.
                            cooldown_sec = _KS_ANON_BLOCKED_TTL if cookie_sig == "anon" else _KS_COOKIE_COOLDOWN_SECONDS
                            self._mark_cookie_cooldown(cookie_sig, cooldown_sec)
                            remaining_cands = len(active_candidates) - (idx + 1)
                            logger.warning(
                                "kuaishou cookie %s hit rate limit (code=%s), benching %.0fs (remaining=%d)",
                                cookie_sig[:8],
                                err_code,
                                cooldown_sec,
                                remaining_cands,
                            )
                            last_error = f"快手请求过快（{err_title}），已自动切换到下一个 Cookie"
                            if idx + 1 < len(active_candidates):
                                continue
                            # Last candidate also rate-limited: report earliest recovery across the pool.
                            cur_now = time.monotonic()
                            earliest = min(
                                (self._cookie_cooldown_until(sig, cur_now) for sig, _, _ in cookie_candidates),
                                default=cur_now + _KS_COOKIE_COOLDOWN_SECONDS,
                            )
                            wait = max(0.0, earliest - cur_now)
                            return (
                                None,
                                f"快手请求过快（{err_title}），所有 Cookie 均处于限流冷却中，约 {int(wait)} 秒后自动恢复，"
                                "建议将检测间隔调大至 120 秒以上",
                            )

                        if not has_live_auth:
                            last_error = (
                                f"快手直播站风控限流（{err_title}）：请配置有效的 live.kuaishou.com 登录 Cookie 并调大检测间隔"
                            )
                            if cookie_sig != "anon":
                                self._mark_cookie_cooldown(cookie_sig, _KS_COOKIE_COOLDOWN_SECONDS)
                            else:
                                self._mark_cookie_cooldown("anon", _KS_ANON_RATE_LIMIT_COOLDOWN)
                            if idx + 1 < len(active_candidates):
                                continue
                            return None, last_error

                        last_error = (
                            f"快手风控限流（{err_title}），已临时冷却当前账号，建议将检测间隔调大至 120 秒以上"
                        )
                        self._mark_cookie_cooldown(cookie_sig, _KS_AUTH_WAF_COOLDOWN)
                        if idx + 1 < len(active_candidates):
                            continue
                        return None, last_error

                _ks_cache_put(_KS_STATE_CACHE, state_key, state, _KS_STATE_CACHE_MAX)
                return state, None

            return None, last_error
        finally:
            _KS_FETCH_LOCK.release()

    def check_live(
        self,
        room_url: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
        need_stream: bool = True,
        cookie_files: Optional[List[str]] = None,
    ) -> LiveStreamInfo:
        # Total deadline across resolve + status + stream requests/retries.
        with deadline_scope(config.parse_timeout_seconds):
            return self._check_live_inner(
                room_url, quality=quality, cookie_file=cookie_file, cookie_files=cookie_files
            )

    def _check_live_inner(
        self,
        room_url: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
        cookie_files: Optional[List[str]] = None,
    ) -> LiveStreamInfo:
        cleaned_url = _extract_url(room_url)
        safe_url = validate_external_url(cleaned_url, allow_private=config.allow_private_urls)

        # Build the cookie-pool candidate list: every user-supplied live cookie
        # (newest first), each keyed by its own signature so rate-limit benching
        # is per-account. The cookieless anonymous session is always the last
        # resort so a flagged account never blocks detection entirely.
        cookie_candidates: List[Tuple[str, Dict[str, str], bool]] = []
        if cookie_files:
            for cf in cookie_files:
                ck, has_auth = _parse_live_cookies(cf)
                sig = (
                    hashlib.sha256(
                        json.dumps(sorted(ck.items()), ensure_ascii=False).encode("utf-8")
                    ).hexdigest()[:16]
                    if has_auth and ck
                    else "anon"
                )
                # Avoid duplicate identical cookies in the pool.
                if any(existing[0] == sig for existing in cookie_candidates):
                    continue
                cookie_candidates.append((sig, ck, has_auth))
        elif cookie_file:
            live_cookies, has_live_auth = _parse_live_cookies(cookie_file)
            sig = (
                hashlib.sha256(
                    json.dumps(sorted(live_cookies.items()), ensure_ascii=False).encode("utf-8")
                ).hexdigest()[:16]
                if has_live_auth and live_cookies
                else "anon"
            )
            cookie_candidates.append((sig, live_cookies, has_live_auth))

        # Put authenticated cookies first; anonymous cookieless session last.
        cookie_candidates.sort(key=lambda c: (not c[2], c[0] == "anon"))
        cookie_candidates.append(("anon", {}, False))
        # De-duplicate the trailing anonymous entry if already present.
        seen: set = set()
        deduped: List[Tuple[str, Dict[str, str], bool]] = []
        for sig, ck, auth in cookie_candidates:
            if sig in seen:
                continue
            seen.add(sig)
            deduped.append((sig, ck, auth))
        cookie_candidates = deduped

        primary_sig = cookie_candidates[0][0] if cookie_candidates else "anon"
        headers = {"User-Agent": PC_UA, "Referer": "https://live.kuaishou.com/"}

        try:
            with httpx.Client(
                follow_redirects=False,
                timeout=httpx.Timeout(15.0, connect=10.0),
                headers=headers,
            ) as resolve_client:
                principal_id = self._resolve_principal_id(resolve_client, safe_url, cookie_sig=primary_sig)
            if not principal_id:
                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=False,
                    engine=self.engine_name,
                    error="无法从快手链接中提取主播 ID，请使用快手直播间或主播主页分享链接",
                )

            state, err_msg = self._fetch_live_state(principal_id, headers, cookie_candidates)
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
                if _ks_room_missing(item):
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=(
                            "快手直播间不存在或主播 ID 无效：快手直播站未收录该 ID"
                            "（App 内的数字 UID 不能直接当作直播间地址使用）。"
                            "请在快手 App 打开该主播主页，通过「分享 → 复制链接」取得链接后重新添加"
                        ),
                    )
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
