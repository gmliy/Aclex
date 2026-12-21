from __future__ import annotations

import hashlib
import json
import math
import os
import signal
import subprocess
import tempfile
import time
from pathlib import Path
from typing import Any, Dict, List, Optional


def _env_timeout(key: str, default: int, minimum: int) -> int:
    raw = (os.getenv(key) or "").strip()
    try:
        val = int(raw) if raw else default
    except ValueError:
        return default
    return max(minimum, val)

IMAGE_EXTENSIONS = {".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".avif"}
VIDEO_EXTENSIONS = {".mp4", ".webm", ".mkv", ".mov", ".m4v", ".avi", ".flv", ".ts"}
SIDECAR_EXTENSIONS = {".vtt", ".srt", ".ass", ".ssa", ".lrc", ".txt", ".json"}


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


_MAX_STDOUT_BYTES = 4 * 1024 * 1024
_MAX_STDERR_BYTES = 256 * 1024


def _run_capped(args, timeout: int):
    """Run ffmpeg/ffprobe with stdout/stderr spooled to temp files and
    polled, so unbounded output cannot OOM the worker; exceeding a cap or
    the timeout kills the process group. Returns a CompletedProcess."""
    with tempfile.TemporaryFile() as out_file, tempfile.TemporaryFile() as err_file:
        proc = subprocess.Popen(
            args, shell=False, stdout=out_file, stderr=err_file,
            start_new_session=True,
        )
        deadline = time.monotonic() + max(1, timeout)
        while True:
            rc = proc.poll()
            out_size = os.fstat(out_file.fileno()).st_size
            err_size = os.fstat(err_file.fileno()).st_size
            if out_size > _MAX_STDOUT_BYTES or err_size > _MAX_STDERR_BYTES:
                _kill_group(proc)
                raise RuntimeError("ffmpeg/ffprobe output exceeds limit")
            if rc is not None:
                break
            if time.monotonic() >= deadline:
                _kill_group(proc)
                raise subprocess.TimeoutExpired(args, timeout)
            time.sleep(0.05)
        out_file.seek(0)
        err_file.seek(0)
        return subprocess.CompletedProcess(
            args,
            proc.returncode,
            stdout=out_file.read(_MAX_STDOUT_BYTES + 1).decode("utf-8", "replace"),
            stderr=err_file.read(_MAX_STDERR_BYTES + 1).decode("utf-8", "replace"),
        )


def _kill_group(proc) -> None:
    try:
        os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
    except OSError:
        try:
            proc.kill()
        except Exception:
            pass
    try:
        proc.wait(timeout=5)
    except Exception:
        pass


def probe_media(path: Path, timeout: Optional[int] = None) -> Dict[str, Any]:
    """Inspect a media file using ffprobe with argument array (shell=False)."""
    effective_timeout = timeout if timeout is not None else _env_timeout("FFPROBE_TIMEOUT_SECONDS", 120, 10)
    proc = _run_capped(
        [
            "ffprobe",
            "-v",
            "error",
            # Local files only: a crafted container/playlist must not make
            # ffprobe fetch http/file URLs embedded in it (SSRF).
            "-protocol_whitelist",
            "file,pipe",
            "-print_format",
            "json",
            "-show_format",
            "-show_streams",
            "-i",
            str(path),
        ],
        timeout=effective_timeout,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"ffprobe failed: {proc.stderr.strip()[:300]}")
    data = json.loads(proc.stdout)
    if not isinstance(data, dict):
        raise RuntimeError("ffprobe returned non-object JSON payload")
    return data


def _check_magic_bytes(path: Path, ext: str) -> Optional[str]:
    try:
        with path.open("rb") as f:
            head = f.read(64)
    except OSError as exc:
        return f"cannot read file: {exc}"
    if ext in IMAGE_EXTENSIONS:
        is_image = (
            head.startswith(b"\xff\xd8\xff")  # JPEG
            or head.startswith(b"\x89PNG\r\n\x1a\n")  # PNG
            or head[:6] in (b"GIF87a", b"GIF89a")
            or (head[:4] == b"RIFF" and head[8:12] == b"WEBP")
            or head.startswith(b"BM")  # BMP
            or (len(head) >= 12 and head[4:8] == b"ftyp" and head[8:12] in (b"avif", b"avis", b"mif1", b"mif2", b"heic", b"heix", b"hevc", b"mif1"))
        )
        return None if is_image else "file content is not a recognized image (magic bytes mismatch)"
    if ext == ".vtt":
        return None if head.lstrip(b"\xef\xbb\xbf \t\r\n").startswith(b"WEBVTT") else "subtitle is not WebVTT"
    if ext == ".json":
        try:
            if path.stat().st_size > 16 * 1024 * 1024:
                return "json sidecar too large"
            json.loads(path.read_text(encoding="utf-8", errors="strict"))
        except Exception:
            return "json sidecar does not parse"
        return None
    if b"\x00" in head:
        return "sidecar contains binary data"
    stripped = head.lstrip().lower()
    if stripped.startswith((b"<!doctype html", b"<html")):
        return "sidecar content is HTML, not text"
    return None


def verify_integrity(path: Path) -> Dict[str, Any]:
    """Verify file exists, is non-empty, and parses cleanly with ffprobe for audio/video."""
    if not path.is_file() or path.stat().st_size == 0:
        return {"verified": False, "error": "file missing or zero bytes"}

    ext = path.suffix.lower()
    if ext in IMAGE_EXTENSIONS or ext in SIDECAR_EXTENSIONS:
        # Extension alone proves nothing: an HTML error page saved as .jpg
        # must not pass. Check magic bytes (any known image format is
        # accepted regardless of extension -- CDNs routinely mislabel
        # webp as .jpg) / basic sidecar sanity.
        magic_error = _check_magic_bytes(path, ext)
        if magic_error:
            return {"verified": False, "error": magic_error}
        return {
            "verified": True,
            "size_bytes": path.stat().st_size,
            "sha256": sha256_file(path),
        }

    try:
        info = probe_media(path)
        raw_fmt = info.get("format")
        fmt = raw_fmt if isinstance(raw_fmt, dict) else {}
        raw_streams = info.get("streams")
        streams = raw_streams if isinstance(raw_streams, list) else []
        width = None
        height = None
        for st in streams:
            if isinstance(st, dict) and st.get("codec_type") == "video":
                w = st.get("width")
                h = st.get("height")
                if isinstance(w, int) and not isinstance(w, bool) and w > 0:
                    width = w
                if isinstance(h, int) and not isinstance(h, bool) and h > 0:
                    height = h
                break
        duration: Optional[float] = None
        raw_duration = fmt.get("duration")
        if raw_duration is not None:
            try:
                parsed_dur = float(raw_duration)
                if math.isfinite(parsed_dur) and parsed_dur >= 0:
                    duration = parsed_dur
            except (TypeError, ValueError):
                duration = None
        return {
            "verified": True,
            "size_bytes": path.stat().st_size,
            "sha256": sha256_file(path),
            "duration_seconds": duration,
            "width": width,
            "height": height,
        }
    except Exception as exc:
        return {"verified": False, "error": str(exc)}


def merge_ts_segments(segments: List[Path], output_path: Path, timeout: Optional[int] = None) -> Path:
    """Losslessly concatenate recorded .ts segments and remux to MP4/MKV/TS using FFmpeg concat demuxer."""
    if not segments:
        raise ValueError("no segments provided for merge")
    effective_timeout = timeout if timeout is not None else _env_timeout("FFMPEG_MERGE_TIMEOUT_SECONDS", 7200, 60)
    out_ext = output_path.suffix.lower()
    is_mp4 = out_ext == ".mp4"
    # Concat-list injection guard: a segment name containing a newline
    # could inject extra "file ..." directives; quotes are escaped below.
    for seg in segments:
        if "\n" in str(seg) or "\r" in str(seg):
            raise ValueError("segment path contains newline")
    fd, concat_name = tempfile.mkstemp(
        prefix=f"{output_path.stem}_concat_", suffix=".txt", dir=str(output_path.parent)
    )
    concat_file = Path(concat_name)
    lines = [f"file '{str(seg.resolve()).replace(chr(39), chr(39) + chr(92) + chr(39) + chr(39))}'" for seg in segments]
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        f.write("\n".join(lines))

    def _run_merge(use_aac_bsf: bool) -> subprocess.CompletedProcess[str]:
        cmd = [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-protocol_whitelist",
            "file,pipe",
            "-f",
            "concat",
            "-safe",
            "0",
            "-i",
            str(concat_file),
            "-c",
            "copy",
        ]
        if is_mp4 and use_aac_bsf:
            cmd.extend(["-bsf:a", "aac_adtstoasc"])
        if is_mp4:
            cmd.extend(["-movflags", "+faststart"])
        cmd.append(str(output_path))
        return _run_capped(cmd, timeout=effective_timeout)

    try:
        proc = _run_merge(use_aac_bsf=False)
        if is_mp4 and proc.returncode != 0 and "aac_adtstoasc" in (proc.stderr or ""):
            proc = _run_merge(use_aac_bsf=True)
        if proc.returncode != 0:
            output_path.unlink(missing_ok=True)
            raise RuntimeError(f"ffmpeg merge failed: {proc.stderr.strip()[:400]}")
        return output_path
    except Exception:
        output_path.unlink(missing_ok=True)
        raise
    finally:
        concat_file.unlink(missing_ok=True)


def extract_thumbnail(
    video_path: Path,
    thumb_path: Path,
    timestamp: str = "00:00:01",
    timeout: Optional[int] = None,
) -> Optional[Path]:
    effective_timeout = timeout if timeout is not None else _env_timeout("FFMPEG_THUMBNAIL_TIMEOUT_SECONDS", 60, 10)
    timestamps = [timestamp]
    if timestamp != "00:00:00":
        timestamps.append("00:00:00")
    for ts in timestamps:
        try:
            proc = _run_capped(
                [
                    "ffmpeg",
                    "-y",
                    "-hide_banner",
                    "-loglevel",
                    "error",
                    "-protocol_whitelist",
                    "file,pipe",
                    "-ss",
                    ts,
                    "-i",
                    str(video_path),
                    "-frames:v",
                    "1",
                    str(thumb_path),
                ],
                timeout=effective_timeout,
            )
        except (subprocess.TimeoutExpired, OSError, RuntimeError):
            thumb_path.unlink(missing_ok=True)
            return None
        if proc.returncode == 0 and thumb_path.exists() and thumb_path.stat().st_size > 0:
            return thumb_path
        thumb_path.unlink(missing_ok=True)
    return None
