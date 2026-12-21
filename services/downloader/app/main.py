from __future__ import annotations

import hashlib
import ipaddress
import json
import logging
import os
import re
import shutil
import signal
import socket
import subprocess
import tempfile
import threading
import time
import traceback
import uuid
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from pathlib import Path
from typing import Any, Dict, Iterator, List, Optional
from urllib.parse import parse_qsl, urlencode, urlparse, urlunparse

import httpx
import redis

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s [downloader] %(message)s")
logger = logging.getLogger("aclex.downloader")

REDIS_URL = os.getenv("REDIS_URL", "redis://localhost:6379/0")
API_INTERNAL_URL = os.getenv("API_INTERNAL_URL", "http://localhost:8080").rstrip("/")
INTERNAL_SERVICE_TOKEN = os.getenv("INTERNAL_SERVICE_TOKEN", "dev_internal_token_replace_me")
STORAGE_ROOT = Path(os.getenv("STORAGE_ROOT", "./storage")).resolve()
def _env_int(key: str, default: int, minimum: Optional[int] = None) -> int:
    raw = (os.getenv(key) or "").strip()
    try:
        val = int(raw) if raw else default
    except ValueError:
        val = default
    if minimum is not None and val < minimum:
        val = minimum
    return val


MAX_DOWNLOAD_SIZE_MB = _env_int("MAX_DOWNLOAD_SIZE_MB", 10240, minimum=0)
TASK_TIMEOUT_SECONDS = _env_int("TASK_TIMEOUT_SECONDS", 3600, minimum=60)
DOWNLOADER_CONCURRENCY = _env_int("DOWNLOADER_CONCURRENCY", 3, minimum=1)
ALLOW_PRIVATE_URLS = os.getenv("ALLOW_PRIVATE_NETWORK_URLS", "false").lower() == "true"
APP_VERSION = os.getenv("APP_VERSION", "0.1.0")
WORKER_ID = f"downloader-{socket.gethostname()}"

PROGRESS_RE = re.compile(r"\[download\]\s+(\d+(?:\.\d+)?)%")
SIZE_RE = re.compile(r"of\s+~?\s*(\d+(?:\.\d+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)\b", re.IGNORECASE)
SPEED_RE = re.compile(r"at\s+(\d+(?:\.\d+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)/s", re.IGNORECASE)
ETA_RE = re.compile(r"ETA\s+(\d{1,4}):(\d{2})(?::(\d{2}))?")

SAFE_AUDIO_FORMATS = {"mp3", "m4a", "aac", "flac", "opus", "vorbis", "wav", "best"}
SAFE_VIDEO_FORMATS = {"mp4", "mkv", "webm", "mov", "flv"}
SAFE_QUALITY_RE = re.compile(r"^[a-zA-Z0-9_+/\[\]=<>.:\-\s]{1,120}$")

SENSITIVE_QUERY_KEYS = {
    "token", "access_token", "auth", "auth_key", "key", "api_key", "apikey",
    "sig", "signature", "sign", "cookie", "cookies", "password", "passwd",
    "secret", "sessdata", "bili_jct", "sessionid", "session", "sid",
    "ticket", "credential", "credentials", "policy", "hdnea", "hdnts",
    "wssecret", "wsts", "awsaccesskeyid", "googleaccessid", "key-pair-id",
    "x-amz-signature", "x-amz-security-token", "x-amz-credential",
    "x-goog-signature", "x-goog-credential",
}
_SENSITIVE_KEY_SUBSTRINGS = (
    "token", "secret", "signature", "password", "passwd", "credential",
    "api_key", "apikey", "access_key", "private_key", "sessdata",
    "sessionid", "x-amz-", "x-goog-",
)
ENTRY_URL_PORTS = frozenset({80, 443})
PLATFORM_COOKIE_DOMAINS = {
    "kuaishou": ("kuaishou.com", "chenzhongtech.com"),
    "douyin": ("douyin.com",),
    "bilibili": ("bilibili.com",),
    "instagram": ("instagram.com",),
    "pixiv": ("pixiv.net",),
    "twitter": ("twitter.com", "x.com"),
    "youtube": ("youtube.com",),
}


def _is_sensitive_query_key(key: str) -> bool:
    k = (key or "").strip().lower()
    return k in SENSITIVE_QUERY_KEYS or any(sub in k for sub in _SENSITIVE_KEY_SUBSTRINGS)


def convert_cookie_payload_to_netscape(payload, platform_code=None, url=None):
    """Raw "k=v; k2=v2" cookie strings are rejected by yt-dlp/gallery-dl
    cookie files; convert to Netscape rows bound to the platform domains
    (or the target host). Already-Netscape payloads pass through."""
    content = (payload or "").strip()
    if not content:
        return payload
    for line in content.splitlines():
        stripped = line.strip()
        if stripped[:10].lower() == "#httponly_":
            stripped = stripped[10:]
        if stripped and not stripped.startswith("#") and len(stripped.split("\t")) >= 7:
            return payload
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
    domains = list(PLATFORM_COOKIE_DOMAINS.get((platform_code or "").strip().lower(), ()))
    if not domains and url:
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
BLOCKED_HOSTNAMES = {"localhost", "metadata.google.internal", "metadata.goog"}
BLOCKED_NETWORKS = (
    ipaddress.ip_network("100.64.0.0/10"),
    ipaddress.ip_network("198.18.0.0/15"),
)

_UNIT_MULTIPLIERS = {
    "b": 1, "kb": 1000, "mb": 1000**2, "gb": 1000**3, "tb": 1000**4,
    "kib": 1024, "mib": 1024**2, "gib": 1024**3, "tib": 1024**4,
}

_stop_event = threading.Event()
_http_client = httpx.Client(timeout=10.0)


class SSRFError(ValueError):
    """Raised when a URL points to a blocked internal, loopback, or metadata address."""


def _is_blocked_ip(ip_str: str) -> bool:
    try:
        ip = ipaddress.ip_address(ip_str)
    except ValueError:
        return True
    if isinstance(ip, ipaddress.IPv6Address) and ip.ipv4_mapped is not None:
        ip = ip.ipv4_mapped
    if ip.is_private or ip.is_loopback or ip.is_link_local or ip.is_multicast or ip.is_reserved or ip.is_unspecified:
        return True
    if isinstance(ip, ipaddress.IPv4Address):
        for net in BLOCKED_NETWORKS:
            if ip in net:
                return True
    return False


def validate_external_url(raw_url: str, allow_private: bool = False) -> str:
    url = (raw_url or "").strip()
    if not url or len(url) > 4096:
        raise SSRFError("URL is empty or exceeds maximum length")
    try:
        parsed = urlparse(url)
    except ValueError as exc:
        raise ValueError("invalid URL format") from exc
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
    if not allow_private and port is not None and port not in ENTRY_URL_PORTS:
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
            if _is_blocked_ip(host):
                raise SSRFError(f"Blocked private or restricted IP address: {host}")
            return url
        try:
            infos = socket.getaddrinfo(
                host,
                port or (443 if parsed.scheme.lower() == "https" else 80),
                proto=socket.IPPROTO_TCP,
            )
        except socket.gaierror as exc:
            raise SSRFError(f"DNS resolution failed for {host}: {exc}") from exc
        if not infos:
            raise SSRFError(f"No DNS records found for {host}")
        for _, _, _, _, sockaddr in infos:
            if _is_blocked_ip(sockaddr[0]):
                raise SSRFError(f"Hostname {host} resolves to restricted IP {sockaddr[0]}")
    return url


def redact_text(text: str) -> str:
    """Redact sensitive query parameters from URLs embedded in error messages."""
    def _repl(match: re.Match[str]) -> str:
        raw = match.group(0)
        try:
            parsed = urlparse(raw)
            clean_netloc = parsed.hostname or ""
            if ":" in clean_netloc:
                clean_netloc = f"[{clean_netloc}]"
            if parsed.port:
                clean_netloc = f"{clean_netloc}:{parsed.port}"
            redacted_q = [
                (k, "[REDACTED]" if _is_sensitive_query_key(k) else v)
                for k, v in parse_qsl(parsed.query, keep_blank_values=True)
            ]
            # Fragment dropped: signed/OAuth URLs carry tokens after '#'.
            return urlunparse(parsed._replace(netloc=clean_netloc, query=urlencode(redacted_q), fragment=""))
        except Exception:
            return "[redacted-url]"
    out = re.sub(r"https?://[^\s'\"<>]+", _repl, text or "")
    out = re.sub(r"(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s,;'\"]+", r"\1[REDACTED]", out)
    out = re.sub(r"(?i)((?:x-internal-token|cookie|set-cookie)\s*[:=]\s*)[^\r\n]+", r"\1[REDACTED]", out)
    return out


def _parse_size_bytes(val_str: str, unit: str) -> int:
    mult = _UNIT_MULTIPLIERS.get(unit.lower(), 1)
    return int(float(val_str) * mult)


def _parse_progress_metrics(line: str) -> Optional[Dict[str, Any]]:
    match = PROGRESS_RE.search(line)
    if not match:
        return None
    pct = min(max(float(match.group(1)), 0.0), 100.0)
    metrics: Dict[str, Any] = {"progress": pct}
    size_match = SIZE_RE.search(line)
    if size_match:
        total_bytes = _parse_size_bytes(size_match.group(1), size_match.group(2))
        metrics["total_bytes"] = total_bytes
        metrics["downloaded_bytes"] = int(total_bytes * min(max(pct, 0.0), 100.0) / 100.0)
    speed_match = SPEED_RE.search(line)
    if speed_match:
        metrics["speed_bytes_per_sec"] = _parse_size_bytes(speed_match.group(1), speed_match.group(2))
    eta_match = ETA_RE.search(line)
    if eta_match:
        if eta_match.group(3) is not None:
            metrics["eta_seconds"] = int(eta_match.group(1)) * 3600 + int(eta_match.group(2)) * 60 + int(eta_match.group(3))
        else:
            metrics["eta_seconds"] = int(eta_match.group(1)) * 60 + int(eta_match.group(2))
    return metrics


_active_lock = threading.Lock()
_active_tasks = 0


def _adjust_active(delta: int) -> None:
    global _active_tasks
    with _active_lock:
        _active_tasks = max(0, _active_tasks + delta)


def _get_active() -> int:
    with _active_lock:
        return _active_tasks


def _headers() -> Dict[str, str]:
    return {"X-Internal-Token": INTERNAL_SERVICE_TOKEN, "Content-Type": "application/json"}


@contextmanager
def _cookie_file_for_user(
    user_id: Optional[str],
    url: str,
    platform_code: Optional[str] = None,
) -> Iterator[Optional[str]]:
    """Fetch decrypted user platform cookie for the target URL and materialize a temporary 0600 file."""
    if not user_id:
        yield None
        return

    tmp_path: Optional[str] = None
    try:
        params: Dict[str, str] = {"user_id": user_id, "url": url}
        if platform_code and platform_code != "generic":
            params["platform_code"] = platform_code
        resp = _http_client.get(
            f"{API_INTERNAL_URL}/api/v1/internal/credentials",
            headers=_headers(),
            params=params,
            timeout=5.0,
        )
        if resp.status_code == 200:
            data = (resp.json() or {}).get("data") or {}
            cred_type = str(data.get("credential_type") or "cookie").lower()
            payload = data.get("payload")
            if cred_type == "cookie" and payload and isinstance(payload, str) and payload.strip():
                fd, candidate_path = tempfile.mkstemp(prefix="aclex_dl_cookie_", suffix=".txt")
                f = None
                try:
                    os.chmod(candidate_path, 0o600)
                    f = os.fdopen(fd, "w", encoding="utf-8")
                    fd = -1
                    with f:
                        f.write(convert_cookie_payload_to_netscape(payload, platform_code, url))
                    tmp_path = candidate_path
                except Exception:
                    if fd >= 0:
                        try:
                            os.close(fd)
                        except OSError:
                            pass
                    try:
                        os.unlink(candidate_path)
                    except OSError:
                        pass
                    raise
    except Exception as exc:
        logger.debug("downloader credential lookup skipped/failed: %s", redact_text(str(exc)))

    try:
        yield tmp_path
    finally:
        if tmp_path:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass


def _heartbeat() -> None:
    try:
        active = _get_active()
        resp = _http_client.post(
            f"{API_INTERNAL_URL}/api/v1/internal/workers/heartbeat",
            headers=_headers(),
            json={
                "id": WORKER_ID,
                "worker_type": "downloader",
                "hostname": socket.gethostname(),
                "version": APP_VERSION,
                "status": "busy" if active > 0 else "online",
                "active_tasks": active,
                "max_concurrency": DOWNLOADER_CONCURRENCY,
                "capabilities": {
                    "yt_dlp": shutil.which("yt-dlp") is not None,
                    "gallery_dl": shutil.which("gallery-dl") is not None,
                    "ffmpeg": shutil.which("ffmpeg") is not None,
                },
            },
            timeout=5.0,
        )
        resp.raise_for_status()
    except Exception as exc:
        logger.debug("downloader heartbeat failed: %s", redact_text(str(exc)))


def _update_task(task_id: str, payload: Dict[str, Any]) -> None:
    try:
        resp = _http_client.patch(
            f"{API_INTERNAL_URL}/api/v1/internal/download-tasks/{task_id}",
            headers=_headers(),
            json=payload,
            timeout=10.0,
        )
        resp.raise_for_status()
    except Exception as exc:
        logger.warning("download callback failed for %s: %s", task_id, redact_text(str(exc)))


_SIDECAR_EXTS = {".vtt", ".srt", ".ass", ".ssa", ".lrc", ".txt", ".json"}
_COVER_EXTS = {".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".avif"}


def _infer_primary_title(collected_files: List[str], media_kind: str) -> Optional[str]:
    if not collected_files:
        return None
    paths = [Path(f) for f in collected_files]
    primaries = [
        p for p in paths
        if p.suffix.lower() not in _SIDECAR_EXTS
        and not (media_kind in ("video", "audio") and p.suffix.lower() in _COVER_EXTS)
    ]
    candidates = primaries or paths
    best = max(candidates, key=lambda p: p.stat().st_size if p.exists() else 0)
    return best.stem


def _sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def build_ytdlp_args(
    url: str,
    temp_dir: Path,
    options: Dict[str, Any],
    cookie_file: Optional[str] = None,
    media_kind: str = "video",
) -> List[str]:
    args = [
        "yt-dlp",
        "--newline",
        "--no-warnings",
        "--max-filesize",
        f"{MAX_DOWNLOAD_SIZE_MB}M",
        "-o",
        str(temp_dir / "%(title).120B [%(id)s].%(ext)s"),
    ]
    if not options.get("playlist"):
        args.append("--no-playlist")
    if cookie_file:
        args.extend(["--cookies", cookie_file])
    is_audio_only = bool(options.get("audio_only")) or media_kind == "audio"
    if is_audio_only:
        raw_audio_fmt = str(options.get("audio_format") or "mp3").strip().lower()
        audio_fmt = raw_audio_fmt if raw_audio_fmt in SAFE_AUDIO_FORMATS else "mp3"
        args.extend(["-x", "--audio-format", audio_fmt])
    else:
        quality = str(options.get("quality") or "best").strip()
        raw_fmt = str(options.get("format") or "mp4").strip().lower()
        fmt = raw_fmt if raw_fmt in SAFE_VIDEO_FORMATS else "mp4"
        if quality != "best" and SAFE_QUALITY_RE.match(quality) and not quality.startswith("-"):
            args.extend(["-f", quality])
        args.extend(["--merge-output-format", fmt, "--remux-video", fmt])
    if options.get("subtitles"):
        args.extend(["--write-subs", "--sub-langs", "all"])
    if options.get("cover"):
        args.append("--write-thumbnail")
    args.extend(["--", url])
    return args


def build_gallerydl_args(
    url: str,
    temp_dir: Path,
    options: Dict[str, Any],
    cookie_file: Optional[str] = None,
) -> List[str]:
    args = ["gallery-dl", "--directory", str(temp_dir)]
    if cookie_file:
        args.extend(["--cookies", cookie_file])
    raw_max_items = options.get("max_items")
    if raw_max_items is not None and raw_max_items != "" and not isinstance(raw_max_items, bool):
        try:
            max_items = max(1, min(int(raw_max_items), 500))
            args.extend(["--range", f"1-{max_items}"])
        except (TypeError, ValueError):
            pass
    args.extend(["--", url])
    return args


def _terminate_process(proc: subprocess.Popen[str]) -> None:
    try:
        pgid = os.getpgid(proc.pid)
        os.killpg(pgid, signal.SIGTERM)
        proc.wait(timeout=5)
    except ProcessLookupError:
        return
    except subprocess.TimeoutExpired:
        try:
            os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        except ProcessLookupError:
            return
        except Exception:
            proc.kill()
        try:
            proc.wait(timeout=5)
        except Exception:
            pass
    except Exception:
        try:
            proc.terminate()
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
        except Exception:
            pass


_inflight_lock = threading.Lock()
_inflight_tasks: set = set()


def process_download(job: Dict[str, Any], rdb_pool: redis.ConnectionPool) -> None:
    # Duplicate delivery of the same task must not run twice concurrently
    # into the shared dl_<task_id> temp dir.
    _task_key = str(job.get("task_id") or "")
    if _task_key:
        with _inflight_lock:
            if _task_key in _inflight_tasks:
                logger.warning("skipping duplicate in-flight download task %s", _task_key)
                return
            _inflight_tasks.add(_task_key)
    try:
        _process_download_inner(job, rdb_pool)
    finally:
        if _task_key:
            with _inflight_lock:
                _inflight_tasks.discard(_task_key)


def _process_download_inner(job: Dict[str, Any], rdb_pool: redis.ConnectionPool) -> None:
    _adjust_active(1)
    rdb = redis.Redis(connection_pool=rdb_pool)
    valid_task_id: Optional[str] = None
    temp_dir: Optional[Path] = None
    handed_off = False
    try:
        task_id = str(job["task_id"])
        # Validate task_id is a safe UUID before building temp_dir path or API URL
        uuid.UUID(task_id)
        valid_task_id = task_id
        user_id = job["user_id"]
        raw_url = job["url"]
        media_kind = str(job.get("media_kind") or "video").strip() or "video"
        engine = str(job.get("engine") or "yt-dlp").strip() or "yt-dlp"
        raw_options = job.get("options")
        options = raw_options if isinstance(raw_options, dict) else {}

        # Check control signal BEFORE setting status='running' to avoid resurrecting cancelled/paused tasks
        try:
            pre_ctrl = rdb.get(f"aclex:control:{task_id}")
        except Exception:
            pre_ctrl = None
        if pre_ctrl in ("cancel", "pause"):
            logger.info("Download task %s already marked %s before start; skipping", task_id, pre_ctrl)
            if pre_ctrl == "cancel":
                shutil.rmtree(STORAGE_ROOT / "tmp" / f"dl_{task_id}", ignore_errors=True)
            return

        url = validate_external_url(raw_url, allow_private=ALLOW_PRIVATE_URLS)

        temp_dir = STORAGE_ROOT / "tmp" / f"dl_{task_id}"
        temp_dir.mkdir(parents=True, exist_ok=True)
        _update_task(task_id, {"status": "running", "progress": 1.0, "worker_id": WORKER_ID})

        with _cookie_file_for_user(user_id, url, platform_code=str(job.get("platform_code") or "").strip() or None) as cookie_file:
            args = (
                build_gallerydl_args(url, temp_dir, options, cookie_file=cookie_file)
                if engine == "gallery-dl" or media_kind in ("image", "gallery")
                else build_ytdlp_args(url, temp_dir, options, cookie_file=cookie_file, media_kind=media_kind)
            )

            proc = subprocess.Popen(
                args,
                shell=False,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
                start_new_session=True,
            )

            started = time.time()
            last_report = time.time()
            report_lock = threading.Lock()
            last_lines: List[str] = []
            control_state: Dict[str, Any] = {"cancelled": False, "action": None, "timed_out": False}
            watch_stop = threading.Event()

            def _watch_process() -> None:
                nonlocal last_report
                while not watch_stop.wait(1.0):
                    if proc.poll() is not None:
                        return
                    try:
                        ctrl = rdb.get(f"aclex:control:{task_id}")
                    except Exception:
                        ctrl = None
                    if ctrl in ("cancel", "pause"):
                        control_state["cancelled"] = True
                        control_state["action"] = ctrl
                        _terminate_process(proc)
                        return
                    if _stop_event.is_set():
                        control_state["cancelled"] = True
                        control_state["action"] = "shutdown"
                        _terminate_process(proc)
                        return
                    if time.time() - started > TASK_TIMEOUT_SECONDS:
                        control_state["timed_out"] = True
                        _terminate_process(proc)
                        return
                    # Keep updated_at fresh for long gallery-dl / muxing jobs so scheduler doesn't false-timeout
                    should_heartbeat = False
                    with report_lock:
                        if time.time() - last_report >= 60.0:
                            last_report = time.time()
                            should_heartbeat = True
                    if should_heartbeat:
                        _update_task(task_id, {"status": "running", "worker_id": WORKER_ID})

            watcher = threading.Thread(target=_watch_process, daemon=True)
            watcher.start()
            try:
                assert proc.stdout is not None
                # Bounded line reads: one giant progress line must not be
                # buffered whole into memory.
                for line in iter(lambda: proc.stdout.readline(65536), ""):
                    line_clean = line.strip()
                    if line_clean:
                        last_lines.append(line_clean)
                        if len(last_lines) > 15:
                            last_lines.pop(0)

                    if control_state["cancelled"] or control_state["timed_out"]:
                        break

                    metrics = _parse_progress_metrics(line_clean)
                    if metrics:
                        should_report = False
                        with report_lock:
                            if time.time() - last_report >= 1.5:
                                last_report = time.time()
                                should_report = True
                        if should_report:
                            payload = {"status": "running", "worker_id": WORKER_ID, **metrics}
                            _update_task(task_id, payload)
            finally:
                watch_stop.set()
                watcher.join(timeout=3.0)
                if proc.stdout is not None:
                    try:
                        proc.stdout.close()
                    except Exception:
                        pass

            try:
                rc = proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                _terminate_process(proc)
                rc = proc.wait(timeout=5)

        if control_state["cancelled"]:
            logger.info("Download task %s interrupted (%s) by control signal", task_id, control_state["action"])
            if control_state["action"] == "pause":
                handed_off = True
            elif control_state["action"] == "shutdown":
                handed_off = True
                _update_task(task_id, {"status": "interrupted", "error_message": "downloader worker restarted"})
            return

        if control_state["timed_out"]:
            _update_task(task_id, {"status": "failed", "error_message": "download task timed out"})
            return

        if rc != 0:
            err_msg = redact_text(" | ".join(last_lines[-3:]) or f"{engine} exited with code {rc}")
            _update_task(task_id, {"status": "failed", "error_message": err_msg[:500]})
            return

        seen_hashes = set()
        collected_files: List[str] = []
        for p in sorted(temp_dir.rglob("*")):
            if p.is_symlink() or not p.is_file():
                continue
            digest = _sha256_file(p)
            if digest in seen_hashes:
                p.unlink(missing_ok=True)
                continue
            seen_hashes.add(digest)
            collected_files.append(str(p))

        if not collected_files:
            _update_task(task_id, {"status": "failed", "error_message": "download finished but produced no output files"})
            return

        effective_media_kind = "audio" if (options.get("audio_only") or media_kind == "audio") else media_kind
        platform_code = str(job.get("platform_code") or "").strip() or None
        inferred_title = _infer_primary_title(collected_files, effective_media_kind)
        progress_payload: Dict[str, Any] = {"status": "running", "progress": 95.0, "worker_id": WORKER_ID}
        if platform_code:
            progress_payload["platform_code"] = platform_code
        if inferred_title:
            progress_payload["title"] = inferred_title[:300]
        _update_task(task_id, progress_payload)
        rdb.lpush(
            "aclex:queue:media_postprocess",
            json.dumps(
                {
                    "job_type": "download_finalize",
                    "task_id": task_id,
                    "user_id": user_id,
                    "media_kind": effective_media_kind,
                    "platform_code": platform_code,
                    "title": inferred_title,
                    "source_url": url,
                    "temp_dir": str(temp_dir),
                    "files": collected_files,
                }
            ),
        )
        handed_off = True
    except Exception as exc:
        redacted_err = redact_text(str(exc))
        redacted_tb = redact_text(traceback.format_exc())
        logger.error("downloader task failed unexpectedly: %s\n%s", redacted_err, redacted_tb)
        if valid_task_id:
            _update_task(valid_task_id, {"status": "failed", "error_message": redacted_err[:500]})
    finally:
        if temp_dir is not None and not handed_off:
            shutil.rmtree(temp_dir, ignore_errors=True)
        _adjust_active(-1)


def _dead_letter(rdb: redis.Redis, raw: str) -> None:
    """Park a malformed job in a bounded dead-letter list instead of
    silently losing it (full ack/redelivery needs a queue redesign)."""
    try:
        rdb.lpush("aclex:queue:download:dead", raw)
        rdb.ltrim("aclex:queue:download:dead", 0, 99)
    except Exception:
        pass


def main() -> None:
    def _handle_sig(_signum: int, _frame: Any) -> None:
        logger.info("Shutdown signal received; stopping downloader worker...")
        _stop_event.set()

    signal.signal(signal.SIGTERM, _handle_sig)
    signal.signal(signal.SIGINT, _handle_sig)

    logger.info("Starting Aclex Downloader Worker (%s, concurrency=%d)", WORKER_ID, DOWNLOADER_CONCURRENCY)
    last_hb = 0.0
    pool_conn = redis.ConnectionPool.from_url(REDIS_URL, decode_responses=True, socket_connect_timeout=5)
    rdb = redis.Redis(connection_pool=pool_conn)
    sem = threading.Semaphore(DOWNLOADER_CONCURRENCY)

    with ThreadPoolExecutor(max_workers=DOWNLOADER_CONCURRENCY) as pool:
        while not _stop_event.is_set():
            if time.time() - last_hb > 20:
                _heartbeat()
                last_hb = time.time()
            acquired = False
            submitted = False
            try:
                if not sem.acquire(timeout=1.0):
                    continue
                acquired = True
                if _stop_event.is_set():
                    break
                item = rdb.brpop("aclex:queue:download", timeout=5)
                if not item:
                    continue
                _, raw = item
                try:
                    job = json.loads(raw)
                except json.JSONDecodeError as exc:
                    logger.warning("dead-lettering malformed JSON from download queue: %s", exc)
                    _dead_letter(rdb, raw)
                    continue
                if not isinstance(job, dict):
                    logger.warning("dead-lettering non-object job payload from download queue")
                    _dead_letter(rdb, raw)
                    continue

                def _run(jb: Dict[str, Any] = job) -> None:
                    try:
                        process_download(jb, pool_conn)
                    except Exception as exc:
                        logger.error("downloader worker task raised unhandled error: %s", redact_text(str(exc)))
                    finally:
                        sem.release()

                pool.submit(_run)
                submitted = True
            except Exception as exc:
                logger.warning("downloader loop warning: %s", redact_text(str(exc)))
                time.sleep(3)
            finally:
                if acquired and not submitted:
                    sem.release()

    pool_conn.disconnect()
    _http_client.close()


if __name__ == "__main__":
    main()
