from __future__ import annotations

import contextvars
import ipaddress
import os
import re
import signal
import socket
import subprocess
import tempfile
import time
from contextlib import contextmanager
from typing import Any, Dict, Iterable, Iterator, List, Optional, Tuple
from urllib.parse import parse_qsl, urlencode, urljoin, urlparse, urlunparse

SENSITIVE_QUERY_KEYS = {
    "token",
    "access_token",
    "auth",
    "auth_key",
    "key",
    "api_key",
    "apikey",
    "sig",
    "signature",
    "sign",
    "cookie",
    "cookies",
    "password",
    "passwd",
    "secret",
    "sessdata",
    "bili_jct",
    "sessionid",
    "session",
    "sid",
    "ticket",
    "credential",
    "credentials",
    "policy",
    "awsaccesskeyid",
    "googleaccessid",
    "key-pair-id",
    "hdnea",
    "hdnts",
    "wssecret",
    "wsts",
    "__token__",
    "x-amz-signature",
    "x-amz-security-token",
    "x-amz-credential",
    "x-goog-signature",
    "x-goog-credential",
}

# Substrings that mark a query key as credential-bearing even when the exact
# platform-specific name is not in SENSITIVE_QUERY_KEYS (e.g. "play_token",
# "cdn_signature_v2", "x-amz-date" style signed-URL parameters).
_SENSITIVE_KEY_SUBSTRINGS = (
    "token",
    "secret",
    "signature",
    "password",
    "passwd",
    "credential",
    "api_key",
    "apikey",
    "access_key",
    "private_key",
    "sessdata",
    "sessionid",
    "x-amz-",
    "x-goog-",
)


def _is_sensitive_query_key(key: str) -> bool:
    k = (key or "").strip().lower()
    if k in SENSITIVE_QUERY_KEYS:
        return True
    return any(sub in k for sub in _SENSITIVE_KEY_SUBSTRINGS)


BLOCKED_HOSTNAMES = {
    "localhost",
    "metadata.google.internal",
    "metadata.goog",
}

BLOCKED_NETWORKS = (
    ipaddress.ip_network("100.64.0.0/10"),  # RFC 6598 CGNAT / Tailscale / VPC shared space
    ipaddress.ip_network("198.18.0.0/15"),  # Benchmark
)

# User-supplied entry URLs may only use the standard web ports; anything else
# is a port-scan / internal-service probe vector. Platform-delivered CDN
# direct links additionally get the two common alternate HTTP(S) ports some
# CDNs serve media from, still excluding every service port.
ENTRY_URL_PORTS = frozenset({80, 443})
CDN_URL_PORTS = frozenset({80, 443, 8080, 8443})

# Hard caps so a hostile/broken upstream or extractor cannot OOM the worker
# by streaming an unbounded body / stdout into memory.
MAX_UPSTREAM_RESPONSE_BYTES = 16 * 1024 * 1024
MAX_COMMAND_STDOUT_BYTES = 16 * 1024 * 1024
MAX_COMMAND_STDERR_BYTES = 1024 * 1024

_URL_RE = re.compile(r"https?://[^\s'\"<>]+")
_BEARER_RE = re.compile(r"""(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s,;'"]+""")
_HEADER_SECRET_RE = re.compile(r"(?i)((?:x-internal-token|cookie|set-cookie)\s*[:=]\s*)[^\r\n]+")


class SSRFError(ValueError):
    """Raised when a URL points to a blocked internal, loopback, or metadata address."""


class ResponseTooLargeError(RuntimeError):
    """Raised when an upstream response body exceeds the configured cap."""


# --- Overall deadline for native adapters ---------------------------------
# A single httpx timeout bounds one request, but native adapters chain many
# requests/retries, so one parse could occupy a worker thread for minutes.
# Entry points wrap their work in deadline_scope(); every capped request
# below then shrinks its timeout to the remaining budget and fails fast
# once the budget is exhausted.
_deadline_var: contextvars.ContextVar[Optional[float]] = contextvars.ContextVar(
    "aclex_native_deadline", default=None
)


@contextmanager
def deadline_scope(seconds: float) -> Iterator[None]:
    """Bound all capped requests in this context to ``seconds`` total.

    Nested scopes keep whichever deadline ends first.
    """
    budget = max(0.1, float(seconds))
    new_deadline = time.monotonic() + budget
    current = _deadline_var.get()
    if current is not None:
        new_deadline = min(new_deadline, current)
    token = _deadline_var.set(new_deadline)
    try:
        yield
    finally:
        _deadline_var.reset(token)


def deadline_remaining() -> Optional[float]:
    """Seconds left in the active deadline scope, or None if unbounded."""
    deadline = _deadline_var.get()
    if deadline is None:
        return None
    return deadline - time.monotonic()


def _apply_deadline_timeout(kwargs: Dict[str, Any]) -> Dict[str, Any]:
    remaining = deadline_remaining()
    if remaining is None:
        return kwargs
    if remaining <= 0:
        raise TimeoutError("native adapter deadline exceeded")
    # Import here: security is also imported by code paths that may not have
    # httpx loaded yet; the timeout object type must match httpx's.
    import httpx

    if "timeout" not in kwargs and remaining >= 20.0:
        # Keep the client's own (shorter) per-request timeout early in the
        # budget; only shrink requests once the deadline tail approaches.
        return kwargs
    kwargs = dict(kwargs)
    existing = kwargs.get("timeout")
    if isinstance(existing, httpx.Timeout):
        # An explicit per-request timeout is a cap the caller chose; the
        # deadline may only shrink it, never replace it with the (usually
        # much larger) remaining budget.
        def _cap(value: Optional[float], cap: float) -> float:
            return cap if value is None else min(value, cap)

        kwargs["timeout"] = httpx.Timeout(
            connect=_cap(existing.connect, remaining),
            read=_cap(existing.read, remaining),
            write=_cap(existing.write, remaining),
            pool=_cap(existing.pool, remaining),
        )
    else:
        kwargs["timeout"] = httpx.Timeout(
            connect=min(10.0, remaining),
            read=remaining,
            write=min(10.0, remaining),
            pool=min(10.0, remaining),
        )
    return kwargs


def is_blocked_ip(ip_str: str) -> bool:
    try:
        ip = ipaddress.ip_address(ip_str)
    except ValueError:
        return True
    if isinstance(ip, ipaddress.IPv6Address) and ip.ipv4_mapped is not None:
        ip = ip.ipv4_mapped
    if (
        ip.is_private
        or ip.is_loopback
        or ip.is_link_local
        or ip.is_multicast
        or ip.is_reserved
        or ip.is_unspecified
    ):
        return True
    if isinstance(ip, ipaddress.IPv4Address):
        for net in BLOCKED_NETWORKS:
            if ip in net:
                return True
    return False


def validate_external_url(
    raw_url: str,
    allow_private: bool = False,
    allowed_ports: Optional[Iterable[int]] = None,
) -> str:
    url = (raw_url or "").strip()
    if not url or len(url) > 4096:
        raise SSRFError("URL is empty or exceeds maximum length")

    try:
        parsed = urlparse(url)
    except ValueError as exc:
        raise SSRFError("invalid URL format") from exc
    if parsed.scheme.lower() not in ("http", "https"):
        raise SSRFError(f"Unsupported URL scheme: {parsed.scheme!r}")
    if parsed.username is not None or parsed.password is not None:
        raise SSRFError("URLs with embedded credentials are not allowed")
    host = (parsed.hostname or "").rstrip(".").lower()
    if not host or "%" in host:
        raise SSRFError("URL missing or invalid hostname")
    try:
        port = parsed.port
    except ValueError as exc:
        raise SSRFError("invalid URL port") from exc
    if port is not None and (port < 1 or port > 65535):
        raise SSRFError("invalid URL port")
    if not allow_private and port is not None:
        ports = ENTRY_URL_PORTS if allowed_ports is None else frozenset(allowed_ports)
        if port not in ports:
            raise SSRFError(f"URL port {port} is not allowed")

    if not allow_private:
        if host in BLOCKED_HOSTNAMES or host.endswith(".localhost") or host.endswith(".internal") or host.endswith(".local"):
            raise SSRFError(f"Blocked internal hostname: {host}")
        parsed_ip = None
        try:
            parsed_ip = ipaddress.ip_address(host)
        except ValueError:
            parsed_ip = None
        if parsed_ip is not None:
            if is_blocked_ip(host):
                raise SSRFError(f"Blocked private or restricted IP address: {host}")
            return url

        try:
            infos = socket.getaddrinfo(host, port or (443 if parsed.scheme.lower() == "https" else 80), proto=socket.IPPROTO_TCP)
        except socket.gaierror as exc:
            raise SSRFError(f"DNS resolution failed for {host}: {exc}") from exc

        if not infos:
            raise SSRFError(f"No DNS records found for {host}")
        for _, _, _, _, sockaddr in infos:
            ip_addr = sockaddr[0]
            if is_blocked_ip(ip_addr):
                raise SSRFError(f"Hostname {host} resolves to restricted IP {ip_addr}")

    return url


def filter_external_url(
    raw_url: Any,
    allow_private: bool = False,
    cache: Optional[Dict[str, Optional[str]]] = None,
) -> Optional[str]:
    """Re-validate a platform-delivered direct/media URL before handing it
    downstream (second-order SSRF guard).

    Returns the URL when it is a public http(s) URL on a standard/CDN port,
    else None so the caller can drop it or fall back to the next candidate.
    ``cache`` memoizes per-URL results within one result-sanitizing pass so
    backup URL lists sharing a CDN host do not repeat DNS lookups.
    """
    if not isinstance(raw_url, str):
        return None
    url = raw_url.strip()
    if not url:
        return None
    if cache is not None and url in cache:
        return cache[url]
    try:
        result: Optional[str] = validate_external_url(
            url, allow_private=allow_private, allowed_ports=CDN_URL_PORTS
        )
    except Exception:
        result = None
    if cache is not None:
        cache[url] = result
    return result


def filter_external_urls(
    raw_urls: Any,
    allow_private: bool = False,
    cache: Optional[Dict[str, Optional[str]]] = None,
) -> List[str]:
    if not isinstance(raw_urls, (list, tuple)):
        return []
    out: List[str] = []
    for u in raw_urls:
        kept = filter_external_url(u, allow_private=allow_private, cache=cache)
        if kept and kept not in out:
            out.append(kept)
    return out


REDIRECT_STATUS_CODES = frozenset({301, 302, 303, 307, 308})


def _decoded_headers(headers: Any) -> List[Tuple[str, str]]:
    """Headers for a rebuilt in-memory response whose body is already decoded.

    ``iter_bytes()`` transparently decompresses gzip/br/deflate, so carrying
    the original ``Content-Encoding`` (or the compressed ``Content-Length``)
    into the new response makes httpx try to decompress the plain body a
    second time, which fails with a zlib header error on every compressed
    upstream reply. Drop the framing headers; httpx recomputes the length
    from the content we pass in.
    """
    drop = {"content-encoding", "content-length", "transfer-encoding"}
    # multi_items() keeps repeated headers (e.g. several Set-Cookie) intact.
    items = headers.multi_items() if hasattr(headers, "multi_items") else headers.items()
    return [(k, v) for k, v in items if k.lower() not in drop]


def _read_capped_stream(response: Any, max_bytes: int, truncate: bool = False) -> Any:
    """Read a streaming httpx response with a hard byte cap.

    Returns a new in-memory response carrying the (decoded) body. With
    ``truncate`` the body is cut at the cap instead of raising -- only for
    header-only probes (short-link Location) where the body is discarded.
    """
    import httpx

    chunks: List[bytes] = []
    total = 0
    try:
        for chunk in response.iter_bytes():
            if not chunk:
                continue
            total += len(chunk)
            if total > max_bytes:
                if not truncate:
                    raise ResponseTooLargeError(
                        f"upstream response exceeds {max_bytes} bytes"
                    )
                keep = len(chunk) - (total - max_bytes)
                if keep > 0:
                    chunks.append(chunk[:keep])
                break
            chunks.append(chunk)
    finally:
        try:
            response.close()
        except Exception:
            pass
    return httpx.Response(
        status_code=response.status_code,
        headers=_decoded_headers(response.headers),
        content=b"".join(chunks),
        request=getattr(response, "request", None),
    )


def request_capped(
    client: Any,
    method: str,
    url: str,
    *,
    max_bytes: int = MAX_UPSTREAM_RESPONSE_BYTES,
    truncate: bool = False,
    **kwargs: Any,
) -> Any:
    """client.get/post equivalent that never buffers an unbounded body.

    Real httpx clients are driven through ``client.stream`` and the body is
    read with a cap; redirect responses are returned without reading the
    body at all. Minimal fake clients in tests (get/post only, no stream)
    fall back to the plain call. The active deadline scope, if any, bounds
    the per-request timeout.
    """
    kwargs = _apply_deadline_timeout(kwargs)
    kwargs.setdefault("follow_redirects", False)
    stream = getattr(client, "stream", None)
    if stream is None:
        verb = getattr(client, method.lower())
        return verb(url, **kwargs)
    with stream(method, url, **kwargs) as response:
        if response.status_code in REDIRECT_STATUS_CODES and response.headers.get("location"):
            import httpx

            return httpx.Response(
                status_code=response.status_code,
                headers=_decoded_headers(response.headers),
                content=b"",
                request=getattr(response, "request", None),
            )
        return _read_capped_stream(response, max_bytes, truncate=truncate)


def send_capped(
    client: Any,
    request: Any,
    *,
    max_bytes: int = MAX_UPSTREAM_RESPONSE_BYTES,
    truncate: bool = False,
) -> Any:
    """client.send equivalent with a capped body read (pinned-IP requests)."""
    remaining = deadline_remaining()
    if remaining is not None and remaining <= 0:
        raise TimeoutError("native adapter deadline exceeded")
    try:
        response = client.send(request, stream=True)
    except TypeError:
        # Minimal fake clients in tests accept send(request) only.
        return client.send(request)
    if response.status_code in REDIRECT_STATUS_CODES and response.headers.get("location"):
        import httpx

        try:
            response.close()
        except Exception:
            pass
        return httpx.Response(
            status_code=response.status_code,
            headers=_decoded_headers(response.headers),
            content=b"",
            request=getattr(response, "request", None) or request,
        )
    return _read_capped_stream(response, max_bytes, truncate=truncate)


def get_with_validated_redirects(client, url, *, allow_private: bool = False, max_redirects: int = 5, max_bytes: int = MAX_UPSTREAM_RESPONSE_BYTES, allowed_ports=None, **kwargs):
    """GET ``url`` following redirects manually, SSRF-validating every hop.

    httpx's built-in redirect following would happily jump from a
    validated public URL to an internal address (cloud metadata, LAN, ...)
    via a ``Location`` header, so each redirect target is resolved against
    the current URL and passed through :func:`validate_external_url` before
    it is requested. The initial URL is assumed to be already validated by
    the caller (or a fixed trusted API endpoint); only redirect targets are
    (re)checked here. At most ``max_redirects`` hops are followed; extra
    ``kwargs`` (headers, params, ...) are forwarded to the request with
    ``params`` applying to the first request only, matching httpx semantics.
    On a cross-host hop (or https->http downgrade) the ``Cookie`` and
    ``Authorization`` headers are stripped so credentials cannot leak to the
    redirect target; domain-bound ``httpx.Cookies`` jars are left to httpx's
    own domain matching. The final body is read with a hard byte cap.
    """
    kwargs.pop("follow_redirects", None)
    # Copy caller headers so cross-host stripping never mutates their dict.
    if kwargs.get("headers") is not None:
        kwargs["headers"] = dict(kwargs["headers"])
    current = str(url)
    for hop in range(max_redirects + 1):
        response = request_capped(client, "GET", current, max_bytes=max_bytes, **kwargs)
        if response.status_code not in REDIRECT_STATUS_CODES:
            return response
        location = response.headers.get("location")
        if not location:
            return response
        if hop >= max_redirects:
            raise SSRFError(f"Too many redirects (>{max_redirects})")
        base = str(getattr(response, "url", "") or current)
        target = validate_external_url(urljoin(base, location), allow_private=allow_private, allowed_ports=allowed_ports)
        # Never forward credentials to a different host (or over an
        # https->http downgrade): a redirect must not leak the platform
        # Cookie/Authorization to whoever controls the Location target.
        # Domain-bound cookie jars (httpx.Cookies) are kept -- httpx itself
        # only sends them to matching domains; a plain dict would go anywhere.
        cur_parsed, tgt_parsed = urlparse(base), urlparse(target)
        cur_host = (cur_parsed.hostname or "").rstrip(".").lower()
        tgt_host = (tgt_parsed.hostname or "").rstrip(".").lower()
        downgrade = cur_parsed.scheme.lower() == "https" and tgt_parsed.scheme.lower() == "http"
        if tgt_host != cur_host or downgrade:
            headers = kwargs.get("headers")
            if headers:
                kwargs["headers"] = {
                    k: v for k, v in headers.items() if k.lower() not in ("cookie", "authorization")
                }
            if isinstance(kwargs.get("cookies"), dict):
                kwargs.pop("cookies", None)
            kwargs.pop("auth", None)
        current = target
        kwargs.pop("params", None)
    raise SSRFError(f"Too many redirects (>{max_redirects})")  # pragma: no cover - loop always returns/raises


def redact_url(raw_url: str) -> str:
    try:
        parsed = urlparse(raw_url)
        clean_netloc = parsed.hostname or ""
        if ":" in clean_netloc:
            clean_netloc = f"[{clean_netloc}]"
        if parsed.port:
            clean_netloc = f"{clean_netloc}:{parsed.port}"
        redacted_q = [
            (k, "[REDACTED]" if _is_sensitive_query_key(k) else v)
            for k, v in parse_qsl(parsed.query, keep_blank_values=True)
        ]
        # Fragment is dropped entirely: signed URLs and OAuth-style flows
        # routinely carry tokens after '#', and it is never sent upstream.
        return urlunparse(
            parsed._replace(netloc=clean_netloc, query=urlencode(redacted_q), fragment="")
        )
    except Exception:
        return "[invalid-url]"


def redact_text(text: str) -> str:
    """Find URLs in text and redact sensitive query parameters using redact_url."""
    if not text:
        return ""
    out = _URL_RE.sub(lambda match: redact_url(match.group(0)), text)
    out = _BEARER_RE.sub(r"\1[REDACTED]", out)
    out = _HEADER_SECRET_RE.sub(r"\1[REDACTED]", out)
    return out


def run_safe_command(
    args: List[str],
    timeout: int = 90,
    max_stdout_bytes: int = MAX_COMMAND_STDOUT_BYTES,
    max_stderr_bytes: int = MAX_COMMAND_STDERR_BYTES,
) -> Tuple[int, str, str]:
    """Execute an external binary strictly with argument array (shell=False).

    stdout/stderr are spooled to temp files and polled, so a runaway
    extractor cannot OOM the worker by emitting unbounded output: exceeding
    either cap (or the timeout) kills the whole process group. The active
    deadline scope, if any, also bounds the timeout.
    """
    if not args or not isinstance(args, list):
        raise ValueError("args must be a non-empty list of strings")
    remaining = deadline_remaining()
    if remaining is not None:
        if remaining <= 0:
            raise TimeoutError("native adapter deadline exceeded")
        timeout = min(float(timeout), remaining)
    deadline = time.monotonic() + max(0.1, float(timeout))

    with tempfile.TemporaryFile() as out_file, tempfile.TemporaryFile() as err_file:
        proc = subprocess.Popen(
            args,
            shell=False,
            stdout=out_file,
            stderr=err_file,
            start_new_session=True,
        )

        def _kill_group() -> None:
            try:
                os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
            except (ProcessLookupError, PermissionError, OSError):
                try:
                    proc.kill()
                except Exception:
                    pass
            try:
                proc.wait(timeout=5)
            except Exception:
                pass

        overflow: Optional[str] = None
        while True:
            rc = proc.poll()
            out_size = os.fstat(out_file.fileno()).st_size
            err_size = os.fstat(err_file.fileno()).st_size
            if out_size > max_stdout_bytes:
                overflow = f"command stdout exceeds {max_stdout_bytes} bytes"
            elif err_size > max_stderr_bytes:
                overflow = f"command stderr exceeds {max_stderr_bytes} bytes"
            if overflow:
                _kill_group()
                raise RuntimeError(overflow)
            if rc is not None:
                break
            if time.monotonic() >= deadline:
                _kill_group()
                raise subprocess.TimeoutExpired(args, timeout)
            time.sleep(0.05)

        out_file.seek(0)
        err_file.seek(0)
        stdout = out_file.read(max_stdout_bytes + 1).decode("utf-8", "replace")
        stderr = err_file.read(max_stderr_bytes + 1).decode("utf-8", "replace")
        return proc.returncode, stdout, stderr
