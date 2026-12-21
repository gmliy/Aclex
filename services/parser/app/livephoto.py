from __future__ import annotations

import io
import os
import socket
import struct
import subprocess
import tempfile
import uuid
import zipfile
from typing import Dict, List, Optional, Tuple
from urllib.parse import urljoin, urlparse

import httpx

from app.config import config
from app.security import (
    CDN_URL_PORTS,
    REDIRECT_STATUS_CODES,
    SSRFError,
    get_with_validated_redirects,
    is_blocked_ip,
    send_capped,
    validate_external_url,
)

MOBILE_UA = (
    "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) "
    "AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)
MAX_IMAGE_BYTES = 25 * 1024 * 1024
MAX_VIDEO_BYTES = 50 * 1024 * 1024
XMP_APP1_HEADER = b"http://ns.adobe.com/xap/1.0/\x00"


def _platform_headers(platform_code: str) -> Dict[str, str]:
    p = (platform_code or "").strip().lower()
    headers = {"User-Agent": MOBILE_UA}
    if p == "douyin":
        headers["Referer"] = "https://www.douyin.com/"
    elif p == "kuaishou":
        headers["Referer"] = "https://www.kuaishou.com/"
    elif p == "bilibili":
        headers["Referer"] = "https://www.bilibili.com/"
    elif p == "pixiv":
        headers["Referer"] = "https://www.pixiv.net/"
    elif p == "weibo":
        headers["Referer"] = "https://weibo.com/"
    elif p == "xiaohongshu":
        headers["Referer"] = "https://www.xiaohongshu.com/"
    elif p == "pipixia":
        headers["Referer"] = "https://h5.pipix.com/"
    return headers


def _get_with_pinned_ip(client: httpx.Client, parsed, ip: str, headers: Dict[str, str], max_bytes: int) -> httpx.Response:
    """GET ``parsed`` via a pinned IPv4 endpoint (Host/SNI keep the real hostname).

    Redirects are followed manually (max 5 hops) and every ``Location`` is
    SSRF-validated before it is requested: same-host targets stay on the
    pinned IP, cross-host targets fall back to a normal validated GET.
    """
    host = parsed.hostname or ""
    current = parsed
    for hop in range(6):
        port = current.port or (443 if current.scheme == "https" else 80)
        netloc = ip if port in (80, 443) else f"{ip}:{port}"
        ip_url = current._replace(netloc=netloc).geturl()
        req_headers = {**headers, "Host": current.netloc}
        req = client.build_request(
            "GET",
            ip_url,
            headers=req_headers,
            extensions={"sni_hostname": host} if current.scheme == "https" else None,
        )
        resp = send_capped(client, req, max_bytes=max_bytes)
        location = resp.headers.get("location")
        if resp.status_code not in REDIRECT_STATUS_CODES or not location:
            return resp
        if hop >= 5:
            raise SSRFError("Too many redirects (>5)")
        target = validate_external_url(
            urljoin(current.geturl(), location),
            allow_private=config.allow_private_urls,
            allowed_ports=CDN_URL_PORTS,
        )
        target_parsed = urlparse(target)
        if (target_parsed.hostname or "").lower() != host.lower():
            return get_with_validated_redirects(
                client,
                target,
                allow_private=config.allow_private_urls,
                allowed_ports=CDN_URL_PORTS,
                max_bytes=max_bytes,
                headers=headers,
            )
        current = target_parsed
    raise SSRFError("Too many redirects (>5)")  # pragma: no cover - loop always returns/raises


def _download_with_failover(
    urls: List[str],
    platform_code: str,
    max_bytes: int,
) -> Tuple[bytes, str]:
    """Download media bytes trying each candidate URL and multiple IPv4 endpoints with fast timeouts."""
    headers = _platform_headers(platform_code)
    last_err: Optional[Exception] = None

    for raw_u in urls:
        u = (raw_u or "").strip()
        if not u:
            continue
        try:
            safe_u = validate_external_url(
                u, allow_private=config.allow_private_urls, allowed_ports=CDN_URL_PORTS
            )
        except Exception as exc:
            last_err = exc
            continue

        parsed = urlparse(safe_u)
        host = parsed.hostname or ""
        port = parsed.port or (443 if parsed.scheme == "https" else 80)

        # Try direct IPv4 resolution failover when no outbound proxy is set
        has_proxy = any(
            os.environ.get(k)
            for k in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy")
        )
        ips: List[str] = []
        blocked_dns = False
        if not has_proxy and host:
            try:
                infos = socket.getaddrinfo(host, port, family=socket.AF_INET, type=socket.SOCK_STREAM)
                ips = list(dict.fromkeys(info[4][0] for info in infos))[:4]
                if not config.allow_private_urls:
                    ips = [ip for ip in ips if not is_blocked_ip(ip)]
                    # Host validated as public but now resolves only to blocked
                    # addresses (rebinding): do not fall through to a plain GET.
                    blocked_dns = bool(infos) and not ips
            except OSError:
                ips = []

        if blocked_dns:
            last_err = SSRFError(f"Hostname {host} resolves to a blocked address")
            continue
        if ips:
            for ip in ips:
                try:
                    with httpx.Client(
                        follow_redirects=False,
                        timeout=httpx.Timeout(12.0, connect=4.0),
                    ) as client:
                        resp = _get_with_pinned_ip(client, parsed, ip, headers, max_bytes)
                        if resp.status_code >= 400:
                            last_err = RuntimeError(f"HTTP {resp.status_code} from {host}")
                            continue
                        content = resp.content
                        if not content or len(content) > max_bytes:
                            last_err = RuntimeError("empty or oversized upstream media")
                            continue
                        return content, resp.headers.get("content-type", "")
                except Exception as exc:
                    last_err = exc
                    continue
        else:
            try:
                with httpx.Client(
                    follow_redirects=False,
                    timeout=httpx.Timeout(12.0, connect=4.0),
                    headers=headers,
                ) as client:
                    resp = get_with_validated_redirects(
                        client,
                        safe_u,
                        allow_private=config.allow_private_urls,
                        allowed_ports=CDN_URL_PORTS,
                        max_bytes=max_bytes,
                    )
                    if resp.status_code >= 400:
                        last_err = RuntimeError(f"HTTP {resp.status_code} from {host}")
                        continue
                    content = resp.content
                    if not content or len(content) > max_bytes:
                        last_err = RuntimeError("empty or oversized upstream media")
                        continue
                    return content, resp.headers.get("content-type", "")
            except Exception as exc:
                last_err = exc
                continue

    raise RuntimeError(f"failed to fetch upstream media for live photo: {last_err}")


def _build_apple_exif_app1(asset_id: str) -> bytes:
    """Build a valid JPEG APP1 Exif segment containing Apple MakerNote tag 0x0011 (AssetIdentifier)."""
    uuid_bytes = asset_id.encode("ascii") + b"\x00"

    # Apple MakerNote layout (Big-Endian 'MM', offsets relative to MakerNote start):
    # [0..13]  "Apple iOS\x00\x00\x01MM" (14 bytes)
    # [14..15] IFD count = 1 (2 bytes)
    # [16..27] Entry: tag=0x0011, type=2 (ASCII), count=len(uuid_bytes), offset=32 (12 bytes)
    # [28..31] Next IFD = 0 (4 bytes)
    # [32..]   uuid_bytes
    mn_header = b"Apple iOS\x00\x00\x01MM"
    mn_value_offset = 14 + 2 + 12 + 4  # 32
    makernote = (
        mn_header
        + struct.pack(">H", 1)
        + struct.pack(">HHII", 0x0011, 2, len(uuid_bytes), mn_value_offset)
        + struct.pack(">I", 0)
        + uuid_bytes
    )

    # TIFF layout (Big-Endian 'MM', offsets relative to TIFF start):
    # [0..7]   "MM\x00\x2a\x00\x00\x00\x08" (8 bytes)
    # [8..25]  IFD0: count=1, ExifIFD tag 0x8769 -> offset 26, next=0 (18 bytes)
    # [26..43] ExifIFD: count=1, MakerNote tag 0x927C -> offset 44, next=0 (18 bytes)
    # [44..]   makernote
    tiff_header = b"MM\x00\x2a" + struct.pack(">I", 8)
    exif_ifd_offset = 8 + 2 + 12 + 4  # 26
    makernote_offset = exif_ifd_offset + 2 + 12 + 4  # 44

    ifd0 = (
        struct.pack(">H", 1)
        + struct.pack(">HHII", 0x8769, 4, 1, exif_ifd_offset)
        + struct.pack(">I", 0)
    )
    exif_ifd = (
        struct.pack(">H", 1)
        + struct.pack(">HHII", 0x927C, 7, len(makernote), makernote_offset)
        + struct.pack(">I", 0)
    )

    payload = b"Exif\x00\x00" + tiff_header + ifd0 + exif_ifd + makernote
    return b"\xff\xe1" + struct.pack(">H", len(payload) + 2) + payload


def inject_apple_asset_id_into_jpeg(jpeg_bytes: bytes, asset_id: str) -> bytes:
    """Inject Apple Live Photo AssetIdentifier EXIF APP1 marker into a JPEG image."""
    if len(jpeg_bytes) < 4 or jpeg_bytes[:2] != b"\xff\xd8":
        raise ValueError("input is not a valid JPEG")
    app1 = _build_apple_exif_app1(asset_id)

    # Strip existing Exif APP1 segments immediately after SOI to avoid duplicate Exif blocks
    pos = 2
    out = bytearray(b"\xff\xd8")
    out.extend(app1)
    while pos + 4 <= len(jpeg_bytes) and jpeg_bytes[pos] == 0xFF:
        marker = jpeg_bytes[pos + 1]
        if marker == 0xDA or marker == 0xD9:  # SOS or EOI: copy rest verbatim
            break
        seg_len = struct.unpack(">H", jpeg_bytes[pos + 2 : pos + 4])[0]
        seg_end = pos + 2 + seg_len
        if seg_end > len(jpeg_bytes):
            break
        if marker == 0xE1 and jpeg_bytes[pos + 4 : pos + 10] == b"Exif\x00\x00":
            pos = seg_end
            continue
        out.extend(jpeg_bytes[pos:seg_end])
        pos = seg_end
    out.extend(jpeg_bytes[pos:])
    return bytes(out)


def _run_ffmpeg_capped(args, timeout: int):
    """Run ffmpeg on local files with stderr spooled/capped (never buffered
    unbounded) and a hard timeout. Returns (returncode, stderr_text)."""
    import signal
    import time

    with tempfile.TemporaryFile() as err_file:
        proc = subprocess.Popen(
            args, shell=False, stdout=subprocess.DEVNULL, stderr=err_file,
            start_new_session=True,
        )
        deadline = time.monotonic() + timeout
        while proc.poll() is None:
            if os.fstat(err_file.fileno()).st_size > 256 * 1024 or time.monotonic() >= deadline:
                try:
                    os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
                except OSError:
                    proc.kill()
                proc.wait(timeout=5)
                raise RuntimeError("ffmpeg exceeded output/time limit")
            time.sleep(0.05)
        err_file.seek(0)
        return proc.returncode, err_file.read(256 * 1024).decode("utf-8", "ignore")


def _convert_image_to_jpeg(img_bytes: bytes, tmpdir: str) -> bytes:
    if len(img_bytes) >= 2 and img_bytes[:2] == b"\xff\xd8":
        return img_bytes
    in_path = os.path.join(tmpdir, "in_img")
    out_path = os.path.join(tmpdir, "out_img.jpg")
    with open(in_path, "wb") as f:
        f.write(img_bytes)
    rc, stderr = _run_ffmpeg_capped(
        ["ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
         "-protocol_whitelist", "file,pipe", "-i", in_path,
         "-frames:v", "1", "-q:v", "2", out_path],
        timeout=20,
    )
    if rc != 0 or not os.path.exists(out_path):
        raise RuntimeError(f"ffmpeg image conversion failed: {stderr[:200]}")
    with open(out_path, "rb") as f:
        return f.read()


def _build_motion_photo_xmp(mp4_size: int) -> bytes:
    """Build dual-compatible Google Motion Photo XMP (V1 Container:Directory + legacy MicroVideoOffset).

    Recognized by Xiaomi HyperOS/MIUI, OPPO/OnePlus ColorOS, vivo OriginOS,
    Samsung One UI, Huawei/Honor Gallery, and Google Photos.
    """
    xml = (
        '<?xpacket begin="\ufeff" id="W5M0MpCehiHzreSzNTczkc9d"?>'
        '<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="Aclex">'
        '<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">'
        '<rdf:Description rdf:about=""'
        ' xmlns:GCamera="http://ns.google.com/photos/1.0/camera/"'
        ' xmlns:Container="http://ns.google.com/photos/1.0/container/"'
        ' xmlns:Item="http://ns.google.com/photos/1.0/container/item/"'
        ' GCamera:MotionPhoto="1"'
        ' GCamera:MotionPhotoVersion="1"'
        ' GCamera:MotionPhotoPresentationTimestampUs="0"'
        ' GCamera:MicroVideo="1"'
        ' GCamera:MicroVideoVersion="1"'
        f' GCamera:MicroVideoOffset="{mp4_size}"'
        ' GCamera:MicroVideoPresentationTimestampUs="0">'
        '<Container:Directory>'
        '<rdf:Seq>'
        '<rdf:li rdf:parseType="Resource">'
        '<Container:Item'
        ' Item:Mime="image/jpeg"'
        ' Item:Semantic="Primary"'
        ' Item:Length="0"'
        ' Item:Padding="0"/>'
        '</rdf:li>'
        '<rdf:li rdf:parseType="Resource">'
        '<Container:Item'
        ' Item:Mime="video/mp4"'
        ' Item:Semantic="MotionPhoto"'
        f' Item:Length="{mp4_size}"'
        ' Item:Padding="0"/>'
        '</rdf:li>'
        '</rdf:Seq>'
        '</Container:Directory>'
        '</rdf:Description>'
        '</rdf:RDF>'
        '</x:xmpmeta>'
        '<?xpacket end="w"?>'
    )
    return xml.encode("utf-8")


def build_android_motion_photo_jpeg(jpeg_bytes: bytes, mp4_bytes: bytes) -> bytes:
    """Build a single-file Android Motion Photo (.jpg): JPEG + XMP APP1 + appended MP4."""
    if len(jpeg_bytes) < 4 or jpeg_bytes[:2] != b"\xff\xd8":
        raise ValueError("input is not a valid JPEG")
    if not mp4_bytes:
        raise ValueError("mp4_bytes must not be empty")

    xmp_payload = XMP_APP1_HEADER + _build_motion_photo_xmp(len(mp4_bytes))
    if len(xmp_payload) + 2 > 0xFFFF:
        raise ValueError("XMP segment exceeds JPEG APP1 limit")
    xmp_app1 = b"\xff\xe1" + struct.pack(">H", len(xmp_payload) + 2) + xmp_payload

    pos = 2
    n = len(jpeg_bytes)
    out = bytearray(b"\xff\xd8")
    xmp_inserted = False

    # Preserve leading APP0 (JFIF) right after SOI if present, then insert XMP APP1.
    if pos + 4 <= n and jpeg_bytes[pos] == 0xFF and jpeg_bytes[pos + 1] == 0xE0:
        app0_len = struct.unpack(">H", jpeg_bytes[pos + 2 : pos + 4])[0]
        app0_end = pos + 2 + app0_len
        if app0_len >= 2 and app0_end <= n:
            out.extend(jpeg_bytes[pos:app0_end])
            pos = app0_end

    out.extend(xmp_app1)
    xmp_inserted = True

    while pos + 2 <= n:
        if jpeg_bytes[pos] != 0xFF:
            out.extend(jpeg_bytes[pos:])
            pos = n
            break
        # Skip fill 0xFF padding bytes
        while pos + 1 < n and jpeg_bytes[pos + 1] == 0xFF:
            pos += 1
        if pos + 1 >= n:
            out.extend(jpeg_bytes[pos:])
            pos = n
            break
        marker = jpeg_bytes[pos + 1]
        if marker == 0xDA or marker == 0xD9:  # SOS or EOI: copy rest verbatim
            out.extend(jpeg_bytes[pos:])
            pos = n
            break
        if marker in (0x01, 0xD8) or (0xD0 <= marker <= 0xD7):  # standalone markers
            out.extend(jpeg_bytes[pos : pos + 2])
            pos += 2
            continue
        if pos + 4 > n:
            out.extend(jpeg_bytes[pos:])
            pos = n
            break
        seg_len = struct.unpack(">H", jpeg_bytes[pos + 2 : pos + 4])[0]
        seg_end = pos + 2 + seg_len
        if seg_len < 2 or seg_end > n:
            out.extend(jpeg_bytes[pos:])
            pos = n
            break
        # Drop any pre-existing XMP APP1 packet to avoid conflicting MotionPhoto/XMP metadata
        if marker == 0xE1 and jpeg_bytes[pos + 4 : pos + 4 + len(XMP_APP1_HEADER)] == XMP_APP1_HEADER:
            pos = seg_end
            continue
        out.extend(jpeg_bytes[pos:seg_end])
        pos = seg_end

    assert xmp_inserted
    out.extend(mp4_bytes)
    return bytes(out)


def _probe_stream_codecs(path: str) -> Tuple[str, str]:
    """Return (video_codec, audio_codec) lowercase strings via ffprobe, or ('', '') on failure."""
    try:
        proc = subprocess.run(
            [
                "ffprobe",
                "-v",
                "error",
                "-protocol_whitelist",
                "file,pipe",
                "-show_entries",
                "stream=codec_type,codec_name",
                "-of",
                "default=nw=1",
                path,
            ],
            capture_output=True,
            text=True,
            timeout=10,
            check=False,
        )
        if proc.returncode != 0:
            return "", ""
        vcodec = ""
        acodec = ""
        cur_type = ""
        for raw_line in (proc.stdout or "").splitlines():
            line = raw_line.strip()
            if line.startswith("codec_type="):
                cur_type = line.split("=", 1)[1].strip().lower()
            elif line.startswith("codec_name="):
                cname = line.split("=", 1)[1].strip().lower()
                if cur_type == "video" and not vcodec:
                    vcodec = cname
                elif cur_type == "audio" and not acodec:
                    acodec = cname
        return vcodec, acodec
    except Exception:
        return "", ""


def _normalize_video_to_android_mp4(video_bytes: bytes, tmpdir: str) -> bytes:
    """Normalize live photo video into a faststart H.264/AAC MP4 for universal Android gallery playback."""
    in_path = os.path.join(tmpdir, "in_vid.mp4")
    out_path = os.path.join(tmpdir, "out_motion.mp4")
    with open(in_path, "wb") as f:
        f.write(video_bytes)

    vcodec, acodec = _probe_stream_codecs(in_path)
    # Fast lossless remux when already H.264 + (AAC or silent)
    if vcodec == "h264" and acodec in ("", "aac"):
        rc, _ = _run_ffmpeg_capped(
            [
                "ffmpeg",
                "-y",
                "-hide_banner",
                "-loglevel",
                "error",
                "-protocol_whitelist",
                "file,pipe",
                "-i",
                in_path,
                "-c",
                "copy",
                "-movflags",
                "+faststart",
                "-f",
                "mp4",
                out_path,
            ],
            timeout=20,
        )
        if rc == 0 and os.path.exists(out_path) and os.path.getsize(out_path) > 0:
            with open(out_path, "rb") as f:
                data = f.read()
            if len(data) >= 12 and data[4:8] == b"ftyp":
                return data

    # Fallback: transcode HEVC/ByteVC1/unusual streams to universally playable H.264 + AAC MP4
    rc, stderr = _run_ffmpeg_capped(
        [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-protocol_whitelist",
            "file,pipe",
            "-i",
            in_path,
            "-map",
            "0:v:0",
            "-map",
            "0:a:0?",
            "-vf",
            "scale=trunc(iw/2)*2:trunc(ih/2)*2",
            "-c:v",
            "libx264",
            "-preset",
            "veryfast",
            "-crf",
            "20",
            "-pix_fmt",
            "yuv420p",
            "-c:a",
            "aac",
            "-b:a",
            "128k",
            "-movflags",
            "+faststart",
            "-f",
            "mp4",
            out_path,
        ],
        timeout=45,
    )
    if rc != 0 or not os.path.exists(out_path):
        raise RuntimeError(f"ffmpeg android motion mp4 build failed: {stderr[:200]}")
    with open(out_path, "rb") as f:
        return f.read()


def _transcode_video_to_apple_mov(video_bytes: bytes, asset_id: str, tmpdir: str) -> bytes:
    in_path = os.path.join(tmpdir, "in_vid.mp4")
    out_path = os.path.join(tmpdir, "out_live.mov")
    with open(in_path, "wb") as f:
        f.write(video_bytes)
    rc, stderr = _run_ffmpeg_capped(
        [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-protocol_whitelist",
            "file,pipe",
            "-i",
            in_path,
            "-map",
            "0:v:0",
            "-map",
            "0:a:0?",
            "-vf",
            "scale=trunc(iw/2)*2:trunc(ih/2)*2",
            "-c:v",
            "libx264",
            "-preset",
            "veryfast",
            "-crf",
            "20",
            "-pix_fmt",
            "yuv420p",
            "-c:a",
            "aac",
            "-b:a",
            "128k",
            "-metadata",
            f"com.apple.quicktime.content.identifier={asset_id}",
            "-metadata",
            "com.apple.quicktime.make=Apple",
            "-metadata",
            "com.apple.quicktime.model=iPhone",
            "-movflags",
            "use_metadata_tags+faststart",
            "-f",
            "mov",
            out_path,
        ],
        timeout=45,
    )
    if rc != 0 or not os.path.exists(out_path):
        raise RuntimeError(f"ffmpeg live photo mov build failed: {stderr[:200]}")
    with open(out_path, "rb") as f:
        return f.read()


def build_live_photo_artifact(
    *,
    video_urls: List[str],
    image_urls: List[str],
    platform_code: str,
    output_format: str = "livp",
) -> Tuple[bytes, str, str]:
    """
    Build a Live Photo / Motion Photo artifact:
      - output_format == 'motion' (aliases: motion_jpg, android, jpg):
          returns (motion_jpeg_bytes, 'image/jpeg', 'jpg') for Android galleries
      - output_format == 'mov':
          returns (mov_bytes, 'video/quicktime', 'mov') with Apple QuickTime content identifier
      - output_format == 'livp':
          returns (livp_zip_bytes, 'application/octet-stream', 'livp') paired Apple Live Photo ZIP
    """
    fmt = (output_format or "livp").strip().lower()
    vid_bytes, _ = _download_with_failover(video_urls, platform_code, MAX_VIDEO_BYTES)

    with tempfile.TemporaryDirectory(prefix="aclex_livephoto_") as tmpdir:
        if fmt in ("motion", "motion_jpg", "android", "jpg"):
            img_bytes, _ = _download_with_failover(image_urls, platform_code, MAX_IMAGE_BYTES)
            jpeg_bytes = _convert_image_to_jpeg(img_bytes, tmpdir)
            mp4_bytes = _normalize_video_to_android_mp4(vid_bytes, tmpdir)
            motion_jpg = build_android_motion_photo_jpeg(jpeg_bytes, mp4_bytes)
            return motion_jpg, "image/jpeg", "jpg"

        asset_id = str(uuid.uuid4()).upper()
        short_tag = asset_id[:8]
        mov_bytes = _transcode_video_to_apple_mov(vid_bytes, asset_id, tmpdir)
        if fmt == "mov":
            return mov_bytes, "video/quicktime", "mov"

        img_bytes, _ = _download_with_failover(image_urls, platform_code, MAX_IMAGE_BYTES)
        jpeg_bytes = _convert_image_to_jpeg(img_bytes, tmpdir)
        tagged_jpeg = inject_apple_asset_id_into_jpeg(jpeg_bytes, asset_id)

        buf = io.BytesIO()
        with zipfile.ZipFile(buf, mode="w", compression=zipfile.ZIP_STORED) as zf:
            zf.writestr(f"IMG_{short_tag}.JPG", tagged_jpeg)
            zf.writestr(f"IMG_{short_tag}.MOV", mov_bytes)
        return buf.getvalue(), "application/octet-stream", "livp"
