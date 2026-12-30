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
                    "-threads",
                    "1",
                    "-protocol_whitelist",
                    "file,pipe",
                    "-ss",
                    ts,
                    "-i",
                    str(video_path),
                    "-frames:v",
                    "1",
                    "-q:v",
                    "3",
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


def _parse_signalstats(stdout: str) -> Dict[str, float]:
    stats: Dict[str, float] = {}
    for line in (stdout or "").splitlines():
        if "lavfi.signalstats." not in line or "=" not in line:
            continue
        key, raw_val = line.split("=", 1)
        metric = key.strip().rsplit(".", 1)[-1]
        if metric not in ("YAVG", "YMIN", "YMAX", "SATAVG"):
            continue
        try:
            val = float(raw_val.strip())
            if math.isfinite(val):
                stats[metric] = val
        except ValueError:
            continue
    return stats


def _score_snapshot_candidate(
    size_bytes: int,
    width: Optional[int],
    height: Optional[int],
    stats: Dict[str, float],
) -> float:
    pixels = (width * height) if (width and height and width > 0 and height > 0) else (1280 * 720)
    bpp = float(size_bytes) / float(max(pixels, 1))
    # Higher compressed JPEG bytes-per-pixel at constant -q:v 2 correlates
    # strongly with sharper focus and richer visual detail vs blurred/solid frames.
    detail_score = min(bpp * 140.0, 45.0)

    yavg = stats.get("YAVG")
    brightness_score = 15.0
    if yavg is not None:
        if yavg < 25.0:
            brightness_score = -35.0
        elif yavg < 55.0:
            brightness_score = (yavg - 25.0) / 30.0 * 25.0
        elif yavg <= 205.0:
            brightness_score = 30.0
        elif yavg <= 235.0:
            brightness_score = (235.0 - yavg) / 30.0 * 25.0
        else:
            brightness_score = -25.0

    ymin = stats.get("YMIN")
    ymax = stats.get("YMAX")
    contrast_score = 8.0
    if ymin is not None and ymax is not None:
        spread = max(0.0, ymax - ymin)
        if spread < 30.0:
            contrast_score = -25.0
        else:
            contrast_score = min(spread / 210.0, 1.0) * 15.0

    satavg = stats.get("SATAVG")
    sat_score = min(max(satavg, 0.0) / 35.0, 1.0) * 10.0 if satavg is not None else 4.0

    return round(detail_score + brightness_score + contrast_score + sat_score, 3)


def make_image_thumbnail(
    src_image: Path,
    thumb_path: Path,
    max_width: int = 960,
    quality: int = 3,
    timeout: Optional[int] = None,
) -> Optional[Path]:
    """Create a lightweight resized JPEG preview thumbnail from an image."""
    effective_timeout = timeout if timeout is not None else _env_timeout("FFMPEG_THUMBNAIL_TIMEOUT_SECONDS", 60, 10)
    try:
        proc = _run_capped(
            [
                "ffmpeg",
                "-y",
                "-hide_banner",
                "-loglevel",
                "error",
                "-threads",
                "1",
                "-protocol_whitelist",
                "file,pipe",
                "-i",
                str(src_image),
                "-vf",
                f"scale='min({max(64, max_width)},iw)':-2",
                "-frames:v",
                "1",
                "-q:v",
                str(max(2, min(15, quality))),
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


def _compute_image_fingerprint(image_path: Path, timeout: int = 15) -> Optional[tuple[int, bytes]]:
    """Compute a lightweight 64-bit dHash + 9x8 grayscale sample for visual similarity dedup."""
    try:
        proc = subprocess.run(
            [
                "ffmpeg",
                "-v",
                "error",
                "-threads",
                "1",
                "-protocol_whitelist",
                "file,pipe",
                "-i",
                str(image_path),
                "-vf",
                "scale=9:8:flags=area,format=gray",
                "-frames:v",
                "1",
                "-f",
                "rawvideo",
                "pipe:1",
            ],
            shell=False,
            capture_output=True,
            timeout=max(3, timeout),
            check=False,
        )
    except (subprocess.TimeoutExpired, OSError):
        return None
    raw = proc.stdout or b""
    if proc.returncode != 0 or len(raw) < 72:
        return None
    sample = raw[:72]
    dhash = 0
    for row in range(8):
        base = row * 9
        for col in range(8):
            dhash = (dhash << 1) | (1 if sample[base + col] < sample[base + col + 1] else 0)
    return dhash, sample


def _fingerprint_distance(
    fp_a: Optional[tuple[int, bytes]],
    fp_b: Optional[tuple[int, bytes]],
) -> tuple[int, float]:
    if fp_a is None or fp_b is None:
        return 64, 255.0
    hamming = (fp_a[0] ^ fp_b[0]).bit_count()
    mad = sum(abs(a - b) for a, b in zip(fp_a[1], fp_b[1])) / 72.0
    return hamming, mad


def _is_visually_similar(
    fp_a: Optional[tuple[int, bytes]],
    fp_b: Optional[tuple[int, bytes]],
) -> bool:
    if fp_a is None or fp_b is None:
        return False
    hamming, mad = _fingerprint_distance(fp_a, fp_b)
    return hamming <= 10 or (hamming <= 14 and mad < 14.0)


def _select_diverse_snapshots(
    candidates: List[Dict[str, Any]],
    target_count: int,
) -> List[Dict[str, Any]]:
    """Select up to `target_count` high-scoring, visually diverse snapshots.

    Pass 1 picks highest-scoring frames that are not visually similar to any
    already-chosen frame. Pass 2 backfills remaining slots (for mostly static
    streams) using farthest-point selection to maximize visual variety.
    """
    if not candidates or target_count <= 0:
        return []
    ranked = sorted(candidates, key=lambda c: c["score"], reverse=True)
    selected: List[Dict[str, Any]] = []
    leftover: List[Dict[str, Any]] = []

    for cand in ranked:
        if len(selected) >= target_count:
            leftover.append(cand)
            continue
        if any(_is_visually_similar(cand.get("fingerprint"), picked.get("fingerprint")) for picked in selected):
            leftover.append(cand)
            continue
        selected.append(cand)

    while len(selected) < target_count and leftover:
        best_idx = 0
        best_key = (-1.0, float("-inf"))
        for i, cand in enumerate(leftover):
            min_dist = min(
                (h * 4.0 + m for h, m in (_fingerprint_distance(cand.get("fingerprint"), p.get("fingerprint")) for p in selected)),
                default=255.0,
            )
            key = (min_dist, cand["score"])
            if key > best_key:
                best_key = key
                best_idx = i
        selected.append(leftover.pop(best_idx))

    return selected


def build_snapshot_contact_sheet(
    image_paths: List[Path],
    output_path: Path,
    tile_size: int = 360,
    timeout: Optional[int] = None,
) -> Optional[Path]:
    """Assemble numbered candidate frames into a single grid JPEG for vision AI ranking."""
    n = len(image_paths)
    if n <= 0:
        return None
    effective_timeout = timeout if timeout is not None else _env_timeout("FFMPEG_THUMBNAIL_TIMEOUT_SECONDS", 60, 10)
    cols = 4 if n <= 16 else 5
    rows = int(math.ceil(n / cols))
    total_slots = cols * rows
    tile_px = max(160, min(480, int(tile_size)))

    font_path = Path("/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf")
    font_opt = f"fontfile={font_path}:" if font_path.is_file() else ""

    cmd: List[str] = [
        "ffmpeg",
        "-y",
        "-hide_banner",
        "-loglevel",
        "error",
        "-threads",
        "1",
        "-protocol_whitelist",
        "file,pipe",
    ]
    for p in image_paths:
        cmd.extend(["-i", str(p)])

    filter_parts: List[str] = []
    concat_inputs: List[str] = []
    for idx in range(n):
        label = f"v{idx}"
        filter_parts.append(
            f"[{idx}:v]scale={tile_px}:{tile_px}:force_original_aspect_ratio=decrease,"
            f"pad={tile_px}:{tile_px}:(ow-iw)/2:(oh-ih)/2:color=black,"
            f"drawtext={font_opt}text='{idx + 1}':fontcolor=white:fontsize=32:"
            f"box=1:boxcolor=black@0.82:boxborderw=8:x=8:y=8[{label}]"
        )
        concat_inputs.append(f"[{label}]")

    for pad_idx in range(n, total_slots):
        label = f"p{pad_idx}"
        filter_parts.append(f"color=c=black:s={tile_px}x{tile_px}:r=1:d=1,trim=end_frame=1[{label}]")
        concat_inputs.append(f"[{label}]")

    filter_parts.append(
        f"{''.join(concat_inputs)}concat=n={total_slots}:v=1:a=0,"
        f"tile={cols}x{rows}:padding=4:margin=4:color=white[grid]"
    )
    cmd.extend([
        "-filter_complex",
        ";".join(filter_parts),
        "-map",
        "[grid]",
        "-frames:v",
        "1",
        "-q:v",
        "4",
        str(output_path),
    ])

    try:
        proc = _run_capped(cmd, timeout=effective_timeout)
    except (subprocess.TimeoutExpired, OSError, RuntimeError):
        output_path.unlink(missing_ok=True)
        return None
    if proc.returncode == 0 and output_path.exists() and output_path.stat().st_size > 0:
        return output_path
    output_path.unlink(missing_ok=True)
    return None


def extract_recording_snapshots(
    video_path: Path,
    work_dir: Path,
    count: int = 6,
    duration_seconds: Optional[float] = None,
    width: Optional[int] = None,
    height: Optional[int] = None,
    timeout: Optional[int] = None,
    ai_config: Optional[Dict[str, Any]] = None,
    platform_code: str = "",
) -> List[Dict[str, Any]]:
    """Extract up to `count` crisp, well-lit, visually diverse HD JPEG snapshots spread across a recording.

    Samples extra candidate windows across [5%, 95%] of the video using
    single-threaded FFmpeg fast keyframe seek + `thumbnail` & `signalstats`
    filters, scores each frame on detail/brightness/contrast/saturation, deduplicates
    exact and visually similar frames via 64-bit dHash + luminance MAD, optionally
    delegates final aesthetic curation to an OpenAI-compatible vision model via a
    numbered contact sheet (with automatic fallback), and returns the selected
    frames sorted chronologically with the best frame flagged `is_best=True`.
    """
    if count <= 0:
        return []
    target_count = max(1, int(count))
    per_shot_timeout = timeout if timeout is not None else _env_timeout("FFMPEG_THUMBNAIL_TIMEOUT_SECONDS", 60, 10)
    work_dir.mkdir(parents=True, exist_ok=True)
    ai_active = (
        isinstance(ai_config, dict)
        and bool(ai_config.get("enabled"))
        and bool(str(ai_config.get("api_key") or "").strip())
        and target_count <= 36
    )

    # Sample a ~3x candidate pool when AI vision curation is active so the model
    # has strong rejection headroom (e.g. picking top 6 from 18 or top 12 from 36),
    # while keeping FFmpeg lookahead lightweight on 2-core servers.
    if ai_active:
        desired_candidates = min(max(target_count * 3, 18), 48)
        extra_candidates = max(6, desired_candidates - target_count)
        thumb_window = 12 if desired_candidates <= 20 else 8
    else:
        extra_candidates = max(4, target_count) if target_count <= 12 else (6 if target_count <= 30 else 4)
        thumb_window = 16 if target_count <= 12 else (8 if target_count <= 30 else 6)

    dur = duration_seconds if (duration_seconds is not None and math.isfinite(duration_seconds) and duration_seconds > 0) else None
    if dur is None:
        sample_points = [1.0]
        use_thumb_filter = False
    elif dur >= 20.0:
        max_useful = max(1, int(dur * 2))
        candidate_count = min(target_count + extra_candidates, max_useful)
        start_t = dur * 0.05
        end_t = dur * 0.95
        step = (end_t - start_t) / max(candidate_count - 1, 1)
        sample_points = [round(start_t + i * step, 2) for i in range(candidate_count)]
        use_thumb_filter = True
    elif dur >= 3.0:
        max_useful = max(1, int(dur * 2))
        candidate_count = min(target_count + extra_candidates, max_useful)
        start_t = dur * 0.03
        end_t = max(start_t, dur * 0.94)
        step = (end_t - start_t) / max(candidate_count - 1, 1)
        sample_points = [round(start_t + i * step, 2) for i in range(candidate_count)]
        use_thumb_filter = dur >= 12.0
    else:
        n_pts = min(target_count, max(1, int(math.ceil(dur * 2))))
        end_t = max(0.0, dur - 0.1)
        step = end_t / max(n_pts - 1, 1) if n_pts > 1 else 0.0
        sample_points = [round(i * step, 2) for i in range(n_pts)]
        use_thumb_filter = False

    candidates: List[Dict[str, Any]] = []
    seen_hashes: set[str] = set()

    for idx, ts in enumerate(sample_points):
        cand_path = work_dir / f"cand_{idx:02d}.jpg"
        vf_chain_options = (
            [f"thumbnail=n={thumb_window},signalstats,metadata=mode=print:file=-", "signalstats,metadata=mode=print:file=-"]
            if use_thumb_filter
            else ["signalstats,metadata=mode=print:file=-"]
        )
        extracted_stdout = ""
        extracted_ok = False
        for vf in vf_chain_options:
            try:
                proc = _run_capped(
                    [
                        "ffmpeg",
                        "-y",
                        "-hide_banner",
                        "-loglevel",
                        "error",
                        "-threads",
                        "1",
                        "-protocol_whitelist",
                        "file,pipe",
                        "-ss",
                        f"{max(0.0, ts):.2f}",
                        "-i",
                        str(video_path),
                        "-vf",
                        vf,
                        "-frames:v",
                        "1",
                        "-q:v",
                        "2",
                        str(cand_path),
                    ],
                    timeout=per_shot_timeout,
                )
            except (subprocess.TimeoutExpired, OSError, RuntimeError):
                cand_path.unlink(missing_ok=True)
                continue
            if proc.returncode == 0 and cand_path.exists() and cand_path.stat().st_size > 0:
                if _check_magic_bytes(cand_path, ".jpg") is None:
                    extracted_stdout = proc.stdout or ""
                    extracted_ok = True
                    break
            cand_path.unlink(missing_ok=True)

        if not extracted_ok:
            continue

        file_hash = sha256_file(cand_path)
        if file_hash in seen_hashes:
            cand_path.unlink(missing_ok=True)
            continue
        seen_hashes.add(file_hash)

        size_bytes = cand_path.stat().st_size
        stats = _parse_signalstats(extracted_stdout)
        score = _score_snapshot_candidate(size_bytes, width, height, stats)
        fingerprint = _compute_image_fingerprint(cand_path, timeout=min(per_shot_timeout, 15))
        candidates.append(
            {
                "path": cand_path,
                "timestamp_seconds": float(ts),
                "size_bytes": size_bytes,
                "sha256": file_hash,
                "score": score,
                "fingerprint": fingerprint,
                "is_best": False,
            }
        )

    if not candidates:
        return []

    selected: List[Dict[str, Any]] = []
    ai_best_path: Optional[Path] = None
    if ai_active and len(candidates) > target_count:
        # Pre-dedup into a diverse pool (up to 3x target, max 48) and split into
        # crisp 4x4 grids (max 16 tiles at 420px each) so faces and expressions
        # are large and clear for the vision model, with ~3x rejection headroom.
        pool_cap = min(len(candidates), max(target_count * 3, 16), 48)
        pool = _select_diverse_snapshots(candidates, pool_cap)
        if len(pool) > target_count:
            pool.sort(key=lambda c: c["timestamp_seconds"])
            try:
                from app.ai_picker import pick_snapshots_with_ai_detailed
            except Exception:
                pick_snapshots_with_ai_detailed = None

            if pick_snapshots_with_ai_detailed is not None and ai_config is not None:
                num_batches = max(1, int(math.ceil(len(pool) / 16.0)))
                batch_picks: List[Dict[str, Any]] = []
                batch_covers: List[Dict[str, Any]] = []
                ai_succeeded_any = False
                ai_refused = False

                for b_idx in range(num_batches):
                    start_i = (b_idx * len(pool)) // num_batches
                    end_i = ((b_idx + 1) * len(pool)) // num_batches
                    sub_pool = pool[start_i:end_i]
                    if not sub_pool:
                        continue
                    # Distribute target_count evenly across chronological batches.
                    sub_quota = (target_count // num_batches) + (1 if b_idx < (target_count % num_batches) else 0)
                    if sub_quota <= 0:
                        continue
                    if len(sub_pool) <= sub_quota:
                        batch_picks.extend(sub_pool)
                        continue

                    picked_sub: List[Dict[str, Any]] = []
                    if not ai_refused:
                        sheet_path = work_dir / f"contact_sheet_{b_idx}.jpg"
                        built_sheet = build_snapshot_contact_sheet(
                            [c["path"] for c in sub_pool],
                            sheet_path,
                            tile_size=420,
                            timeout=per_shot_timeout,
                        )
                        if built_sheet is not None:
                            ai_res = pick_snapshots_with_ai_detailed(
                                built_sheet,
                                total=len(sub_pool),
                                count=sub_quota,
                                ai_config=ai_config,
                            )
                            sheet_path.unlink(missing_ok=True)
                            picked_indices = ai_res.get("picked")
                            if picked_indices:
                                ai_succeeded_any = True
                                picked_sub = [sub_pool[i - 1] for i in picked_indices]
                                batch_covers.append(picked_sub[0])
                                if len(picked_sub) < sub_quota:
                                    chosen_sub = {c["path"] for c in picked_sub}
                                    rem_sub = [c for c in sub_pool if c["path"] not in chosen_sub]
                                    picked_sub.extend(_select_diverse_snapshots(rem_sub, sub_quota - len(picked_sub)))
                            elif ai_res.get("refused"):
                                # Safety refusal on first batch: short-circuit remaining batches
                                # immediately instead of wasting API calls and seconds.
                                ai_refused = True
                    if not picked_sub:
                        picked_sub = _select_diverse_snapshots(sub_pool, sub_quota)
                    batch_picks.extend(picked_sub)

                if ai_succeeded_any and batch_picks:
                    # Deduplicate preserving order and enforce exact target_count.
                    seen_p: set[Path] = set()
                    for c in batch_picks:
                        if c["path"] not in seen_p:
                            seen_p.add(c["path"])
                            selected.append(c)
                            if len(selected) >= target_count:
                                break
                    if len(batch_covers) >= 2 and not ai_refused:
                        tie_sheet = work_dir / "contact_sheet_tiebreak.jpg"
                        built_tie = build_snapshot_contact_sheet(
                            [c["path"] for c in batch_covers],
                            tie_sheet,
                            tile_size=420,
                            timeout=per_shot_timeout,
                        )
                        if built_tie is not None:
                            tie_res = pick_snapshots_with_ai_detailed(
                                built_tie,
                                total=len(batch_covers),
                                count=1,
                                ai_config=ai_config,
                                timeout=30.0,
                                cover_tiebreak=True,
                            )
                            tie_sheet.unlink(missing_ok=True)
                            tie_picked = tie_res.get("picked")
                            if tie_picked:
                                ai_best_path = batch_covers[tie_picked[0] - 1]["path"]
                    if ai_best_path is None and batch_covers:
                        ai_best_path = max(batch_covers, key=lambda c: c["score"])["path"]

    if not selected:
        selected = _select_diverse_snapshots(candidates, target_count)

    selected_paths = {c["path"] for c in selected}
    for c in candidates:
        if c["path"] not in selected_paths:
            try:
                c["path"].unlink(missing_ok=True)
            except OSError:
                pass

    best_path = ai_best_path if ai_best_path in selected_paths else max(selected, key=lambda c: c["score"])["path"]
    for c in selected:
        c["is_best"] = c["path"] == best_path
        c.pop("fingerprint", None)

    selected.sort(key=lambda c: c["timestamp_seconds"])
    return selected


def trim_media_lossless(
    src_path: Path,
    output_path: Path,
    start_sec: float,
    end_sec: float,
    timeout: Optional[int] = None,
) -> Path:
    """Losslessly extract [start_sec, end_sec] from a local video via FFmpeg stream copy."""
    if not src_path.is_file():
        raise FileNotFoundError(f"source video missing: {src_path}")
    if (
        not math.isfinite(start_sec)
        or not math.isfinite(end_sec)
        or start_sec < 0
        or end_sec <= start_sec
    ):
        raise ValueError("invalid trim range")

    effective_timeout = timeout if timeout is not None else _env_timeout("FFMPEG_TRIM_TIMEOUT_SECONDS", 1800, 30)
    out_ext = output_path.suffix.lower()
    is_mp4_family = out_ext in (".mp4", ".m4v", ".mov")

    def _run_trim(use_aac_bsf: bool) -> subprocess.CompletedProcess[str]:
        cmd = [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-protocol_whitelist",
            "file,pipe",
            "-ss",
            f"{start_sec:.3f}",
            "-to",
            f"{end_sec:.3f}",
            "-i",
            str(src_path),
            "-map",
            "0:v?",
            "-map",
            "0:a?",
            "-c",
            "copy",
            "-avoid_negative_ts",
            "make_zero",
        ]
        if is_mp4_family and use_aac_bsf:
            cmd.extend(["-bsf:a", "aac_adtstoasc"])
        if is_mp4_family:
            cmd.extend(["-movflags", "+faststart"])
        cmd.append(str(output_path))
        return _run_capped(cmd, timeout=effective_timeout)

    try:
        proc = _run_trim(use_aac_bsf=False)
        if is_mp4_family and proc.returncode != 0 and "aac_adtstoasc" in (proc.stderr or ""):
            proc = _run_trim(use_aac_bsf=True)
        if proc.returncode != 0:
            output_path.unlink(missing_ok=True)
            raise RuntimeError(f"ffmpeg trim failed: {(proc.stderr or '').strip()[:400]}")
        if not output_path.exists() or output_path.stat().st_size == 0:
            output_path.unlink(missing_ok=True)
            raise RuntimeError("ffmpeg trim produced an empty output file")
        return output_path
    except Exception:
        output_path.unlink(missing_ok=True)
        raise
