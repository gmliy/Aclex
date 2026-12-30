from __future__ import annotations

import json
import logging
import mimetypes
import os
import re
import shutil
from datetime import datetime, timedelta, timezone
from urllib.parse import parse_qsl, urlencode, urlparse, urlunparse
import signal
import socket
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from typing import Any, Dict, List, Optional

import httpx
import redis

from app.ffmpeg_ops import (
    IMAGE_EXTENSIONS,
    SIDECAR_EXTENSIONS,
    VIDEO_EXTENSIONS,
    extract_recording_snapshots,
    extract_thumbnail,
    make_image_thumbnail,
    merge_ts_segments,
    probe_media,
    trim_media_lossless,
    verify_integrity,
)

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s [media-worker] %(message)s")
logging.getLogger("httpx").setLevel(logging.WARNING)
logging.getLogger("httpcore").setLevel(logging.WARNING)
logger = logging.getLogger("aclex.media_worker")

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


MEDIA_WORKER_CONCURRENCY = _env_int("MEDIA_WORKER_CONCURRENCY", 2, minimum=1)
APP_VERSION = os.getenv("APP_VERSION", "0.4.1")
WORKER_ID = f"media-worker-{socket.gethostname()}"

_active_lock = threading.Lock()
_active_tasks = 0
_dynamic_limit = MEDIA_WORKER_CONCURRENCY
_MAX_DYNAMIC_LIMIT = 32


def _effective_limit(value: int) -> int:
    """0/missing heartbeat limit means the configured default, not unlimited."""
    if value <= 0:
        return MEDIA_WORKER_CONCURRENCY
    return min(value, _MAX_DYNAMIC_LIMIT)
_shutdown_event = threading.Event()
_http_client = httpx.Client(timeout=10.0)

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
    "session",
    "sessdata",
    "bili_jct",
    "password",
    "passwd",
    "secret",
    "x-amz-signature",
    "x-amz-security-token",
    "x-amz-credential",
    "x-goog-signature",
    "x-goog-credential",
    "policy",
    "sessionid",
    "ticket",
    "hdnea",
    "hdnts",
    "wssecret",
    "wsts",
    "awsaccesskeyid",
    "googleaccessid",
    "key-pair-id",
}
_SENSITIVE_KEY_SUBSTRINGS = (
    "token", "secret", "signature", "password", "passwd", "credential",
    "api_key", "apikey", "access_key", "private_key", "sessdata",
    "sessionid", "x-amz-", "x-goog-",
)


def _is_sensitive_query_key(key: str) -> bool:
    k = (key or "").strip().lower()
    return k in SENSITIVE_QUERY_KEYS or any(sub in k for sub in _SENSITIVE_KEY_SUBSTRINGS)
_URL_RE = re.compile(r"""https?://[^\s'"<>]+""", re.IGNORECASE)
_BEARER_RE = re.compile(r"""(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s,;'"]+""")
_HEADER_SECRET_RE = re.compile(r"(?i)((?:x-internal-token|cookie|set-cookie)\s*[:=]\s*)[^\r\n]+")


def _redact_url(raw_url: str) -> str:
    try:
        parsed = urlparse(raw_url)
    except ValueError:
        return "[invalid-url]"
    if not parsed.scheme or not parsed.netloc:
        return raw_url
    netloc = parsed.netloc
    if "@" in netloc:
        _, host_part = netloc.rsplit("@", 1)
        netloc = f"***@{host_part}"
    query = parsed.query
    if query:
        pairs = parse_qsl(query, keep_blank_values=True)
        redacted_pairs = [
            (k, "[REDACTED]" if _is_sensitive_query_key(k) else v)
            for k, v in pairs
        ]
        query = urlencode(redacted_pairs, doseq=True)
    return urlunparse((parsed.scheme, netloc, parsed.path, parsed.params, query, ""))


def _redact_text(text: Any) -> str:
    s = str(text or "")
    s = _URL_RE.sub(lambda m: _redact_url(m.group(0)), s)
    s = _BEARER_RE.sub(r"\1[REDACTED]", s)
    s = _HEADER_SECRET_RE.sub(r"\1[REDACTED]", s)
    return s


def _adjust_active(delta: int) -> None:
    global _active_tasks
    with _active_lock:
        _active_tasks = max(0, _active_tasks + delta)


def _get_active() -> int:
    with _active_lock:
        return _active_tasks


def _headers() -> Dict[str, str]:
    return {"X-Internal-Token": INTERNAL_SERVICE_TOKEN, "Content-Type": "application/json"}


def _ensure_within_dir(path: Path, target_dir: Path) -> Path:
    resolved_dir = target_dir.resolve()
    resolved_path = path.resolve()
    if resolved_path == resolved_dir or not resolved_path.is_relative_to(resolved_dir):
        raise ValueError(f"output path escapes target directory: {path.name}")
    return path


def _heartbeat() -> None:
    global _dynamic_limit
    try:
        active = _get_active()
        resp = _http_client.post(
            f"{API_INTERNAL_URL}/api/v1/internal/workers/heartbeat",
            headers=_headers(),
            json={
                "id": WORKER_ID,
                "worker_type": "media-worker",
                "hostname": socket.gethostname(),
                "version": APP_VERSION,
                "status": "busy" if active > 0 else "online",
                "active_tasks": active,
                "max_concurrency": _dynamic_limit,
                "capabilities": {"ffmpeg": shutil.which("ffmpeg") is not None, "ffprobe": shutil.which("ffprobe") is not None},
            },
            timeout=5.0,
        )
        if resp.status_code == 200:
            limits = ((resp.json() or {}).get("data") or {}).get("limits") or {}
            if "media_worker" in limits:
                _dynamic_limit = _effective_limit(int(limits["media_worker"]))
    except Exception:
        pass


def _register_media(payload: Dict[str, Any]) -> str:
    resp = _http_client.post(
        f"{API_INTERNAL_URL}/api/v1/internal/media",
        headers=_headers(),
        json=payload,
        timeout=10.0,
    )
    resp.raise_for_status()
    body = resp.json()
    data = body.get("data") if isinstance(body, dict) else {}
    return str(data.get("id") or "") if isinstance(data, dict) else ""


def _update_recording(session_id: str, payload: Dict[str, Any], retries: int = 4) -> bool:
    for attempt in range(max(1, retries)):
        try:
            resp = _http_client.patch(
                f"{API_INTERNAL_URL}/api/v1/internal/recordings/{session_id}",
                headers=_headers(),
                json=payload,
                timeout=10.0,
            )
            if resp.status_code == 404:
                # Session already deleted or terminal; retrying will not help.
                return True
            resp.raise_for_status()
            return True
        except Exception as exc:
            logger.warning(
                "failed to update recording session %s (attempt %d/%d): %s",
                session_id,
                attempt + 1,
                max(1, retries),
                _redact_text(exc),
            )
            if attempt + 1 < max(1, retries):
                time.sleep(min(2.0 * (attempt + 1), 6.0))
    return False


def _is_safe_temp_dir(temp_dir: Path) -> bool:
    try:
        if not str(temp_dir) or temp_dir.is_symlink() or not temp_dir.exists() or not temp_dir.is_dir():
            return False
        tmp_root = (STORAGE_ROOT / "tmp").resolve()
        resolved = temp_dir.resolve()
        return resolved != tmp_root and resolved.is_relative_to(tmp_root)
    except (OSError, ValueError):
        return False


def _is_safe_temp_file(file_path: Path) -> bool:
    try:
        if not str(file_path) or file_path.is_symlink() or not file_path.exists() or not file_path.is_file():
            return False
        tmp_root = (STORAGE_ROOT / "tmp").resolve()
        resolved = file_path.resolve()
        return resolved != tmp_root and resolved.is_relative_to(tmp_root)
    except (OSError, ValueError):
        return False


def _unique_dest_path(dest_dir: Path, safe_name: str) -> Path:
    candidate = dest_dir / safe_name
    if not candidate.exists():
        return candidate
    stem = Path(safe_name).stem
    suffix = Path(safe_name).suffix
    counter = 1
    while True:
        candidate = dest_dir / f"{stem}_{counter}{suffix}"
        if not candidate.exists():
            return candidate
        counter += 1


def _reserve_dest_path(dest_dir: Path, safe_name: str) -> Path:
    """Atomically claim a destination name with an O_EXCL placeholder.

    _unique_dest_path alone is check-then-act: two concurrent finalizes
    could pick the same name and the later move/ffmpeg -y would overwrite
    the earlier file. The placeholder holds the name until the real file
    replaces it (move/ffmpeg overwrite the placeholder itself).
    """
    stem = Path(safe_name).stem
    suffix = Path(safe_name).suffix
    counter = 0
    while True:
        name = safe_name if counter == 0 else f"{stem}_{counter}{suffix}"
        candidate = dest_dir / name
        try:
            fd = os.open(candidate, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o644)
        except FileExistsError:
            counter += 1
            continue
        os.close(fd)
        return candidate


def _try_extract_cover(video_path: Path, cover_stem: str) -> Optional[str]:
    try:
        covers_dir = STORAGE_ROOT / "covers"
        covers_dir.mkdir(parents=True, exist_ok=True)
        thumb_path = _reserve_dest_path(covers_dir, f"{cover_stem}_thumb.jpg")
        _ensure_within_dir(thumb_path, covers_dir)
        extracted = extract_thumbnail(video_path, thumb_path)
        if extracted is not None and extracted.exists() and extracted.stat().st_size > 0:
            return f"covers/{thumb_path.name}"
        thumb_path.unlink(missing_ok=True)
    except Exception as exc:
        logger.debug("thumbnail extraction skipped for %s: %s", video_path.name, _redact_text(exc))
    return None


def _is_task_cancelled(rdb: Optional[redis.Redis], task_id: str) -> bool:
    if rdb is None:
        return False
    try:
        return rdb.get(f"aclex:control:{task_id}") == "cancel"
    except Exception:
        return False


def _finalize_download(job: Dict[str, Any], rdb: Optional[redis.Redis] = None) -> None:
    task_id = str(job["task_id"])
    uuid.UUID(task_id)
    user_id = job["user_id"]
    media_kind = str(job.get("media_kind") or "video").strip() or "video"
    base_folder = {"video": "videos", "image": "images", "gallery": "images", "audio": "audio"}.get(media_kind, "videos")
    temp_dir = Path(job.get("temp_dir") or "")

    primary_rel: Optional[str] = None
    downloaded_cover_rel: Optional[str] = None
    all_ok = True
    cancelled_mid_postprocess = False
    move_failed = False
    task_patched = False
    try:
        if _is_task_cancelled(rdb, task_id):
            logger.info("download task %s was cancelled before postprocess; skipping registration", task_id)
            return
        raw_files_val = job.get("files")
        raw_files: List[str] = [f for f in raw_files_val if isinstance(f, str) and f.strip()] if isinstance(raw_files_val, list) else []
        if media_kind in ("video", "audio"):
            # Process downloaded cover images before primary video/audio so videos can reuse them.
            raw_files.sort(key=lambda f: 0 if Path(f).suffix.lower() in IMAGE_EXTENSIONS else 1)

        verified_entries: List[tuple[Path, Dict[str, Any], str, str, str]] = []
        has_verified_primary = False
        for raw_file in raw_files:
            src = Path(raw_file)
            if not _is_safe_temp_file(src):
                logger.warning("skipping unsafe or missing file path for download task %s: %s", task_id, raw_file)
                all_ok = False
                continue
            check = verify_integrity(src)
            if not check.get("verified"):
                all_ok = False
                continue

            ext = src.suffix.lower()
            file_media_type = "image" if media_kind == "gallery" else media_kind
            file_source_type = "download"
            folder = base_folder
            if media_kind in ("video", "audio") and ext in IMAGE_EXTENSIONS:
                file_media_type = "cover"
                file_source_type = "cover"
                folder = "covers"
            elif ext in SIDECAR_EXTENSIONS:
                file_media_type = "subtitle"
                file_source_type = "subtitle"
                folder = "subtitles"
            elif media_kind in ("image", "gallery") and ext in VIDEO_EXTENSIONS:
                file_media_type = "video"
                folder = "videos"
            if file_source_type == "download":
                has_verified_primary = True
            verified_entries.append((src, check, file_media_type, file_source_type, folder))

        for src, check, file_media_type, file_source_type, folder in (verified_entries if has_verified_primary else []):
            if _is_task_cancelled(rdb, task_id):
                logger.info("download task %s cancelled during postprocess; aborting remaining files", task_id)
                cancelled_mid_postprocess = True
                break
            dest_dir = STORAGE_ROOT / folder
            safe_name = f"{task_id[:8]}_{src.name}"
            dest: Optional[Path] = None
            try:
                dest_dir.mkdir(parents=True, exist_ok=True)
                dest = _reserve_dest_path(dest_dir, safe_name)
                _ensure_within_dir(dest, dest_dir)
                shutil.move(str(src), str(dest))
            except Exception as exc:
                # Landing failure (disk full, permission, cross-device
                # error) must not kill the whole finalize and leave the
                # task stuck in "running": mark this file failed, keep
                # the temp dir for inspection/retry, finish the rest and
                # still patch the task to a terminal state below.
                logger.error(
                    "failed to land file %s for download task %s: %s",
                    src.name, task_id, _redact_text(exc),
                )
                if dest is not None:
                    dest.unlink(missing_ok=True)
                all_ok = False
                move_failed = True
                continue
            rel_path = f"{folder}/{dest.name}"
            mime, _ = mimetypes.guess_type(str(dest))

            cover_rel: Optional[str] = None
            extracted_cover_rel: Optional[str] = None
            if file_media_type == "video":
                if downloaded_cover_rel:
                    cover_rel = downloaded_cover_rel
                else:
                    extracted_cover_rel = _try_extract_cover(dest, dest.stem)
                    cover_rel = extracted_cover_rel

            try:
                payload: Dict[str, Any] = {
                    "user_id": user_id,
                    "media_type": file_media_type,
                    "source_type": file_source_type,
                    "source_task_id": task_id,
                    "platform_code": job.get("platform_code"),
                    "source_url": job.get("source_url"),
                    "title": src.stem,
                    "file_name": dest.name,
                    "storage_path": rel_path,
                    "mime_type": mime,
                    "file_ext": dest.suffix.lstrip("."),
                    "file_size_bytes": check.get("size_bytes", 0),
                    "sha256_hash": check.get("sha256"),
                    "width": check.get("width"),
                    "height": check.get("height"),
                    "duration_seconds": check.get("duration_seconds"),
                    "integrity_status": "verified",
                }
                if cover_rel:
                    payload["cover_path"] = cover_rel
                _register_media(payload)
                if file_source_type == "cover" and downloaded_cover_rel is None:
                    downloaded_cover_rel = rel_path
                elif file_source_type == "download":
                    primary_rel = rel_path
            except httpx.HTTPStatusError as exc:
                dest.unlink(missing_ok=True)
                if extracted_cover_rel:
                    (STORAGE_ROOT / extracted_cover_rel).unlink(missing_ok=True)
                if exc.response is not None and exc.response.status_code == 404:
                    logger.info("download task %s was cancelled or deleted during postprocess; cleaned up %s", task_id, rel_path)
                    cancelled_mid_postprocess = True
                    break
                logger.error("failed to register media file %s: %s", rel_path, _redact_text(exc))
                all_ok = False
            except Exception as exc:
                logger.error("failed to register media file %s: %s", rel_path, _redact_text(exc))
                dest.unlink(missing_ok=True)
                if extracted_cover_rel:
                    (STORAGE_ROOT / extracted_cover_rel).unlink(missing_ok=True)
                all_ok = False

        if cancelled_mid_postprocess:
            return

        patch_body: Dict[str, Any] = {
            "status": "completed" if primary_rel else "failed",
            "progress": 100.0 if primary_rel else 0.0,
            "output_path": primary_rel,
            "integrity_verified": all_ok and primary_rel is not None,
        }
        if job.get("platform_code"):
            patch_body["platform_code"] = job.get("platform_code")
        if job.get("title"):
            patch_body["title"] = str(job.get("title"))[:300]
        if not primary_rel:
            patch_body["error_message"] = "downloaded files failed integrity verification or media registration"
        try:
            resp = _http_client.patch(
                f"{API_INTERNAL_URL}/api/v1/internal/download-tasks/{task_id}",
                headers=_headers(),
                json=patch_body,
                timeout=10.0,
            )
            resp.raise_for_status()
            task_patched = True
        except Exception as exc:
            logger.error("failed to patch download task %s: %s", task_id, _redact_text(exc))
    except Exception as exc:
        # Unexpected finalize failure: still try to move the task to a
        # terminal state instead of leaving it running forever.
        logger.error("download finalize failed for task %s: %s", task_id, _redact_text(exc))
        if not task_patched and not cancelled_mid_postprocess:
            try:
                resp = _http_client.patch(
                    f"{API_INTERNAL_URL}/api/v1/internal/download-tasks/{task_id}",
                    headers=_headers(),
                    json={
                        "status": "completed" if primary_rel else "failed",
                        "progress": 100.0 if primary_rel else 0.0,
                        "output_path": primary_rel,
                        "integrity_verified": False,
                        "error_message": f"media postprocess failed: {_redact_text(exc)[:400]}",
                    },
                    timeout=10.0,
                )
                resp.raise_for_status()
            except Exception as patch_exc:
                logger.error("failed to patch download task %s: %s", task_id, _redact_text(patch_exc))
    finally:
        # Keep the temp dir when a landing failure left source files in it
        # (scheduler orphan cleanup reclaims it for terminal tasks).
        if not move_failed and _is_safe_temp_dir(temp_dir):
            shutil.rmtree(temp_dir, ignore_errors=True)


RECORDING_MIME_TYPES = {
    "mp4": "video/mp4",
    "mkv": "video/x-matroska",
    "ts": "video/mp2t",
}

PLATFORM_LABELS = {
    "douyin": "抖音",
    "kuaishou": "快手",
    "bilibili": "Bilibili",
    "twitch": "Twitch",
    "youtube": "YouTube",
    "yy": "YY",
    "douyu": "斗鱼",
    "huya": "虎牙",
    "netease_cc": "网易CC",
    "longzhu": "龙珠",
    "soop": "SOOP",
    "pandatv": "PandaTV",
    "inke": "映客",
    "huajiao": "花椒",
    "v6cn": "六间房",
    "jiuxiu": "九秀",
}


def _get_recording_meta(session_id: str) -> Dict[str, Any]:
    safe_id = str(uuid.UUID(session_id))
    for attempt in range(3):
        try:
            resp = _http_client.get(
                f"{API_INTERNAL_URL}/api/v1/internal/recordings/{safe_id}/meta",
                headers=_headers(),
                timeout=5.0,
            )
            if resp.status_code == 200:
                data = (resp.json() or {}).get("data") or {}
                raw_snap = data.get("snapshot_count")
                snap_count = 6
                if isinstance(raw_snap, (int, float)) and not isinstance(raw_snap, bool):
                    snap_count = max(0, int(raw_snap))
                ai_snapshot = data.get("ai_snapshot") if isinstance(data.get("ai_snapshot"), dict) else None
                return {
                    "streamer_name": str(data.get("streamer_name") or "").strip(),
                    "stream_title": str(data.get("stream_title") or "").strip(),
                    "room_url": str(data.get("room_url") or "").strip(),
                    "room_id": str(data.get("room_id") or "").strip(),
                    "avatar_url": str(data.get("avatar_url") or "").strip(),
                    "platform_code": str(data.get("platform_code") or "").strip(),
                    "skip_ai_snapshot": bool(data.get("skip_ai_snapshot")),
                    "snapshot_count": snap_count,
                    "ai_snapshot": ai_snapshot,
                }
            if resp.status_code == 404:
                return {}
        except Exception as exc:
            logger.warning(
                "failed to fetch recording meta for %s (attempt %d/3): %s",
                session_id,
                attempt + 1,
                _redact_text(exc),
            )
        if attempt < 2:
            time.sleep(1.5 * (attempt + 1))
    return {}


def _extract_and_prepare_recording_snapshots(
    video_path: Path,
    session_id: str,
    file_stem: str,
    ts_file: str,
    check: Dict[str, Any],
    snapshot_count: int,
    ai_config: Optional[Dict[str, Any]] = None,
    platform_code: str = "",
) -> tuple[Optional[str], List[Dict[str, Any]]]:
    """Extract HD snapshots for a finished recording and derive an upgraded video cover.

    Returns (best_cover_rel_path, prepared_snapshots). Never raises: any error
    logs a warning and returns (None, []) so callers fall back cleanly.
    """
    if snapshot_count <= 0:
        return None, []

    work_dir = STORAGE_ROOT / "tmp" / f"snap_{session_id[:12]}_{uuid.uuid4().hex[:6]}"
    images_dir = STORAGE_ROOT / "images"
    covers_dir = STORAGE_ROOT / "covers"
    prepared: List[Dict[str, Any]] = []
    best_cover_rel: Optional[str] = None
    try:
        images_dir.mkdir(parents=True, exist_ok=True)
        covers_dir.mkdir(parents=True, exist_ok=True)
        selected = extract_recording_snapshots(
            video_path,
            work_dir,
            count=snapshot_count,
            duration_seconds=check.get("duration_seconds"),
            width=check.get("width"),
            height=check.get("height"),
            ai_config=ai_config,
            platform_code=platform_code,
        )
        if not selected:
            return None, []

        total = len(selected)
        best_image_path: Optional[Path] = None
        for idx, item in enumerate(selected, start=1):
            src_img = Path(item["path"])
            dest_img = _reserve_dest_path(images_dir, f"{file_stem}_{ts_file}_shot{idx:02d}.jpg")
            _ensure_within_dir(dest_img, images_dir)
            try:
                shutil.move(str(src_img), str(dest_img))
            except Exception:
                dest_img.unlink(missing_ok=True)
                continue

            thumb_rel: Optional[str] = None
            thumb_dest = _reserve_dest_path(covers_dir, f"rec_{session_id[:12]}_shot{idx:02d}_thumb.jpg")
            try:
                _ensure_within_dir(thumb_dest, covers_dir)
                made = make_image_thumbnail(dest_img, thumb_dest, max_width=960, quality=3)
                if made is not None and made.exists() and made.stat().st_size > 0:
                    thumb_rel = f"covers/{made.name}"
                else:
                    thumb_dest.unlink(missing_ok=True)
            except Exception:
                thumb_dest.unlink(missing_ok=True)

            if item.get("is_best") or best_image_path is None:
                best_image_path = dest_img

            prepared.append(
                {
                    "dest_path": dest_img,
                    "storage_path": f"images/{dest_img.name}",
                    "file_name": dest_img.name,
                    "cover_path": thumb_rel,
                    "file_size_bytes": dest_img.stat().st_size,
                    "sha256_hash": item.get("sha256"),
                    "snapshot_index": idx,
                    "snapshot_total": total,
                    "captured_at_seconds": round(float(item.get("timestamp_seconds") or 0.0), 1),
                }
            )

        if best_image_path is not None and best_image_path.exists():
            cover_dest = _reserve_dest_path(covers_dir, f"rec_{session_id[:12]}_thumb.jpg")
            try:
                _ensure_within_dir(cover_dest, covers_dir)
                made_cover = make_image_thumbnail(best_image_path, cover_dest, max_width=960, quality=3)
                if made_cover is not None and made_cover.exists() and made_cover.stat().st_size > 0:
                    best_cover_rel = f"covers/{made_cover.name}"
                else:
                    cover_dest.unlink(missing_ok=True)
            except Exception:
                cover_dest.unlink(missing_ok=True)
        return best_cover_rel, prepared
    except Exception as exc:
        logger.warning("recording snapshot extraction skipped for %s: %s", session_id, _redact_text(exc))
        for p in prepared:
            try:
                Path(p["dest_path"]).unlink(missing_ok=True)
                if p.get("cover_path"):
                    (STORAGE_ROOT / p["cover_path"]).unlink(missing_ok=True)
            except OSError:
                pass
        if best_cover_rel:
            (STORAGE_ROOT / best_cover_rel).unlink(missing_ok=True)
        return None, []
    finally:
        shutil.rmtree(work_dir, ignore_errors=True)


def _finalize_recording(job: Dict[str, Any]) -> None:
    session_id = str(job["session_id"])
    uuid.UUID(session_id)
    user_id = job["user_id"]
    temp_dir = Path(job.get("temp_dir") or "")
    if not _is_safe_temp_dir(temp_dir):
        logger.warning("Rejected unsafe or missing temp_dir for recording session %s: %s", session_id, temp_dir)
        _update_recording(
            session_id,
            {
                "status": "failed",
                "integrity_verified": False,
                "error_message": "invalid or missing recording temp_dir",
            },
        )
        return

    keep_temp = True
    try:
        segments = sorted(p for p in temp_dir.glob("*.ts") if not p.is_symlink() and p.is_file())
        if not segments:
            logger.warning("No TS segments found for recording session %s", session_id)
            _update_recording(
                session_id,
                {
                    "status": "failed",
                    "integrity_verified": False,
                    "error_message": "no TS segments found for recording session",
                },
            )
            return

        segments_total = sum(p.stat().st_size for p in segments)
        if segments_total <= 0:
            logger.warning("Recording segments are all zero bytes for session %s", session_id)
            _update_recording(
                session_id,
                {
                    "status": "failed",
                    "integrity_verified": False,
                    "error_message": "recording segments are empty (zero bytes); segments kept in temp_dir",
                },
            )
            return

        requested_fmt = str(job.get("output_format") or "mp4").strip().lower().lstrip(".")
        out_ext = requested_fmt if requested_fmt in RECORDING_MIME_TYPES else "mp4"
        dest_dir = STORAGE_ROOT / "recordings"
        dest_dir.mkdir(parents=True, exist_ok=True)
        # Merging writes a second full copy beside the segments; refuse
        # up front (keeping segments) instead of failing mid-merge.
        free_bytes = shutil.disk_usage(dest_dir).free
        needed_bytes = segments_total + 256 * 1024 * 1024
        if free_bytes < needed_bytes:
            logger.error(
                "insufficient disk space to merge recording %s: free=%d needed=%d",
                session_id, free_bytes, needed_bytes,
            )
            _update_recording(
                session_id,
                {
                    "status": "failed",
                    "integrity_verified": False,
                    "error_message": (
                        f"insufficient disk space to merge recording: "
                        f"free {free_bytes // (1024*1024)} MB, need {needed_bytes // (1024*1024)} MB; "
                        f"segments kept in temp_dir"
                    ),
                },
            )
            return
        cst_now = datetime.now(timezone(timedelta(hours=8)))
        ts_file = cst_now.strftime("%Y-%m-%d-%H-%M")
        streamer_name = str(job.get("streamer_name") or "").strip()
        raw_title = str(job.get("stream_title") or "").strip()
        meta = _get_recording_meta(session_id)
        if not streamer_name:
            streamer_name = str(meta.get("streamer_name") or "").strip()
        if not raw_title:
            raw_title = str(meta.get("stream_title") or "").strip()
        room_url = str(meta.get("room_url") or "").strip()
        room_id = str(meta.get("room_id") or "").strip()
        avatar_url = str(meta.get("avatar_url") or "").strip()
        snapshot_count = meta.get("snapshot_count") if isinstance(meta.get("snapshot_count"), int) else 6
        ai_snapshot_cfg = meta.get("ai_snapshot") if isinstance(meta.get("ai_snapshot"), dict) else None
        display_name = streamer_name or raw_title or f"Live_{session_id[:8]}"
        safe_name = re.sub(r'[\\/:*?"<>|\r\n]+', "_", display_name).strip(" ._")[:60] or f"live_{session_id[:8]}"
        platform_label = PLATFORM_LABELS.get(str(job.get("platform_code") or "").strip().lower(), "")
        file_stem = f"{platform_label}_{safe_name}" if platform_label else safe_name
        out_path = _reserve_dest_path(dest_dir, f"{file_stem}_{ts_file}.{out_ext}")
        _ensure_within_dir(out_path, dest_dir)
        out_name = out_path.name
        stop_keepalive = threading.Event()

        def _keepalive_loop() -> None:
            while not stop_keepalive.wait(60.0):
                _update_recording(session_id, {"status": "running"}, retries=1)

        keepalive_thread = threading.Thread(target=_keepalive_loop, daemon=True)
        keepalive_thread.start()
        prepared_snapshots: List[Dict[str, Any]] = []
        cover_rel: Optional[str] = None
        try:
            merge_ts_segments(segments, out_path)
            check = verify_integrity(out_path)
            if check.get("verified"):
                plat_code = str(job.get("platform_code") or meta.get("platform_code") or "").strip().lower()
                cover_rel, prepared_snapshots = _extract_and_prepare_recording_snapshots(
                    out_path,
                    session_id,
                    file_stem,
                    ts_file,
                    check,
                    snapshot_count,
                    ai_config=ai_snapshot_cfg,
                    platform_code=plat_code,
                )
                if not cover_rel:
                    cover_rel = _try_extract_cover(out_path, f"rec_{session_id[:12]}")
        finally:
            stop_keepalive.set()
            keepalive_thread.join(timeout=2.0)

        def _cleanup_prepared_snapshots() -> None:
            for snap in prepared_snapshots:
                try:
                    Path(snap["dest_path"]).unlink(missing_ok=True)
                    if snap.get("cover_path"):
                        (STORAGE_ROOT / snap["cover_path"]).unlink(missing_ok=True)
                except OSError:
                    pass

        if check.get("verified"):
            title = display_name
            try:
                media_payload: Dict[str, Any] = {
                    "user_id": user_id,
                    "media_type": "recording",
                    "source_type": "recording",
                    "source_task_id": session_id,
                    "platform_code": job.get("platform_code"),
                    "title": title,
                    "file_name": out_name,
                    "storage_path": f"recordings/{out_name}",
                    "mime_type": RECORDING_MIME_TYPES[out_ext],
                    "file_ext": out_ext,
                    "file_size_bytes": check.get("size_bytes", 0),
                    "sha256_hash": check.get("sha256"),
                    "width": check.get("width"),
                    "height": check.get("height"),
                    "duration_seconds": check.get("duration_seconds"),
                    "integrity_status": "verified",
                }
                if cover_rel:
                    media_payload["cover_path"] = cover_rel
                media_file_id = _register_media(media_payload)
            except httpx.HTTPStatusError as exc:
                out_path.unlink(missing_ok=True)
                if cover_rel:
                    (STORAGE_ROOT / cover_rel).unlink(missing_ok=True)
                _cleanup_prepared_snapshots()
                if exc.response is not None and exc.response.status_code == 404:
                    logger.info("recording session %s was deleted during postprocess; cleaned up output file", session_id)
                    keep_temp = False
                    return
                raise
            except Exception:
                out_path.unlink(missing_ok=True)
                if cover_rel:
                    (STORAGE_ROOT / cover_rel).unlink(missing_ok=True)
                _cleanup_prepared_snapshots()
                raise
            if not media_file_id or int(check.get("size_bytes") or 0) <= 0:
                out_path.unlink(missing_ok=True)
                if cover_rel:
                    (STORAGE_ROOT / cover_rel).unlink(missing_ok=True)
                _cleanup_prepared_snapshots()
                _update_recording(
                    session_id,
                    {
                        "status": "failed",
                        "integrity_verified": False,
                        "error_message": "media registration returned no file id or zero size; segments kept in temp_dir",
                    },
                )
                return

            # Register the extracted HD snapshots into the Media Library image category.
            # Failures here are logged and cleaned up individually without failing the recording.
            for snap in prepared_snapshots:
                snap_meta: Dict[str, Any] = {
                    "author": display_name,
                    "recording_session_id": session_id,
                    "snapshot_index": snap["snapshot_index"],
                    "snapshot_total": snap["snapshot_total"],
                    "captured_at_seconds": snap["captured_at_seconds"],
                }
                if room_url:
                    snap_meta["author_url"] = room_url
                if room_id:
                    snap_meta["author_id"] = room_id
                if avatar_url:
                    snap_meta["author_avatar"] = avatar_url
                snap_payload: Dict[str, Any] = {
                    "user_id": user_id,
                    "media_type": "image",
                    "source_type": "recording_snapshot",
                    "source_task_id": session_id,
                    "platform_code": job.get("platform_code"),
                    "source_url": room_url or None,
                    "title": display_name,
                    "file_name": snap["file_name"],
                    "storage_path": snap["storage_path"],
                    "mime_type": "image/jpeg",
                    "file_ext": "jpg",
                    "file_size_bytes": snap["file_size_bytes"],
                    "sha256_hash": snap.get("sha256_hash"),
                    "width": check.get("width"),
                    "height": check.get("height"),
                    "integrity_status": "verified",
                    "metadata": snap_meta,
                }
                if snap.get("cover_path"):
                    snap_payload["cover_path"] = snap["cover_path"]
                try:
                    _register_media(snap_payload)
                except Exception as snap_exc:
                    logger.warning(
                        "failed to register recording snapshot %s for session %s: %s",
                        snap["file_name"],
                        session_id,
                        _redact_text(snap_exc),
                    )
                    try:
                        Path(snap["dest_path"]).unlink(missing_ok=True)
                        if snap.get("cover_path"):
                            (STORAGE_ROOT / snap["cover_path"]).unlink(missing_ok=True)
                    except OSError:
                        pass
            keep_temp = False
            duration_int = int(check["duration_seconds"]) if check.get("duration_seconds") is not None else None
            final_status = str(job.get("final_status") or "completed").strip()
            if final_status not in ("completed", "interrupted", "cancelled"):
                final_status = "completed"
            _update_recording(
                session_id,
                {
                    "status": final_status,
                    "final_media_file_id": media_file_id or None,
                    "integrity_verified": True,
                    "file_size_bytes": check.get("size_bytes", 0),
                    "duration_seconds": duration_int,
                },
            )
        else:
            out_path.unlink(missing_ok=True)
            _update_recording(
                session_id,
                {
                    "status": "failed",
                    "integrity_verified": False,
                    "error_message": check.get("error") or "recording integrity verification failed",
                },
            )
    except Exception as exc:
        safe_exc = _redact_text(exc)
        logger.error("recording finalize failed for session %s: %s", session_id, safe_exc)
        _update_recording(
            session_id,
            {
                "status": "failed",
                "integrity_verified": False,
                "error_message": f"recording postprocess failed: {safe_exc[:450]}",
            },
        )
    finally:
        # Never delete captured segments on failure: they are the only
        # copy of the recording and can be re-merged after freeing space.
        if not keep_temp and _is_safe_temp_dir(temp_dir):
            shutil.rmtree(temp_dir, ignore_errors=True)
        elif keep_temp:
            logger.warning("keeping recording segments for session %s in %s", session_id, temp_dir)


def _recurate_recording_snapshots(job: Dict[str, Any]) -> None:
    """Re-run AI / local cover & highlight snapshot curation on an existing local recording."""
    media_id = str(job.get("media_id") or "").strip()
    uuid.UUID(media_id)
    user_id = str(job.get("user_id") or "").strip()
    session_id = str(job.get("session_id") or "").strip()
    rel_storage = str(job.get("storage_path") or "").strip()
    if not rel_storage:
        return
    video_path = (STORAGE_ROOT / rel_storage).resolve()
    try:
        _ensure_within_dir(video_path, STORAGE_ROOT)
    except ValueError:
        logger.warning("recurate rejected unsafe storage_path: %s", rel_storage)
        return
    if not video_path.is_file():
        logger.warning("recurate skipped because local video is missing: %s", rel_storage)
        return

    meta = _get_recording_meta(session_id) if session_id else {}
    snapshot_count = meta.get("snapshot_count") if isinstance(meta.get("snapshot_count"), int) and meta["snapshot_count"] > 0 else 6
    ai_snapshot_cfg = meta.get("ai_snapshot") if isinstance(meta.get("ai_snapshot"), dict) else None
    plat_code = str(job.get("platform_code") or meta.get("platform_code") or "").strip().lower()
    display_name = str(meta.get("streamer_name") or job.get("title") or video_path.stem).strip()
    safe_name = re.sub(r'[\\/:*?"<>|\r\n]+', "_", display_name).strip(" ._")[:60] or video_path.stem[:40]
    platform_label = PLATFORM_LABELS.get(plat_code, "")
    file_stem = f"{platform_label}_{safe_name}" if platform_label else safe_name
    ts_file = datetime.now(timezone(timedelta(hours=8))).strftime("%Y-%m-%d-%H-%M")

    check = verify_integrity(video_path)
    if not check.get("verified"):
        logger.warning("recurate failed integrity check for media %s", media_id)
        return

    tag_id = session_id or media_id
    cover_rel, prepared_snapshots = _extract_and_prepare_recording_snapshots(
        video_path,
        tag_id,
        file_stem,
        ts_file,
        check,
        snapshot_count,
        ai_config=ai_snapshot_cfg,
        platform_code=plat_code,
    )
    if cover_rel:
        try:
            resp = _http_client.patch(
                f"{API_INTERNAL_URL}/api/v1/internal/media/{media_id}/cover",
                headers=_headers(),
                json={"cover_path": cover_rel},
                timeout=10.0,
            )
            resp.raise_for_status()
            logger.info("recurated cover updated for media %s -> %s", media_id, cover_rel)
        except Exception as exc:
            logger.warning("failed to update recurated cover for media %s: %s", media_id, _redact_text(exc))
            (STORAGE_ROOT / cover_rel).unlink(missing_ok=True)

    room_url = str(meta.get("room_url") or "").strip()
    room_id = str(meta.get("room_id") or "").strip()
    avatar_url = str(meta.get("avatar_url") or "").strip()
    for snap in prepared_snapshots:
        snap_meta: Dict[str, Any] = {
            "author": display_name,
            "recording_session_id": session_id or media_id,
            "snapshot_index": snap["snapshot_index"],
            "snapshot_total": snap["snapshot_total"],
            "captured_at_seconds": snap["captured_at_seconds"],
        }
        if room_url:
            snap_meta["author_url"] = room_url
        if room_id:
            snap_meta["author_id"] = room_id
        if avatar_url:
            snap_meta["author_avatar"] = avatar_url
        snap_payload: Dict[str, Any] = {
            "user_id": user_id,
            "media_type": "image",
            "source_type": "recording_snapshot",
            "source_task_id": session_id or None,
            "platform_code": plat_code or None,
            "source_url": room_url or None,
            "title": display_name,
            "file_name": snap["file_name"],
            "storage_path": snap["storage_path"],
            "mime_type": "image/jpeg",
            "file_ext": "jpg",
            "file_size_bytes": snap["file_size_bytes"],
            "sha256_hash": snap.get("sha256_hash"),
            "width": check.get("width"),
            "height": check.get("height"),
            "integrity_status": "verified",
            "metadata": snap_meta,
        }
        if snap.get("cover_path"):
            snap_payload["cover_path"] = snap["cover_path"]
        try:
            _register_media(snap_payload)
        except Exception as snap_exc:
            logger.warning("failed to register recurated snapshot %s: %s", snap["file_name"], _redact_text(snap_exc))
            try:
                Path(snap["dest_path"]).unlink(missing_ok=True)
                if snap.get("cover_path"):
                    (STORAGE_ROOT / snap["cover_path"]).unlink(missing_ok=True)
            except OSError:
                pass


def _update_trim_job(job_id: str, payload: Dict[str, Any], retries: int = 3) -> bool:
    for attempt in range(max(1, retries)):
        try:
            resp = _http_client.patch(
                f"{API_INTERNAL_URL}/api/v1/internal/trim-jobs/{job_id}",
                headers=_headers(),
                json=payload,
                timeout=10.0,
            )
            if resp.status_code == 404:
                return True
            resp.raise_for_status()
            return True
        except Exception as exc:
            logger.warning(
                "failed to update trim job %s (attempt %d/%d): %s",
                job_id,
                attempt + 1,
                max(1, retries),
                _redact_text(exc),
            )
            if attempt + 1 < max(1, retries):
                time.sleep(min(1.5 * (attempt + 1), 5.0))
    return False


def _trim_media_file(job: Dict[str, Any]) -> None:
    """Losslessly trim a local media file into a new Media Library entry without touching the original."""
    job_id = str(job.get("job_id") or "").strip()
    source_media_id = str(job.get("source_media_id") or "").strip()
    user_id = str(job.get("user_id") or "").strip()
    uuid.UUID(job_id)
    uuid.UUID(source_media_id)
    uuid.UUID(user_id)

    out_path: Optional[Path] = None
    cover_rel: Optional[str] = None
    try:
        start_sec = float(job.get("start_sec", -1))
        end_sec = float(job.get("end_sec", -1))
        if start_sec < 0 or end_sec <= start_sec:
            raise ValueError("裁剪起止时间不合法")

        rel_storage = str(job.get("storage_path") or "").strip()
        if not rel_storage:
            raise ValueError("missing source storage_path")
        src_path = (STORAGE_ROOT / rel_storage).resolve()
        _ensure_within_dir(src_path, STORAGE_ROOT)
        if not src_path.is_file():
            raise FileNotFoundError("本地源视频文件不存在")

        _update_trim_job(job_id, {"status": "running"})

        src_duration: Optional[float] = None
        try:
            probe_info = probe_media(src_path)
            raw_dur = (probe_info.get("format") or {}).get("duration")
            if raw_dur is not None:
                parsed = float(raw_dur)
                if parsed > 0:
                    src_duration = parsed
        except Exception as exc:
            logger.warning("trim source probe warning for %s: %s", source_media_id, _redact_text(exc))

        if src_duration is not None and end_sec > src_duration + 0.5:
            raise ValueError(f"结束时间超出视频总时长 ({src_duration:.1f}s)")

        media_type = str(job.get("media_type") or "recording").strip().lower()
        if media_type not in ("recording", "video"):
            media_type = "recording"
        source_type = str(job.get("source_type") or ("recording" if media_type == "recording" else "download")).strip().lower()
        if source_type not in ("recording", "download"):
            source_type = "recording" if media_type == "recording" else "download"

        dest_folder = "recordings" if media_type == "recording" else "videos"
        dest_dir = STORAGE_ROOT / dest_folder
        dest_dir.mkdir(parents=True, exist_ok=True)

        src_size = src_path.stat().st_size
        if src_duration and src_duration > 0:
            est_size = int(src_size * min(1.0, (end_sec - start_sec) / src_duration))
        else:
            est_size = src_size
        free_bytes = shutil.disk_usage(dest_dir).free
        needed_bytes = min(src_size, max(est_size, 0)) + 128 * 1024 * 1024
        if free_bytes < needed_bytes:
            raise RuntimeError(
                f"磁盘可用空间不足（剩余 {free_bytes // (1024 * 1024)} MB，需要约 {needed_bytes // (1024 * 1024)} MB）"
            )

        src_ext = src_path.suffix.lower().lstrip(".")
        out_ext = src_ext if src_ext in ("mp4", "mkv", "webm", "mov", "m4v") else "mp4"

        plat_code = str(job.get("platform_code") or "").strip().lower()
        plat_label = PLATFORM_LABELS.get(plat_code, "")
        author = str(job.get("author") or "").strip()
        orig_title = str(job.get("orig_title") or "").strip()
        clip_title = str(job.get("title") or "").strip() or orig_title or author or src_path.stem
        base_name = author or orig_title or src_path.stem
        safe_base = re.sub(r'[\\/:*?"<>|\r\n]+', "_", base_name).strip(" ._")[:50] or src_path.stem[:40]
        if plat_label and not safe_base.startswith(f"{plat_label}_"):
            file_stem = f"{plat_label}_{safe_base}"
        else:
            file_stem = safe_base
        ts_file = datetime.now(timezone(timedelta(hours=8))).strftime("%Y-%m-%d-%H-%M")
        out_path = _reserve_dest_path(dest_dir, f"{file_stem}_clip_{ts_file}_{job_id[:6]}.{out_ext}")
        _ensure_within_dir(out_path, dest_dir)

        trim_media_lossless(src_path, out_path, start_sec, end_sec)
        check = verify_integrity(out_path)
        if not check.get("verified") or int(check.get("size_bytes") or 0) <= 0:
            raise RuntimeError(check.get("error") or "裁剪后视频完整性校验失败")

        cover_rel = _try_extract_cover(out_path, f"trim_{job_id[:12]}")

        mime = RECORDING_MIME_TYPES.get(out_ext)
        if not mime:
            mime, _ = mimetypes.guess_type(str(out_path))
        if not mime:
            mime = "video/mp4"

        meta: Dict[str, Any] = {
            "trimmed_from_media_id": source_media_id,
            "trim_job_id": job_id,
            "trim_start_sec": round(start_sec, 1),
            "trim_end_sec": round(end_sec, 1),
        }
        for key in ("author", "author_url", "author_id", "author_avatar", "stream_title"):
            val = str(job.get(key) or "").strip()
            if val:
                meta[key] = val

        media_payload: Dict[str, Any] = {
            "user_id": user_id,
            "media_type": media_type,
            "source_type": source_type,
            "platform_code": plat_code or None,
            "source_url": str(job.get("source_url") or "").strip() or None,
            "title": clip_title,
            "file_name": out_path.name,
            "storage_path": f"{dest_folder}/{out_path.name}",
            "mime_type": mime,
            "file_ext": out_ext,
            "file_size_bytes": check.get("size_bytes", 0),
            "sha256_hash": check.get("sha256"),
            "width": check.get("width"),
            "height": check.get("height"),
            "duration_seconds": check.get("duration_seconds"),
            "integrity_status": "verified",
            "metadata": meta,
        }
        if cover_rel:
            media_payload["cover_path"] = cover_rel

        new_media_id = _register_media(media_payload)
        if not new_media_id:
            raise RuntimeError("新裁剪视频入库失败（未返回媒体 ID）")

        _update_trim_job(
            job_id,
            {
                "status": "completed",
                "new_media_id": new_media_id,
                "new_file_name": out_path.name,
                "new_media_type": media_type,
                "title": clip_title,
                "duration_seconds": check.get("duration_seconds"),
                "file_size_bytes": check.get("size_bytes", 0),
            },
        )
        logger.info(
            "trimmed media %s [%.2fs-%.2fs] -> %s (%s)",
            source_media_id,
            start_sec,
            end_sec,
            new_media_id,
            out_path.name,
        )
    except Exception as exc:
        if out_path is not None:
            out_path.unlink(missing_ok=True)
        if cover_rel:
            (STORAGE_ROOT / cover_rel).unlink(missing_ok=True)
        safe_exc = _redact_text(exc)
        logger.error("media trim failed for job %s (source=%s): %s", job_id, source_media_id, safe_exc)
        _update_trim_job(
            job_id,
            {
                "status": "failed",
                "error_message": f"无损裁剪失败：{safe_exc[:400]}",
            },
        )


_inflight_lock = threading.Lock()
_inflight_jobs: set = set()


def _handle_job(job: Dict[str, Any], rdb: Optional[redis.Redis] = None) -> None:
    # Duplicate delivery of the same finalize job must not run twice
    # concurrently (double registration / same-name landing races).
    jtype = job.get("job_type")
    if jtype == "recording_recurate":
        job_key = str(job.get("media_id") or "")
    elif jtype == "media_trim":
        job_key = str(job.get("job_id") or "")
    else:
        job_key = str(job.get("session_id") or job.get("task_id") or "")
    if job_key:
        with _inflight_lock:
            if job_key in _inflight_jobs:
                logger.warning("skipping duplicate in-flight media-worker job %s", job_key)
                return
            _inflight_jobs.add(job_key)
    try:
        if jtype == "recording_finalize":
            _finalize_recording(job)
        elif jtype == "recording_recurate":
            _recurate_recording_snapshots(job)
        elif jtype == "media_trim":
            _trim_media_file(job)
        else:
            _finalize_download(job, rdb=rdb)
    except Exception as exc:
        logger.error("media-worker job failed: %s", _redact_text(exc))
    finally:
        if job_key:
            with _inflight_lock:
                _inflight_jobs.discard(job_key)


def _install_signal_handlers() -> None:
    def _on_signal(signum: int, _frame: Any) -> None:
        logger.info("Received signal %d; shutting down media-worker gracefully...", signum)
        _shutdown_event.set()

    for sig in (signal.SIGTERM, signal.SIGINT):
        try:
            signal.signal(sig, _on_signal)
        except ValueError:
            pass


def _dead_letter(rdb: redis.Redis, queue: str, raw: str) -> None:
    """Park a malformed job in a bounded dead-letter list for inspection
    instead of silently losing it (full ack/redelivery needs queue redesign)."""
    try:
        rdb.lpush(queue, raw)
        rdb.ltrim(queue, 0, 99)
    except Exception:
        pass


def main() -> None:
    _install_signal_handlers()
    logger.info("Starting Aclex Media Worker (%s, initial_concurrency=%d)", WORKER_ID, _dynamic_limit)
    last_hb = 0.0
    redis_pool = redis.ConnectionPool.from_url(REDIS_URL, decode_responses=True, socket_connect_timeout=5)
    rdb: Optional[redis.Redis] = None

    try:
        with ThreadPoolExecutor(max_workers=32) as pool:
            while not _shutdown_event.is_set():
                if time.time() - last_hb > 20:
                    _heartbeat()
                    last_hb = time.time()
                try:
                    if rdb is None:
                        rdb = redis.Redis(connection_pool=redis_pool)
                    limit = _effective_limit(_dynamic_limit)
                    if _get_active() >= limit:
                        time.sleep(0.5)
                        continue
                    item = rdb.brpop("aclex:queue:media_postprocess", timeout=2)
                    if not item:
                        continue
                    _, raw = item
                    try:
                        job = json.loads(raw)
                    except json.JSONDecodeError as exc:
                        logger.warning("dead-lettering malformed JSON from media_postprocess queue: %s", exc)
                        _dead_letter(rdb, "aclex:queue:media_postprocess:dead", raw)
                        continue
                    if not isinstance(job, dict):
                        logger.warning("dead-lettering non-object job payload from media_postprocess queue")
                        _dead_letter(rdb, "aclex:queue:media_postprocess:dead", raw)
                        continue

                    def _run(jb: Dict[str, Any] = job, client: Optional[redis.Redis] = rdb) -> None:
                        try:
                            _handle_job(jb, rdb=client)
                        except Exception as exc:
                            logger.error("media-worker task raised unhandled error: %s", _redact_text(exc))
                        finally:
                            _adjust_active(-1)

                    _adjust_active(1)
                    try:
                        pool.submit(_run)
                    except Exception:
                        _adjust_active(-1)
                        raise
                except Exception as exc:
                    if _shutdown_event.is_set():
                        break
                    logger.warning("media-worker loop warning: %s", _redact_text(exc))
                    rdb = None
                    time.sleep(3)
    finally:
        redis_pool.disconnect()
        _http_client.close()


if __name__ == "__main__":
    main()
