"""Browser-impersonating HTTP fetch for sites behind Cloudflare bot checks.

Some platforms reject plain httpx and yt-dlp requests from datacenter IPs
(403/406), but serve pages to a Chrome TLS/JA3 fingerprint via curl_cffi.
Used by adapters that need it, always with SSRF-validated URLs whose host
the adapter has already matched.
"""
from __future__ import annotations

import time
from typing import Dict, Iterable, Optional, Tuple
from urllib.parse import urljoin

from app.config import config
from app.security import deadline_remaining, validate_external_url

MAX_PAGE_BYTES = 4_000_000
MAX_REDIRECTS = 5

CookieEntry = Tuple[str, str, Optional[str]]

# Browser-IP/TLS-bound Cloudflare challenge cookies exported from a user's PC
# always trigger HTTP 403 when replayed from a server IP. Strip them by default.
_CF_BOUND_COOKIES = frozenset({
    "cf_clearance",
    "__cf_bm",
    "_cfuvid",
    "cf_chl_2",
    "cf_chl_prog",
    "cf_chl_rc_m",
    "cf_chl_rc_ni",
})


class ImpersonateResponse:
    def __init__(self, status_code: int, text: str, url: str) -> None:
        self.status_code = status_code
        self.text = text
        self.url = url


def impersonate_request(
    method: str,
    url: str,
    *,
    data: Optional[object] = None,
    headers: Optional[Dict[str, str]] = None,
    cookies: Optional[Dict[str, str]] = None,
    cookie_entries: Optional[Iterable[CookieEntry]] = None,
    default_cookie_domain: Optional[str] = None,
    timeout: float = 20.0,
    retry_statuses: tuple = (403, 406, 429, 502, 503, 504),
    strip_cf_cookies: bool = True,
) -> ImpersonateResponse:
    from curl_cffi import requests as curl_requests

    initial_rem = deadline_remaining()
    if initial_rem is not None and initial_rem <= 0:
        raise TimeoutError("native adapter deadline exceeded")

    safe_initial_url = validate_external_url(url, allow_private=config.allow_private_urls)

    # Cloudflare intermittently answers 403/406/429 or resets connections even
    # to a Chrome fingerprint; a short retry usually gets through.
    # Using a Session with domain-scoped cookies preserves auth across locale
    # subdomain redirects, while manual redirect handling re-validates every
    # hop against SSRF.
    last_exc: Optional[Exception] = None
    response = None
    for attempt in range(3):
        rem = deadline_remaining()
        if rem is not None and rem <= 0:
            raise TimeoutError("native adapter deadline exceeded")
        eff_timeout = min(float(timeout), max(1.0, rem)) if rem is not None else float(timeout)
        try:
            with curl_requests.Session(impersonate="chrome") as session:
                if cookie_entries is not None:
                    for name, value, dom in cookie_entries:
                        if not name:
                            continue
                        if strip_cf_cookies and name.strip().lower() in _CF_BOUND_COOKIES:
                            continue
                        target_dom = dom or default_cookie_domain
                        if target_dom:
                            session.cookies.set(name, value, domain=target_dom)
                        else:
                            session.cookies.set(name, value)
                elif cookies:
                    for name, value in cookies.items():
                        if not name:
                            continue
                        if strip_cf_cookies and name.strip().lower() in _CF_BOUND_COOKIES:
                            continue
                        if default_cookie_domain:
                            session.cookies.set(name, value, domain=default_cookie_domain)
                        else:
                            session.cookies.set(name, value)

                cur_method = method
                cur_url = safe_initial_url
                cur_data = data
                for _hop in range(MAX_REDIRECTS + 1):
                    hop_rem = deadline_remaining()
                    if hop_rem is not None and hop_rem <= 0:
                        raise TimeoutError("native adapter deadline exceeded")
                    hop_timeout = min(eff_timeout, max(1.0, hop_rem)) if hop_rem is not None else eff_timeout
                    response = session.request(
                        cur_method,
                        cur_url,
                        data=cur_data,
                        headers=headers or {},
                        timeout=hop_timeout,
                        allow_redirects=False,
                    )
                    if response.status_code not in (301, 302, 303, 307, 308):
                        break
                    loc = response.headers.get("location") or response.headers.get("Location")
                    if not loc:
                        break
                    cur_url = validate_external_url(
                        urljoin(cur_url, loc),
                        allow_private=config.allow_private_urls,
                    )
                    if response.status_code == 303 or (
                        response.status_code in (301, 302) and cur_method.upper() == "POST"
                    ):
                        cur_method = "GET"
                        cur_data = None
            if response is not None and (response.status_code not in retry_statuses or attempt == 2):
                break
        except TimeoutError:
            raise
        except Exception as exc:
            last_exc = exc
            if attempt == 2:
                raise
        sleep_sec = 1.5 * (attempt + 1)
        rem_after = deadline_remaining()
        if rem_after is not None:
            if rem_after <= 0.2:
                if last_exc is not None:
                    raise last_exc
                break
            sleep_sec = min(sleep_sec, rem_after - 0.1)
        if sleep_sec > 0:
            time.sleep(sleep_sec)

    if response is None:
        if last_exc is not None:
            raise last_exc
        raise RuntimeError("impersonate request failed without response")

    text = response.text or ""
    if len(text) > MAX_PAGE_BYTES:
        text = text[:MAX_PAGE_BYTES]
    return ImpersonateResponse(response.status_code, text, str(response.url))
