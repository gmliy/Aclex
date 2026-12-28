from __future__ import annotations

import asyncio
import hmac
import json
import logging
import os
import socket
import tempfile
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from contextlib import asynccontextmanager, contextmanager
from typing import Any, Dict, Iterator, List, Optional, Tuple

import httpx
import redis
from fastapi import FastAPI, Header, HTTPException
from fastapi.responses import JSONResponse, Response, StreamingResponse

from adapters.platforms.live.kuaishou.adapter import get_cookie_pool_status as get_kuaishou_cookie_pool_status
from app.config import config
from app.livephoto import build_live_photo_artifact
from app.mux import iter_mux_stream, start_mux_process
from app.registry import PlatformRegistry
from app.cookie_checker import convert_cookie_payload_to_netscape
from app.security import SSRFError, filter_external_url, redact_text, redact_url
from schemas.models import (
    LivePhotoBuildRequest,
    LiveStreamInfo,
    LiveStreamRequest,
    MediaMuxRequest,
    ParseRequest,
    ParseResult,
)

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s [parser] %(message)s")
logging.getLogger("httpx").setLevel(logging.WARNING)
logging.getLogger("httpcore").setLevel(logging.WARNING)
logger = logging.getLogger("aclex.parser")

registry = PlatformRegistry()
stop_event = threading.Event()
worker_id = f"parser-{socket.gethostname()}"
_active_lock = threading.Lock()
_active_tasks = 0
_http_sem = threading.Semaphore(max(2, config.worker_concurrency * 2))
_http_client = httpx.Client(timeout=10.0)


def _adjust_active(delta: int) -> None:
    global _active_tasks
    with _active_lock:
        _active_tasks = max(0, _active_tasks + delta)


def _get_active() -> int:
    with _active_lock:
        return _active_tasks


def _internal_headers() -> Dict[str, str]:
    return {"X-Internal-Token": config.internal_service_token, "Content-Type": "application/json"}


def _validate_uuid(raw_id: Any, field_name: str) -> str:
    val = str(raw_id or "").strip()
    try:
        uuid.UUID(val)
    except (ValueError, AttributeError, TypeError) as exc:
        raise ValueError(f"invalid {field_name}: {val!r}") from exc
    return val


# Defensive cap on how many cookie accounts get materialized per request;
# the API already bounds the stored pool at 8.
_MAX_COOKIE_POOL = 8


def _fetch_user_credentials(
    user_id: Optional[str],
    platform_code: Optional[str] = None,
    url: Optional[str] = None,
) -> List[Tuple[str, str]]:
    """Fetch decrypted platform cookies from the API as [(label, payload), ...], newest first."""
    if not user_id:
        return []
    try:
        params: Dict[str, str] = {"user_id": user_id}
        if platform_code and platform_code != "generic":
            params["platform_code"] = platform_code
        if url:
            params["url"] = url

        resp = _http_client.get(
            f"{config.api_internal_url}/api/v1/internal/credentials",
            headers=_internal_headers(),
            params=params,
            timeout=5.0,
        )
        if resp.status_code != 200:
            return []
        data = (resp.json() or {}).get("data") or {}
        out: List[Tuple[str, str]] = []
        creds = data.get("credentials")
        if isinstance(creds, list):
            for item in creds:
                if not isinstance(item, dict):
                    continue
                if str(item.get("credential_type") or "cookie").lower() != "cookie":
                    continue
                payload = item.get("payload")
                if isinstance(payload, str) and payload.strip():
                    out.append((str(item.get("label") or "default"), payload))
        if not out:
            # Older API responses only carry the single top-level payload field.
            cred_type = str(data.get("credential_type") or "cookie").lower()
            payload = data.get("payload")
            if cred_type == "cookie" and isinstance(payload, str) and payload.strip():
                out.append(("default", payload))
        return out[:_MAX_COOKIE_POOL]
    except Exception as exc:
        logger.debug("credential lookup skipped/failed: %s", redact_text(str(exc)))
        return []


def _materialize_cookie_file(payload: str, platform_code: Optional[str], url: Optional[str]) -> str:
    """Write a cookie payload to a 0600 temp file and return its path."""
    fd, candidate_path = tempfile.mkstemp(prefix="aclex_cookie_", suffix=".txt")
    f = None
    try:
        os.chmod(candidate_path, 0o600)
        f = os.fdopen(fd, "w", encoding="utf-8")
        fd = -1
        with f:
            f.write(convert_cookie_payload_to_netscape(payload, platform_code, url))
        return candidate_path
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


@contextmanager
def _cookie_file_for_user(
    user_id: Optional[str],
    platform_code: Optional[str] = None,
    url: Optional[str] = None,
) -> Iterator[Optional[str]]:
    """Materialize the user's newest platform cookie as a temporary 0600 file."""
    creds = _fetch_user_credentials(user_id, platform_code=platform_code, url=url)
    tmp_path: Optional[str] = None
    if creds:
        tmp_path = _materialize_cookie_file(creds[0][1], platform_code, url)
    try:
        yield tmp_path
    finally:
        if tmp_path:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass


@contextmanager
def _labeled_cookie_files_for_user(
    user_id: Optional[str],
    platform_code: Optional[str] = None,
    url: Optional[str] = None,
) -> Iterator[List[Tuple[str, str]]]:
    """Materialize every stored platform cookie as [(label, path), ...] temp 0600 files."""
    creds = _fetch_user_credentials(user_id, platform_code=platform_code, url=url)
    labeled_paths: List[Tuple[str, str]] = []
    try:
        for label, payload in creds:
            try:
                labeled_paths.append((label, _materialize_cookie_file(payload, platform_code, url)))
            except Exception as exc:
                logger.warning("failed to materialize cookie '%s': %s", label, redact_text(str(exc)))
        yield labeled_paths
    finally:
        for _label, path in labeled_paths:
            try:
                os.unlink(path)
            except OSError:
                pass


@contextmanager
def _cookie_files_for_user(
    user_id: Optional[str],
    platform_code: Optional[str] = None,
    url: Optional[str] = None,
) -> Iterator[List[str]]:
    """Materialize every stored platform cookie (the rotation pool) as temp 0600 files."""
    with _labeled_cookie_files_for_user(user_id, platform_code=platform_code, url=url) as labeled:
        yield [path for _label, path in labeled]


def _check_live_with_cookies(adapter: Any, room_url: str, cookie_files: List[str], **kwargs: Any) -> LiveStreamInfo:
    """Invoke adapter.check_live, handing pool-aware adapters the full cookie list."""
    if cookie_files and getattr(adapter, "cookie_pool", False):
        return adapter.check_live(room_url, cookie_files=cookie_files, **kwargs)
    return adapter.check_live(room_url, cookie_file=cookie_files[0] if cookie_files else None, **kwargs)


_dynamic_limit = config.worker_concurrency
_MAX_DYNAMIC_LIMIT = 64


def _effective_limit(value: int) -> int:
    """Concurrency cap actually enforced.

    A heartbeat limit of 0 (or a missing/garbled one) must never mean
    "unlimited" -- before the first heartbeat that let the worker spawn
    unbounded yt-dlp processes. 0 falls back to the configured default;
    absurd values are clamped to the thread-pool size.
    """
    if value <= 0:
        return config.worker_concurrency
    return min(value, _MAX_DYNAMIC_LIMIT)


def _send_heartbeat() -> None:
    global _dynamic_limit
    try:
        resp = _http_client.post(
            f"{config.api_internal_url}/api/v1/internal/workers/heartbeat",
            headers=_internal_headers(),
            json={
                "id": worker_id,
                "worker_type": "parser",
                "hostname": socket.gethostname(),
                "version": config.app_version,
                "status": "busy" if _get_active() > 0 else "online",
                "active_tasks": _get_active(),
                "max_concurrency": _dynamic_limit,
                "capabilities": {
                    "yt_dlp_version": registry.ytdlp.version(),
                    "gallery_dl_version": registry.gallerydl.version(),
                },
            },
            timeout=5.0,
        )
        resp.raise_for_status()
        limits = ((resp.json() or {}).get("data") or {}).get("limits") or {}
        if "parser" in limits:
            _dynamic_limit = _effective_limit(int(limits["parser"]))
    except Exception as exc:
        logger.debug("parser heartbeat failed: %s", redact_text(str(exc)))


def _update_parse_task(task_id: str, payload: Dict[str, Any]) -> None:
    safe_task_id = _validate_uuid(task_id, "task_id")
    for attempt in range(3):
        try:
            resp = _http_client.patch(
                f"{config.api_internal_url}/api/v1/internal/parse-tasks/{safe_task_id}",
                headers=_internal_headers(),
                json=payload,
                timeout=10.0,
            )
            if resp.status_code == 404:
                return
            resp.raise_for_status()
            return
        except Exception as exc:
            if attempt == 2:
                logger.warning("failed to callback parse task %s: %s", task_id, redact_text(str(exc)))
                return
            time.sleep(1.0 * (attempt + 1))


def _is_live_room_recording(room_id: str) -> bool:
    """Return True when the live room already has an active recording session.

    Fails open (returns False) on transient API errors so monitoring never stalls.
    """
    try:
        safe_room_id = _validate_uuid(room_id, "room_id")
        resp = _http_client.get(
            f"{config.api_internal_url}/api/v1/internal/live-rooms/{safe_room_id}/recording-active",
            headers=_internal_headers(),
            timeout=3.0,
        )
        if resp.status_code != 200:
            return False
        data = (resp.json() or {}).get("data") or {}
        return bool(data.get("active"))
    except Exception as exc:
        logger.debug("active recording check failed for room %s: %s", room_id, redact_text(str(exc)))
        return False


def _update_live_room_status(room_id: str, payload: Dict[str, Any]) -> None:
    safe_room_id = _validate_uuid(room_id, "room_id")
    for attempt in range(3):
        try:
            resp = _http_client.patch(
                f"{config.api_internal_url}/api/v1/internal/live-rooms/{safe_room_id}/status",
                headers=_internal_headers(),
                json=payload,
                timeout=10.0,
            )
            if resp.status_code == 404:
                return
            resp.raise_for_status()
            return
        except Exception as exc:
            if attempt == 2:
                logger.warning("failed to callback live room status %s: %s", room_id, redact_text(str(exc)))
                return
            time.sleep(1.0 * (attempt + 1))


def _handle_job(queue_name: str, job: Dict[str, Any]) -> None:
    # Active-slot accounting is done by the worker loop at submit time so
    # queued-but-not-started jobs count against the concurrency limit.
    try:
        if queue_name == "aclex:queue:parse":
            task_id = _validate_uuid(job.get("task_id"), "task_id")
            user_id = job.get("user_id")
            url = str(job.get("url") or "").strip()
            if not url:
                _update_parse_task(
                    task_id,
                    {
                        "status": "failed",
                        "progress": 100,
                        "error_code": "INVALID_ARGUMENT",
                        "error_message": "missing source url in parse job",
                    },
                )
                return
            media_kind = str(job.get("media_kind") or "video").strip() or "video"
            logger.info("Processing parse task %s (%s) url=%s", task_id, media_kind, redact_url(url))
            _update_parse_task(task_id, {"status": "running", "progress": 20, "worker_id": worker_id})
            try:
                result = _parse_with_auto_fallback(url, media_kind=media_kind, user_id=user_id)
                _update_parse_task(
                    task_id,
                    {
                        "status": "completed",
                        "progress": 100,
                        "platform_code": result.platform_code,
                        "engine": result.engine,
                        "worker_id": worker_id,
                        "result_summary": result.model_dump(),
                    },
                )
            except SSRFError as exc:
                _update_parse_task(
                    task_id,
                    {
                        "status": "failed",
                        "progress": 100,
                        "error_code": "SSRF_BLOCKED",
                        "error_message": redact_text(str(exc)),
                    },
                )
            except Exception as exc:
                _update_parse_task(
                    task_id,
                    {
                        "status": "failed",
                        "progress": 100,
                        "error_code": "PARSE_FAILED",
                        "error_message": redact_text(str(exc))[:500],
                    },
                )
        elif queue_name == "aclex:queue:live_monitor":
            room_id = _validate_uuid(job.get("live_room_id"), "live_room_id")
            user_id = job.get("user_id")
            room_url = str(job.get("room_url") or "").strip()
            if not room_url:
                _update_live_room_status(
                    room_id,
                    {
                        "live_status": "check_failed",
                        "worker_id": worker_id,
                        "error_message": "missing room_url in live monitor job",
                    },
                )
                return
            platform_code = str(job.get("platform_code") or "generic").strip() or "generic"
            if not job.get("force") and _is_live_room_recording(room_id):
                logger.info("Skipping live room check %s (%s): recording already active", room_id, platform_code)
                return
            logger.info("Checking live room %s (%s)", room_id, platform_code)
            try:
                adapter = registry.resolve(room_url, media_kind="live", platform_hint=platform_code)
                with _cookie_files_for_user(user_id, platform_code=adapter.code, url=room_url) as cookie_files:
                    info = _sanitize_live_info(
                        _check_live_with_cookies(adapter, room_url, cookie_files, need_stream=False)
                    )
                live_status = "live" if info.is_live else ("check_failed" if info.error else "offline")
                _update_live_room_status(
                    room_id,
                    {
                        "live_status": live_status,
                        "title": info.title,
                        "streamer_name": info.streamer_name,
                        "avatar_url": info.avatar_url,
                        "viewer_count": info.viewer_count,
                        "worker_id": worker_id,
                        "error_message": redact_text(info.error)[:500] if info.error else None,
                    },
                )
            except Exception as exc:
                _update_live_room_status(
                    room_id,
                    {
                        "live_status": "check_failed",
                        "worker_id": worker_id,
                        "error_message": redact_text(str(exc))[:500],
                    },
                )
    except Exception as exc:
        logger.error("parser job failed unexpectedly (queue=%s): %s", queue_name, redact_text(str(exc)))


def _dead_letter(rdb: redis.Redis, queue: str, raw: str) -> None:
    try:
        rdb.lpush(queue, raw)
        rdb.ltrim(queue, 0, 99)
    except Exception:
        pass


def _worker_loop() -> None:
    logger.info("Starting Parser Redis worker loop (%s, dynamic_limit=%d)", worker_id, _dynamic_limit)
    last_hb = 0.0
    rdb: Optional[redis.Redis] = None

    try:
        with ThreadPoolExecutor(max_workers=64) as pool:
            while not stop_event.is_set():
                now = time.time()
                if now - last_hb > 20:
                    _send_heartbeat()
                    last_hb = now
                try:
                    if rdb is None:
                        rdb = redis.Redis.from_url(config.redis_url, decode_responses=True, socket_connect_timeout=5)
                    limit = _effective_limit(_dynamic_limit)
                    if _get_active() >= limit:
                        time.sleep(0.5)
                        continue
                    item = rdb.brpop(["aclex:queue:parse", "aclex:queue:live_monitor"], timeout=5)
                    if not item:
                        continue
                    queue_name, raw_payload = item
                    try:
                        job = json.loads(raw_payload)
                    except json.JSONDecodeError as exc:
                        logger.warning("dead-lettering malformed JSON from %s: %s", queue_name, exc)
                        _dead_letter(rdb, queue_name + ":dead", raw_payload)
                        continue
                    if not isinstance(job, dict):
                        logger.warning("dead-lettering non-object job payload from %s", queue_name)
                        _dead_letter(rdb, queue_name + ":dead", raw_payload)
                        continue

                    def _run(qn: str = queue_name, jb: Dict[str, Any] = job) -> None:
                        try:
                            _handle_job(qn, jb)
                        except Exception as exc:
                            logger.error("parser worker task raised unhandled error (queue=%s): %s", qn, redact_text(str(exc)))
                        finally:
                            _adjust_active(-1)

                    _adjust_active(1)
                    try:
                        pool.submit(_run)
                    except Exception:
                        _adjust_active(-1)
                        raise
                except Exception as exc:
                    logger.debug("parser worker cycle warning: %s", redact_text(str(exc)))
                    if rdb is not None:
                        try:
                            rdb.close()
                        except Exception:
                            pass
                        rdb = None
                    time.sleep(2)
    finally:
        if rdb is not None:
            try:
                rdb.close()
            except Exception:
                pass


@asynccontextmanager
async def lifespan(_app: FastAPI):
    thread = threading.Thread(target=_worker_loop, daemon=False)
    thread.start()
    yield
    stop_event.set()
    await asyncio.to_thread(thread.join, config.parse_timeout_seconds + 5)
    _http_client.close()


app = FastAPI(title="Aclex Parser Service", version=config.app_version, lifespan=lifespan)


def _verify_internal(x_internal_token: str | None) -> None:
    if not x_internal_token or not hmac.compare_digest(x_internal_token, config.internal_service_token):
        raise HTTPException(status_code=401, detail="invalid internal service token")


@app.get("/health")
def health() -> Dict[str, Any]:
    return {
        "status": "healthy",
        "service": "parser",
        "version": config.app_version,
        "yt_dlp": registry.ytdlp.version(),
        "gallery_dl": registry.gallerydl.version(),
    }



def _sanitize_parse_result(res: ParseResult) -> ParseResult:
    """Re-validate every platform-delivered URL before it leaves the parser.

    Native adapters and extractors return direct media/backup/thumbnail
    URLs taken from upstream payloads; without this pass a crafted payload
    could hand downstream (browser proxy, recorder, downloader) a private
    or metadata address -- second-order SSRF. Blocked URLs are dropped,
    and a blocked play_url is replaced by the first surviving backup.
    """
    cache: Dict[str, Optional[str]] = {}

    def _f(value: Any) -> Optional[str]:
        return filter_external_url(value, allow_private=config.allow_private_urls, cache=cache)

    res.thumbnail_url = _f(res.thumbnail_url)
    res.author_url = _f(res.author_url)
    res.author_avatar = _f(res.author_avatar)
    if res.items:
        kept = []
        for item in res.items:
            item.url = _f(item.url) or ""
            if not item.url:
                continue
            item.preview_url = _f(item.preview_url) or item.url
            item.backup_urls = [u for u in (_f(u) for u in item.backup_urls) if u]
            item.live_video_url = _f(item.live_video_url)
            item.live_video_backup_urls = [
                u for u in (_f(u) for u in item.live_video_backup_urls) if u
            ]
            if item.live_video_url is None and item.live_video_backup_urls:
                item.live_video_url = item.live_video_backup_urls.pop(0)
            item.is_live_photo = bool(item.is_live_photo and item.live_video_url)
            item.index = len(kept) + 1
            kept.append(item)
        res.items = kept
        res.item_count = len(kept)
        if kept and not res.thumbnail_url:
            res.thumbnail_url = kept[0].preview_url
    raw = res.raw_summary or {}
    for key in list(raw.keys()):
        if "url" not in key:
            continue
        value = raw[key]
        if isinstance(value, list):
            raw[key] = [u for u in (_f(u) for u in value) if u]
        elif isinstance(value, str):
            raw[key] = _f(value)
    if not raw.get("play_url") and raw.get("backup_play_urls"):
        raw["play_url"] = raw["backup_play_urls"].pop(0)
    res.raw_summary = raw
    return res


def _sanitize_live_info(info: LiveStreamInfo) -> LiveStreamInfo:
    """Drop blocked/private live stream or avatar URLs instead of delivering them."""
    if info.avatar_url:
        info.avatar_url = filter_external_url(info.avatar_url, allow_private=config.allow_private_urls)
    if info.stream_url:
        kept = filter_external_url(info.stream_url, allow_private=config.allow_private_urls)
        if not kept:
            info.stream_url = None
            if info.is_live:
                info.is_live = False
                info.error = info.error or "直播流地址被安全策略拦截"
        else:
            info.stream_url = kept
    return info


def _has_parse_media(res: ParseResult) -> bool:
    if res.items:
        return True
    raw = res.raw_summary or {}
    play_url = raw.get("play_url")
    return isinstance(play_url, str) and bool(play_url.strip())


def _parse_with_auto_fallback(
    url: str,
    media_kind: str = "auto",
    user_id: Optional[str] = None,
    platform_hint: Optional[str] = None,
) -> ParseResult:
    kind = (media_kind or "video").strip().lower()
    adapter = registry.resolve(url, media_kind=kind, platform_hint=platform_hint)
    primary_exc: Optional[Exception] = None
    primary_res: Optional[ParseResult] = None
    try:
        with _cookie_file_for_user(user_id, platform_code=adapter.code, url=url) as cookie_file:
            primary_res = adapter.parse(url, cookie_file=cookie_file)
        if kind != "auto" or _has_parse_media(primary_res):
            return _sanitize_parse_result(primary_res)
    except SSRFError:
        raise
    except Exception as exc:
        if kind != "auto":
            raise
        primary_exc = exc

    # Auto mode fallback: if video/primary adapter failed or found no playable media, try image/gallery-dl
    if adapter.media_type != "image":
        img_adapter = registry.resolve(url, media_kind="image", platform_hint=platform_hint)
        if type(img_adapter) is not type(adapter):
            try:
                with _cookie_file_for_user(user_id, platform_code=img_adapter.code, url=url) as img_cookie:
                    img_res = img_adapter.parse(url, cookie_file=img_cookie)
                if _has_parse_media(img_res):
                    return _sanitize_parse_result(img_res)
            except SSRFError:
                raise
            except Exception as img_exc:
                logger.debug("auto image fallback failed for %s: %s", redact_url(url), redact_text(str(img_exc)))

    if primary_res is not None:
        return _sanitize_parse_result(primary_res)
    assert primary_exc is not None
    raise primary_exc


def _friendly_parse_error(exc: Exception) -> str:
    """Map known parse failure categories to fixed, safe user-facing messages
    without exposing raw exception traces."""
    raw = str(exc or "").lower()
    if "xsec_token" in raw or "小红书" in raw:
        return "小红书解析失败：当前 IP 触发安全验证或缺少 xsec_token，请配置小红书 Cookie 或使用带参数的分享短链重试"
    if "instagram" in raw and ("cookie" in raw or "challenged" in raw or "400" in raw or "login" in raw):
        return "Instagram 解析失败：Cookie 会话可能已过期或触发风控校验，请在平台管理重新导入 Cookie 后重试"
    if "快手" in raw or "kuaishou" in raw:
        return "快手作品解析失败：未提取到有效视频或图文直链，请确认链接有效或更新快手 Cookie"
    if "微博" in raw or "weibo" in raw:
        return "微博解析失败：该微博可能仅登录可见或已删除，可尝试配置微博 Cookie 后重试"
    if "pixiv" in raw or "phpsessid" in raw:
        return "Pixiv 解析失败：R-18 或受限作品请先在平台管理配置包含 PHPSESSID 的 Cookie"
    if "404" in raw or "not found" in raw or "unavailable" in raw or "deleted" in raw:
        return "目标内容不存在或已被作者删除"
    if "403" in raw or "429" in raw or "rate limit" in raw or "captcha" in raw or "verify" in raw:
        return "目标平台触发访问限制或风控验证，请稍后重试或配置对应平台 Cookie"
    if "cookie" in raw or "login" in raw or "sign in" in raw or "auth" in raw:
        return "该内容需要登录后访问，请在「平台管理」中配置或更新对应平台的 Cookie"
    if "timeout" in raw or "timed out" in raw:
        return "请求目标平台超时，请稍后重试"
    return "解析失败，请检查链接是否有效或稍后重试"


@app.post("/internal/parse", response_model=ParseResult)
def internal_parse(req: ParseRequest, x_internal_token: str | None = Header(default=None)):
    _verify_internal(x_internal_token)
    with _http_sem:
        try:
            return _parse_with_auto_fallback(
                req.url,
                media_kind=req.media_kind,
                user_id=req.user_id,
                platform_hint=req.platform_hint,
            )
        except SSRFError as exc:
            logger.warning("parse request blocked by SSRF guard: %s", redact_text(str(exc)))
            raise HTTPException(status_code=400, detail="目标 URL 被安全策略拦截") from exc
        except Exception as exc:
            logger.exception("parse request failed: %s", redact_text(str(exc)))
            raise HTTPException(status_code=500, detail=_friendly_parse_error(exc)) from exc


@app.post("/internal/live/stream", response_model=LiveStreamInfo)
def internal_live_stream(req: LiveStreamRequest, x_internal_token: str | None = Header(default=None)):
    _verify_internal(x_internal_token)
    with _http_sem:
        try:
            adapter = registry.resolve(req.room_url, media_kind="live", platform_hint=req.platform_code)
            with _cookie_files_for_user(req.user_id, platform_code=adapter.code, url=req.room_url) as cookie_files:
                info = _sanitize_live_info(
                    _check_live_with_cookies(adapter, req.room_url, cookie_files, quality=req.quality)
                )
                if info.error:
                    info.error = redact_text(info.error)
                return info
        except SSRFError as exc:
            logger.warning("live stream request blocked by SSRF guard: %s", redact_text(str(exc)))
            msg = "目标 URL 被安全策略拦截"
            return JSONResponse(status_code=400, content={"error": msg, "detail": msg})
        except Exception as exc:
            logger.exception("live stream request failed: %s", redact_text(str(exc)))
            msg = "直播流获取失败，请稍后重试"
            return JSONResponse(status_code=500, content={"error": msg, "detail": msg})


@app.post("/internal/livephoto/build")
def internal_livephoto_build(req: LivePhotoBuildRequest, x_internal_token: str | None = Header(default=None)):
    _verify_internal(x_internal_token)
    with _http_sem:
        try:
            data, content_type, ext = build_live_photo_artifact(
                video_urls=req.video_urls,
                image_urls=req.image_urls,
                platform_code=req.platform_code,
                output_format=req.output_format,
            )
            return Response(
                content=data,
                media_type=content_type,
                headers={"X-LivePhoto-Ext": ext},
            )
        except SSRFError as exc:
            logger.warning("livephoto build blocked by SSRF guard: %s", redact_text(str(exc)))
            raise HTTPException(status_code=400, detail="目标 URL 被安全策略拦截") from exc
        except Exception as exc:
            logger.exception("livephoto build failed: %s", redact_text(str(exc)))
            raise HTTPException(status_code=502, detail="Live Photo 生成失败，请稍后重试") from exc


@app.post("/internal/media/mux")
def internal_media_mux(req: MediaMuxRequest, x_internal_token: str | None = Header(default=None)):
    _verify_internal(x_internal_token)
    if not req.video_urls and not (req.audio_only and req.audio_urls):
        raise HTTPException(status_code=400, detail="video_urls is required")
    try:
        session = start_mux_process(
            video_urls=req.video_urls,
            audio_urls=req.audio_urls or [],
            platform_code=req.platform_code,
            headers=req.headers or {},
            audio_only=bool(req.audio_only),
            audio_format=req.audio_format or "m4a",
        )
    except SSRFError as exc:
        logger.warning("media mux blocked by SSRF guard: %s", redact_text(str(exc)))
        raise HTTPException(status_code=400, detail="目标 URL 被安全策略拦截") from exc
    except Exception as exc:
        logger.warning("media mux failed to start: %s", redact_text(str(exc)))
        raise HTTPException(status_code=502, detail="音视频合并启动失败") from exc

    # Verify ffmpeg actually produces output before sending HTTP 200 headers
    first_chunk = session.read_first_chunk(65536, timeout=25.0)
    if not first_chunk:
        session.cleanup()
        logger.warning("media mux produced no data for platform=%s", req.platform_code)
        raise HTTPException(status_code=502, detail="音视频合并失败，请稍后重试")

    media_type = "video/mp4"
    if req.audio_only:
        media_type = "audio/mpeg" if (req.audio_format or "").strip().lower() == "mp3" else "audio/mp4"
    return StreamingResponse(
        iter_mux_stream(session, first_chunk),
        media_type=media_type,
        headers={"Cache-Control": "no-store"},
    )


@app.get("/internal/platforms/kuaishou/cookie-pool")
def internal_kuaishou_cookie_pool(
    user_id: Optional[str] = None,
    x_internal_token: str | None = Header(default=None),
):
    _verify_internal(x_internal_token)
    with _labeled_cookie_files_for_user(user_id, platform_code="kuaishou") as labeled_files:
        return get_kuaishou_cookie_pool_status(labeled_files)


@app.get("/internal/platforms/{code}/health")
def internal_platform_health(
    code: str,
    user_id: Optional[str] = None,
    x_internal_token: str | None = Header(default=None),
):
    _verify_internal(x_internal_token)
    with _labeled_cookie_files_for_user(user_id, platform_code=code) as labeled_files:
        primary_file = labeled_files[0][1] if labeled_files else None
        return registry.health_by_code(
            code,
            cookie_file=primary_file,
            labeled_cookie_files=labeled_files if len(labeled_files) > 1 else None,
        )
