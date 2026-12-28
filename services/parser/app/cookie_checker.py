from __future__ import annotations

import base64
import json
import logging
import os
import re
import socket
import time
from typing import Any, Dict, Iterable, List, Optional, Tuple, Union

import httpx

from app.impersonate import impersonate_request
from app.security import (
    deadline_scope,
    get_with_validated_redirects,
    is_blocked_ip,
    redact_text,
    request_capped,
    send_capped,
)

logger = logging.getLogger(__name__)

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

COOKIE_REQUIRED_PLATFORMS = {"bilibili", "douyin", "kuaishou", "instagram", "twitter"}

# Registrable domains a platform's cookies may be sent to. Cookies are bound
# to these domains in an httpx.Cookies jar so a redirect (or a look-alike
# short link) to any other host never receives the platform session.
PLATFORM_COOKIE_DOMAINS: Dict[str, Tuple[str, ...]] = {
    "kuaishou": ("kuaishou.com", "chenzhongtech.com"),
    "douyin": ("douyin.com",),
    "bilibili": ("bilibili.com",),
    "instagram": ("instagram.com",),
    "pixiv": ("pixiv.net",),
    "pinterest": ("pinterest.com",),
    "tiktok": ("tiktok.com",),
    "twitch": ("twitch.tv",),
    "twitter": ("twitter.com", "x.com"),
    "youtube": ("youtube.com",),
    "weibo": ("weibo.com", "weibo.cn"),
    "xiaohongshu": ("xiaohongshu.com", "rednote.com"),
    "pipixia": ("pipix.com",),
    "yy": ("yy.com",),
    "douyu": ("douyu.com",),
    "huya": "huya.com",
    "netease_cc": ("cc.163.com", "163.com"),
    "longzhu": ("longzhu.com",),
    "soop": ("sooplive.co.kr", "sooplive.com", "afreecatv.com"),
    "pandatv": ("pandalive.co.kr",),
    "inke": ("inke.cn",),
    "huajiao": ("huajiao.com",),
    "v6cn": ("6.cn",),
    "jiuxiu": ("9xiu.com",),
}

# (name, value, domain) -- domain is the Netscape domain field (leading dot
# preserved), or None for a raw "k=v; k2=v2" cookie string with no domain.
CookieEntry = Tuple[str, str, Optional[str]]

INITIAL_STATE_RE = re.compile(r"window\.__INITIAL_STATE__\s*=\s*(\{.*?\});\s*(?:\(function|</script>)", re.S)
IG_POLARIS_USERNAME_RE = re.compile(
    r'"PolarisViewer"\s*,\s*\[\s*\]\s*,\s*\{.{0,4000}?"username"\s*:\s*"([^"]+)"',
    re.S,
)


def _has_proxy_env() -> bool:
    return any(
        os.environ.get(k)
        for k in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy")
    )


def _check_kuaishou_www(entries: List[CookieEntry]) -> Optional[Dict[str, Any]]:
    """Validate Kuaishou main-site (www.kuaishou.com) session via GraphQL visionOwnerInfo."""
    jar = build_cookie_jar(entries, PLATFORM_COOKIE_DOMAINS["kuaishou"])
    payload = {
        "operationName": "visionOwnerInfo",
        "variables": {},
        "query": "query visionOwnerInfo { visionOwnerInfo { id name __typename } }",
    }
    base_headers = {
        "User-Agent": PC_UA,
        "Referer": "https://www.kuaishou.com/",
        "Origin": "https://www.kuaishou.com",
        "Content-Type": "application/json",
    }

    def _parse_resp(r: httpx.Response) -> Optional[Dict[str, Any]]:
        if r.status_code != 200:
            return None
        body = r.json() or {}
        owner = (body.get("data") or {}).get("visionOwnerInfo") or {}
        if isinstance(owner, dict):
            uname = str(owner.get("name") or "").strip()
            uid = str(owner.get("id") or "").strip()
            if uname or uid:
                return {
                    "valid": True,
                    "cookie_status": "valid",
                    "account": uname or uid,
                    "message": f"快手 Cookie 有效（已登录：{uname or uid}）",
                }
        return None

    # When no proxy is configured, try each resolved IPv4 directly with SNI preserved
    # because some www.kuaishou.com CDN IPs stall TLS handshakes on overseas routes.
    last_exc: Optional[Exception] = None
    if not _has_proxy_env():
        try:
            infos = socket.getaddrinfo("www.kuaishou.com", 443, family=socket.AF_INET, type=socket.SOCK_STREAM)
            resolved = list(dict.fromkeys(info[4][0] for info in infos))
        except OSError:
            resolved = []
        # DNS-rebinding guard: never dial a private/metadata address even if
        # www.kuaishou.com suddenly resolves to one.
        ips = [ip for ip in resolved if not is_blocked_ip(ip)]
        if resolved and not ips:
            return None
        # The pinned-IP request URL host is an IP, so the domain-bound jar
        # would (correctly) not match it; the destination is pinned by the
        # filtered IP + SNI/Host, so pass the www-applicable cookies as an
        # explicit header instead.
        cookie_header = build_cookie_header(entries, "www.kuaishou.com", PLATFORM_COOKIE_DOMAINS["kuaishou"])
        for ip in ips[:4]:
            try:
                with httpx.Client(
                    follow_redirects=False,
                    timeout=httpx.Timeout(6.0, connect=2.5),
                    cookies=jar,
                ) as c:
                    req = c.build_request(
                        "POST",
                        f"https://{ip}/graphql",
                        headers={
                            **base_headers,
                            "Host": "www.kuaishou.com",
                            **({"Cookie": cookie_header} if cookie_header else {}),
                        },
                        json=payload,
                        extensions={"sni_hostname": "www.kuaishou.com"},
                    )
                    r = send_capped(c, req)
                    return _parse_resp(r)
            except (httpx.TimeoutException, httpx.ConnectError) as exc:
                last_exc = exc
        if ips:
            if last_exc is not None:
                raise last_exc
            return None

    # Proxy configured (or DNS fallback): standard hostname request with brief retry
    for _ in range(2):
        try:
            with httpx.Client(
                follow_redirects=False,
                timeout=httpx.Timeout(6.0, connect=3.0),
                cookies=jar,
            ) as c:
                r = request_capped(c, "POST", "https://www.kuaishou.com/graphql", headers=base_headers, json=payload)
                return _parse_resp(r)
        except (httpx.TimeoutException, httpx.ConnectError) as exc:
            last_exc = exc

    if last_exc is not None:
        raise last_exc
    return None


def _check_kuaishou_live(client: httpx.Client, cookies: Optional[Dict[str, str]] = None) -> Optional[Dict[str, Any]]:
    """Validate Kuaishou live-site (live.kuaishou.com) session via __INITIAL_STATE__.user.

    Kuaishou's SSR state no longer exposes ``ownerInfo.name`` / ``ownerInfo.id`` (privacy
    change): a logged-in session still yields a populated ``ownerInfo`` (counts, verifiedStatus,
    bannedStatus, ...) while an anonymous one has an empty ``userInfoQuery``. So a non-empty
    ``ownerInfo`` is treated as proof of login, and the account label falls back to the
    ``userId`` cookie.
    """
    last_exc: Optional[Exception] = None
    r = None
    for _attempt in range(2):
        try:
            r = get_with_validated_redirects(
                client,
                "https://live.kuaishou.com/",
                headers={"Referer": "https://live.kuaishou.com/"},
                timeout=httpx.Timeout(8.0, connect=4.0),
            )
            break
        except (httpx.TimeoutException, httpx.ConnectError) as exc:
            last_exc = exc
    if r is None:
        raise last_exc  # type: ignore[misc]
    if r.status_code >= 500 or r.status_code == 429:
        raise RuntimeError(f"live.kuaishou.com returned HTTP {r.status_code}")
    m = INITIAL_STATE_RE.search(r.text)
    if m:
        raw = re.sub(r":\s*undefined\b", ":null", m.group(1))
        state = json.loads(raw)
        user = state.get("user") or {}
        owner_info = (user.get("userInfoQuery") or {}).get("ownerInfo") or {}
        if not isinstance(owner_info, dict):
            owner_info = {}
        uname = str(owner_info.get("name") or user.get("name") or "").strip()
        uid = str(
            owner_info.get("id")
            or owner_info.get("originUserId")
            or user.get("id")
            or user.get("userId")
            or ""
        ).strip()
        if uid == "0":
            uid = ""
        if not uid and cookies:
            cookie_uid = str(cookies.get("userId") or "").strip()
            if cookie_uid and cookie_uid != "0":
                uid = cookie_uid
        has_owner_profile = bool(owner_info)
        if uname or uid or has_owner_profile:
            label = uname or uid or "已登录"
            return {
                "valid": True,
                "cookie_status": "valid",
                "account": label,
                "message": f"快手 Cookie 有效（已登录：{label}，支持直播录制）",
            }
    return None


def _extract_ig_username(html: str) -> str:
    m = IG_POLARIS_USERNAME_RE.search(html or "")
    if m:
        return m.group(1).strip()
    return ""


def _extract_yt_text(node: Any) -> str:
    if isinstance(node, dict):
        if isinstance(node.get("simpleText"), str):
            return node["simpleText"].strip()
        runs = node.get("runs")
        if isinstance(runs, list):
            return "".join(str(r.get("text") or "") for r in runs if isinstance(r, dict)).strip()
    elif isinstance(node, str):
        return node.strip()
    return ""


def _extract_yt_account(data: Any) -> str:
    items = []

    def _walk(obj: Any) -> None:
        if isinstance(obj, dict):
            ai = obj.get("accountItem")
            if isinstance(ai, dict):
                items.append(ai)
            for v in obj.values():
                _walk(v)
        elif isinstance(obj, list):
            for v in obj:
                _walk(v)

    _walk(data)
    if not items:
        return ""
    selected = next((it for it in items if it.get("isSelected")), items[0])
    name = _extract_yt_text(selected.get("accountName"))
    handle = _extract_yt_text(selected.get("channelHandle"))
    if name and handle and handle not in name:
        return f"{name} ({handle})"
    return name or handle


def parse_cookie_file_with_domains(cookie_file: Optional[str]) -> List[CookieEntry]:
    """Parse a cookie file keeping each cookie's domain.

    Netscape cookies.txt entries keep their domain field; a raw
    "k=v; k2=v2" string has no domain information, so its entries get
    domain=None and are bound to the platform domains by build_cookie_jar.
    """
    entries: List[CookieEntry] = []
    if not cookie_file:
        return entries
    try:
        with open(cookie_file, "r", encoding="utf-8", errors="ignore") as f:
            content = f.read().strip()
    except OSError:
        return entries
    if not content:
        return entries

    parsed_netscape = False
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
            domain = parts[0].strip().lower() or None
            name, val = parts[5].strip(), parts[6].strip()
            if name:
                entries.append((name, val, domain))
    if parsed_netscape:
        return entries

    for pair in content.split(";"):
        if "=" in pair:
            k, v = pair.split("=", 1)
            k = k.strip()
            if k:
                entries.append((k, v.strip(), None))
    return entries


def parse_cookie_file(cookie_file: Optional[str]) -> Dict[str, str]:
    """Flat name->value view (later entries win); prefer the domain-aware
    parse + build_cookie_jar for anything that sends cookies over HTTP."""
    return {name: val for name, val, _domain in parse_cookie_file_with_domains(cookie_file)}


def _domain_allowed(domain: str, allowed_domains: Iterable[str]) -> bool:
    host = domain.lstrip(".").rstrip(".").lower()
    return any(host == d or host.endswith("." + d) for d in (a.lstrip(".").lower() for a in allowed_domains))


def build_cookie_jar(
    cookies: Union[Dict[str, str], Iterable[CookieEntry]],
    allowed_domains: Iterable[str],
) -> httpx.Cookies:
    """Build a domain-bound httpx.Cookies jar for one platform.

    ``cookies`` is either parse_cookie_file_with_domains() entries or a plain
    name->value dict (treated as domain-less). Rules:
    - Netscape entries keep their own domain (host-only stays host-only,
      ".platform" stays subdomain-wide) but are dropped entirely when the
      domain is outside ``allowed_domains`` -- a foreign cookie smuggled into
      the file is never sent anywhere.
    - Domain-less cookies (raw string / dict) are bound to ".<platform
      domain>" for every allowed domain, so they reach the platform's hosts
      (e.g. kuaishou.com and chenzhongtech.com) and no other host.
    httpx then only attaches each cookie to requests whose host matches.
    """
    allowed = [d.lstrip(".").rstrip(".").lower() for d in allowed_domains if d]
    if isinstance(cookies, dict):
        entries: List[CookieEntry] = [(k, v, None) for k, v in cookies.items()]
    else:
        entries = list(cookies)
    jar = httpx.Cookies()
    for name, value, domain in entries:
        if not name:
            continue
        if domain:
            if _domain_allowed(domain, allowed):
                jar.set(name, value, domain=domain.lower())
        else:
            for platform_domain in allowed:
                jar.set(name, value, domain=f".{platform_domain}")
    return jar


def build_cookie_header(
    cookies: Union[Dict[str, str], Iterable[CookieEntry]],
    host: str,
    allowed_domains: Iterable[str],
) -> str:
    """Cookie header value for a pinned-IP request to ``host``.

    Only for requests whose URL host is a validated IP with SNI/Host pinned
    to the platform host, where the domain-bound jar cannot match. Includes
    exactly the cookies that would apply to ``host``: domain-less cookies
    (when host is within the platform domains) and Netscape entries whose
    domain covers host. Later entries win per name.
    """
    allowed = [d.lstrip(".").rstrip(".").lower() for d in allowed_domains if d]
    host = host.rstrip(".").lower()
    if isinstance(cookies, dict):
        entries: List[CookieEntry] = [(k, v, None) for k, v in cookies.items()]
    else:
        entries = list(cookies)
    picked: Dict[str, str] = {}
    for name, value, domain in entries:
        if not name:
            continue
        if domain:
            d = domain.lstrip(".").rstrip(".").lower()
            covers = host == d or (domain.startswith(".") and host.endswith("." + d))
            if _domain_allowed(d, allowed) and covers:
                picked[name] = value
        elif _domain_allowed(host, allowed):
            picked[name] = value
    return "; ".join(f"{k}={v}" for k, v in picked.items())


def convert_cookie_payload_to_netscape(
    payload: str,
    platform_code: Optional[str] = None,
    url: Optional[str] = None,
) -> str:
    """Return a Netscape cookies.txt payload yt-dlp/gallery-dl can consume.

    Users often paste a raw "k=v; k2=v2" Cookie header string. Written to a
    file as-is, yt-dlp/gallery-dl reject it (no domain columns), so the
    cookie silently never applied even though the health check (which binds
    raw cookies to the platform domains itself) reported it valid. Convert
    raw strings to Netscape rows bound to the platform domains (or, for
    unknown platforms, the target URL host). Already-Netscape payloads are
    returned unchanged.
    """
    content = (payload or "").strip()
    if not content:
        return payload
    for line in content.splitlines():
        stripped = line.strip()
        if stripped[:10].lower() == "#httponly_":
            stripped = stripped[10:]
        if stripped and not stripped.startswith("#") and len(stripped.split("\t")) >= 7:
            return payload  # already Netscape format

    pairs = []
    for pair in content.split(";"):
        if "=" not in pair:
            continue
        name, value = pair.split("=", 1)
        name = name.strip().replace("\t", "").replace("\r", "").replace("\n", "")
        value = value.strip().replace("\t", "").replace("\r", "").replace("\n", "")
        if name:
            pairs.append((name, value))
    if not pairs:
        return payload

    domains: List[str] = list(PLATFORM_COOKIE_DOMAINS.get((platform_code or "").strip().lower(), ()))
    if not domains and url:
        from urllib.parse import urlparse

        host = (urlparse(url).hostname or "").rstrip(".").lower()
        if host:
            domains = [host]
    if not domains:
        return payload

    lines = ["# Netscape HTTP Cookie File"]
    for domain in domains:
        for name, value in pairs:
            lines.append(f".{domain}\tTRUE\t/\tFALSE\t2147483647\t{name}\t{value}")
    return "\n".join(lines) + "\n"



def validate_platform_cookie(code: str, cookie_file: Optional[str]) -> Dict[str, Any]:
    """Validate whether the platform's configured cookie is present and genuinely logged in."""
    norm = (code or "").strip().lower()

    if not cookie_file:
        if norm in COOKIE_REQUIRED_PLATFORMS:
            return {
                "valid": False,
                "cookie_status": "missing",
                "error": "未配置 Cookie（请先点击 Cookie 按钮配置有效登录凭据）",
            }
        return {
            "valid": True,
            "cookie_status": "optional",
            "message": "该平台无需 Cookie，引擎正常",
        }

    entries = parse_cookie_file_with_domains(cookie_file)
    cookies = {name: val for name, val, _domain in entries}
    if not cookies:
        return {
            "valid": False,
            "cookie_status": "invalid_format",
            "error": "Cookie 格式无效（未能解析出任何键值对，请粘贴 Netscape cookies.txt 或完整 Cookie 字符串）",
        }

    try:
        return _validate_platform_cookie_inner(norm, entries, cookies)
    except Exception as exc:
        logger.warning("cookie check failed: %s", redact_text(str(exc)))
        return {
            "valid": False,
            "cookie_status": "check_error",
            "error": "Cookie 有效性检测请求失败，请稍后重试",
        }


def _validate_platform_cookie_inner(norm, entries, cookies):
    # Overall deadline: chained platform checks (e.g. kuaishou live + www
    # with per-IP retries) must not occupy the caller for minutes.
    with deadline_scope(45.0):
        with httpx.Client(
            follow_redirects=False,
            timeout=httpx.Timeout(12.0, connect=8.0),
            headers={"User-Agent": PC_UA},
            cookies=build_cookie_jar(entries, PLATFORM_COOKIE_DOMAINS.get(norm, ())),
        ) as client:
            if norm == "bilibili":
                r = request_capped(
                    client,
                    "GET",
                    "https://api.bilibili.com/x/web-interface/nav",
                    headers={"Referer": "https://www.bilibili.com/"},
                )
                body = r.json() or {}
                data = body.get("data") or {}
                if body.get("code") == 0 and data.get("isLogin"):
                    uname = data.get("uname") or "未知用户"
                    return {
                        "valid": True,
                        "cookie_status": "valid",
                        "account": uname,
                        "message": f"Bilibili Cookie 有效（已登录：{uname}）",
                    }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": "Bilibili Cookie 已失效或未登录（请重新获取包含 SESSDATA 的有效 Cookie）",
                }

            if norm == "douyin":
                # live.douyin.com occasionally stalls a connection for the
                # full connect timeout (~8s observed). Fail fast and retry
                # once on a fresh connection instead of hanging the check.
                last_exc: Optional[Exception] = None
                r = None
                for _attempt in range(2):
                    try:
                        r = request_capped(
                            client,
                            "GET",
                            "https://live.douyin.com/webcast/user/me/",
                            params={"aid": "6383", "app_name": "douyin_web", "device_platform": "web"},
                            headers={"Referer": "https://live.douyin.com/"},
                            timeout=httpx.Timeout(6.0, connect=3.0),
                        )
                        break
                    except (httpx.TimeoutException, httpx.ConnectError) as exc:
                        last_exc = exc
                if r is None:
                    raise last_exc  # type: ignore[misc]
                body = r.json() or {}
                data = body.get("data") or {}
                if body.get("status_code") == 0 and (data.get("id") or data.get("nickname")):
                    nick = data.get("nickname") or str(data.get("id"))
                    return {
                        "valid": True,
                        "cookie_status": "valid",
                        "account": nick,
                        "message": f"抖音 Cookie 有效（已登录：{nick}）",
                    }
                msg = data.get("prompts") or data.get("message") or "未登录或已过期"
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": f"抖音 Cookie 无效或已失效（{msg}）",
                }

            if norm == "kuaishou":
                live_err: Optional[Exception] = None
                try:
                    res = _check_kuaishou_live(client, cookies)
                    if res:
                        return res
                except Exception as exc:
                    live_err = exc

                www_err: Optional[Exception] = None
                try:
                    res = _check_kuaishou_www(entries)
                    if res:
                        acc = res.get("account") or ""
                        res["message"] = (
                            f"快手主站 Cookie 有效（已登录：{acc}），但缺少 live.kuaishou.com 直播登录态；"
                            "如需稳定录制直播，请登录 live.kuaishou.com 重新导出 Cookie"
                        )
                        return res
                except Exception as exc:
                    www_err = exc

                if live_err is not None or www_err is not None:
                    raise live_err or www_err
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": "快手 Cookie 无效或已失效（未检测到有效登录态，请重新登录 live.kuaishou.com 或 www.kuaishou.com 导出 Cookie）",
                }

            if norm == "twitter":
                auth_token = cookies.get("auth_token")
                ct0 = cookies.get("ct0")
                if not auth_token or not ct0:
                    return {
                        "valid": False,
                        "cookie_status": "expired",
                        "error": "X / Twitter Cookie 缺少 auth_token 或 ct0，请登录 x.com 后导出完整 Cookie",
                    }
                r = request_capped(
                    client,
                    "GET",
                    "https://x.com/i/api/1.1/account/multi/list.json",
                    headers={
                        "Authorization": "Bearer AAAAAAAAAAAAAAAAAAAAANRILgAAAAAAnNwIzUejRCOuH5E6I8xnZz4puTs%3D1Zv7ttfk8LF81IUq16cHjhLTvJu4FA33AGWWjCpTnA",
                        "x-csrf-token": ct0,
                        "x-twitter-auth-type": "OAuth2Session",
                        "Referer": "https://x.com/",
                    },
                )
                if r.status_code == 200:
                    screen_name = ""
                    try:
                        users = (r.json() or {}).get("users") or []
                        if users and isinstance(users[0], dict):
                            screen_name = str(users[0].get("screen_name") or users[0].get("name") or "").strip()
                    except Exception:
                        pass
                    if screen_name:
                        return {
                            "valid": True,
                            "cookie_status": "valid",
                            "account": f"@{screen_name}",
                            "message": f"X / Twitter Cookie 有效（已登录：@{screen_name}）",
                        }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": f"X / Twitter Cookie 已失效或未登录 (HTTP {r.status_code})",
                }

            if norm == "instagram":
                if not cookies.get("sessionid"):
                    return {
                        "valid": False,
                        "cookie_status": "expired",
                        "error": "Instagram Cookie 缺少 sessionid，无法保持登录态",
                    }
                ig_headers = {
                    "X-IG-App-ID": "936619743392459",
                    "X-ASBD-ID": "129477",
                    "X-IG-WWW-Claim": "0",
                    "X-Requested-With": "XMLHttpRequest",
                    "Accept": "*/*",
                    "Referer": "https://www.instagram.com/accounts/edit/",
                    "Sec-Fetch-Dest": "empty",
                    "Sec-Fetch-Mode": "cors",
                    "Sec-Fetch-Site": "same-origin",
                }
                if cookies.get("csrftoken"):
                    ig_headers["X-CSRFToken"] = cookies["csrftoken"]

                r = request_capped(
                    client,
                    "GET",
                    "https://www.instagram.com/api/v1/accounts/edit/web_form_data/",
                    headers=ig_headers,
                )
                ct = (r.headers.get("content-type") or "").lower()
                if r.status_code == 200 and "json" in ct:
                    body = r.json() or {}
                    form_data = body.get("form_data")
                    if body.get("status") == "ok" and isinstance(form_data, dict):
                        username = str(form_data.get("username") or "").strip()
                        first_name = str(form_data.get("first_name") or "").strip()
                        if not username:
                            try:
                                r_edit = request_capped(
                                    client,
                                    "GET",
                                    "https://www.instagram.com/accounts/edit/",
                                    headers={"Referer": "https://www.instagram.com/"},
                                )
                                if r_edit.status_code == 200:
                                    username = _extract_ig_username(r_edit.text)
                            except Exception:
                                pass
                        account = f"@{username}" if username else (first_name or str(cookies.get("ds_user_id") or "").strip())
                        return {
                            "valid": True,
                            "cookie_status": "valid",
                            "account": account or None,
                            "message": f"Instagram Cookie 有效（已登录：{account}）" if account else "Instagram Cookie 有效",
                        }
                elif r.status_code == 200:
                    username = _extract_ig_username(r.text)
                    if username:
                        account = f"@{username}"
                        return {
                            "valid": True,
                            "cookie_status": "valid",
                            "account": account,
                            "message": f"Instagram Cookie 有效（已登录：{account}）",
                        }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": f"Instagram Cookie 已失效或被风控拦截 (HTTP {r.status_code})",
                }

            if norm == "youtube":
                r = request_capped(
                    client,
                    "GET",
                    "https://www.youtube.com/getAccountSwitcherEndpoint",
                    headers={"Referer": "https://www.youtube.com/"},
                )
                if r.status_code == 200:
                    txt = r.text or ""
                    if txt.startswith(")]}'"):
                        txt = txt.split("\n", 1)[1] if "\n" in txt else txt[4:]
                    try:
                        body = json.loads(txt) or {}
                    except Exception:
                        body = {}
                    if body.get("code") == "SUCCESS":
                        account = _extract_yt_account(body)
                        if account:
                            return {
                                "valid": True,
                                "cookie_status": "valid",
                                "account": account,
                                "message": f"YouTube Cookie 有效（已登录：{account}）",
                            }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": f"YouTube Cookie 已失效或未登录（HTTP {r.status_code}，请重新登录 youtube.com 导出有效 Cookie）",
                }

            if norm == "pixiv":
                if "PHPSESSID" not in cookies:
                    return {
                        "valid": False,
                        "cookie_status": "expired",
                        "error": "Pixiv Cookie 缺少 PHPSESSID",
                    }
                r = request_capped(
                    client,
                    "GET",
                    "https://www.pixiv.net/setting_user.php",
                    headers={"Referer": "https://www.pixiv.net/"},
                )
                if r.status_code == 200:
                    uname = ""
                    m_u = re.search(r'"user_name"\s*:\s*"([^"]+)"', r.text) or re.search(r'name="user_account"[^>]*value="([^"]+)"', r.text)
                    if m_u:
                        uname = m_u.group(1).strip()
                    return {
                        "valid": True,
                        "cookie_status": "valid",
                        "account": uname or None,
                        "message": f"Pixiv Cookie 有效（已登录：{uname}）" if uname else "Pixiv Cookie 有效",
                    }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": f"Pixiv Cookie 已失效或未登录 (HTTP {r.status_code})",
                }

            if norm == "twitch":
                auth_token = (cookies.get("auth-token") or "").strip()
                if not auth_token:
                    return {
                        "valid": False,
                        "cookie_status": "expired",
                        "error": "Twitch Cookie 缺少 auth-token（公开直播无需 Cookie，如需登录态请登录 twitch.tv 后重新导出）",
                    }
                r = request_capped(
                    client,
                    "POST",
                    "https://gql.twitch.tv/gql",
                    headers={
                        "Client-ID": "kimne78kx3ncx6brgo4mv6wki5h1ko",
                        "Authorization": f"OAuth {auth_token}",
                        "Content-Type": "application/json",
                        "Referer": "https://www.twitch.tv/",
                    },
                    json={"query": "query { currentUser { id login displayName } }"},
                )
                if r.status_code == 200:
                    body = r.json() or {}
                    user = (body.get("data") or {}).get("currentUser")
                    if isinstance(user, dict):
                        display = str(user.get("displayName") or user.get("login") or "").strip()
                        if display:
                            return {
                                "valid": True,
                                "cookie_status": "valid",
                                "account": display,
                                "message": f"Twitch Cookie 有效（已登录：{display}）",
                            }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": f"Twitch Cookie 已失效或未登录 (HTTP {r.status_code})",
                }

            if norm == "weibo":
                r = impersonate_request(
                    "GET",
                    "https://weibo.com/ajax/config/get_config",
                    headers={"Referer": "https://weibo.com/", "User-Agent": PC_UA},
                    cookie_entries=entries,
                    default_cookie_domain=".weibo.com",
                    timeout=12.0,
                )
                if r.status_code == 200 and r.text:
                    try:
                        body = json.loads(r.text) or {}
                    except ValueError:
                        body = {}
                    u = ((body.get("data") or {}).get("user")) or {}
                    uname = str(u.get("screen_name") or "").strip() if isinstance(u, dict) else ""
                    if uname:
                        return {
                            "valid": True,
                            "cookie_status": "valid",
                            "account": uname,
                            "message": f"微博 Cookie 有效（已登录：{uname}）",
                        }
                if cookies.get("SUB") and cookies.get("SUBP"):
                    return {
                        "valid": True,
                        "cookie_status": "configured",
                        "message": "已配置微博 SUB/SUBP Cookie（公开内容也可自动访客解析）",
                    }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": "微博 Cookie 未检测到登录态（请登录 weibo.com 后重新导出 Cookie）",
                }

            if norm == "xiaohongshu":
                r = impersonate_request(
                    "GET",
                    "https://edith.xiaohongshu.com/api/sns/web/v2/user/me",
                    headers={"Referer": "https://www.xiaohongshu.com/", "Origin": "https://www.xiaohongshu.com", "User-Agent": PC_UA},
                    cookie_entries=entries,
                    default_cookie_domain=".xiaohongshu.com",
                    timeout=12.0,
                )
                if r.status_code == 200 and r.text:
                    try:
                        body = json.loads(r.text) or {}
                    except ValueError:
                        body = {}
                    data = body.get("data") if isinstance(body.get("data"), dict) else {}
                    if body.get("success") and not data.get("guest"):
                        uname = str(data.get("nickname") or data.get("red_id") or data.get("user_id") or "").strip()
                        if uname:
                            return {
                                "valid": True,
                                "cookie_status": "valid",
                                "account": uname,
                                "message": f"小红书 Cookie 有效（已登录：{uname}）",
                            }
                return {
                    "valid": False,
                    "cookie_status": "expired",
                    "error": "小红书 Cookie 已失效或为访客态（请在浏览器登录 xiaohongshu.com 后导出 web_session Cookie）",
                }

            # Other platforms: presence only -- login state was NOT verified
            # against the platform, so do not claim the cookie is valid.
            return {
                "valid": True,
                "cookie_status": "configured",
                "message": f"已配置 Cookie（共 {len(cookies)} 项，未验证登录态）",
            }
