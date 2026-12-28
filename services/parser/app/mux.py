from __future__ import annotations

import logging
import os
import re
import select
import shutil
import signal
import subprocess
import tempfile
import threading
from typing import Dict, IO, Iterator, List, Optional, Tuple

import httpx

from app.config import config
from app.security import SSRFError, filter_external_url, get_with_validated_redirects, redact_text

logger = logging.getLogger("aclex.parser.mux")

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

_ALLOWED_MUX_HEADERS = {"user-agent", "referer", "cookie", "origin"}
_CONTENT_RANGE_TOTAL_RE = re.compile(r"bytes\s+\d+-\d+/(\d+)")
# Bilibili's Akamai DASH CDN rejects open-ended GET / `Range: bytes=0-` with 403
# and requires bounded chunked Range requests (matching browser MSE players).
_CHUNKED_RANGE_BYTES = 2 * 1024 * 1024


def _build_headers_dict(platform_code: str, extra_headers: Optional[Dict[str, str]] = None) -> Dict[str, str]:
    p = (platform_code or "").strip().lower()
    merged: Dict[str, str] = {"User-Agent": PC_UA}
    if p == "bilibili":
        merged["Referer"] = "https://www.bilibili.com/"
    elif p == "youtube":
        merged["Referer"] = "https://www.youtube.com/"
    elif p == "douyin":
        merged["Referer"] = "https://www.douyin.com/"
    elif p == "kuaishou":
        merged["Referer"] = "https://www.kuaishou.com/"
    elif p == "tiktok":
        merged["Referer"] = "https://www.tiktok.com/"
    elif p == "twitch":
        merged["Referer"] = "https://www.twitch.tv/"
    elif p == "twitter":
        merged["Referer"] = "https://x.com/"
    elif p == "instagram":
        merged["Referer"] = "https://www.instagram.com/"
    elif p == "huya":
        merged["Referer"] = "https://www.huya.com/"

    if isinstance(extra_headers, dict):
        for k, v in extra_headers.items():
            if not k or v is None:
                continue
            ks = str(k).replace("\r", "").replace("\n", "").strip()
            vs = str(v).replace("\r", "").replace("\n", "").strip()
            if ks.lower() in _ALLOWED_MUX_HEADERS and vs and ":" not in ks:
                for existing_k in list(merged.keys()):
                    if existing_k.lower() == ks.lower():
                        del merged[existing_k]
                merged[ks] = vs
    return merged


def _format_ffmpeg_headers(headers: Dict[str, str]) -> str:
    return "".join(f"{k}: {v}\r\n" for k, v in headers.items())


def _first_valid_url(candidates: List[str]) -> Optional[str]:
    cache: Dict[str, Optional[str]] = {}
    for raw in candidates:
        kept = filter_external_url(
            raw,
            allow_private=config.allow_private_urls,
            cache=cache,
        )
        if kept:
            return kept
    return None


def _is_hls_url(url: str) -> bool:
    path = (url or "").lower().split("?", 1)[0]
    return path.endswith(".m3u8")


def _terminate_proc(proc: subprocess.Popen) -> None:
    if proc.poll() is not None:
        return
    try:
        os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
    except OSError:
        try:
            proc.terminate()
        except OSError:
            pass
    try:
        proc.wait(timeout=3)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        except OSError:
            try:
                proc.kill()
            except OSError:
                pass
        try:
            proc.wait(timeout=2)
        except subprocess.TimeoutExpired:
            pass


def _pump_chunked_range_to_fifo(
    url: str,
    fifo_path: str,
    headers: Dict[str, str],
    stop_ev: threading.Event,
) -> None:
    """Stream an upstream DASH media object into a local FIFO using bounded Range requests."""
    # Always open/close the FIFO even on upstream failure so ffmpeg never deadlocks on open().
    fd = -1
    try:
        with httpx.Client(
            follow_redirects=False,
            timeout=httpx.Timeout(30.0, connect=10.0),
            headers=headers,
        ) as client:
            fd = os.open(fifo_path, os.O_WRONLY)
            offset = 0
            total: Optional[int] = None
            while not stop_ev.is_set():
                end = offset + _CHUNKED_RANGE_BYTES - 1
                if total is not None and end >= total:
                    end = total - 1
                if total is not None and offset >= total:
                    break
                req_headers = {**headers, "Range": f"bytes={offset}-{end}"}
                resp = get_with_validated_redirects(
                    client,
                    url,
                    allow_private=config.allow_private_urls,
                    headers=req_headers,
                    max_bytes=_CHUNKED_RANGE_BYTES + 65536,
                )
                if resp.status_code not in (200, 206):
                    logger.warning("chunked mux fetch HTTP %d for %s", resp.status_code, redact_text(url)[:120])
                    break
                cr = resp.headers.get("content-range") or ""
                m = _CONTENT_RANGE_TOTAL_RE.search(cr)
                if m:
                    total = int(m.group(1))
                body = resp.content
                if not body:
                    break
                mv = memoryview(body)
                written = 0
                while written < len(body) and not stop_ev.is_set():
                    n = os.write(fd, mv[written:])
                    if n <= 0:
                        return
                    written += n
                offset += len(body)
                if resp.status_code == 200 or (total is None and len(body) < _CHUNKED_RANGE_BYTES):
                    break
    except (BrokenPipeError, OSError):
        pass
    except Exception as exc:
        if not stop_ev.is_set():
            logger.warning("chunked mux pump failed: %s", redact_text(str(exc))[:200])
    finally:
        if fd >= 0:
            try:
                os.close(fd)
            except OSError:
                pass
        else:
            # Open+close non-blocking if we failed before opening, to unblock reader
            try:
                tmp_fd = os.open(fifo_path, os.O_WRONLY | os.O_NONBLOCK)
                os.close(tmp_fd)
            except OSError:
                pass


class MuxSession:
    """Manages an ffmpeg remux subprocess plus optional FIFO feeder threads."""

    def __init__(
        self,
        proc: subprocess.Popen,
        stop_ev: Optional[threading.Event] = None,
        tmp_dir: Optional[str] = None,
        fifo_paths: Optional[List[str]] = None,
        stderr_file: Optional[IO[bytes]] = None,
    ) -> None:
        self.proc = proc
        self.stop_ev = stop_ev
        self.tmp_dir = tmp_dir
        self.fifo_paths = list(fifo_paths or [])
        self.stderr_file = stderr_file

    def read_first_chunk(self, size: int = 65536, timeout: float = 25.0) -> bytes:
        stdout = self.proc.stdout
        if stdout is None:
            return b""
        try:
            ready, _, _ = select.select([stdout], [], [], timeout)
            if not ready:
                return b""
            return stdout.read(size)
        except Exception:
            return b""

    def cleanup(self) -> None:
        if self.stop_ev is not None:
            self.stop_ev.set()
        # Unblock any feeder thread still waiting in os.open(fifo, O_WRONLY)
        for fp in self.fifo_paths:
            try:
                rfd = os.open(fp, os.O_RDONLY | os.O_NONBLOCK)
                os.close(rfd)
            except OSError:
                pass
        try:
            if self.proc.stdout:
                self.proc.stdout.close()
        except Exception:
            pass
        _terminate_proc(self.proc)
        if self.stderr_file is not None:
            try:
                self.stderr_file.seek(0)
                err_tail = self.stderr_file.read(2048).decode("utf-8", "ignore").strip()
                if self.proc.returncode not in (0, None, -signal.SIGTERM, -signal.SIGPIPE) and err_tail:
                    logger.warning("ffmpeg mux exited %s: %s", self.proc.returncode, redact_text(err_tail)[:300])
            except Exception:
                pass
            finally:
                try:
                    self.stderr_file.close()
                except Exception:
                    pass
                self.stderr_file = None
        if self.tmp_dir:
            shutil.rmtree(self.tmp_dir, ignore_errors=True)
            self.tmp_dir = None


def start_mux_process(
    *,
    video_urls: List[str],
    audio_urls: List[str],
    platform_code: str = "",
    headers: Optional[Dict[str, str]] = None,
    audio_only: bool = False,
    audio_format: str = "m4a",
) -> MuxSession:
    """Launch an SSRF-validated ffmpeg process that remuxes DASH (video+audio)
    or HLS (.m3u8) into a fragmented MP4 stream, or extracts audio (m4a/mp3) on stdout.
    """
    if not video_urls and not (audio_only and audio_urls):
        raise ValueError("video_urls is required")

    video_url = _first_valid_url(video_urls) if video_urls else None
    if video_urls and not video_url:
        raise SSRFError("all video URLs blocked by SSRF policy")

    audio_url: Optional[str] = None
    if audio_urls:
        audio_url = _first_valid_url(audio_urls)
        if not audio_url:
            raise SSRFError("all audio URLs blocked by SSRF policy")

    if not video_url and not audio_url:
        raise SSRFError("no valid media URLs available")

    norm_audio_fmt = (audio_format or "m4a").strip().lower()
    if norm_audio_fmt not in ("m4a", "mp3"):
        norm_audio_fmt = "m4a"

    hdr_dict = _build_headers_dict(platform_code, headers)
    p_norm = (platform_code or "").strip().lower()

    def _audio_output_args() -> List[str]:
        if norm_audio_fmt == "mp3":
            return ["-vn", "-c:a", "libmp3lame", "-b:a", "192k", "-f", "mp3", "pipe:1"]
        return [
            "-vn",
            "-c:a",
            "aac",
            "-b:a",
            "192k",
            "-movflags",
            "frag_keyframe+empty_moov+default_base_moof",
            "-f",
            "mp4",
            "pipe:1",
        ]

    # Bilibili Akamai CDN requires bounded chunked Range requests; feed ffmpeg via local FIFOs.
    if p_norm == "bilibili" and audio_url and (audio_only or (video_url and not _is_hls_url(video_url))):
        tmp_dir = tempfile.mkdtemp(prefix="aclex_mux_")
        af = os.path.join(tmp_dir, "a.m4a")
        os.mkfifo(af)
        stop_ev = threading.Event()
        fifo_paths = [af]
        threading.Thread(
            target=_pump_chunked_range_to_fifo,
            args=(audio_url, af, hdr_dict, stop_ev),
            daemon=True,
        ).start()
        if audio_only:
            args = [
                "ffmpeg",
                "-hide_banner",
                "-loglevel",
                "error",
                "-protocol_whitelist",
                "file,pipe",
                "-i",
                af,
                "-map",
                "0:a:0",
                *_audio_output_args(),
            ]
        else:
            assert video_url is not None
            vf = os.path.join(tmp_dir, "v.mp4")
            os.mkfifo(vf)
            fifo_paths.insert(0, vf)
            threading.Thread(
                target=_pump_chunked_range_to_fifo,
                args=(video_url, vf, hdr_dict, stop_ev),
                daemon=True,
            ).start()
            args = [
                "ffmpeg",
                "-hide_banner",
                "-loglevel",
                "error",
                "-protocol_whitelist",
                "file,pipe",
                "-i",
                vf,
                "-i",
                af,
                "-map",
                "0:v:0",
                "-map",
                "1:a:0",
                "-c",
                "copy",
                "-movflags",
                "frag_keyframe+empty_moov+default_base_moof",
                "-f",
                "mp4",
                "pipe:1",
            ]
        stderr_file = tempfile.TemporaryFile()
        try:
            proc = subprocess.Popen(
                args,
                shell=False,
                stdout=subprocess.PIPE,
                stderr=stderr_file,
                start_new_session=True,
            )
        except Exception:
            stop_ev.set()
            for fp in fifo_paths:
                try:
                    rfd = os.open(fp, os.O_RDONLY | os.O_NONBLOCK)
                    os.close(rfd)
                except OSError:
                    pass
            stderr_file.close()
            shutil.rmtree(tmp_dir, ignore_errors=True)
            raise
        return MuxSession(proc, stop_ev=stop_ev, tmp_dir=tmp_dir, fifo_paths=fifo_paths, stderr_file=stderr_file)

    primary_src = audio_url if (audio_only and audio_url) else video_url
    assert primary_src is not None
    if not primary_src.startswith(("http://", "https://")):
        raise SSRFError("invalid media URL scheme")
    if not audio_only and audio_url and not audio_url.startswith(("http://", "https://")):
        raise SSRFError("invalid audio URL scheme")

    hdr_str = _format_ffmpeg_headers(hdr_dict)
    proto_wl = "http,https,tcp,tls,crypto"
    is_hls = _is_hls_url(primary_src)

    args = [
        "ffmpeg",
        "-hide_banner",
        "-loglevel",
        "error",
        "-rw_timeout",
        "15000000",
        "-protocol_whitelist",
        proto_wl,
    ]
    if is_hls:
        args.extend(["-reconnect", "1", "-reconnect_delay_max", "5"])
    else:
        args.extend(["-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5"])
    if hdr_str:
        args.extend(["-headers", hdr_str])
    args.extend(["-i", primary_src])

    if audio_only:
        args.extend(["-map", "0:a:0?"])
        args.extend(_audio_output_args())
    else:
        if audio_url:
            args.extend([
                "-rw_timeout",
                "15000000",
                "-protocol_whitelist",
                proto_wl,
                "-reconnect",
                "1",
                "-reconnect_streamed",
                "1",
                "-reconnect_delay_max",
                "5",
            ])
            if hdr_str:
                args.extend(["-headers", hdr_str])
            args.extend(["-i", audio_url])
            args.extend(["-map", "0:v:0", "-map", "1:a:0"])
        else:
            args.extend(["-map", "0:v:0?", "-map", "0:a:0?"])

        args.extend(["-c", "copy"])
        if is_hls:
            # HLS MPEG-TS carries ADTS AAC; MP4 requires ASC bitstream conversion.
            args.extend(["-bsf:a", "aac_adtstoasc"])
        args.extend([
            "-movflags",
            "frag_keyframe+empty_moov+default_base_moof",
            "-f",
            "mp4",
            "pipe:1",
        ])

    stderr_file = tempfile.TemporaryFile()
    try:
        proc = subprocess.Popen(
            args,
            shell=False,
            stdout=subprocess.PIPE,
            stderr=stderr_file,
            start_new_session=True,
        )
    except Exception:
        stderr_file.close()
        raise
    return MuxSession(proc, stderr_file=stderr_file)


def iter_mux_stream(session: MuxSession, first_chunk: bytes, chunk_size: int = 65536) -> Iterator[bytes]:
    """Yield chunks from an already-started ffmpeg mux session and guarantee cleanup."""
    try:
        if first_chunk:
            yield first_chunk
        stdout = session.proc.stdout
        if stdout is None:
            return
        while True:
            chunk = stdout.read(chunk_size)
            if not chunk:
                break
            yield chunk
    finally:
        session.cleanup()
