import importlib.util
import subprocess
import sys
from pathlib import Path
from urllib.parse import urlparse

import pytest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "services" / "parser"))

from app.registry import PlatformRegistry
from app.security import SSRFError, get_with_validated_redirects, is_blocked_ip, redact_text, redact_url, validate_external_url
from engines.gallerydl.engine import GalleryDlEngine
from engines.ytdlp.engine import YtDlpEngine

_ff_spec = importlib.util.spec_from_file_location("ffmpeg_ops", ROOT / "services" / "media-worker" / "app" / "ffmpeg_ops.py")
ffmpeg_ops = importlib.util.module_from_spec(_ff_spec)
assert _ff_spec and _ff_spec.loader
_ff_spec.loader.exec_module(ffmpeg_ops)


def _load_media_worker_main(monkeypatch):
    monkeypatch.setitem(sys.modules, "app.ffmpeg_ops", ffmpeg_ops)
    mw_spec = importlib.util.spec_from_file_location("mw_main", ROOT / "services" / "media-worker" / "app" / "main.py")
    mw_main = importlib.util.module_from_spec(mw_spec)
    assert mw_spec and mw_spec.loader
    mw_spec.loader.exec_module(mw_main)
    return mw_main


def test_ssrf_blocks_private_and_metadata_addresses():
    blocked_urls = [
        "http://127.0.0.1:8080/internal",
        "http://localhost/admin",
        "http://localhost./admin",
        "http://metadata.google.internal./computeMetadata/v1/",
        "http://169.254.169.254/latest/meta-data/",
        "http://10.0.0.5/secret",
        "http://192.168.1.10/status",
        "http://100.64.0.1/cgnat",
        "http://198.18.0.1/bench",
        "http://example.com:99999/bad-port",
        "http://example.com:notaport/bad-port",
        "file:///etc/passwd",
        "ftp://example.com/file.mp4",
    ]
    for url in blocked_urls:
        with pytest.raises(SSRFError):
            validate_external_url(url, allow_private=False)

    assert is_blocked_ip("127.0.0.1") is True
    assert is_blocked_ip("169.254.169.254") is True
    assert is_blocked_ip("100.64.1.10") is True
    assert is_blocked_ip("::ffff:100.64.0.1") is True
    assert is_blocked_ip("198.18.0.1") is True
    assert is_blocked_ip("8.8.8.8") is False


def test_validated_redirects_block_ssrf_hop_and_follow_safe_hops():
    class _Resp:
        def __init__(self, status_code, url, location=None):
            self.status_code = status_code
            self.url = url
            self.headers = {"location": location} if location else {}

    class _Client:
        def __init__(self, routes):
            self.routes = routes
            self.requested = []

        def get(self, url, **kwargs):
            assert kwargs.get("follow_redirects") is False
            self.requested.append(url)
            return self.routes[url]

    # Redirect to cloud metadata must be rejected and never requested.
    evil = _Client({
        "https://8.8.8.8/start": _Resp(302, "https://8.8.8.8/start", "http://169.254.169.254/latest/meta-data/"),
    })
    with pytest.raises(SSRFError):
        get_with_validated_redirects(evil, "https://8.8.8.8/start")
    assert evil.requested == ["https://8.8.8.8/start"]

    # Relative redirect is resolved, validated, and followed; final response returned.
    safe = _Client({
        "https://8.8.8.8/start": _Resp(302, "https://8.8.8.8/start", "/next"),
        "https://8.8.8.8/next": _Resp(200, "https://8.8.8.8/next"),
    })
    resp = get_with_validated_redirects(safe, "https://8.8.8.8/start")
    assert resp.status_code == 200
    assert safe.requested == ["https://8.8.8.8/start", "https://8.8.8.8/next"]

    # Redirect loops stop after max_redirects hops.
    loop = _Client({
        "https://8.8.8.8/loop": _Resp(302, "https://8.8.8.8/loop", "/loop"),
    })
    with pytest.raises(SSRFError):
        get_with_validated_redirects(loop, "https://8.8.8.8/loop", max_redirects=5)
    assert len(loop.requested) == 6


def test_redact_url_and_text_removes_sensitive_params():
    raw = "https://user:secretpass@example.com/watch?v=123&token=abc&sessdata=xyz&cookie=1"
    redacted = redact_url(raw)
    assert "secretpass" not in redacted
    assert "abc" not in redacted
    assert "xyz" not in redacted
    assert "v=123" in redacted

    msg = f"yt-dlp failed for {raw} with error"
    redacted_msg = redact_text(msg)
    assert "secretpass" not in redacted_msg
    assert "abc" not in redacted_msg
    assert "xyz" not in redacted_msg
    assert "v=123" in redacted_msg


def test_platform_registry_routing():
    reg = PlatformRegistry()
    assert reg.resolve("https://www.youtube.com/watch?v=dQw4w9WgXcQ", "video").code == "youtube"
    assert reg.resolve("https://www.bilibili.com/video/BV1xx411c7mD", "video").code == "bilibili"
    assert reg.resolve("https://www.douyin.com/video/123456", "video").code == "douyin"
    assert reg.resolve("https://www.pixiv.net/artworks/123456", "image").code == "pixiv"
    assert reg.resolve("https://www.instagram.com/p/abc/", "image").code == "instagram"
    assert reg.resolve("https://live.bilibili.com/12345", "live").code == "bilibili"
    assert reg.resolve("https://example.org/custom-video", "video").code == "generic"
    assert reg.resolve("https://example.org/custom-gallery", "image").code == "generic"


def test_ytdlp_and_gallerydl_normalization():
    yt = YtDlpEngine()
    res = yt._normalize_video_result(
        {
            "id": "abc123",
            "title": "Sample Video",
            "uploader": "Creator",
            "duration": 125.5,
            "upload_date": "20261201",
            "width": 1920,
            "height": 1080,
            "vcodec": "avc1",
            "acodec": "mp4a",
            "filesize_approx": 12345678.7,
            "formats": [
                {
                    "format_id": "137",
                    "ext": "mp4",
                    "width": 1920,
                    "height": 1080,
                    "vcodec": "avc1",
                    "filesize_approx": 9876543.4,
                }
            ],
            "subtitles": {"en": [{"ext": "vtt", "name": "English"}]},
        },
        "https://www.youtube.com/watch?v=abc123",
        "youtube",
    )
    assert res.platform_code == "youtube"
    assert res.title == "Sample Video"
    assert res.estimated_size_bytes == 12345679
    assert len(res.formats) == 1
    assert res.formats[0].filesize_bytes == 9876543
    assert len(res.subtitles) == 1

    assert yt._resolve_live_stream_url({"manifest_url": "https://cdn.example.com/live.m3u8"}) == "https://cdn.example.com/live.m3u8"
    assert yt._resolve_live_stream_url({"formats": [{"url": "https://cdn.example.com/fmt.flv"}]}) == "https://cdn.example.com/fmt.flv"

    gd = GalleryDlEngine()
    img_res = gd._normalize_gallery_result(
        [
            [2, {"title": "Art Set", "author": {"name": "ArtistA", "account": "artist_a"}, "category": "pixiv"}],
            [3, "https://img.example.com/1.png", {"filename": "1", "extension": "png", "width": 1000, "height": 1200}],
            [3, "https://img.example.com/2.png", {"filename": "2", "extension": "png", "width": 1000, "height": 1200}],
        ],
        "https://www.pixiv.net/artworks/999",
        "pixiv",
    )
    assert img_res.media_kind == "gallery"
    assert img_res.author == "ArtistA"
    assert img_res.item_count == 2
    assert len(img_res.items) == 2


def test_ffmpeg_media_worker_merge_and_integrity(tmp_path: Path):
    seg1 = tmp_path / "part_01.ts"
    seg2 = tmp_path / "part_02.ts"
    for seg in (seg1, seg2):
        rc = subprocess.run(
            [
                "ffmpeg", "-y", "-f", "lavfi", "-i", "color=c=black:s=320x240:d=1",
                "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1",
                "-c:v", "libx264", "-c:a", "aac", "-f", "mpegts", str(seg),
            ],
            capture_output=True,
            check=False,
        ).returncode
        assert rc == 0

    merged = tmp_path / "merged.mp4"
    ffmpeg_ops.merge_ts_segments([seg1, seg2], merged)
    check = ffmpeg_ops.verify_integrity(merged)
    assert check["verified"] is True
    assert check["width"] == 320
    assert check["height"] == 240
    assert check["size_bytes"] > 0

    thumb = tmp_path / "thumb.jpg"
    assert ffmpeg_ops.extract_thumbnail(merged, thumb, timestamp="00:00:00") == thumb
    assert thumb.exists() and thumb.stat().st_size > 0


def test_verify_integrity_handles_non_numeric_duration(tmp_path: Path, monkeypatch):
    sample = tmp_path / "clip.mkv"
    sample.write_bytes(b"dummy-video-bytes")
    monkeypatch.setattr(
        ffmpeg_ops,
        "probe_media",
        lambda _p: {
            "format": {"duration": "N/A"},
            "streams": [{"codec_type": "video", "width": 1280, "height": 720}],
        },
    )
    check = ffmpeg_ops.verify_integrity(sample)
    assert check["verified"] is True
    assert check["duration_seconds"] is None
    assert check["width"] == 1280
    assert check["height"] == 720


def test_ffmpeg_media_worker_merge_mkv_and_ts(tmp_path: Path):
    seg1 = tmp_path / "part_01.ts"
    rc = subprocess.run(
        [
            "ffmpeg", "-y", "-f", "lavfi", "-i", "color=c=blue:s=160x120:d=1",
            "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1",
            "-c:v", "libx264", "-c:a", "aac", "-f", "mpegts", str(seg1),
        ],
        capture_output=True,
        check=False,
    ).returncode
    assert rc == 0

    for ext in ("mkv", "ts"):
        out = tmp_path / f"merged.{ext}"
        ffmpeg_ops.merge_ts_segments([seg1], out)
        check = ffmpeg_ops.verify_integrity(out)
        assert check["verified"] is True
        assert check["size_bytes"] > 0


def test_media_worker_recording_finalize_reports_errors(tmp_path: Path, monkeypatch):
    mw_main = _load_media_worker_main(monkeypatch)
    try:
        reported = []
        monkeypatch.setattr(mw_main, "_update_recording", lambda sid, payload: reported.append((sid, payload)))
        monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path)

        tmp_root = tmp_path / "tmp"
        tmp_root.mkdir()

        # Empty directory inside STORAGE_ROOT/tmp -> reports missing segments and failed status
        empty_dir = tmp_root / "empty"
        empty_dir.mkdir()
        mw_main._finalize_recording({"session_id": "11111111-1111-1111-1111-111111111111", "user_id": "u1", "temp_dir": str(empty_dir)})
        assert len(reported) == 1
        assert reported[0][1]["status"] == "failed"
        assert reported[0][1]["integrity_verified"] is False
        assert "no TS segments" in reported[0][1]["error_message"]

        # Corrupt segment inside STORAGE_ROOT/tmp -> catches FFmpeg failure and reports failed status
        bad_dir = tmp_root / "bad"
        bad_dir.mkdir()
        (bad_dir / "part_00_0000.ts").write_bytes(b"not a valid transport stream")
        mw_main._finalize_recording({"session_id": "22222222-2222-2222-2222-222222222222", "user_id": "u1", "temp_dir": str(bad_dir), "output_format": "mp4"})
        assert len(reported) == 2
        assert reported[1][1]["status"] == "failed"
        assert reported[1][1]["integrity_verified"] is False
        assert "postprocess failed" in reported[1][1]["error_message"]
        # Merge failure must keep the captured segments for re-merge.
        assert bad_dir.exists()
        assert (bad_dir / "part_00_0000.ts").exists()

        # Unsafe temp_dir outside STORAGE_ROOT/tmp -> rejected before globbing
        outside_dir = tmp_path / "outside"
        outside_dir.mkdir()
        mw_main._finalize_recording({"session_id": "33333333-3333-3333-3333-333333333333", "user_id": "u1", "temp_dir": str(outside_dir)})
        assert len(reported) == 3
        assert reported[2][1]["status"] == "failed"
        assert "invalid" in reported[2][1]["error_message"]
    finally:
        mw_main._http_client.close()


def test_media_worker_finalize_download_reuses_cover_without_overwrite_and_requires_primary(tmp_path: Path, monkeypatch):
    mw_main = _load_media_worker_main(monkeypatch)
    try:
        monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path)

        registered = []
        patched = []

        class _FakeResp:
            def raise_for_status(self):
                return None

        monkeypatch.setattr(mw_main, "_register_media", lambda payload: registered.append(payload) or "media-id")
        monkeypatch.setattr(mw_main._http_client, "patch", lambda url, **kwargs: patched.append((url, kwargs["json"])) or _FakeResp())
        monkeypatch.setattr(
            mw_main,
            "verify_integrity",
            lambda p: {"verified": True, "size_bytes": p.stat().st_size, "sha256": "abc123", "width": 1920, "height": 1080, "duration_seconds": 10.0}
            if p.suffix == ".mp4"
            else {"verified": True, "size_bytes": p.stat().st_size, "sha256": "cover123"},
        )

        extract_called = []
        monkeypatch.setattr(mw_main, "_try_extract_cover", lambda *args, **kwargs: extract_called.append(args) or "covers/should_not_run.jpg")

        # Case 1: Downloaded cover + video -> reuses downloaded cover without calling ffmpeg extract or overwriting
        task1_id = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
        dl_dir1 = tmp_path / "tmp" / f"dl_{task1_id}"
        dl_dir1.mkdir(parents=True)
        cover_file = dl_dir1 / "sample.jpg"
        video_file = dl_dir1 / "sample.mp4"
        original_cover_bytes = b"original-downloaded-cover-bytes"
        cover_file.write_bytes(original_cover_bytes)
        video_file.write_bytes(b"fake-mp4-video-bytes")

        mw_main._finalize_download(
            {
                "task_id": task1_id,
                "user_id": "u1",
                "media_kind": "video",
                "source_url": "https://example.com/watch?v=1",
                "temp_dir": str(dl_dir1),
                "files": [str(video_file), str(cover_file)],
            }
        )

        assert extract_called == []
        assert len(registered) == 2
        cover_entry = next(r for r in registered if r["media_type"] == "cover")
        video_entry = next(r for r in registered if r["media_type"] == "video")
        assert video_entry["cover_path"] == cover_entry["storage_path"]
        assert (tmp_path / cover_entry["storage_path"]).read_bytes() == original_cover_bytes
        assert patched[-1][1]["status"] == "completed"
        assert patched[-1][1]["output_path"] == video_entry["storage_path"]
        assert patched[-1][1]["integrity_verified"] is True

        # Case 2: Cover succeeds but primary video fails -> task marked failed (primary_rel is None)
        task2_id = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
        dl_dir2 = tmp_path / "tmp" / f"dl_{task2_id}"
        dl_dir2.mkdir(parents=True)
        cover_only = dl_dir2 / "only_cover.jpg"
        bad_video = dl_dir2 / "broken.mp4"
        cover_only.write_bytes(b"cover-bytes")
        bad_video.write_bytes(b"broken-video-bytes")

        monkeypatch.setattr(
            mw_main,
            "verify_integrity",
            lambda p: {"verified": False, "error": "corrupt"} if p.suffix == ".mp4" else {"verified": True, "size_bytes": p.stat().st_size, "sha256": "cov2"},
        )

        mw_main._finalize_download(
            {
                "task_id": task2_id,
                "user_id": "u1",
                "media_kind": "video",
                "source_url": "https://example.com/watch?v=2",
                "temp_dir": str(dl_dir2),
                "files": [str(cover_only), str(bad_video)],
            }
        )

        assert patched[-1][1]["status"] == "failed"
        assert patched[-1][1]["output_path"] is None
        assert patched[-1][1]["integrity_verified"] is False
    finally:
        mw_main._http_client.close()


def test_media_worker_v119_cancel_race_and_gallery_video_classification(tmp_path: Path, monkeypatch):
    mw_main = _load_media_worker_main(monkeypatch)
    try:
        monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path.resolve())
        registered = []
        patched = []

        monkeypatch.setattr(
            mw_main,
            "verify_integrity",
            lambda fp: {"verified": True, "size_bytes": fp.stat().st_size, "sha256": "abc"},
        )
        monkeypatch.setattr(mw_main, "_try_extract_cover", lambda *a, **kw: None)
        monkeypatch.setattr(mw_main, "_register_media", lambda payload: registered.append(payload) or "m1")

        class _FakeResp:
            def raise_for_status(self):
                return None

        monkeypatch.setattr(
            mw_main._http_client,
            "patch",
            lambda url, **kw: (patched.append((url, kw.get("json"))), _FakeResp())[1],
        )

        # Case 1: Cancelled task in Redis should skip media registration & patching and clean temp_dir
        class _CancelledRedis:
            def get(self, key: str):
                return "cancel"

        task_cancel = "cccccccc-cccc-cccc-cccc-cccccccccccc"
        dl_dir1 = tmp_path / "tmp" / f"dl_{task_cancel}"
        dl_dir1.mkdir(parents=True)
        vid1 = dl_dir1 / "clip.mp4"
        vid1.write_bytes(b"video-data")

        mw_main._finalize_download(
            {
                "task_id": task_cancel,
                "user_id": "u1",
                "media_kind": "video",
                "source_url": "https://example.com/v1",
                "temp_dir": str(dl_dir1),
                "files": [str(vid1)],
            },
            rdb=_CancelledRedis(),
        )
        assert registered == []
        assert patched == []
        assert not dl_dir1.exists()

        # Case 2: gallery-dl image task containing .mp4 should be classified as video in videos/
        task_gal = "dddddddd-dddd-dddd-dddd-dddddddddddd"
        dl_dir2 = tmp_path / "tmp" / f"dl_{task_gal}"
        dl_dir2.mkdir(parents=True)
        anim_mp4 = dl_dir2 / "reel.mp4"
        anim_mp4.write_bytes(b"mp4-reel-bytes")

        mw_main._finalize_download(
            {
                "task_id": task_gal,
                "user_id": "u1",
                "media_kind": "image",
                "source_url": "https://instagram.com/p/123",
                "temp_dir": str(dl_dir2),
                "files": [str(anim_mp4)],
            }
        )
        assert len(registered) == 1
        assert registered[0]["media_type"] == "video"
        assert registered[0]["storage_path"].startswith("videos/")
        assert patched[-1][1]["status"] == "completed"
    finally:
        mw_main._http_client.close()


def test_v1210_non_finite_metadata_and_gallerydl_coercion(tmp_path: Path, monkeypatch):
    from engines.gallerydl.engine import GalleryDlEngine
    from engines.ytdlp.engine import _to_int

    assert _to_int(float("nan")) is None
    assert _to_int(float("inf")) is None
    assert _to_int(123.6) == 124

    sample = tmp_path / "clip.mp4"
    sample.write_bytes(b"fake-mp4-data")
    monkeypatch.setattr(
        ffmpeg_ops,
        "probe_media",
        lambda _p: {
            "format": {"duration": "NaN"},
            "streams": [{"codec_type": "video", "width": 0, "height": 720}],
        },
    )
    res = ffmpeg_ops.verify_integrity(sample)
    assert res["verified"] is True
    assert res["duration_seconds"] is None
    assert res["width"] is None
    assert res["height"] == 720

    gd = GalleryDlEngine()
    parsed = gd._normalize_gallery_result(
        [[3, "https://example.com/1.jpg", {"filename": "1", "extension": "jpg", "width": "", "height": "1080", "filesize": "unknown"}]],
        "https://example.com/post/1",
        "generic",
    )
    assert parsed.item_count == 1
    assert parsed.items[0].width is None
    assert parsed.items[0].height == 1080
    assert parsed.items[0].filesize_bytes is None


def test_v132_ssrf_blocks_local_mdns_and_ipv6_zone():
    with pytest.raises(SSRFError):
        validate_external_url("http://printer.local/status")
    with pytest.raises(SSRFError):
        validate_external_url("http://[fe80::1%25eth0]/")


def test_v134_parser_redact_url_preserves_ipv6_brackets():
    out = redact_url("https://user:pass@[2001:db8::1]:8443/watch?token=secret&id=42")
    assert "[2001:db8::1]:8443" in out
    assert "user:pass" not in out
    assert "secret" not in out
    assert "id=42" in out


def test_v140_platform_registry_matches_fqdn_trailing_dot() -> None:
    registry = PlatformRegistry()
    assert registry.resolve("https://www.youtube.com./watch?v=dQw4w9WgXcQ", "video").code == "youtube"
    assert registry.resolve("https://www.pixiv.net./artworks/123456", "image").code == "pixiv"
    assert registry.resolve("https://live.bilibili.com./12345", "live").code == "bilibili"


def test_v142_progress_clamp_and_ensure_within_dir(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    mw_main = _load_media_worker_main(monkeypatch)

    with pytest.raises(ValueError):
        mw_main._ensure_within_dir(tmp_path, tmp_path)
    inside = tmp_path / "ok.mp4"
    assert mw_main._ensure_within_dir(inside, tmp_path) == inside


def test_v144_parser_redaction_coercion_and_verify_integrity_dir(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from engines.gallerydl import engine as gdl_mod
    from engines.ytdlp import engine as ytdlp_mod

    yt = ytdlp_mod.YtDlpEngine()
    monkeypatch.setattr(ytdlp_mod, "validate_external_url", lambda u, allow_private=False: u)
    monkeypatch.setattr(
        ytdlp_mod,
        "run_safe_command",
        lambda args, timeout=90: (1, "", "ERROR: failed fetching https://example.com/v?token=topsecret123&id=9"),
    )
    with pytest.raises(RuntimeError) as exc_info:
        yt.parse_video("https://example.com/v?token=topsecret123&id=9")
    assert "topsecret123" not in str(exc_info.value)
    assert "id=9" in str(exc_info.value)

    live_res = yt.extract_live_stream("https://example.com/live?token=livekey999", "generic")
    assert live_res.is_live is False
    assert live_res.error is not None and "livekey999" not in live_res.error

    norm = yt._normalize_video_result(
        {
            "id": 42,
            "title": "Sample",
            "duration": float("nan"),
            "formats": [
                "invalid-non-dict",
                {"format_id": "18", "width": 1280.0, "height": "720", "fps": float("inf"), "tbr": float("nan")},
            ],
        },
        "https://example.com/watch?v=42",
        "generic",
    )
    assert norm.duration_seconds is None
    assert len(norm.formats) == 1
    assert norm.formats[0].width == 1280
    assert norm.formats[0].height == 720
    assert norm.formats[0].fps is None
    assert norm.formats[0].tbr is None

    gd = gdl_mod.GalleryDlEngine()
    monkeypatch.setattr(gdl_mod, "validate_external_url", lambda u, allow_private=False: u)
    monkeypatch.setattr(
        gdl_mod,
        "run_safe_command",
        lambda args, timeout=90: (1, "", "ERROR: HTTP 403 https://example.com/g?sig=secret_sig_777"),
    )
    with pytest.raises(RuntimeError) as g_exc:
        gd.parse_images("https://example.com/g?sig=secret_sig_777")
    assert "secret_sig_777" not in str(g_exc.value)

    gal = gd._normalize_gallery_result(
        [[3, "https://example.com/img.jpg", {"title": 12345, "filename": 999, "extension": "jpg", "preview": None}]],
        "https://example.com/post/999",
        "generic",
    )
    assert gal.title == "12345"
    assert gal.items[0].filename == "999"

    dir_probe = ffmpeg_ops.verify_integrity(tmp_path)
    assert dir_probe["verified"] is False


def test_v147_registry_gallery_kind_routing() -> None:
    registry = PlatformRegistry()
    pixiv = registry.resolve("https://www.pixiv.net/artworks/999", "gallery")
    assert pixiv.code == "pixiv"
    assert pixiv.engine_name == "pixiv-native"
    generic_gal = registry.resolve("https://example.org/album/1", "gallery")
    assert generic_gal.code == "generic"
    assert generic_gal.engine_name == "gallery-dl"


def test_v152_safe_env_int_fallback(monkeypatch: pytest.MonkeyPatch) -> None:
    from app.config import _env_int

    monkeypatch.setenv("ACLEX_TEST_INT", "")
    assert _env_int("ACLEX_TEST_INT", 42, minimum=1) == 42
    monkeypatch.setenv("ACLEX_TEST_INT", "not-a-number")
    assert _env_int("ACLEX_TEST_INT", 42, minimum=1) == 42
    monkeypatch.setenv("ACLEX_TEST_INT", "0")
    assert _env_int("ACLEX_TEST_INT", 42, minimum=1) == 1
    monkeypatch.setenv("ACLEX_TEST_INT", " 16 ")
    assert _env_int("ACLEX_TEST_INT", 42, minimum=1) == 16


def test_v1512_ffmpeg_ops_cleanup_and_non_dict_probe(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    import importlib.util
    import subprocess
    spec = importlib.util.spec_from_file_location("aclex_ffmpeg_ops", Path(__file__).resolve().parents[2] / "services/media-worker/app/ffmpeg_ops.py")
    assert spec and spec.loader
    ffmpeg_ops = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(ffmpeg_ops)

    # Non-dict ffprobe JSON should fail cleanly in verify_integrity
    sample = tmp_path / "clip.mp4"
    sample.write_bytes(b"fake-video-bytes")

    monkeypatch.setattr(
        ffmpeg_ops,
        "_run_capped",
        lambda args, timeout: subprocess.CompletedProcess(args, 0, stdout="[]", stderr=""),
    )
    res = ffmpeg_ops.verify_integrity(sample)
    assert res["verified"] is False
    assert "non-object" in res["error"]

    # Non-dict stream entry inside valid ffprobe dict should be skipped safely
    monkeypatch.setattr(
        ffmpeg_ops,
        "_run_capped",
        lambda args, timeout: subprocess.CompletedProcess(
            args, 0, stdout='{"format": {"duration": "12.5"}, "streams": ["bad", {"codec_type": "video", "width": 1280, "height": 720}]}', stderr=""
        ),
    )
    res_ok = ffmpeg_ops.verify_integrity(sample)
    assert res_ok["verified"] is True
    assert res_ok["width"] == 1280
    assert res_ok["height"] == 720
    assert res_ok["duration_seconds"] == 12.5

    # Failed merge_ts_segments should remove partial output_path
    seg = tmp_path / "seg0.ts"
    seg.write_bytes(b"ts-data")
    out_file = tmp_path / "merged.mp4"

    def _fake_fail_merge(cmd, timeout):
        out_file.write_bytes(b"partial-corrupt")
        return subprocess.CompletedProcess(cmd, 1, stdout="", stderr="mux error")

    monkeypatch.setattr(ffmpeg_ops, "_run_capped", _fake_fail_merge)
    with pytest.raises(RuntimeError, match="ffmpeg merge failed"):
        ffmpeg_ops.merge_ts_segments([seg], out_file)
    assert not out_file.exists()


def test_v1516_media_worker_gallery_classification(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    mw = _load_media_worker_main(monkeypatch)
    monkeypatch.setattr(mw, "STORAGE_ROOT", tmp_path)
    temp_dir = tmp_path / "tmp" / "dl_11111111-1111-1111-1111-111111111111"
    temp_dir.mkdir(parents=True)
    img = temp_dir / "photo.jpg"
    img.write_bytes(b"\xff\xd8\xff\xd9")

    registered = []
    monkeypatch.setattr(mw, "_register_media", lambda payload: registered.append(payload) or "media-1")
    patched = []

    class _DummyResp:
        def raise_for_status(self):
            return None

    monkeypatch.setattr(mw._http_client, "patch", lambda url, **kw: patched.append(kw.get("json")) or _DummyResp())
    mw._finalize_download(
        {
            "task_id": "11111111-1111-1111-1111-111111111111",
            "user_id": "22222222-2222-2222-2222-222222222222",
            "media_kind": "gallery",
            "temp_dir": str(temp_dir),
            "files": [str(img), None, 123],
        }
    )
    assert len(registered) == 1
    assert registered[0]["media_type"] == "image"
    assert registered[0]["storage_path"].startswith("images/")
    assert patched and patched[0]["status"] == "completed"


def test_v1517_malformed_ipv6_url_and_temp_symlink_guards(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    with pytest.raises(SSRFError):
        validate_external_url("http://[::1/bad", allow_private=False)

    mw = _load_media_worker_main(monkeypatch)
    monkeypatch.setattr(mw, "STORAGE_ROOT", tmp_path)
    tmp_root = tmp_path / "tmp"
    real_dir = tmp_root / "dl_real"
    real_dir.mkdir(parents=True)
    real_file = real_dir / "video.mp4"
    real_file.write_bytes(b"data")

    link_dir = tmp_root / "dl_link"
    link_dir.symlink_to(real_dir, target_is_directory=True)
    link_file = real_dir / "link.mp4"
    link_file.symlink_to(real_file)

    assert mw._is_safe_temp_dir(real_dir) is True
    assert mw._is_safe_temp_dir(link_dir) is False
    assert mw._is_safe_temp_file(real_file) is True
    assert mw._is_safe_temp_file(link_file) is False


def test_v1518_media_worker_redact_text(monkeypatch):
    mw = _load_media_worker_main(monkeypatch)

    raw = (
        "HTTP 500 calling https://user:secretpass@cdn.example.com/live/seg.ts"
        "?token=abc123&quality=1080p&X-Amz-Signature=deadbeef "
        "Authorization: Bearer topsecret_jwt_value"
    )
    redacted = mw._redact_text(raw)
    assert "secretpass" not in redacted
    assert "abc123" not in redacted
    assert "deadbeef" not in redacted
    assert "topsecret_jwt_value" not in redacted
    assert "quality=1080p" in redacted
    assert "***@cdn.example.com" in redacted
    assert mw._redact_url("http://[::1/bad") == "[invalid-url]"


def test_v1519_adapter_malformed_url_and_ytdlp_non_dict_fields():
    from app.registry import PlatformRegistry
    from engines.ytdlp.engine import YtDlpEngine, _sanitize_headers

    registry = PlatformRegistry()
    # Malformed IPv6 bracket URL must not crash adapter.matches() before SSRF validation
    adapter = registry.resolve("http://[::1/bad", media_kind="video")
    assert adapter.code == "generic"

    engine = YtDlpEngine()
    res = engine._normalize_video_result(
        {
            "id": "v1",
            "title": "Sample",
            "formats": "not-a-list",
            "subtitles": ["not-a-dict"],
            "automatic_captions": "also-not-a-dict",
        },
        "https://example.com/watch?v=1",
        "generic",
    )
    assert res.formats == []
    assert res.subtitles == []

    hdrs = _sanitize_headers(
        {
            "User-Agent": "Aclex/1.0\r\nX-Injected: evil",
            "Bad:Header": "val",
            "Referer": "https://example.com/",
        }
    )
    assert hdrs == {"User-Agent": "Aclex/1.0X-Injected: evil", "Referer": "https://example.com/"}


def test_v1521_large_video_ffmpeg_timeouts(monkeypatch):
    import importlib.util
    from pathlib import Path

    spec = importlib.util.spec_from_file_location(
        "media_worker_ffmpeg_ops_v1521",
        Path("services/media-worker/app/ffmpeg_ops.py").resolve(),
    )
    mod = importlib.util.module_from_spec(spec)
    assert spec and spec.loader
    spec.loader.exec_module(mod)

    monkeypatch.delenv("FFMPEG_MERGE_TIMEOUT_SECONDS", raising=False)
    monkeypatch.delenv("FFPROBE_TIMEOUT_SECONDS", raising=False)
    assert mod._env_timeout("FFMPEG_MERGE_TIMEOUT_SECONDS", 7200, 60) == 7200
    assert mod._env_timeout("FFPROBE_TIMEOUT_SECONDS", 120, 10) == 120

    monkeypatch.setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "10")
    assert mod._env_timeout("FFMPEG_MERGE_TIMEOUT_SECONDS", 7200, 60) == 60

    monkeypatch.setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "not-a-number")
    assert mod._env_timeout("FFMPEG_MERGE_TIMEOUT_SECONDS", 7200, 60) == 7200

    monkeypatch.setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "14400")
    assert mod._env_timeout("FFMPEG_MERGE_TIMEOUT_SECONDS", 7200, 60) == 14400


def test_cookie_checker_instagram_and_kuaishou(tmp_path, monkeypatch):
    import httpx
    from app import cookie_checker

    class _FakeResponse:
        def __init__(self, status_code: int, body=None, text: str = "", content_type: str = "application/json"):
            self.status_code = status_code
            self._body = body
            self.text = text
            self.headers = {"content-type": content_type}

        def json(self):
            return self._body

    # 1. Instagram valid cookie via web_form_data + PolarisViewer username
    ig_cookie = tmp_path / "ig.txt"
    ig_cookie.write_text(".instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tabc123\n.instagram.com\tTRUE\t/\tTRUE\t0\tcsrftoken\tcsrf1\n")

    class _FakeIGClient:
        def __init__(self, *args, **kwargs):
            pass

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def get(self, url, **kwargs):
            if "web_form_data" in url:
                return _FakeResponse(200, {"status": "ok", "form_data": {"first_name": "Tester"}})
            if "/accounts/edit/" in url:
                return _FakeResponse(
                    200,
                    text='["PolarisViewer",[],{"data":{"username":"ig_tester"}}]',
                    content_type="text/html",
                )
            return _FakeResponse(404)

    monkeypatch.setattr(httpx, "Client", _FakeIGClient)
    res_ig = cookie_checker.validate_platform_cookie("instagram", str(ig_cookie))
    assert res_ig["valid"] is True
    assert res_ig["cookie_status"] == "valid"
    assert res_ig["account"] == "@ig_tester"

    # 2. Instagram expired cookie returns 302
    class _FakeIGExpiredClient(_FakeIGClient):
        def get(self, url, **kwargs):
            return _FakeResponse(302, text="", content_type="text/html")

    monkeypatch.setattr(httpx, "Client", _FakeIGExpiredClient)
    res_ig_exp = cookie_checker.validate_platform_cookie("instagram", str(ig_cookie))
    assert res_ig_exp["valid"] is False
    assert res_ig_exp["cookie_status"] == "expired"

    # 3. Kuaishou www.kuaishou.com cookie succeeds via GraphQL visionOwnerInfo
    # Hermetic DNS/proxy: force the pinned-IP path with a public address
    # (real DNS may return fake-IP/private answers that are now filtered).
    for _k in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"):
        monkeypatch.delenv(_k, raising=False)
    monkeypatch.setattr(
        cookie_checker.socket,
        "getaddrinfo",
        lambda host, port, family=0, type=0: [(2, 1, 6, "", ("8.8.8.8", port))],
    )
    ks_cookie = tmp_path / "ks.txt"
    ks_cookie.write_text("www.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.server.webday7_st\ttok\n")

    class _FakeKSWwwClient:
        def __init__(self, *args, **kwargs):
            pass

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def post(self, url, **kwargs):
            return _FakeResponse(200, {"data": {"visionOwnerInfo": {"id": "3xabc", "name": "快手用户"}}})

        def build_request(self, method, url, **kwargs):
            return (method, url, kwargs)

        def send(self, req):
            return self.post(req[1], **req[2])

        def get(self, url, **kwargs):
            return _FakeResponse(200, text="<html></html>", content_type="text/html")

    monkeypatch.setattr(httpx, "Client", _FakeKSWwwClient)
    res_ks = cookie_checker.validate_platform_cookie("kuaishou", str(ks_cookie))
    assert res_ks["valid"] is True
    assert res_ks["cookie_status"] == "valid"
    assert res_ks["account"] == "快手用户"

    # 4. Kuaishou live.kuaishou.com via #HttpOnly_ Netscape cookies and userInfoQuery.ownerInfo
    ks_live_cookie = tmp_path / "ks_live_httponly.txt"
    ks_live_cookie.write_text(
        "# Netscape HTTP Cookie File\n"
        "#HttpOnly_live.kuaishou.com\tFALSE\t/\tTRUE\t0\tkuaishou.live.web_st\tlive_st_val\n"
        "#HttpOnly_live.kuaishou.com\tFALSE\t/\tTRUE\t0\tkuaishou.live.web_ph\tlive_ph_val\n"
    )
    parsed_ho = cookie_checker.parse_cookie_file(str(ks_live_cookie))
    assert parsed_ho.get("kuaishou.live.web_st") == "live_st_val"
    assert parsed_ho.get("kuaishou.live.web_ph") == "live_ph_val"

    class _FakeKSLiveClient(_FakeKSWwwClient):
        def post(self, url, **kwargs):
            return _FakeResponse(200, {"data": {"visionOwnerInfo": None}})

        def get(self, url, **kwargs):
            return _FakeResponse(
                200,
                text='<script>window.__INITIAL_STATE__={"user":{"name":"","userInfoQuery":{"ownerInfo":{"id":"u123","name":"直播用户"}}}};</script>',
                content_type="text/html",
            )

    monkeypatch.setattr(httpx, "Client", _FakeKSLiveClient)
    res_ks_live = cookie_checker.validate_platform_cookie("kuaishou", str(ks_live_cookie))
    assert res_ks_live["valid"] is True
    assert res_ks_live["account"] == "直播用户"

    # 4b. Kuaishou removed ownerInfo.name/id from SSR state: a populated ownerInfo
    # (counts/verifiedStatus/...) still proves login, account falls back to userId cookie.
    ks_live_noname_cookie = tmp_path / "ks_live_noname.txt"
    ks_live_noname_cookie.write_text(
        "# Netscape HTTP Cookie File\n"
        "#HttpOnly_live.kuaishou.com\tFALSE\t/\tTRUE\t0\tkuaishou.live.web_st\tlive_st_val\n"
        ".kuaishou.com\tTRUE\t/\tFALSE\t0\tuserId\t987654321\n"
    )

    class _FakeKSLiveNoNameClient(_FakeKSWwwClient):
        def post(self, url, **kwargs):
            return _FakeResponse(200, {"data": {"visionOwnerInfo": None}})

        def get(self, url, **kwargs):
            return _FakeResponse(
                200,
                text='<script>window.__INITIAL_STATE__={"user":{"name":"","userInfoQuery":{"ownerInfo":{"cityName":"","isNew":false,"verifiedStatus":{"verified":false},"counts":{"fan":1}},"kshellBalance":{}}}};</script>',
                content_type="text/html",
            )

    monkeypatch.setattr(httpx, "Client", _FakeKSLiveNoNameClient)
    res_ks_noname = cookie_checker.validate_platform_cookie("kuaishou", str(ks_live_noname_cookie))
    assert res_ks_noname["valid"] is True
    assert res_ks_noname["cookie_status"] == "valid"
    assert res_ks_noname["account"] == "987654321"

    # 5. Kuaishou expired on both www and live
    class _FakeKSExpiredClient(_FakeKSWwwClient):
        def post(self, url, **kwargs):
            return _FakeResponse(200, {"data": {"visionOwnerInfo": None}})

        def get(self, url, **kwargs):
            return _FakeResponse(
                200,
                text='<script>window.__INITIAL_STATE__={"user":{"name":"","userInfoQuery":{}}};</script>',
                content_type="text/html",
            )

    monkeypatch.setattr(httpx, "Client", _FakeKSExpiredClient)
    res_ks_exp = cookie_checker.validate_platform_cookie("kuaishou", str(ks_cookie))
    assert res_ks_exp["valid"] is False
    assert res_ks_exp["cookie_status"] == "expired"

    # 6. YouTube valid cookie returns accountName + channelHandle
    yt_cookie = tmp_path / "yt.txt"
    yt_cookie.write_text(".youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\tvalid_sid\n")

    class _FakeYTClient(_FakeIGClient):
        def get(self, url, **kwargs):
            return _FakeResponse(
                200,
                text=")]}'\n"
                + '{"code":"SUCCESS","data":{"actions":[{"getMultiPageMenuAction":{"menu":{"multiPageMenuRenderer":{"sections":[{"accountSectionListRenderer":{"contents":[{"accountItemSectionRenderer":{"contents":[{"accountItem":{"accountName":{"simpleText":"Demo User"},"channelHandle":{"simpleText":"@demo"},"isSelected":true}}]}}]}}]}}}}]}}',
                content_type="application/json",
            )

    monkeypatch.setattr(httpx, "Client", _FakeYTClient)
    res_yt = cookie_checker.validate_platform_cookie("youtube", str(yt_cookie))
    assert res_yt["valid"] is True
    assert res_yt["cookie_status"] == "valid"
    assert res_yt["account"] == "Demo User (@demo)"

    # 7. YouTube expired cookie returns 302
    class _FakeYTExpiredClient(_FakeIGClient):
        def get(self, url, **kwargs):
            return _FakeResponse(302, text="", content_type="text/html")

    monkeypatch.setattr(httpx, "Client", _FakeYTExpiredClient)
    res_yt_exp = cookie_checker.validate_platform_cookie("youtube", str(yt_cookie))
    assert res_yt_exp["valid"] is False
    assert res_yt_exp["cookie_status"] == "expired"


def test_kuaishou_live_adapter_cookie_scoping_and_rate_limit_fallback(tmp_path, monkeypatch):
    import httpx
    from adapters.platforms.live.kuaishou import adapter as ks_mod
    from engines.gallerydl.engine import GalleryDlEngine
    from engines.ytdlp.engine import YtDlpEngine

    # 1. Main-site only cookies should NOT be marked as live-site auth
    www_cookie = tmp_path / "ks_www.txt"
    www_cookie.write_text(
        ".kuaishou.com\tTRUE\t/\tFALSE\t0\tdid\tweb_static_did\n"
        "www.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.server.webday7_st\tabc\n"
    )
    parsed_www, has_live = ks_mod._parse_live_cookies(str(www_cookie))
    assert "kuaishou.server.webday7_st" not in parsed_www
    assert has_live is False

    # 2. More specific live.kuaishou.com cookies must NOT be overwritten by later .kuaishou.com cookies
    live_cookie = tmp_path / "ks_live.txt"
    live_cookie.write_text(
        ".live.kuaishou.com\tTRUE\t/\tFALSE\t0\tdid\tweb_live_did\n"
        "live.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.live.bfb1s\tlive_tok\n"
        ".kuaishou.com\tTRUE\t/\tFALSE\t0\tdid\tweb_parent_did\n"
    )
    parsed_live, has_live2 = ks_mod._parse_live_cookies(str(live_cookie))
    assert parsed_live.get("kuaishou.live.bfb1s") == "live_tok"
    assert parsed_live.get("did") == "web_live_did"
    assert has_live2 is True

    calls = []

    class _FakeImpResp:
        def __init__(self, text: str, status_code: int = 200):
            self.text = text
            self.status_code = status_code
            self.url = "https://live.kuaishou.com/u/YY199191"

    LIVE_STATE = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":true,"author":{"name":"测试主播"},'
        '"liveStream":{"caption":"开播啦","playUrls":{"h264":{"adaptationSet":'
        '{"representation":[{"bitrate":2000,"name":"超清","url":"https://pull.example.com/live.flv"}]}}}}}]}};</script>'
    )

    def _rate_limit_state(err_title: str = "请求过快，请稍后重试", err_code: int = 2) -> str:
        return (
            '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
            f'{{"isLiving":false,"errorType":{{"type":{err_code},"title":"{err_title}"}}}}'
            ']}};</script>'
        )

    def _fake_impersonate(method, url, **kwargs):
        ck = dict(kwargs.get("cookies") or {})
        calls.append(ck)
        # Cookie A is rate-limited ("请求过快"); cookie B works fine.
        if ck.get("kuaishou.live.bfb1s") == "cookie_a":
            return _FakeImpResp(_rate_limit_state())
        return _FakeImpResp(LIVE_STATE)

    monkeypatch.setattr(ks_mod, "impersonate_request", _fake_impersonate)
    monkeypatch.setattr(ks_mod, "validate_external_url", lambda u, allow_private=False: u)
    monkeypatch.setattr(ks_mod, "_KS_MIN_INTERVAL_SECONDS", 0.0)
    ks_mod._KS_STATE_CACHE.clear()
    ks_mod._KS_PRINCIPAL_CACHE.clear()
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    ks_mod._KS_COOKIE_CAPTCHA_UNTIL.clear()
    ks_mod._KS_ANON_BLOCKED_UNTIL = 0.0
    ks_mod._KS_RR_CURSOR = 0

    adapter = ks_mod.KuaishouLiveAdapter(YtDlpEngine(), GalleryDlEngine())

    cookie_a = tmp_path / "ks_cookie_a.txt"
    cookie_a.write_text(
        ".live.kuaishou.com\tFALSE\t/\tFALSE\t0\tdid\tdid_a\n"
        "live.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.live.bfb1s\tcookie_a\n"
    )
    cookie_b = tmp_path / "ks_cookie_b.txt"
    cookie_b.write_text(
        ".live.kuaishou.com\tFALSE\t/\tFALSE\t0\tdid\tdid_b\n"
        "live.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.live.bfb1s\tcookie_b\n"
    )

    # 3. Cookie pool rotation: cookie_a is rate-limited ("请求过快"), the adapter
    #    automatically falls through to cookie_b which succeeds. The rate-limited
    #    cookie is benched per-account instead of poisoning the whole pool.
    info = adapter.check_live(
        "https://live.kuaishou.com/u/YY199191",
        cookie_files=[str(cookie_a), str(cookie_b)],
    )
    assert info.is_live is True
    assert info.streamer_name == "测试主播"
    assert info.stream_url == "https://pull.example.com/live.flv"
    assert info.error is None
    assert len(calls) == 2
    assert calls[0].get("kuaishou.live.bfb1s") == "cookie_a"
    assert calls[1].get("kuaishou.live.bfb1s") == "cookie_b"

    # 4. Repeated check within the TTL hits the per-cookie cache: 0 extra HTTP calls.
    info2 = adapter.check_live(
        "https://live.kuaishou.com/u/YY199191",
        cookie_files=[str(cookie_a), str(cookie_b)],
    )
    assert info2.is_live is True
    assert info2.stream_url == "https://pull.example.com/live.flv"
    assert len(calls) == 2

    # 5. After step 3, cookie_a must be benched per-account (verified via the
    #    cooldown dict), and a fresh check with only cookie_a must not burn an
    #    HTTP request on it — the anonymous session falls back instead.
    assert len(ks_mod._KS_COOLDOWN_BY_COOKIE) >= 1, "cookie_a should be benched after rate limit"
    ks_mod._KS_STATE_CACHE.clear()
    calls_before = len(calls)
    info_a = adapter.check_live("https://live.kuaishou.com/u/YY199191", cookie_file=str(cookie_a))
    assert info_a.is_live is True  # fell through to anonymous session
    assert len(calls) == calls_before + 1  # exactly one new HTTP request (anon)
    assert calls[-1] == {}  # the new request was the anonymous session, not cookie_a

    # 6. All cookies rate-limited -> cooldown hint instead of burning requests.
    def _all_rate_limited(method, url, **kwargs):
        calls.append(dict(kwargs.get("cookies") or {}))
        return _FakeImpResp(_rate_limit_state())

    calls.clear()
    monkeypatch.setattr(ks_mod, "impersonate_request", _all_rate_limited)
    ks_mod._KS_STATE_CACHE.clear()
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    ks_mod._KS_ANON_BLOCKED_UNTIL = 0.0
    info_all = adapter.check_live(
        "https://live.kuaishou.com/u/YY199191",
        cookie_files=[str(cookie_a), str(cookie_b)],
    )
    assert info_all.is_live is False
    assert "冷却" in info_all.error or "请求过快" in info_all.error
    assert len(calls) == 3  # cookie_a, cookie_b, anon each tried once, then benched

    # 7. errorType.type == 22 ("错误代码22") with a populated author block means
    #    streamer is offline, NOT WAF rate-limit and NOT a missing page.
    ks_mod._KS_STATE_CACHE.clear()
    monkeypatch.setattr(ks_mod, "impersonate_request", _fake_impersonate)
    offline_state = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":false,"author":{"name":"离线主播","id":"OfflineRoom1"},'
        '"errorType":{"type":22,"title":"错误代码22","content":"浏览其他内容"}}'
        ']}};</script>'
    )

    def _offline(method, url, **kwargs):
        calls.append(dict(kwargs.get("cookies") or {}))
        return _FakeImpResp(offline_state)

    monkeypatch.setattr(ks_mod, "impersonate_request", _offline)
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    info_off = adapter.check_live("https://live.kuaishou.com/u/OfflineRoom1", cookie_file=str(cookie_b))
    assert info_off.is_live is False
    assert info_off.error is None
    assert info_off.streamer_name == "离线主播"

    # 8. errorType.type == 22 with an EMPTY author block means the /u/<id> page
    #    does not exist (wrong numeric UID / deleted account): surface an
    #    explicit error instead of a silent, permanent "offline".
    ks_mod._KS_STATE_CACHE.clear()
    missing_state = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":false,"author":{},"errorType":{"type":22,"title":"错误代码22"}}'
        ']}};</script>'
    )

    def _missing(method, url, **kwargs):
        calls.append(dict(kwargs.get("cookies") or {}))
        return _FakeImpResp(missing_state)

    monkeypatch.setattr(ks_mod, "impersonate_request", _missing)
    info_missing = adapter.check_live("https://live.kuaishou.com/u/455810139", cookie_file=str(cookie_b))
    assert info_missing.is_live is False
    assert info_missing.error is not None and "直播间不存在" in info_missing.error


def test_kuaishou_video_adapter_native_video_and_atlas(monkeypatch):
    import json
    import httpx
    from adapters.platforms.video.kuaishou import adapter as ks_vid
    from engines.gallerydl.engine import GalleryDlEngine
    from engines.ytdlp.engine import YtDlpEngine

    video_state = {
        "entry": {
            "photo": {
                "photoId": "3x8pznn6zvcjidu",
                "caption": "快手测试视频",
                "userName": "快手作者",
                "duration": 7200,
                "width": 720,
                "height": 1408,
                "mainMvUrls": [{"cdn": "txmov2.a.kwimgs.com", "url": "https://txmov2.a.kwimgs.com/upic/test.mp4"}],
                "coverUrls": [{"cdn": "p2.a.yximgs.com", "url": "https://p2.a.yximgs.com/upic/test.jpg"}],
            }
        }
    }
    atlas_state = {
        "entry": {
            "photo": {
                "photoId": "3xatlas123",
                "caption": "快手图集",
                "userName": "图集作者",
            },
            "atlas": {
                "cdn": ["tx2.a.yximgs.com"],
                "list": ["/ufile/atlas/1.webp", "/ufile/atlas/2.webp"],
                "size": [{"w": 1080, "h": 1440}, {"w": 1080, "h": 1440}],
            },
        }
    }

    current_html = f"<script>window.INIT_STATE = {json.dumps(video_state)};</script>"

    class _FakeResp:
        def __init__(self, text: str, url: str):
            self.status_code = 200
            self.text = text
            self.url = url

    class _FakeClient:
        def __init__(self, *args, **kwargs):
            pass

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def get(self, url, **kwargs):
            return _FakeResp(current_html, "https://v.m.chenzhongtech.com/fw/photo/3x8pznn6zvcjidu")

    monkeypatch.setattr(httpx, "Client", _FakeClient)
    monkeypatch.setattr(ks_vid, "validate_external_url", lambda u, allow_private=False: u)

    adapter = ks_vid.KuaishouVideoAdapter(YtDlpEngine(), GalleryDlEngine())
    res = adapter.parse("https://v.kuaishou.com/JxKlh2KX")
    assert res.platform_code == "kuaishou"
    assert res.media_kind == "video"
    assert res.engine == "kuaishou-native"
    assert res.title == "快手测试视频"
    assert res.author == "快手作者"
    assert res.duration_seconds == 7.2
    assert res.resolution == "720x1408"
    assert res.raw_summary["play_url"] == "https://txmov2.a.kwimgs.com/upic/test.mp4"

    # Atlas / gallery post
    current_html = f"<script>window.INIT_STATE = {json.dumps(atlas_state)};</script>"
    res_atlas = adapter.parse("https://v.kuaishou.com/AtlasTest")
    assert res_atlas.platform_code == "kuaishou"
    assert res_atlas.media_kind == "gallery"
    assert res_atlas.item_count == 2
    assert len(res_atlas.items) == 2
    assert res_atlas.items[0].url == "https://tx2.a.yximgs.com/ufile/atlas/1.webp"

    # Single picture post (SINGLE_PICTURE + singlePicture=True + empty mainMvUrls)
    single_state = {
        "entry": {
            "single": {"cdnList": [{"cdn": "p2.a.yximgs.com"}, {"cdn": "p23.a.yximgs.com"}], "type": 3},
            "photo": {
                "photoId": "5223049883856505264",
                "photoType": "SINGLE_PICTURE",
                "singlePicture": True,
                "caption": "快手单图测试",
                "userName": "单图作者",
                "width": 1080,
                "height": 1920,
                "mainMvUrls": [],
                "coverUrls": [
                    {"cdn": "p2.a.yximgs.com", "url": "https://p2.a.yximgs.com/upic/single.jpg"},
                    {"cdn": "p23.a.yximgs.com", "url": "https://p23.a.yximgs.com/upic/single.jpg"},
                ],
            },
        }
    }
    current_html = f"<script>window.INIT_STATE = {json.dumps(single_state)};</script>"
    res_single = adapter.parse("https://v.kuaishou.com/JGkXAzrV")
    assert res_single.platform_code == "kuaishou"
    assert res_single.media_kind == "image"
    assert res_single.item_count == 1
    assert res_single.items[0].url == "https://p2.a.yximgs.com/upic/single.jpg"
    assert res_single.items[0].backup_urls == ["https://p23.a.yximgs.com/upic/single.jpg"]
    assert res_single.items[0].is_live_photo is False

    # Kuaishou Live Photo (single + atlas live photo items)
    live_atlas_state = {
        "entry": {
            "photo": {
                "photoId": "3xliveatlas",
                "photoType": "HORIZONTAL_ATLAS",
                "caption": "快手实况图集",
                "userName": "实况作者",
                "ext_params": {
                    "atlas": {
                        "cdnList": [{"cdn": "p2.a.yximgs.com"}, {"cdn": "p5.a.yximgs.com"}],
                        "list": [
                            {"url": "/ufile/atlas/live1.jpg", "livePhotoUrl": "https://txmov2.a.kwimgs.com/live1.mp4"},
                            "/ufile/atlas/static2.jpg",
                        ],
                    }
                },
            }
        }
    }
    current_html = f"<script>window.INIT_STATE = {json.dumps(live_atlas_state)};</script>"
    res_live = adapter.parse("https://v.kuaishou.com/LiveAtlas")
    assert res_live.media_kind == "gallery"
    assert res_live.item_count == 2
    assert res_live.items[0].is_live_photo is True
    assert res_live.items[0].live_video_url == "https://txmov2.a.kwimgs.com/live1.mp4"
    assert res_live.items[0].backup_urls == ["https://p5.a.yximgs.com/ufile/atlas/live1.jpg"]
    assert res_live.items[1].is_live_photo is False
    assert res_live.raw_summary["has_live_photos"] is True
    assert res_live.raw_summary["live_photo_count"] == 1


def test_douyin_live_photo_and_cdn_ranking_and_livp_exif():
    from adapters.platforms.video.douyin import adapter as dy
    from app.livephoto import inject_apple_asset_id_into_jpeg

    # CDN ranking should prioritize p3-sign JPEG over p5-ex-gddgtc-sign WebP and preserve backups
    raw_urls = [
        "https://p5-ex-gddgtc-sign.douyinpic.com/img~q80.webp?sig=1",
        "https://p26-sign.douyinpic.com/img~q80.webp?sig=2",
        "https://p3-sign.douyinpic.com/img~q75.webp?sig=3",
        "https://p3-sign.douyinpic.com/img~q75.jpeg?sig=4",
    ]
    ranked = dy._rank_douyin_image_urls(raw_urls)
    assert ranked[0] == "https://p3-sign.douyinpic.com/img~q75.jpeg?sig=4"
    assert ranked[-1] == "https://p5-ex-gddgtc-sign.douyinpic.com/img~q80.webp?sig=1"
    assert len(ranked) == 4

    # Douyin slidesinfo Live Photo parsing
    slides_item = {
        "aweme_id": "7708080619138092645",
        "desc": "抖音实况图测试",
        "author": {"nickname": "测试作者"},
        "images": [
            {
                "clip_type": 3,
                "width": 1308,
                "height": 1744,
                "url_list": raw_urls,
                "video": {
                    "play_addr": {
                        "url_list": [
                            "https://v3-web.douyinvod.com/live_clip_1.mp4",
                            "https://v26-web.douyinvod.com/live_clip_1.mp4",
                        ]
                    }
                },
            },
            {
                "clip_type": 2,
                "width": 1308,
                "height": 1744,
                "url_list": ["https://p3-sign.douyinpic.com/static_2.jpeg"],
            },
        ],
    }
    parsed = dy._build_parse_result("https://v.douyin.com/test/", slides_item)
    assert parsed is not None
    assert parsed.media_kind == "gallery"
    assert parsed.item_count == 2
    assert parsed.items[0].is_live_photo is True
    assert parsed.items[0].live_video_url == "https://v3-web.douyinvod.com/live_clip_1.mp4"
    assert parsed.items[0].live_video_backup_urls == ["https://v26-web.douyinvod.com/live_clip_1.mp4"]
    assert parsed.items[0].url == "https://p3-sign.douyinpic.com/img~q75.jpeg?sig=4"
    assert len(parsed.items[0].backup_urls) == 3
    assert parsed.items[1].is_live_photo is False
    assert parsed.raw_summary["has_live_photos"] is True
    assert parsed.raw_summary["live_photo_count"] == 1

    # Apple AssetIdentifier EXIF injection into minimal JPEG
    minimal_jpeg = b"\xff\xd8\xff\xda\x00\x02\xff\xd9"
    asset_uuid = "12345678-1234-1234-1234-123456789ABC"
    tagged = inject_apple_asset_id_into_jpeg(minimal_jpeg, asset_uuid)
    assert tagged.startswith(b"\xff\xd8\xff\xe1")
    assert b"Exif\x00\x00" in tagged
    assert b"Apple iOS\x00\x00\x01MM" in tagged
    assert asset_uuid.encode("ascii") in tagged
    assert tagged.endswith(b"\xff\xd9")

    # Video URL ranking should prefer direct CDN hosts over /aweme/v1/play/ gateways
    ranked_vids = dy._rank_douyin_video_urls(
        [
            "https://aweme.snssdk.com/aweme/v1/play/?video_id=abc",
            "https://v3-dy-o.zjcdn.com/direct_live.mp4?sig=1",
            "https://api.amemv.com/aweme/v1/play/?video_id=abc",
            "https://v5-dy-o-abtest.zjcdn.com/backup_live.mp4?sig=2",
        ]
    )
    assert ranked_vids[0] == "https://v3-dy-o.zjcdn.com/direct_live.mp4?sig=1"
    assert ranked_vids[1] == "https://v5-dy-o-abtest.zjcdn.com/backup_live.mp4?sig=2"
    assert ranked_vids[-1].startswith("https://aweme.snssdk.com/aweme/v1/play/") or ranked_vids[-1].startswith("https://api.amemv.com/aweme/v1/play/")


def test_douyin_amemv_detail_priority_and_kuaishou_live_feedbyid_fallback(monkeypatch):
    import httpx
    from adapters.platforms.video.douyin import adapter as dy
    from adapters.platforms.video.kuaishou import adapter as ks_vid
    from engines.gallerydl.engine import GalleryDlEngine
    from engines.ytdlp.engine import YtDlpEngine

    # 1. Douyin adapter should query api.amemv.com detail first and extract clip_type=5 Live Photos
    class _FakeDouyinResp:
        def __init__(self, status_code=200, url="", text="", payload=None):
            self.status_code = status_code
            self.url = url
            self.text = text
            self._payload = payload

        def json(self):
            return self._payload

    amemv_payload = {
        "aweme_detail": {
            "aweme_id": "7718675517960413898",
            "desc": "单张实况动图测试",
            "author": {"nickname": "测试实况作者"},
            "images": [
                {
                    "clip_type": 5,
                    "live_photo_type": 1,
                    "width": 720,
                    "height": 1280,
                    "url_list": [
                        "https://p3-pc-sign.douyinpic.com/tos-cn-i-0813c001/live.jpeg?x=1",
                    ],
                    "video": {
                        "play_addr": {
                            "url_list": [
                                "https://api.amemv.com/aweme/v1/play/?video_id=v1",
                                "https://v3-dy-o.zjcdn.com/live_motion.mp4?x=1",
                            ]
                        }
                    },
                }
            ],
        }
    }

    class _FakeDouyinClient:
        def __init__(self, *args, **kwargs):
            pass

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def get(self, url, **kwargs):
            if (urlparse(url).hostname or "") == "v.douyin.com":
                return _FakeDouyinResp(
                    status_code=200,
                    url="https://www.iesdouyin.com/share/note/7718675517960413898/",
                    text="<html></html>",
                )
            if (urlparse(url).hostname or "") == "api.amemv.com" and urlparse(url).path == "/aweme/v1/aweme/detail/":
                return _FakeDouyinResp(status_code=200, url=url, payload=amemv_payload)
            return _FakeDouyinResp(status_code=404, url=url)

    monkeypatch.setattr(httpx, "Client", _FakeDouyinClient)
    monkeypatch.setattr(dy, "validate_external_url", lambda u, allow_private=False: u)

    dy_adapter = dy.DouyinVideoAdapter(YtDlpEngine(), GalleryDlEngine())
    dy_res = dy_adapter.parse("https://v.douyin.com/_pxzd_fA5pI/")
    assert dy_res.media_kind == "image"
    assert dy_res.item_count == 1
    assert dy_res.items[0].is_live_photo is True
    assert dy_res.items[0].live_video_url == "https://v3-dy-o.zjcdn.com/live_motion.mp4?x=1"
    assert dy_res.raw_summary["has_live_photos"] is True
    assert dy_res.raw_summary["live_photo_count"] == 1

    # 2. Kuaishou adapter should fall back to live_api/profile/feedbyid using resolved userId from redirect URL
    class _FakeKuaishouClient:
        def __init__(self, *args, **kwargs):
            pass

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def get(self, url, **kwargs):
            if "live.kuaishou.com/live_api/profile/feedbyid" in url:
                return _FakeDouyinResp(
                    status_code=200,
                    url=url,
                    payload={
                        "data": {
                            "currentWork": {
                                "id": "3xsdywuwkw8zpai",
                                "caption": "#随拍",
                                "workType": "single",
                                "width": 976,
                                "height": 1920,
                                "author": {"name": "西儿"},
                                "imgUrls": ["https://p2.a.yximgs.com/upic/test_single.jpg"],
                                "poster": "https://p5.a.yximgs.com/upic/test_single.jpg",
                                "playUrl": "",
                            }
                        }
                    },
                )
            # Mobile share HTML without INIT_STATE, but redirected URL carries photoId + userId
            return _FakeDouyinResp(
                status_code=200,
                url="https://v.m.chenzhongtech.com/fw/photo/3xsdywuwkw8zpai?userId=3xmgzj2xzwca3he",
                text="<html><body>no init state</body></html>",
            )

    monkeypatch.setattr(httpx, "Client", _FakeKuaishouClient)
    monkeypatch.setattr(ks_vid, "validate_external_url", lambda u, allow_private=False: u)

    ks_adapter = ks_vid.KuaishouVideoAdapter(YtDlpEngine(), GalleryDlEngine())
    ks_res = ks_adapter.parse("https://v.kuaishou.com/J0ithLXw")
    assert ks_res.platform_code == "kuaishou"
    assert ks_res.media_kind == "image"
    assert ks_res.item_count == 1
    assert ks_res.items[0].url == "https://p2.a.yximgs.com/upic/test_single.jpg"
    assert ks_res.author == "西儿"


def test_validated_redirects_strip_credentials_cross_host():
    class _Resp:
        def __init__(self, status_code, url, location=None):
            self.status_code = status_code
            self.url = url
            self.headers = {"location": location} if location else {}

    class _Client:
        def __init__(self, routes):
            self.routes = routes
            self.seen = []  # (url, headers dict)

        def get(self, url, **kwargs):
            assert kwargs.get("follow_redirects") is False
            self.seen.append((url, dict(kwargs.get("headers") or {})))
            return self.routes[url]

    creds = {"Cookie": "session=secret", "Authorization": "Bearer secret", "User-Agent": "UA"}

    # Cross-host hop: Cookie/Authorization stripped, other headers kept,
    # and the caller's dict is not mutated.
    cross = _Client({
        "https://8.8.8.8/start": _Resp(302, "https://8.8.8.8/start", "https://1.1.1.1/landing"),
        "https://1.1.1.1/landing": _Resp(200, "https://1.1.1.1/landing"),
    })
    resp = get_with_validated_redirects(cross, "https://8.8.8.8/start", headers=dict(creds))
    assert resp.status_code == 200
    assert cross.seen[0][1] == creds
    assert cross.seen[1][1] == {"User-Agent": "UA"}

    # Same-host hop keeps credentials.
    same = _Client({
        "https://8.8.8.8/start": _Resp(302, "https://8.8.8.8/start", "/next"),
        "https://8.8.8.8/next": _Resp(200, "https://8.8.8.8/next"),
    })
    get_with_validated_redirects(same, "https://8.8.8.8/start", headers=dict(creds))
    assert same.seen[1][1] == creds

    # https -> http downgrade on the same host also strips credentials.
    down = _Client({
        "https://8.8.8.8/start": _Resp(302, "https://8.8.8.8/start", "http://8.8.8.8/next"),
        "http://8.8.8.8/next": _Resp(200, "http://8.8.8.8/next"),
    })
    get_with_validated_redirects(down, "https://8.8.8.8/start", headers=dict(creds))
    assert down.seen[1][1] == {"User-Agent": "UA"}


def test_registry_hint_requires_domain_match():
    reg = PlatformRegistry()
    # Hint + matching platform host (incl. short links) selects the adapter.
    assert reg.resolve("https://v.kuaishou.com/abc", "video", platform_hint="kuaishou").code == "kuaishou"
    assert reg.resolve("https://v.douyin.com/abc/", "video", platform_hint="douyin").code == "douyin"
    assert reg.resolve("https://b23.tv/abc", "live", platform_hint="bilibili").code == "bilibili"
    # Hint + foreign / look-alike host must not select the cookie-bearing
    # native adapter; falls back to domain matching / generic.
    assert reg.resolve("https://evil.example.net/abc", "video", platform_hint="kuaishou").code == "generic"
    assert reg.resolve("https://kuaishou.com.evil.example.net/abc", "video", platform_hint="kuaishou").code == "generic"
    assert reg.resolve("https://notkuaishou.com/abc", "video", platform_hint="kuaishou").code == "generic"
    assert reg.resolve("https://evil.example.net/123", "live", platform_hint="bilibili").code == "generic"
    # Hint mismatch but real platform domain: domain matching wins.
    assert reg.resolve("https://www.douyin.com/video/123", "video", platform_hint="kuaishou").code == "douyin"


def test_cookie_jar_domain_binding(tmp_path, monkeypatch):
    import httpx
    from app import cookie_checker

    for key in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"):
        monkeypatch.delenv(key, raising=False)

    def cookie_header_for(jar, url):
        with httpx.Client(cookies=jar) as client:
            return client.build_request("GET", url).headers.get("cookie") or ""

    ks_file = tmp_path / "ks.txt"
    ks_file.write_text(
        ".kuaishou.com\tTRUE\t/\tFALSE\t0\tdid\tweb_did\n"
        "www.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.server.web_st\twww_tok\n"
        "live.kuaishou.com\tFALSE\t/\tTRUE\t0\tkuaishou.live.web_st\tlive_tok\n"
        ".chenzhongtech.com\tTRUE\t/\tFALSE\t0\tcz\tcz_tok\n"
        ".evil.example.net\tTRUE\t/\tFALSE\t0\tstolen\tevil_tok\n"
    )
    entries = cookie_checker.parse_cookie_file_with_domains(str(ks_file))
    assert ("did", "web_did", ".kuaishou.com") in entries
    assert ("kuaishou.live.web_st", "live_tok", "live.kuaishou.com") in entries
    # Flat view stays available for presence checks.
    assert cookie_checker.parse_cookie_file(str(ks_file))["did"] == "web_did"

    jar = cookie_checker.build_cookie_jar(entries, cookie_checker.PLATFORM_COOKIE_DOMAINS["kuaishou"])
    www = cookie_header_for(jar, "https://www.kuaishou.com/graphql")
    assert "did=web_did" in www and "kuaishou.server.web_st=www_tok" in www
    assert "live_tok" not in www and "evil_tok" not in www and "cz_tok" not in www
    live = cookie_header_for(jar, "https://live.kuaishou.com/")
    assert "did=web_did" in live and "kuaishou.live.web_st=live_tok" in live
    assert "www_tok" not in live and "evil_tok" not in live
    cz = cookie_header_for(jar, "https://v.m.chenzhongtech.com/fw/photo/1")
    assert "cz=cz_tok" in cz and "web_did" not in cz
    # Foreign and look-alike hosts receive nothing; the smuggled .evil
    # cookie was dropped from the jar entirely.
    assert cookie_header_for(jar, "https://evil.example.net/") == ""
    assert cookie_header_for(jar, "https://kuaishou.com.evil.example.net/") == ""
    assert all(c.name != "stolen" for c in jar.jar)

    # Raw cookie string (no domains) binds to every platform domain only.
    raw_file = tmp_path / "raw.txt"
    raw_file.write_text("a=1; b=2")
    raw_entries = cookie_checker.parse_cookie_file_with_domains(str(raw_file))
    assert raw_entries == [("a", "1", None), ("b", "2", None)]
    raw_jar = cookie_checker.build_cookie_jar(raw_entries, cookie_checker.PLATFORM_COOKIE_DOMAINS["kuaishou"])
    assert "a=1" in cookie_header_for(raw_jar, "https://www.kuaishou.com/")
    assert "a=1" in cookie_header_for(raw_jar, "https://v.m.chenzhongtech.com/")
    assert cookie_header_for(raw_jar, "https://evil.example.net/") == ""

    # Dict input (domain-less) for a two-domain platform.
    tw_jar = cookie_checker.build_cookie_jar(
        {"auth_token": "t"}, cookie_checker.PLATFORM_COOKIE_DOMAINS["twitter"]
    )
    assert "auth_token=t" in cookie_header_for(tw_jar, "https://x.com/")
    assert "auth_token=t" in cookie_header_for(tw_jar, "https://twitter.com/")
    assert cookie_header_for(tw_jar, "https://evil.example.net/") == ""

    # Pinned-IP header helper picks exactly the host-applicable cookies.
    header = cookie_checker.build_cookie_header(
        entries, "www.kuaishou.com", cookie_checker.PLATFORM_COOKIE_DOMAINS["kuaishou"]
    )
    assert "did=web_did" in header and "www_tok" in header
    assert "live_tok" not in header and "evil_tok" not in header and "cz_tok" not in header


def test_kuaishou_www_direct_ip_filters_blocked(monkeypatch):
    import httpx
    from app import cookie_checker

    for key in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"):
        monkeypatch.delenv(key, raising=False)

    entries = [("kuaishou.server.web_st", "www_tok", "www.kuaishou.com")]

    def fake_dns(ips):
        return lambda host, port, family=0, type=0: [(2, 1, 6, "", (ip, port)) for ip in ips]

    # All resolved IPs blocked (rebinding): no direct connection at all.
    monkeypatch.setattr(cookie_checker.socket, "getaddrinfo", fake_dns(["169.254.169.254", "10.0.0.5"]))

    class _ExplodingClient:
        def __init__(self, *args, **kwargs):
            raise AssertionError("must not dial a blocked IP")

    monkeypatch.setattr(httpx, "Client", _ExplodingClient)
    assert cookie_checker._check_kuaishou_www(entries) is None

    # Mixed answers: only the public IP is dialed, with the www cookie
    # passed explicitly (pinned IP + SNI/Host) and a domain-bound jar.
    monkeypatch.setattr(cookie_checker.socket, "getaddrinfo", fake_dns(["169.254.169.254", "8.8.8.8"]))
    seen = {}

    class _Resp:
        status_code = 200

        def json(self):
            return {"data": {"visionOwnerInfo": {"id": "u1", "name": "快手用户"}}}

    class _FakeClient:
        def __init__(self, *args, **kwargs):
            seen["cookies"] = kwargs.get("cookies")

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def build_request(self, method, url, **kwargs):
            seen["url"] = url
            seen["headers"] = kwargs.get("headers") or {}
            return (method, url, kwargs)

        def send(self, req):
            return _Resp()

    monkeypatch.setattr(httpx, "Client", _FakeClient)
    res = cookie_checker._check_kuaishou_www(entries)
    assert res is not None and res["valid"] is True
    assert seen["url"] == "https://8.8.8.8/graphql"
    assert seen["headers"].get("Host") == "www.kuaishou.com"
    assert "kuaishou.server.web_st=www_tok" in (seen["headers"].get("Cookie") or "")
    assert isinstance(seen["cookies"], httpx.Cookies)


def test_douyin_short_link_location_validated(monkeypatch):
    import httpx
    from adapters.platforms.video.douyin import adapter as dy

    real_validate = dy.validate_external_url
    monkeypatch.setattr(
        dy,
        "validate_external_url",
        lambda u, allow_private=False: u if "v.douyin.com" in u else real_validate(u, allow_private=allow_private),
    )

    requested = []

    class _Resp:
        status_code = 302
        url = "https://v.douyin.com/evil/"
        text = ""
        headers = {"location": "http://169.254.169.254/latest/meta-data/"}

    class _FakeClient:
        def __init__(self, *args, **kwargs):
            assert kwargs.get("follow_redirects") is False

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def get(self, url, **kwargs):
            requested.append(url)
            return _Resp()

    monkeypatch.setattr(httpx, "Client", _FakeClient)
    with pytest.raises(SSRFError):
        dy._parse_douyin_native("https://v.douyin.com/evil/")
    # The metadata target was never requested.
    assert requested and all("169.254" not in u for u in requested)


def test_no_follow_redirects_true_left_in_parser():
    parser_root = ROOT / "services" / "parser"
    offenders = [
        str(path.relative_to(ROOT))
        for path in sorted(parser_root.rglob("*.py"))
        if "follow_redirects=True" in path.read_text(encoding="utf-8")
        or "follow_redirects = True" in path.read_text(encoding="utf-8")
    ]
    assert offenders == []


# --- P2 Python audit fixes (items 19-30) ---


def test_p2_port_restriction_and_delivered_url_filter():
    from app.security import filter_external_url

    # Entry URLs: only 80/443 (item 23); allow_private relaxes.
    assert validate_external_url("https://8.8.8.8/video") == "https://8.8.8.8/video"
    assert validate_external_url("https://8.8.8.8:443/video") == "https://8.8.8.8:443/video"
    for bad in ("https://8.8.8.8:8080/video", "http://8.8.8.8:6379/", "https://8.8.8.8:22/"):
        with pytest.raises(SSRFError):
            validate_external_url(bad)
    assert validate_external_url("http://127.0.0.1:8080/x", allow_private=True)

    # Delivered CDN URLs (item 19): private/metadata/non-web ports dropped,
    # common CDN alternate ports kept.
    assert filter_external_url("http://127.0.0.1/v.mp4") is None
    assert filter_external_url("http://169.254.169.254/latest/") is None
    assert filter_external_url("https://8.8.8.8:6379/v.mp4") is None
    assert filter_external_url("https://8.8.8.8:8080/v.mp4") == "https://8.8.8.8:8080/v.mp4"
    assert filter_external_url("file:///etc/passwd") is None
    assert filter_external_url(None) is None


def test_p2_sanitize_parse_and_live_results():
    from app import main as parser_main
    from schemas.models import ImageItem, LiveStreamInfo, ParseResult

    res = ParseResult(
        platform_code="douyin",
        media_kind="video",
        engine="test",
        source_url="https://www.douyin.com/video/1",
        thumbnail_url="http://10.0.0.1/cover.jpg",
        items=[
            ImageItem(index=1, url="http://127.0.0.1/a.jpg"),
            ImageItem(index=2, url="https://8.8.8.8/b.jpg", backup_urls=["http://192.168.1.1/c.jpg"]),
        ],
        raw_summary={
            "play_url": "http://169.254.169.254/v.mp4",
            "backup_play_urls": ["https://8.8.8.8/v.mp4"],
        },
    )
    clean = parser_main._sanitize_parse_result(res)
    assert clean.raw_summary["play_url"] == "https://8.8.8.8/v.mp4"
    assert clean.thumbnail_url == "https://8.8.8.8/b.jpg"  # private thumb replaced
    assert [i.url for i in clean.items] == ["https://8.8.8.8/b.jpg"]
    assert clean.items[0].backup_urls == []
    assert clean.item_count == 1

    info = LiveStreamInfo(
        platform_code="kuaishou", room_url="https://live.kuaishou.com/u/1",
        is_live=True, stream_url="http://127.0.0.1:1935/live.flv",
    )
    clean_info = parser_main._sanitize_live_info(info)
    assert clean_info.stream_url is None and clean_info.is_live is False


def test_p2_ytdlp_and_gallerydl_filter_delivered_urls(monkeypatch):
    import json as _json

    from engines.gallerydl import engine as gdl_mod
    from engines.ytdlp import engine as ytdlp_mod

    monkeypatch.setattr(ytdlp_mod, "validate_external_url", lambda u, allow_private=False: u)
    payload = {
        "id": "x", "title": "t",
        "formats": [
            {"format_id": "a", "ext": "mp4", "url": "http://127.0.0.1/v.mp4",
             "vcodec": "avc1", "acodec": "mp4a", "width": 1920, "height": 1080},
            {"format_id": "b", "ext": "mp4", "url": "https://8.8.8.8/v.mp4",
             "vcodec": "avc1", "acodec": "mp4a", "width": 1280, "height": 720},
        ],
    }
    monkeypatch.setattr(
        ytdlp_mod, "run_safe_command",
        lambda args, timeout=90: (0, _json.dumps(payload), ""),
    )
    res = ytdlp_mod.YtDlpEngine().parse_video("https://example.com/v")
    assert res.raw_summary["play_url"] == "https://8.8.8.8/v.mp4"

    monkeypatch.setattr(gdl_mod, "validate_external_url", lambda u, allow_private=False: u)
    records = [
        [3, "http://127.0.0.1/1.jpg", {"filename": "1", "extension": "jpg"}],
        [3, "https://8.8.8.8/2.jpg", {"filename": "2", "extension": "jpg"}],
    ]
    monkeypatch.setattr(
        gdl_mod, "run_safe_command",
        lambda args, timeout=90: (0, _json.dumps(records), ""),
    )
    img_res = gdl_mod.GalleryDlEngine().parse_images("https://example.com/g")
    assert [i.url for i in img_res.items] == ["https://8.8.8.8/2.jpg"]


def test_p2_ffmpeg_protocol_whitelist_and_concat_injection(tmp_path: Path, monkeypatch):
    seg = tmp_path / "seg0.ts"
    seg.write_bytes(b"ts")
    out = tmp_path / "merged.mp4"
    seen = []

    def _fake_run(cmd, timeout):
        seen.append(cmd)
        Path(cmd[-1]).write_bytes(b"out")
        return subprocess.CompletedProcess(cmd, 0, stdout="{}", stderr="")

    monkeypatch.setattr(ffmpeg_ops, "_run_capped", _fake_run)
    ffmpeg_ops.merge_ts_segments([seg], out)
    assert "-protocol_whitelist" in seen[-1]
    assert seen[-1][seen[-1].index("-protocol_whitelist") + 1] == "file,pipe"

    ffmpeg_ops.probe_media(seg)
    assert "-protocol_whitelist" in seen[-1]

    evil = tmp_path / "bad\nfile '/etc/passwd'.ts"
    with pytest.raises(ValueError):
        ffmpeg_ops.merge_ts_segments([evil], out)


def test_p2_concurrency_limit_zero_is_default_not_unlimited(monkeypatch):
    from app import main as parser_main
    from app.config import config as parser_config

    assert parser_main._effective_limit(0) == parser_config.worker_concurrency
    assert parser_main._effective_limit(-3) == parser_config.worker_concurrency
    assert parser_main._effective_limit(2) == 2
    assert parser_main._effective_limit(9999) == parser_main._MAX_DYNAMIC_LIMIT

    mw = _load_media_worker_main(monkeypatch)
    assert mw._effective_limit(0) == mw.MEDIA_WORKER_CONCURRENCY
    assert mw._effective_limit(9999) == mw._MAX_DYNAMIC_LIMIT


def test_p2_output_and_response_caps_and_deadline():
    import httpx

    from app.security import (
        ResponseTooLargeError,
        deadline_scope,
        request_capped,
        run_safe_command,
    )

    with pytest.raises(RuntimeError):
        run_safe_command(
            [sys.executable, "-c", "print('x' * 100000)"],
            timeout=10, max_stdout_bytes=1024,
        )
    rc, out, _ = run_safe_command([sys.executable, "-c", "print('ok')"], timeout=10)
    assert rc == 0 and out.strip() == "ok"

    def _handler(request):
        return httpx.Response(200, content=b"x" * 100000)

    with httpx.Client(transport=httpx.MockTransport(_handler)) as client:
        with pytest.raises(ResponseTooLargeError):
            request_capped(client, "GET", "https://8.8.8.8/big", max_bytes=1024)
        resp = request_capped(client, "GET", "https://8.8.8.8/big", max_bytes=1024, truncate=True)
        assert len(resp.content) == 1024

    # Deadline scope shrinks per-request timeout and fails fast when spent.
    captured = {}

    class _FakeClient:
        def get(self, url, **kwargs):
            captured.update(kwargs)
            return object()

    with deadline_scope(5.0):
        request_capped(_FakeClient(), "GET", "https://8.8.8.8/")
    assert captured["timeout"].read <= 5.0
    with deadline_scope(0.05):
        import time as _time

        _time.sleep(0.15)
        with pytest.raises(TimeoutError):
            request_capped(_FakeClient(), "GET", "https://8.8.8.8/")


def test_capped_response_does_not_double_decompress():
    """Regression: iter_bytes() already decompresses, so the rebuilt response
    must not keep Content-Encoding -- otherwise .json()/.text re-decompresses
    the plain body and dies with a zlib header error (broke parse, live-room
    checks and cookie health checks on every gzip/br upstream)."""
    import gzip

    import httpx

    from app.security import get_with_validated_redirects, request_capped

    body = b'{"code": 0, "data": {"isLogin": true}}'
    compressed = gzip.compress(body)

    def _handler(request):
        if request.url.path == "/redir":
            return httpx.Response(
                302,
                headers={
                    "location": "https://8.8.8.8/final",
                    "content-encoding": "gzip",
                    "content-length": str(len(compressed)),
                },
                content=compressed,
            )
        return httpx.Response(
            200,
            headers={
                "content-type": "application/json",
                "content-encoding": "gzip",
                "content-length": str(len(compressed)),
            },
            content=compressed,
        )

    with httpx.Client(transport=httpx.MockTransport(_handler)) as client:
        resp = request_capped(client, "GET", "https://8.8.8.8/nav")
        assert resp.json() == {"code": 0, "data": {"isLogin": True}}
        assert "content-encoding" not in resp.headers
        # Redirect hop with a compressed body, then the gzip final page.
        resp = get_with_validated_redirects(client, "https://8.8.8.8/redir")
        assert resp.json()["data"]["isLogin"] is True


def test_p2_redaction_fragment_and_signed_params(monkeypatch):
    out = redact_url(
        "https://8.8.8.8/v.mp4?sign=abc&x-amz-signature=def&play_token=ghi&id=7#access_token=jkl"
    )
    for secret in ("abc", "def", "ghi", "jkl"):
        assert secret not in out
    assert "id=7" in out and "#" not in out
    assert "hunter2" not in redact_text("Authorization: Bearer hunter2")
    assert "sess=xyz" not in redact_text("Cookie: sess=xyz")

    mw = _load_media_worker_main(monkeypatch)
    mw_out = mw._redact_text("fail https://8.8.8.8/v?hdnea=abc&id=1#token=zzz")
    assert "abc" not in mw_out and "zzz" not in mw_out


def test_p2_raw_cookie_converted_to_netscape(tmp_path: Path):
    from app.cookie_checker import convert_cookie_payload_to_netscape, validate_platform_cookie

    converted = convert_cookie_payload_to_netscape(
        "SESSDATA=abc; bili_jct=def", "bilibili", "https://www.bilibili.com/video/1"
    )
    lines = [l for l in converted.splitlines() if l and not l.startswith("#")]
    assert len(lines) == 2
    parts = lines[0].split("\t")
    assert len(parts) == 7 and parts[0] == ".bilibili.com" and parts[5] == "SESSDATA"

    # Unknown platform binds to the target host; Netscape passes through.
    converted2 = convert_cookie_payload_to_netscape("a=1", "generic", "https://www.example.com/x")
    assert ".www.example.com\t" in converted2
    netscape = ".bilibili.com\tTRUE\t/\tTRUE\t0\tSESSDATA\tabc\n"
    assert convert_cookie_payload_to_netscape(netscape, "bilibili") == netscape

    # Health check must not claim an unverified cookie is valid.
    raw_file = tmp_path / "cookie.txt"
    raw_file.write_text("a=1; b=2")
    res = validate_platform_cookie("generic", str(raw_file))
    assert res["cookie_status"] == "configured"
    assert "未验证" in res["message"]


def test_p2_media_worker_reserve_and_landing_failure(tmp_path: Path, monkeypatch):
    mw = _load_media_worker_main(monkeypatch)
    monkeypatch.setattr(mw, "STORAGE_ROOT", tmp_path.resolve())

    dest_dir = tmp_path / "videos"
    dest_dir.mkdir()
    first = mw._reserve_dest_path(dest_dir, "clip.mp4")
    second = mw._reserve_dest_path(dest_dir, "clip.mp4")
    assert first != second and first.exists() and second.exists()

    # Landing failure: task reaches a terminal patch, temp dir kept.
    task_id = "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee"
    dl_dir = tmp_path / "tmp" / f"dl_{task_id}"
    dl_dir.mkdir(parents=True)
    vid = dl_dir / "clip.mp4"
    vid.write_bytes(b"\x00\x00\x00\x18ftypmp42" + b"x" * 64)
    monkeypatch.setattr(
        mw, "verify_integrity",
        lambda p: {"verified": True, "size_bytes": p.stat().st_size, "sha256": "abc"},
    )

    def _boom_move(src, dst):
        raise OSError("disk full")

    monkeypatch.setattr(mw.shutil, "move", _boom_move)
    patched = []

    class _FakeResp:
        def raise_for_status(self):
            return None

    monkeypatch.setattr(
        mw._http_client, "patch",
        lambda url, **kw: (patched.append(kw.get("json")), _FakeResp())[1],
    )
    mw._finalize_download(
        {"task_id": task_id, "user_id": "u1", "media_kind": "video",
         "temp_dir": str(dl_dir), "files": [str(vid)]}
    )
    assert patched and patched[-1]["status"] == "failed"
    assert dl_dir.exists() and vid.exists()


def test_p2_kuaishou_cache_bounded_per_user_and_lock_deadline():
    from adapters.platforms.live.kuaishou import adapter as ks_mod
    from app.security import deadline_scope

    ks_mod._KS_STATE_CACHE.clear()
    for i in range(ks_mod._KS_STATE_CACHE_MAX + 50):
        ks_mod._ks_cache_put(
            ks_mod._KS_STATE_CACHE, ("anon", f"room{i}"), {"i": i}, ks_mod._KS_STATE_CACHE_MAX
        )
    assert len(ks_mod._KS_STATE_CACHE) == ks_mod._KS_STATE_CACHE_MAX
    ks_mod._KS_STATE_CACHE.clear()

    # Per-user isolation: user A's cached state is invisible to user B.
    ks_mod._ks_cache_put(ks_mod._KS_STATE_CACHE, ("sigA", "room1"), {"owner": "A"}, 128)
    assert ks_mod._ks_cache_get(ks_mod._KS_STATE_CACHE, ("sigA", "room1"), 30) == {"owner": "A"}
    assert ks_mod._ks_cache_get(ks_mod._KS_STATE_CACHE, ("sigB", "room1"), 30) is None
    ks_mod._KS_STATE_CACHE.clear()

    # Single-flight lock wait is bounded by the deadline.
    adapter = ks_mod.KuaishouLiveAdapter.__new__(ks_mod.KuaishouLiveAdapter)
    assert ks_mod._KS_FETCH_LOCK.acquire(timeout=1)
    try:
        with deadline_scope(0.2):
            state, err = adapter._fetch_live_state(
                "room1", {}, [("anon", {"did": "x"}, False)]
            )
        assert state is None and err and "超时" in err
    finally:
        ks_mod._KS_FETCH_LOCK.release()


def test_p2_integrity_magic_bytes(tmp_path: Path):
    html_jpg = tmp_path / "cover.jpg"
    html_jpg.write_bytes(b"<!DOCTYPE html><html>error</html>")
    assert ffmpeg_ops.verify_integrity(html_jpg)["verified"] is False

    webp_as_jpg = tmp_path / "photo.jpg"
    webp_as_jpg.write_bytes(b"RIFF\x10\x00\x00\x00WEBPVP8 " + b"x" * 32)
    assert ffmpeg_ops.verify_integrity(webp_as_jpg)["verified"] is True

    real_jpg = tmp_path / "real.jpg"
    real_jpg.write_bytes(b"\xff\xd8\xff\xe0" + b"x" * 32)
    assert ffmpeg_ops.verify_integrity(real_jpg)["verified"] is True

    bad_vtt = tmp_path / "sub.vtt"
    bad_vtt.write_bytes(b"<html>nope</html>")
    assert ffmpeg_ops.verify_integrity(bad_vtt)["verified"] is False

    bad_json = tmp_path / "info.json"
    bad_json.write_bytes(b"<html>nope</html>")
    assert ffmpeg_ops.verify_integrity(bad_json)["verified"] is False


def test_instagram_share_link_resolves_to_reel_and_uses_cookie(monkeypatch):
    """Regression: /share/<code> hides reel-vs-photo. gallery-dl on a reel
    share link yields only ytdl:// items (filtered as unusable) and the old
    anonymous-only yt-dlp fallback failed on audience-restricted reels."""
    from adapters.platforms.image.instagram import adapter as ig_mod

    calls = []

    class _FakeYtDlp:
        def parse_video(self, url, platform_code=None, cookie_file=None):
            calls.append(("ytdlp", url, cookie_file))
            if cookie_file is None:
                raise RuntimeError("This content isn't available to everyone")
            return "reel-result"

    class _FakeGalleryDl:
        def parse_images(self, url, platform_code=None, cookie_file=None):
            calls.append(("gallerydl", url, cookie_file))
            raise RuntimeError("gallery-dl returned no usable media URLs")

    monkeypatch.setattr(
        ig_mod, "_resolve_share_url",
        lambda url: "https://www.instagram.com/reel/Dg5vTogNqyB/",
    )
    adapter = ig_mod.InstagramImageAdapter(_FakeYtDlp(), _FakeGalleryDl())
    result = adapter.parse(
        "https://www.instagram.com/share/GDhLiBVa1", cookie_file="/tmp/ig.txt"
    )
    assert result == "reel-result"
    # Routed straight to yt-dlp with the cookie; gallery-dl never ran.
    assert calls == [("ytdlp", "https://www.instagram.com/reel/Dg5vTogNqyB/", "/tmp/ig.txt")]

    # /p/ video where gallery-dl finds nothing usable: cookie before anon.
    calls.clear()
    result = adapter.parse(
        "https://www.instagram.com/p/DgpSNdcydte/", cookie_file="/tmp/ig.txt"
    )
    assert result == "reel-result"
    assert [c[0] for c in calls] == ["gallerydl", "ytdlp"]
    assert calls[1][2] == "/tmp/ig.txt"


def test_deadline_scope_never_widens_explicit_timeout():
    """An explicit short per-request timeout must survive deadline_scope;
    replacing it with the remaining budget made fail-fast checks hang."""
    import httpx

    from app.security import deadline_scope, request_capped

    captured = {}

    class _FakeClient:
        def get(self, url, **kwargs):
            captured.update(kwargs)
            return object()

    with deadline_scope(45.0):
        request_capped(
            _FakeClient(), "GET", "https://8.8.8.8/",
            timeout=httpx.Timeout(6.0, connect=3.0),
        )
    assert captured["timeout"].connect == 3.0
    assert captured["timeout"].read == 6.0


def test_youtube_parse_live_page():
    import json as _json

    from adapters.platforms.live.youtube.adapter import parse_live_page

    def page(data):
        return "<script>var ytInitialData = " + _json.dumps(data) + ";</script>"

    live = {
        "contents": {
            "twoColumnWatchNextResults": {
                "results": {
                    "results": {
                        "contents": [
                            {
                                "videoPrimaryInfoRenderer": {
                                    "title": {"runs": [{"text": "Live Title"}]},
                                    "viewCount": {
                                        "videoViewCountRenderer": {
                                            "isLive": True,
                                            "originalViewCount": "1234",
                                        }
                                    },
                                }
                            },
                            {
                                "videoSecondaryInfoRenderer": {
                                    "owner": {
                                        "videoOwnerRenderer": {
                                            "title": {"runs": [{"text": "Streamer"}]}
                                        }
                                    }
                                }
                            },
                        ]
                    }
                }
            }
        }
    }
    parsed = parse_live_page(page(live))
    assert parsed == {
        "is_live": True,
        "title": "Live Title",
        "streamer_name": "Streamer",
        "avatar_url": None,
        "viewer_count": 1234,
    }

    # Offline channel page: initial data without watch primary info.
    offline = parse_live_page(page({"contents": {"channel": {}}}))
    assert offline["is_live"] is False

    # Ended stream / VOD page: primary info present but not live.
    vod = _json.loads(_json.dumps(live))
    vod["contents"]["twoColumnWatchNextResults"]["results"]["results"]["contents"][0][
        "videoPrimaryInfoRenderer"
    ]["viewCount"]["videoViewCountRenderer"]["isLive"] = False
    assert parse_live_page(page(vod))["is_live"] is False

    # Consent wall / layout change: inconclusive -> caller falls back.
    assert parse_live_page("<html>consent</html>") is None
    assert parse_live_page("var ytInitialData = {broken") is None


def test_twitch_lightweight_live_check_helpers():
    from adapters.platforms.live.twitch.adapter import extract_login, parse_gql_user

    assert extract_login("https://www.twitch.tv/kazumiworld?tt_content=channel") == "kazumiworld"
    assert extract_login("https://twitch.tv/sharonqueen") == "sharonqueen"
    assert extract_login("https://www.twitch.tv/videos/12345") is None
    assert extract_login("https://example.com/kazumiworld") is None
    assert extract_login("https://www.twitch.tv/") is None

    live = parse_gql_user(
        {"data": {"user": {"displayName": "KazumiWorld",
                           "stream": {"id": "1", "title": "Pool Party", "viewersCount": 74, "type": "live"}}}}
    )
    assert live == {"is_live": True, "title": "Pool Party",
                    "streamer_name": "KazumiWorld", "avatar_url": None, "viewer_count": 74}

    offline = parse_gql_user({"data": {"user": {"displayName": "Twitch", "stream": None}}})
    assert offline["is_live"] is False and offline["streamer_name"] == "Twitch"

    unknown = parse_gql_user({"data": {"user": None}})
    assert unknown["is_live"] is False

    # Inconclusive payloads fall back to yt-dlp.
    assert parse_gql_user({"errors": [{"message": "x"}]}) is None
    assert parse_gql_user(None) is None


def test_tiktok_guest_cookie_unquoting_and_whitelist():
    from engines.ytdlp.engine import _extract_tiktok_guest_cookie

    raw = (
        'ttwid=1%7Cabc; Domain=.tiktok.com; Path=/; Secure; '
        'sessionid=SECRET_USER_COOKIE; '
        'tt_csrf_token=tok123; Path=/; '
        'tt_chain_token="G9sXrQypQzh6/ia0q/t02A=="; Domain=.tiktok.com'
    )
    cleaned = _extract_tiktok_guest_cookie(raw)
    assert "ttwid=1%7Cabc" in cleaned
    assert "tt_csrf_token=tok123" in cleaned
    assert "tt_chain_token=G9sXrQypQzh6/ia0q/t02A==" in cleaned
    assert '"' not in cleaned
    assert "SECRET_USER_COOKIE" not in cleaned


def test_ytdlp_dash_mux_candidates():
    from engines.ytdlp.engine import YtDlpEngine

    sample = {
        "formats": [
            {"format_id": "30280", "ext": "m4a", "vcodec": "none", "acodec": "mp4a.40.2", "abr": 192, "url": "https://cdn.example.com/audio.m4s"},
            {"format_id": "30080", "ext": "mp4", "vcodec": "avc1.640033", "acodec": "none", "width": 1920, "height": 1080, "tbr": 3000, "url": "https://cdn.example.com/video.m4s"},
        ]
    }
    assert YtDlpEngine._direct_audio_url_candidates(sample) == ["https://cdn.example.com/audio.m4s"]
    assert YtDlpEngine._mux_video_url_candidates(sample) == [("https://cdn.example.com/video.m4s", 1080)]
    is_vonly, ss = YtDlpEngine._inspect_selected_play_format(sample, "https://cdn.example.com/video.m4s")
    assert is_vonly is True and ss == 1080


def test_gallerydl_recovers_instagram_mixed_carousel_video():
    from engines.gallerydl.engine import GalleryDlEngine

    eng = GalleryDlEngine()
    records = [
        [2, {"title": "Mix", "username": "alice"}],
        [3, "https://cdn.example.com/pic1.jpg", {"extension": "jpg", "width": 1080, "height": 1350}],
        [3, "ytdl:https://www.instagram.com/p/abc/2.mp4", {
            "extension": "mp4",
            "display_url": "https://cdn.example.com/poster2.jpg",
            "video_url": "https://cdn.example.com/clip2.mp4",
            "width": 1080,
            "height": 1920,
        }],
    ]
    res = eng._normalize_gallery_result(records, "https://www.instagram.com/p/abc/", "instagram")
    assert len(res.items) == 2
    assert res.items[0].url == "https://cdn.example.com/pic1.jpg"
    assert res.items[1].url == "https://cdn.example.com/poster2.jpg"
    assert res.items[1].live_video_url == "https://cdn.example.com/clip2.mp4"
    assert res.items[1].is_live_photo is True


def test_pixiv_extract_illust_id():
    from adapters.platforms.image.pixiv.adapter import _extract_illust_id

    assert _extract_illust_id("https://www.pixiv.net/artworks/153209280") == "153209280"
    assert _extract_illust_id("https://www.pixiv.net/en/artworks/153209280#big_0") == "153209280"
    assert _extract_illust_id("https://www.pixiv.net/member_illust.php?mode=medium&illust_id=153209280") == "153209280"
    assert _extract_illust_id("https://www.pixiv.net/users/12345") is None


def test_build_android_motion_photo_jpeg_xmp_and_offset():
    import struct
    from app.livephoto import XMP_APP1_HEADER, build_android_motion_photo_jpeg

    # Minimal valid JPEG: SOI + APP0 (JFIF) + old XMP APP1 + SOS + payload + EOI
    app0_body = b"JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"
    app0 = b"\xff\xe0" + struct.pack(">H", len(app0_body) + 2) + app0_body
    old_xmp_payload = XMP_APP1_HEADER + b"<x:xmpmeta>OLD_XMP</x:xmpmeta>"
    old_xmp = b"\xff\xe1" + struct.pack(">H", len(old_xmp_payload) + 2) + old_xmp_payload
    sos = b"\xff\xda\x00\x08\x01\x01\x00\x00\x3f\x00\x11\x22\xff\xd9"
    fake_jpg = b"\xff\xd8" + app0 + old_xmp + sos
    fake_mp4 = b"\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom" + b"\xab" * 100

    motion = build_android_motion_photo_jpeg(fake_jpg, fake_mp4)
    assert motion.startswith(b"\xff\xd8\xff\xe0")
    assert b"OLD_XMP" not in motion
    assert XMP_APP1_HEADER in motion
    assert f'GCamera:MicroVideoOffset="{len(fake_mp4)}"'.encode() in motion
    assert f'Item:Length="{len(fake_mp4)}"'.encode() in motion
    assert b'GCamera:MotionPhoto="1"' in motion
    assert b'Item:Semantic="MotionPhoto"' in motion
    # Appended MP4 must sit at exact tail matching MicroVideoOffset
    assert motion[-len(fake_mp4):] == fake_mp4
    # Byte right before MP4 must be JPEG EOI
    assert motion[-len(fake_mp4) - 2 : -len(fake_mp4)] == b"\xff\xd9"


def test_build_live_photo_artifact_motion_format(monkeypatch):
    from app import livephoto as lp

    fake_jpg = b"\xff\xd8\xff\xda\x00\x08\x01\x01\x00\x00\x3f\x00\xaa\xff\xd9"
    fake_mp4 = b"\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2" + b"\x01" * 64

    def _fake_dl(urls, platform_code, max_bytes):
        if "img" in urls[0]:
            return fake_jpg, "image/jpeg"
        return fake_mp4, "video/mp4"

    monkeypatch.setattr(lp, "_download_with_failover", _fake_dl)
    monkeypatch.setattr(lp, "_normalize_video_to_android_mp4", lambda vid, tmpdir: vid)

    data, ct, ext = lp.build_live_photo_artifact(
        image_urls=["https://cdn.example.com/img.jpg"],
        video_urls=["https://cdn.example.com/vid.mp4"],
        platform_code="douyin",
        output_format="motion",
    )
    assert ct == "image/jpeg"
    assert ext == "jpg"
    assert data.endswith(fake_mp4)
    assert f'GCamera:MicroVideoOffset="{len(fake_mp4)}"'.encode() in data


def test_kuaishou_extracts_extended_live_photo_fields():
    from adapters.platforms.video.kuaishou.adapter import _extract_live_video_urls_from_obj

    obj = {
        "livePhotoVideo": {
            "cdnList": [{"cdn": "txmov2.a.kwimgs.com"}],
            "live_video_url": "/upic/2026/12/live_clip.mp4",
        }
    }
    urls = _extract_live_video_urls_from_obj(obj, ["txmov2.a.kwimgs.com"])
    assert urls == ["https://txmov2.a.kwimgs.com/upic/2026/12/live_clip.mp4"]


def test_v1525_new_platform_registry_routing_and_avatars():
    from app import main as parser_main
    from schemas.models import LiveStreamInfo, ParseResult

    reg = PlatformRegistry()

    # 3 new parse platforms (video + image/gallery/live-photo)
    assert reg.resolve("https://weibo.com/1653603955/RwlrTklbl", "auto").code == "weibo"
    assert reg.resolve("https://m.weibo.cn/detail/4189191225395228", "image").code == "weibo"
    assert reg.resolve("https://www.xiaohongshu.com/explore/674051740000000007027a15", "auto").code == "xiaohongshu"
    assert reg.resolve("https://xhslink.com/a/abc123", "image").code == "xiaohongshu"
    assert reg.resolve("https://h5.pipix.com/item/7385813877985909043", "auto").code == "pipixia"

    # 10 new live recording platforms
    live_cases = [
        ("yy", "https://www.yy.com/54880976/54880976"),
        ("douyu", "https://www.douyu.com/63136"),
        ("netease_cc", "https://cc.163.com/249133/"),
        ("longzhu", "https://www.longzhu.com/live/3552"),
        ("soop", "https://play.sooplive.co.kr/affifaonline"),
        ("pandatv", "https://www.pandalive.co.kr/live/play/heaveninc"),
        ("inke", "https://mlive.inke.cn/app/hot/live?uid=727594872"),
        ("huajiao", "https://www.huajiao.com/l/219823730"),
        ("v6cn", "https://v.6.cn/670374"),
        ("jiuxiu", "https://www.9xiu.com/598598"),
    ]
    for expected, url in live_cases:
        assert reg.resolve(url, "live", platform_hint=expected).code == expected
        assert reg.resolve(url, "live").code == expected

    # Avatar URL SSRF sanitization on both ParseResult and LiveStreamInfo
    pr = ParseResult(
        platform_code="weibo",
        media_kind="video",
        engine="weibo-native",
        source_url="https://weibo.com/1/abc",
        author_avatar="http://127.0.0.1/internal.png",
    )
    assert parser_main._sanitize_parse_result(pr).author_avatar is None

    li = LiveStreamInfo(
        platform_code="douyu",
        room_url="https://www.douyu.com/63136",
        is_live=True,
        avatar_url="http://169.254.169.254/latest/meta-data/",
        stream_url="https://8.8.8.8/live.flv",
    )
    assert parser_main._sanitize_live_info(li).avatar_url is None


def test_pipixia_short_link_render_data_and_retry(monkeypatch):
    import json
    from urllib.parse import quote
    from adapters.platforms.video.pipixia import adapter as ppx_mod
    from app.impersonate import ImpersonateResponse

    full_payload = {
        "ppxItemDetail": {
            "item": {
                "item_id_str": "7625069669975595310",
                "content": "皮皮虾测试视频",
                "author": {
                    "id_str": "52695479016",
                    "name": "测试作者",
                    "avatar": {"url_list": [{"url": "https://p3-ppx.byteimg.com/avatar.jpg"}]},
                },
                "video": {
                    "duration": 13.4,
                    "video_width": 720,
                    "video_height": 1280,
                    "cover_image": {"url_list": [{"url": "https://p3-ppx.byteimg.com/cover.jpg"}]},
                    "video_high": {"url_list": [{"url": "https://v3-ppx.byteimg.com/video.mp4"}]},
                },
            }
        }
    }
    degraded_html = f'<html><script id="RENDER_DATA" type="application/json">{quote(json.dumps({"sessionConfig": {}}))}</script></html>'
    full_html = f'<html><script id="RENDER_DATA" type="application/json">{quote(json.dumps(full_payload))}</script></html>'

    calls = []

    def fake_impersonate(method, url, **kwargs):
        assert "allow_redirects" not in kwargs
        calls.append(url)
        if len(calls) == 1:
            return ImpersonateResponse(
                200,
                degraded_html,
                "https://h5.pipix.com/ppx/item/7625069669975595310?app_id=1319",
            )
        return ImpersonateResponse(200, full_html, url)

    monkeypatch.setattr(ppx_mod, "impersonate_request", fake_impersonate)
    monkeypatch.setattr(ppx_mod, "validate_external_url", lambda u, **kw: u)
    monkeypatch.setattr(ppx_mod, "_fetch_clean_url_from_api", lambda u: None)

    res = ppx_mod._parse_pipixia_native("https://h5.pipix.com/s/uFzU8PXd9ms/")
    assert res is not None
    assert res.platform_code == "pipixia"
    assert res.media_kind == "video"
    assert res.title == "皮皮虾测试视频"
    assert res.author == "测试作者"
    assert res.resolution == "720x1280"
    assert (res.raw_summary or {}).get("play_url") == "https://v3-ppx.byteimg.com/video.mp4"
    assert calls == [
        "https://h5.pipix.com/s/uFzU8PXd9ms/",
        "https://h5.pipix.com/ppx/item/7625069669975595310",
    ]


def test_pipixia_clean_resolver_parses_api_response(monkeypatch):
    """The resolver parses code=200 + data.url and validates the URL.

    PIPIXIA_CLEAN_API now defaults to empty (privacy: no user URLs leave
    the instance), so the test opts in explicitly via a stub config.
    """
    import json
    from types import SimpleNamespace
    from adapters.platforms.video.pipixia import adapter as ppx_mod
    from app.impersonate import ImpersonateResponse

    clean = "https://v26-cdn-tos.ppxvod.com/x/video/tos/cn/tos-cn-ve-0076/CLEAN.mp4"
    calls = []

    def fake_impersonate(method, url, **kwargs):
        calls.append(url)
        return ImpersonateResponse(200, json.dumps({"code": 200, "data": {"url": clean}}), url)

    monkeypatch.setattr(ppx_mod, "impersonate_request", fake_impersonate)
    monkeypatch.setattr(ppx_mod, "validate_external_url", lambda u, **kw: u)
    # Enable the resolver for this test only (default is empty/disabled).
    monkeypatch.setattr(ppx_mod, "config", SimpleNamespace(
        pipixia_clean_api="https://resolver.example/api",
        pipixia_clean_api_timeout=12,
        allow_private_urls=False,
    ))
    # The configured resolver endpoint is used; url must be percent-encoded.
    assert ppx_mod._fetch_clean_url_from_api("https://h5.pipix.com/s/abc/") == clean
    assert "url=https%3A%2F%2Fh5.pipix.com%2Fs%2Fabc%2F" in calls[0]
    assert calls[0].startswith("https://resolver.example/api?")

    # failure -> None, never raises
    monkeypatch.setattr(ppx_mod, "impersonate_request", lambda *a, **k: ImpersonateResponse(500, "err", "x"))
    assert ppx_mod._fetch_clean_url_from_api("https://h5.pipix.com/s/abc/") is None

    # Empty endpoint (the new default) disables the resolver entirely:
    # no HTTP call is made at all.
    calls.clear()
    monkeypatch.setattr(ppx_mod, "config", SimpleNamespace(
        pipixia_clean_api="",
        pipixia_clean_api_timeout=12,
        allow_private_urls=False,
    ))
    assert ppx_mod._fetch_clean_url_from_api("https://h5.pipix.com/s/abc/") is None
    assert calls == []


def test_pipixia_clean_resolver_source(monkeypatch):
    """Pipixia native endpoints only serve a watermarked stream (corner overlay
    + branded tail); the configurable clean resolver must be preferred.
    """
    import json
    from adapters.platforms.video.pipixia import adapter as ppx_mod
    from app.impersonate import ImpersonateResponse

    clean = "https://v26-cdn-tos.ppxvod.com/x/video/tos/cn/tos-cn-ve-0076/CLEAN.mp4"
    monkeypatch.setattr(ppx_mod, "_fetch_clean_url_from_api", lambda u: clean)
    item = {
        "item_id_str": "1", "content": "t",
        "video": {"video_download": {"url_list": [{"url": "https://v6-cdn-tos.ppxvod.com/x/video/tos/hxsy/tos-hxsy-ve-0076/WM.mp4"}]}},
    }
    res = ppx_mod._build_from_item("u", item, "1", clean)
    assert (res.raw_summary or {}).get("play_url") == clean
    assert not (res.raw_summary or {}).get("watermarked_only")
    assert res.formats[0].format_note == "无水印原画"


def test_pipixia_retries_degraded_shell_pages():
    """The SSR edge intermittently serves a shell whose bootstrap JS still
    contains the literal 'ppxItemDetail'. Retrying must continue until a real
    item is extracted, not stop on that string being present.
    """
    import json
    from urllib.parse import quote
    from adapters.platforms.video.pipixia import adapter as ppx_mod
    from app.impersonate import ImpersonateResponse

    payload = {"ppxItemDetail": {"item": {
        "item_id_str": "7625069669975595310", "content": "ok",
        "video": {"video_download": {"url_list": [{"url": "https://v3-ppx.byteimg.com/v.mp4"}]}},
    }}}
    shell = f'<html><script id="RENDER_DATA" type="application/json">{quote(json.dumps({"ppxItemDetail": {}}))}</script></html>'
    full = f'<html><script id="RENDER_DATA" type="application/json">{quote(json.dumps(payload))}</script></html>'
    calls = []

    def fake(method, url, **kwargs):
        calls.append(url)
        return ImpersonateResponse(200, full if len(calls) >= 4 else shell, url)

    orig = ppx_mod.impersonate_request
    orig_val = ppx_mod.validate_external_url
    orig_clean = ppx_mod._fetch_clean_url_from_api
    ppx_mod.impersonate_request = fake
    ppx_mod.validate_external_url = lambda u, **kw: u
    ppx_mod._fetch_clean_url_from_api = lambda u: None
    try:
        res = ppx_mod._parse_pipixia_native("https://h5.pipix.com/ppx/item/7625069669975595310")
    finally:
        ppx_mod.impersonate_request = orig
        ppx_mod.validate_external_url = orig_val
        ppx_mod._fetch_clean_url_from_api = orig_clean
    assert res is not None and res.title == "ok"
    assert len(calls) >= 4, f"should retry past degraded shells, got {len(calls)} calls"


def test_pipixia_prefers_clean_video_and_labels_watermarked_streams():
    """Pipixia must return the no-watermark master when available and never
    label a watermarked hxsy stream as '无水印原画'.
    """
    from adapters.platforms.video.pipixia import adapter as ppx_mod

    clean = "https://v6-cdn-tos.ppxvod.com/x/video/tos/cn/tos-cn-ve-0076/clean.mp4"
    watermarked = "https://v6-cdn-tos.ppxvod.com/x/video/tos/hxsy/tos-hxsy-ve-0076/wm.mp4"

    # origin_video_download present -> clean master wins over watermarked
    item = {
        "item_id_str": "1",
        "content": "t",
        "author": {"id": 9, "name": "a"},
        "origin_video_download": {"url_list": [{"url": clean}]},
        "video": {"video_download": {"url_list": [{"url": watermarked}]}},
    }
    res = ppx_mod._build_from_item("u", item, "1")
    assert (res.raw_summary or {}).get("play_url") == clean
    assert not (res.raw_summary or {}).get("watermarked_only")
    assert res.formats[0].format_note == "无水印原画"

    # only watermarked stream -> must be labelled, never passed off as clean
    item2 = {"item_id_str": "2", "content": "t2", "video": {"video_download": {"url_list": [{"url": watermarked}]}}}
    res2 = ppx_mod._build_from_item("u", item2, "2")
    assert (res2.raw_summary or {}).get("play_url") == watermarked
    assert (res2.raw_summary or {}).get("watermarked_only") is True
    assert "水印" in res2.formats[0].format_note

    # clean re-upload by the same author in APP comments wins over watermark
    item3 = {
        "item_id_str": "3",
        "content": "t3",
        "author": {"id": 9},
        "comments": [{"item": {"author": {"id": 9}, "video": {"video_high": {"url_list": [{"url": clean}]}}}}],
        "video": {"video_download": {"url_list": [{"url": watermarked}]}},
    }
    res3 = ppx_mod._build_from_item("u", item3, "3")
    assert (res3.raw_summary or {}).get("play_url") == clean
    assert not (res3.raw_summary or {}).get("watermarked_only")
    # a different author's comment must be ignored
    item4 = {
        "item_id_str": "4", "content": "t4", "author": {"id": 9},
        "comments": [{"item": {"author": {"id": 99}, "video": {"video_high": {"url_list": [{"url": clean}]}}}}],
        "video": {"video_download": {"url_list": [{"url": watermarked}]}},
    }
    res4 = ppx_mod._build_from_item("u", item4, "4")
    assert (res4.raw_summary or {}).get("play_url") == watermarked
    assert (res4.raw_summary or {}).get("watermarked_only") is True


def test_pipixia_title_fallback_when_content_empty():
    """Many Pipixia videos have an empty ``content``; the share title must be
    used instead of a generic ``皮皮虾 <id>`` placeholder.
    """
    from adapters.platforms.video.pipixia import adapter as ppx_mod

    vid = {"video_download": {"url_list": [{"url": "https://v3-ppx.byteimg.com/v.mp4"}]}}
    it = {"item_id_str": "7625069669975595310", "content": "", "video": vid}
    it["share"] = {"title": "神Yuia的这个内容太有意思了，分享给你，快点开看看！"}
    res = ppx_mod._build_from_item("u", it, "7625069669975595310")
    assert res.title == "神Yuia的这个内容太有意思了，分享给你，快点开看看！"

    # real content still takes priority over share title
    it2 = {"item_id_str": "2", "content": "真实标题", "share": {"title": "分享标题"}, "video": vid}
    assert ppx_mod._build_from_item("u", it2, "2").title == "真实标题"

    # no title anywhere -> stable placeholder
    it3 = {"item_id_str": "3", "content": "", "video": vid}
    assert ppx_mod._build_from_item("u", it3, "3").title == "皮皮虾 3"


def test_v020_recording_finalize_keeps_segments_on_failure(tmp_path: Path, monkeypatch):
    mw_main = _load_media_worker_main(monkeypatch)
    try:
        reported = []
        monkeypatch.setattr(mw_main, "_update_recording", lambda sid, payload: reported.append(payload))
        monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path)
        tmp_root = tmp_path / "tmp"
        tmp_root.mkdir()

        # All-zero segments: explicit failure, segments kept.
        zero_dir = tmp_root / "zero"
        zero_dir.mkdir()
        (zero_dir / "part_000_0000.ts").write_bytes(b"")
        mw_main._finalize_recording({"session_id": "44444444-4444-4444-4444-444444444444", "user_id": "u1", "temp_dir": str(zero_dir)})
        assert reported[-1]["status"] == "failed"
        assert "zero bytes" in reported[-1]["error_message"]
        assert (zero_dir / "part_000_0000.ts").exists()

        # Insufficient disk space for merge: explicit failure, segments kept.
        seg_dir = tmp_root / "seg"
        seg_dir.mkdir()
        (seg_dir / "part_000_0000.ts").write_bytes(b"x" * 1024)
        monkeypatch.setattr(mw_main.shutil, "disk_usage", lambda p: type("U", (), {"free": 1024})())
        mw_main._finalize_recording({"session_id": "55555555-5555-5555-5555-555555555555", "user_id": "u1", "temp_dir": str(seg_dir)})
        assert reported[-1]["status"] == "failed"
        assert "insufficient disk space" in reported[-1]["error_message"]
        assert (seg_dir / "part_000_0000.ts").exists()
    finally:
        mw_main._http_client.close()


def test_v020_recording_finalize_success_registers_and_cleans(tmp_path: Path, monkeypatch):
    mw_main = _load_media_worker_main(monkeypatch)
    try:
        reported = []
        registered = []
        monkeypatch.setattr(mw_main, "_update_recording", lambda sid, payload: reported.append(payload))
        monkeypatch.setattr(mw_main, "_register_media", lambda payload: registered.append(payload) or "66666666-6666-6666-6666-666666666666")
        monkeypatch.setattr(mw_main, "_get_recording_meta", lambda sid: {"streamer_name": "tester", "stream_title": ""})
        monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path)
        tmp_root = tmp_path / "tmp"
        tmp_root.mkdir()
        seg_dir = tmp_root / "ok"
        seg_dir.mkdir()
        seg = seg_dir / "part_000_0000.ts"
        subprocess.run(
            ["ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
             "-f", "lavfi", "-i", "testsrc=duration=2:size=320x240:rate=10",
             "-f", "lavfi", "-i", "sine=duration=2",
             "-c:v", "libx264", "-c:a", "aac", "-shortest", str(seg)],
            check=True,
        )
        mw_main._finalize_recording({"session_id": "77777777-7777-7777-7777-777777777777", "user_id": "u1", "temp_dir": str(seg_dir), "platform_code": "twitch"})
        assert reported[-1]["status"] == "completed"
        assert reported[-1]["file_size_bytes"] > 0
        assert reported[-1]["final_media_file_id"] == "66666666-6666-6666-6666-666666666666"
        assert registered and registered[0]["file_size_bytes"] > 0
        out = tmp_path / registered[0]["storage_path"]
        assert out.exists() and out.stat().st_size > 0
        assert not seg_dir.exists()
    finally:
        mw_main._http_client.close()


def test_v020_kuaishou_room_missing_vs_offline() -> None:
    """errorType 22 with an empty author block means the /u/<id> page does not
    exist (numeric UID / wrong ID), while a real offline streamer keeps a
    populated author block — the latter must stay a clean "offline"."""
    from adapters.platforms.live.kuaishou.adapter import _ks_room_missing

    missing_22 = {"type": 22, "title": "错误代码22", "content": "浏览其他内容", "url": "/"}
    # Nonexistent page: errorType 22 + empty author (the 455810139 case).
    assert _ks_room_missing({"isLiving": False, "errorType": missing_22, "author": {}}) is True
    assert _ks_room_missing({"isLiving": False, "errorType": missing_22, "author": {"name": "  ", "id": ""}}) is True
    assert _ks_room_missing({"isLiving": False, "errorType": missing_22}) is True
    # Real offline streamer: populated author block => offline, not missing.
    assert _ks_room_missing({"isLiving": False, "errorType": None, "author": {"name": "糖宝儿", "id": "CB20210413"}}) is False
    assert _ks_room_missing({"isLiving": False, "errorType": missing_22, "author": {"name": "糖宝儿", "id": "CB20210413"}}) is False
    # WAF rate-limit state is handled elsewhere, never as "room missing".
    assert _ks_room_missing({"isLiving": False, "errorType": {"type": 2, "title": "请求过快，请稍后重试"}, "author": {}}) is False
    # Never classify a living room as missing, even with odd error metadata.
    assert _ks_room_missing({"isLiving": True, "errorType": missing_22, "author": {}}) is False
    # Malformed input must not raise.
    assert _ks_room_missing(None) is False
    assert _ks_room_missing("n/a") is False
    assert _ks_room_missing({"isLiving": False, "errorType": "22", "author": {}}) is False


def test_v020_kuaishou_round_robin_anon_cooldown_and_captcha(tmp_path, monkeypatch):
    """Round-robin distributes requests across all authenticated cookies,
    benches captcha'd cookies on later checks, and enforces anon cooldown so
    full-pool rate limit stops firing upstream requests (and avoids false
    '重新导出' cookie-expired alerts)."""
    from adapters.platforms.live.kuaishou import adapter as ks_mod

    class _FakeResp:
        def __init__(self, text: str, status_code: int = 200):
            self.text = text
            self.status_code = status_code
            self.url = "https://live.kuaishou.com/u/room"

    LIVE_HTML = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":true,"author":{"name":"主播"},'
        '"liveStream":{"caption":"直播","playUrls":{"h264":{"adaptationSet":'
        '{"representation":[{"bitrate":2000,"name":"超清","url":"https://pull.example.com/a.flv"}]}}}}}]}};</script>'
    )
    RL_HTML = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":false,"errorType":{"type":2,"title":"请求过快，请稍后重试"}}]}};</script>'
    )
    CAPTCHA_HTML = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":false,"errorType":{"type":400002,"title":"请完成滑块验证"}}]}};</script>'
    )

    c_files = []
    for tag in ("c1", "c2", "c3"):
        p = tmp_path / f"{tag}.txt"
        p.write_text(f"live.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.live.bfb1s\t{tag}\n")
        c_files.append(str(p))

    monkeypatch.setattr(ks_mod, "validate_external_url", lambda u, allow_private=False: u)
    monkeypatch.setattr(ks_mod, "_KS_MIN_INTERVAL_SECONDS", 0.0)
    ks_mod._KS_STATE_CACHE.clear()
    ks_mod._KS_PRINCIPAL_CACHE.clear()
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    ks_mod._KS_COOKIE_CAPTCHA_UNTIL.clear()
    ks_mod._KS_ANON_BLOCKED_UNTIL = 0.0
    ks_mod._KS_RR_CURSOR = 0

    used_tokens = []
    monkeypatch.setattr(
        ks_mod,
        "impersonate_request",
        lambda method, url, **kw: (used_tokens.append((kw.get("cookies") or {}).get("kuaishou.live.bfb1s")), _FakeResp(LIVE_HTML))[1],
    )
    adapter = ks_mod.KuaishouLiveAdapter(YtDlpEngine(), GalleryDlEngine())
    for idx in range(3):
        info = adapter.check_live(f"https://live.kuaishou.com/u/room{idx}", cookie_files=c_files)
        assert info.is_live is True
    assert used_tokens == ["c1", "c2", "c3"]

    # Captcha on c1 benches c1 so the next check skips it completely.
    ks_mod._KS_STATE_CACHE.clear()
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    ks_mod._KS_COOKIE_CAPTCHA_UNTIL.clear()
    ks_mod._KS_ANON_BLOCKED_UNTIL = 0.0
    ks_mod._KS_RR_CURSOR = 0
    cap_calls = []

    def _cap_mock(method, url, **kw):
        tok = (kw.get("cookies") or {}).get("kuaishou.live.bfb1s")
        cap_calls.append(tok)
        return _FakeResp(CAPTCHA_HTML if tok == "c1" else LIVE_HTML)

    monkeypatch.setattr(ks_mod, "impersonate_request", _cap_mock)
    assert adapter.check_live("https://live.kuaishou.com/u/r_cap1", cookie_files=c_files[:2]).is_live is True
    assert cap_calls == ["c1", "c2"]
    assert adapter.check_live("https://live.kuaishou.com/u/r_cap2", cookie_files=c_files[:2]).is_live is True
    assert cap_calls == ["c1", "c2", "c2"]

    # Full-pool rate limit benches all cookies + anon; subsequent call makes 0 HTTP requests.
    ks_mod._KS_STATE_CACHE.clear()
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    ks_mod._KS_COOKIE_CAPTCHA_UNTIL.clear()
    ks_mod._KS_ANON_BLOCKED_UNTIL = 0.0
    ks_mod._KS_RR_CURSOR = 0
    rl_calls = []
    monkeypatch.setattr(
        ks_mod,
        "impersonate_request",
        lambda method, url, **kw: (rl_calls.append((kw.get("cookies") or {}).get("kuaishou.live.bfb1s") or "anon"), _FakeResp(RL_HTML))[1],
    )
    res1 = adapter.check_live("https://live.kuaishou.com/u/r_rl1", cookie_files=c_files[:2])
    assert res1.is_live is False
    assert res1.error and "冷却" in res1.error
    assert "重新导出" not in res1.error
    assert len(rl_calls) == 3

    res2 = adapter.check_live("https://live.kuaishou.com/u/r_rl2", cookie_files=c_files[:2])
    assert res2.is_live is False
    assert res2.error and "冷却" in res2.error
    assert len(rl_calls) == 3


def test_v020_xiaohongshu_short_link_and_cookie_pool(tmp_path, monkeypatch):
    """Regression suite for parser, recorder, and media-worker fixes synced in v0.2.0."""
    import json
    import time
    from adapters.platforms.video.xiaohongshu import adapter as xhs_mod
    from app import cookie_checker
    from app.impersonate import ImpersonateResponse, impersonate_request
    from app.security import deadline_scope

    # 1. Xiaohongshu xhslink.com short link resolves cleanly without invalid allow_redirects/headers access
    xhs_calls = []
    note_html = (
        '<script>window.__INITIAL_STATE__={"note":{"noteDetailMap":{"65a1b2c3d4e5f6a7b8c9d0e1":{"note":{'
        '"noteId":"65a1b2c3d4e5f6a7b8c9d0e1","title":"测试笔记","type":"normal",'
        '"user":{"nickname":"小红薯","userId":"u123"},'
        '"imageList":[{"urlDefault":"https://sns-webpic-qc.xhscdn.com/pic1.jpg"}]}}}}}</script>'
    )

    def _fake_xhs_imp(method, url, **kw):
        assert "allow_redirects" not in kw
        xhs_calls.append((url, kw.get("cookie_entries")))
        if "xhslink.com" in url:
            assert kw.get("cookie_entries") is None
            return ImpersonateResponse(200, note_html, "https://www.xiaohongshu.com/explore/65a1b2c3d4e5f6a7b8c9d0e1")
        return ImpersonateResponse(200, note_html, url)

    monkeypatch.setattr(xhs_mod, "impersonate_request", _fake_xhs_imp)
    monkeypatch.setattr(xhs_mod, "validate_external_url", lambda u, allow_private=False: u)
    xhs_res = xhs_mod._parse_xiaohongshu_native("http://xhslink.com/a/test123")
    assert xhs_res is not None
    assert xhs_res.platform_code == "xiaohongshu"
    assert xhs_res.title == "测试笔记"
    assert len(xhs_res.items) == 1
    assert len(xhs_calls) == 1

    # 5. impersonate_request respects expired deadline_scope immediately.
    # deadline_scope enforces a 0.1s floor, so sleep past 0.1s to expire it.
    with deadline_scope(0.1):
        time.sleep(0.12)
        with pytest.raises(TimeoutError):
            impersonate_request("GET", "https://example.com/")

    # 6. Multi-cookie health_by_code validates every cookie in the pool.
    reg = PlatformRegistry()
    monkeypatch.setattr(reg.ytdlp, "binary_path", lambda: "/usr/bin/yt-dlp")
    monkeypatch.setattr(reg.gallerydl, "binary_path", lambda: "/usr/bin/gallery-dl")
    monkeypatch.setattr(
        "app.registry.validate_platform_cookie",
        lambda code, cf: (
            {"valid": True, "cookie_status": "valid", "account": "acc1"}
            if "ok" in str(cf)
            else {"valid": False, "cookie_status": "expired", "error": "expired"}
        ),
    )
    h = reg.health_by_code(
        "kuaishou",
        cookie_file="/tmp/ok.txt",
        labeled_cookie_files=[("大号", "/tmp/ok.txt"), ("小号", "/tmp/bad.txt")],
    )
    assert h["healthy"] is True
    assert h["cookie_status"] == "partial"
    assert "小号" in str(h["message"])

    # 7. media-worker _update_recording retries transient errors.
    mw = _load_media_worker_main(monkeypatch)
    attempts = {"n": 0}

    class _FakeResp200:
        status_code = 200

        def raise_for_status(self):
            return None

    def _flaky_patch(*args, **kwargs):
        attempts["n"] += 1
        if attempts["n"] < 2:
            raise RuntimeError("temporary api timeout")
        return _FakeResp200()

    monkeypatch.setattr(mw._http_client, "patch", _flaky_patch)
    monkeypatch.setattr(mw.time, "sleep", lambda _s: None)
    assert mw._update_recording("00000000-0000-0000-0000-000000000001", {"status": "completed"}, retries=3) is True
    assert attempts["n"] == 2


def test_kuaishou_cookie_check_live_timeout_retry_and_no_false_expired(tmp_path, monkeypatch):
    """Transient live.kuaishou.com timeout must retry once, and persistent live
    timeout / 5xx must report check_error instead of falsely reporting expired
    when www.kuaishou.com answers 200 with no login."""
    import httpx
    from app import cookie_checker

    class _FakeResp:
        def __init__(self, status_code: int, payload=None, text: str = ""):
            self.status_code = status_code
            self._payload = payload
            self.text = text
            self.headers = {"content-type": "application/json" if payload is not None else "text/html"}

        def json(self):
            return self._payload

    for _k in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"):
        monkeypatch.delenv(_k, raising=False)
    monkeypatch.setattr(
        cookie_checker.socket,
        "getaddrinfo",
        lambda host, port, family=0, type=0: [(2, 1, 6, "", ("8.8.8.8", port))],
    )

    ks_live_cookie = tmp_path / "ks_live.txt"
    ks_live_cookie.write_text(
        "# Netscape HTTP Cookie File\n"
        "#HttpOnly_live.kuaishou.com\tFALSE\t/\tTRUE\t0\tkuaishou.live.web_st\tlive_st_val\n"
        ".kuaishou.com\tTRUE\t/\tFALSE\t0\tuserId\t987654321\n"
    )
    LIVE_OK_HTML = (
        '<script>window.__INITIAL_STATE__={"user":{"name":"","userInfoQuery":'
        '{"ownerInfo":{"id":"u1","name":"大风车Yuia"}}}};</script>'
    )

    # Case 1: first GET to live.kuaishou.com times out, retry succeeds.
    get_calls = {"n": 0}

    class _FlakyLiveClient:
        def __init__(self, *args, **kwargs):
            pass

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def build_request(self, method, url, **kwargs):
            return (method, url, kwargs)

        def send(self, req):
            return _FakeResp(200, {"data": {"visionOwnerInfo": None}})

        def get(self, url, **kwargs):
            get_calls["n"] += 1
            if get_calls["n"] == 1:
                raise httpx.ConnectTimeout("transient connect stall")
            return _FakeResp(200, text=LIVE_OK_HTML)

    monkeypatch.setattr(httpx, "Client", _FlakyLiveClient)
    res_retry = cookie_checker.validate_platform_cookie("kuaishou", str(ks_live_cookie))
    assert res_retry["valid"] is True
    assert res_retry["cookie_status"] == "valid"
    assert res_retry["account"] == "大风车Yuia"
    assert get_calls["n"] == 2

    # Case 2: live.kuaishou.com times out persistently while www returns 200 (not logged in)
    # -> must report check_error, never falsely report expired.
    class _AlwaysTimeoutLiveClient(_FlakyLiveClient):
        def get(self, url, **kwargs):
            raise httpx.ConnectTimeout("live.kuaishou.com unreachable")

    monkeypatch.setattr(httpx, "Client", _AlwaysTimeoutLiveClient)
    res_timeout = cookie_checker.validate_platform_cookie("kuaishou", str(ks_live_cookie))
    assert res_timeout["valid"] is False
    assert res_timeout["cookie_status"] == "check_error"

    # Case 3: live.kuaishou.com returns HTTP 503 while www returns 200 (not logged in)
    # -> must report check_error, not expired.
    class _Live503Client(_FlakyLiveClient):
        def get(self, url, **kwargs):
            return _FakeResp(503, text="Service Unavailable")

    monkeypatch.setattr(httpx, "Client", _Live503Client)
    res_503 = cookie_checker.validate_platform_cookie("kuaishou", str(ks_live_cookie))
    assert res_503["valid"] is False
    assert res_503["cookie_status"] == "check_error"

    # Case 4: live.kuaishou.com times out, but www.kuaishou.com confirms valid login -> still valid.
    class _TimeoutLiveValidWwwClient(_AlwaysTimeoutLiveClient):
        def send(self, req):
            return _FakeResp(200, {"data": {"visionOwnerInfo": {"id": "3xabc", "name": "主站用户"}}})

    monkeypatch.setattr(httpx, "Client", _TimeoutLiveValidWwwClient)
    res_www_ok = cookie_checker.validate_platform_cookie("kuaishou", str(ks_live_cookie))
    assert res_www_ok["valid"] is True
    assert res_www_ok["cookie_status"] == "valid"
    assert res_www_ok["account"] == "主站用户"


def test_kuaishou_captcha_cooldown_duration_and_logging(tmp_path, monkeypatch, caplog):
    """Slider captcha (400002) benches the affected cookie for a sustained cooldown
    (>= 600s, not 60s) without blocking a freshly imported cookie, and logs a
    redacted warning without exposing raw cookie values."""
    import logging
    import time
    from adapters.platforms.live.kuaishou import adapter as ks_mod

    class _FakeResp:
        def __init__(self, text: str, status_code: int = 200):
            self.text = text
            self.status_code = status_code
            self.url = "https://live.kuaishou.com/u/room"

    CAPTCHA_HTML = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":false,"errorType":{"type":400002,"title":"请完成滑块验证"}}]}};</script>'
    )
    LIVE_HTML = (
        '<script>window.__INITIAL_STATE__={"liveroom":{"playList":['
        '{"isLiving":true,"author":{"name":"主播"},'
        '"liveStream":{"caption":"直播","playUrls":{"h264":{"adaptationSet":'
        '{"representation":[{"bitrate":2000,"name":"超清","url":"https://pull.example.com/a.flv"}]}}}}}]}};</script>'
    )

    secret_val = "super_secret_kuaishou_token_xyz"
    old_cookie = tmp_path / "old.txt"
    old_cookie.write_text(f"live.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.live.bfb1s\t{secret_val}\n")
    new_cookie = tmp_path / "new.txt"
    new_cookie.write_text("live.kuaishou.com\tFALSE\t/\tFALSE\t0\tkuaishou.live.bfb1s\tfresh_token_abc\n")

    monkeypatch.setattr(ks_mod, "validate_external_url", lambda u, allow_private=False: u)
    monkeypatch.setattr(ks_mod, "_KS_MIN_INTERVAL_SECONDS", 0.0)
    ks_mod._KS_STATE_CACHE.clear()
    ks_mod._KS_PRINCIPAL_CACHE.clear()
    ks_mod._KS_COOLDOWN_BY_COOKIE.clear()
    ks_mod._KS_COOKIE_CAPTCHA_UNTIL.clear()
    ks_mod._KS_ANON_BLOCKED_UNTIL = 0.0
    ks_mod._KS_RR_CURSOR = 0

    def _mock_req(method, url, **kw):
        tok = (kw.get("cookies") or {}).get("kuaishou.live.bfb1s")
        if tok == "fresh_token_abc":
            return _FakeResp(LIVE_HTML)
        return _FakeResp(CAPTCHA_HTML)

    monkeypatch.setattr(ks_mod, "impersonate_request", _mock_req)
    adapter = ks_mod.KuaishouLiveAdapter(YtDlpEngine(), GalleryDlEngine())

    before = time.monotonic()
    with caplog.at_level(logging.WARNING, logger=ks_mod.logger.name):
        res_cap = adapter.check_live("https://live.kuaishou.com/u/room_cap", cookie_files=[str(old_cookie)])
    assert res_cap.is_live is False
    assert res_cap.error and "滑块" in res_cap.error

    # Affected cookie must be benched for >= 600s (not 60s).
    auth_sigs = [sig for sig in ks_mod._KS_COOKIE_CAPTCHA_UNTIL if sig != "anon"]
    assert len(auth_sigs) == 1
    remaining = ks_mod._KS_COOKIE_CAPTCHA_UNTIL[auth_sigs[0]] - before
    assert remaining >= 600.0

    # Warning was logged with cookie signature prefix and never leaks raw token.
    warn_text = "\n".join(rec.getMessage() for rec in caplog.records)
    assert auth_sigs[0][:8] in warn_text
    assert secret_val not in warn_text

    # Freshly imported cookie works immediately despite old cookie being benched.
    res_new = adapter.check_live("https://live.kuaishou.com/u/room_cap", cookie_files=[str(new_cookie)])
    assert res_new.is_live is True


def test_recording_snapshot_scoring_prefers_bright_sharp_over_dark_flat():
    dark_flat = ffmpeg_ops._score_snapshot_candidate(
        size_bytes=5_000,
        width=1280,
        height=720,
        stats={"YAVG": 12.0, "YMIN": 5.0, "YMAX": 20.0, "SATAVG": 2.0},
    )
    bright_sharp = ffmpeg_ops._score_snapshot_candidate(
        size_bytes=220_000,
        width=1280,
        height=720,
        stats={"YAVG": 145.0, "YMIN": 16.0, "YMAX": 240.0, "SATAVG": 30.0},
    )
    assert bright_sharp > dark_flat


def test_extract_recording_snapshots_and_finalize_registers_six_images(tmp_path: Path, monkeypatch):
    # Generate a 10-second synthetic recording with moving testsrc2 pattern so
    # each sampled timestamp has a distinct visual frame.
    seg = tmp_path / "tmp" / "rec_44444444-4444-4444-4444-444444444444" / "part_000_0000.ts"
    seg.parent.mkdir(parents=True)
    rc = subprocess.run(
        [
            "ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=10:duration=10",
            "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "10",
            "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-f", "mpegts", str(seg),
        ],
        capture_output=True,
        check=False,
    ).returncode
    assert rc == 0

    mw_main = _load_media_worker_main(monkeypatch)
    try:
        registered = []
        updated = []
        monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path)
        monkeypatch.setattr(
            mw_main,
            "_get_recording_meta",
            lambda sid: {
                "streamer_name": "测试主播",
                "stream_title": "今晚直播",
                "room_url": "https://live.kuaishou.com/u/test_streamer",
                "room_id": "test_streamer",
                "avatar_url": "https://cdn.example.com/avatar.jpg",
                "snapshot_count": 6,
            },
        )
        monkeypatch.setattr(
            mw_main,
            "_register_media",
            lambda payload: registered.append(payload) or f"mid-{len(registered)}",
        )
        monkeypatch.setattr(mw_main, "_update_recording", lambda sid, payload, retries=4: updated.append((sid, payload)) or True)

        mw_main._finalize_recording(
            {
                "session_id": "44444444-4444-4444-4444-444444444444",
                "user_id": "u-test",
                "platform_code": "kuaishou",
                "temp_dir": str(seg.parent),
                "output_format": "mp4",
                "final_status": "completed",
            }
        )

        rec_entries = [r for r in registered if r["media_type"] == "recording"]
        snap_entries = [r for r in registered if r["media_type"] == "image"]
        assert len(rec_entries) == 1
        assert len(snap_entries) == 6
        assert rec_entries[0].get("cover_path", "").startswith("covers/")
        assert (tmp_path / rec_entries[0]["cover_path"]).is_file()

        for idx, snap in enumerate(snap_entries, start=1):
            assert snap["source_type"] == "recording_snapshot"
            assert snap["storage_path"].startswith("images/")
            assert (tmp_path / snap["storage_path"]).is_file()
            assert snap.get("cover_path", "").startswith("covers/")
            assert (tmp_path / snap["cover_path"]).is_file()
            meta = snap["metadata"]
            assert meta["author"] == "测试主播"
            assert meta["author_url"] == "https://live.kuaishou.com/u/test_streamer"
            assert meta["author_id"] == "test_streamer"
            assert meta["author_avatar"] == "https://cdn.example.com/avatar.jpg"
            assert meta["snapshot_index"] == idx
            assert meta["snapshot_total"] == 6

        assert updated and updated[-1][1]["status"] == "completed"
        assert updated[-1][1]["integrity_verified"] is True
    finally:
        mw_main._http_client.close()


def test_select_diverse_snapshots_deduplicates_visually_similar_frames():
    fp_pose_a1 = (0xAAAAAAAAAAAAAAAA, bytes([120] * 72))
    fp_pose_a2 = (0xAAAAAAAAAAAAAAAB, bytes([122] * 72))  # Hamming=1, MAD=2 -> visually similar to A1
    fp_pose_b = (0x5555555555555555, bytes([40] * 72))    # Very different
    fp_pose_c = (0xF0F0F0F00F0F0F0F, bytes([210] * 72))   # Very different

    candidates = [
        {"path": Path("a1.jpg"), "score": 95.0, "timestamp_seconds": 10.0, "fingerprint": fp_pose_a1},
        {"path": Path("a2.jpg"), "score": 94.0, "timestamp_seconds": 12.0, "fingerprint": fp_pose_a2},
        {"path": Path("b.jpg"), "score": 85.0, "timestamp_seconds": 30.0, "fingerprint": fp_pose_b},
        {"path": Path("c.jpg"), "score": 80.0, "timestamp_seconds": 50.0, "fingerprint": fp_pose_c},
    ]
    selected = ffmpeg_ops._select_diverse_snapshots(candidates, target_count=3)
    picked = {c["path"].name for c in selected}
    # Must skip near-duplicate a2 in favor of visually distinct b and c.
    assert picked == {"a1.jpg", "b.jpg", "c.jpg"}

    # When requesting more frames than distinct poses, farthest-point backfill still fills the quota.
    selected_all = ffmpeg_ops._select_diverse_snapshots(candidates, target_count=4)
    assert len(selected_all) == 4


def test_ai_snapshot_picker_parsing_and_contact_sheet(tmp_path: Path):
    ai_spec = importlib.util.spec_from_file_location("ai_picker", ROOT / "services" / "media-worker" / "app" / "ai_picker.py")
    ai_picker = importlib.util.module_from_spec(ai_spec)
    assert ai_spec and ai_spec.loader
    ai_spec.loader.exec_module(ai_picker)

    assert ai_picker.parse_ai_selection('{"selected": [4, 2, 6, 1, 2, 99, 0]}', total=8, count=4) == [4, 2, 6, 1]
    assert ai_picker.parse_ai_selection('<think>analyzing...</think>\n```json\n{"selected": [3, 1]}\n```', total=6, count=2) == [3, 1]
    assert ai_picker.parse_ai_selection("Best picks: [5, 2, 4]", total=6, count=3) == [5, 2, 4]
    assert ai_picker.parse_ai_selection("I cannot assist with this request.", total=6, count=3) == []

    # Build a real numbered contact sheet from 5 synthetic JPEGs using FFmpeg.
    imgs = []
    for i, color in enumerate(("red", "green", "blue", "yellow", "cyan")):
        p = tmp_path / f"img_{i}.jpg"
        rc = subprocess.run(
            ["ffmpeg", "-y", "-f", "lavfi", "-i", f"color=c={color}:s=320x240:d=1", "-frames:v", "1", str(p)],
            capture_output=True,
            check=False,
        ).returncode
        assert rc == 0
        imgs.append(p)
    sheet = tmp_path / "sheet.jpg"
    built = ffmpeg_ops.build_snapshot_contact_sheet(imgs, sheet, tile_size=180)
    assert built == sheet and sheet.exists() and sheet.stat().st_size > 1000


def test_extract_recording_snapshots_batches_large_ai_pool(tmp_path: Path, monkeypatch):
    # Verify 12-shot AI curation splits a 24+ candidate pool into crisp <=16-tile
    # batches and picks the exact target count across chronological halves.
    vid = tmp_path / "long_clip.mp4"
    rc = subprocess.run(
        [
            "ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=5:duration=20",
            "-c:v", "libx264", "-preset", "ultrafast", str(vid),
        ],
        capture_output=True,
        check=False,
    ).returncode
    assert rc == 0

    ai_spec = importlib.util.spec_from_file_location("ai_picker_batch", ROOT / "services" / "media-worker" / "app" / "ai_picker.py")
    ai_picker_mod = importlib.util.module_from_spec(ai_spec)
    assert ai_spec and ai_spec.loader
    ai_spec.loader.exec_module(ai_picker_mod)

    calls = []
    tiebreak_calls = []

    def _fake_pick_detailed(sheet_path, total, count, ai_config, timeout=45.0, cover_tiebreak=False):
        assert total <= 16
        assert sheet_path.is_file()
        if cover_tiebreak:
            tiebreak_calls.append((total, count))
            return {"picked": [1], "refused": False, "model": "m", "error": None}
        calls.append((total, count))
        return {"picked": list(range(1, min(count, total) + 1)), "refused": False, "model": "m", "error": None}

    monkeypatch.setattr(ai_picker_mod, "pick_snapshots_with_ai_detailed", _fake_pick_detailed)
    monkeypatch.setitem(sys.modules, "app.ai_picker", ai_picker_mod)

    snaps = ffmpeg_ops.extract_recording_snapshots(
        vid,
        tmp_path / "work",
        count=12,
        duration_seconds=20.0,
        width=320,
        height=240,
        ai_config={"enabled": True, "api_base": "https://example.com/v1", "api_key": "k", "model": "m"},
    )
    assert len(snaps) == 12
    assert len(calls) >= 2
    assert sum(c for _, c in calls) == 12
    assert len(tiebreak_calls) == 1
    assert sum(1 for s in snaps if s["is_best"]) == 1


def test_parser_skips_live_monitor_check_when_recording_active(monkeypatch):
    import app.main as parser_main

    room_id = "11111111-1111-1111-1111-111111111111"
    resolve_calls = []
    status_calls = []

    monkeypatch.setattr(parser_main, "_is_live_room_recording", lambda rid: rid == room_id)
    monkeypatch.setattr(parser_main.registry, "resolve", lambda *a, **kw: resolve_calls.append((a, kw)))
    monkeypatch.setattr(parser_main, "_update_live_room_status", lambda *a, **kw: status_calls.append((a, kw)))

    # Scheduled check while recording is active must be skipped without touching platform adapter.
    parser_main._handle_job(
        "aclex:queue:live_monitor",
        {
            "live_room_id": room_id,
            "user_id": "22222222-2222-2222-2222-222222222222",
            "platform_code": "kuaishou",
            "room_url": "https://live.kuaishou.com/u/demo",
        },
    )
    assert resolve_calls == []
    assert status_calls == []

    # Explicit manual check (force=True) bypasses skip guard.
    class _DummyAdapter:
        code = "kuaishou"
        cookie_pool = False

        def check_live(self, *a, **kw):
            from schemas.models import LiveStreamInfo
            return LiveStreamInfo(platform_code="kuaishou", room_url="https://live.kuaishou.com/u/demo", is_live=True)

    monkeypatch.setattr(parser_main.registry, "resolve", lambda *a, **kw: _DummyAdapter())
    monkeypatch.setattr(parser_main, "_fetch_user_credentials", lambda *a, **kw: [])
    parser_main._handle_job(
        "aclex:queue:live_monitor",
        {
            "live_room_id": room_id,
            "user_id": "22222222-2222-2222-2222-222222222222",
            "platform_code": "kuaishou",
            "room_url": "https://live.kuaishou.com/u/demo",
            "force": True,
        },
    )
    assert len(status_calls) == 1
    assert status_calls[0][0][0] == room_id
    assert status_calls[0][0][1]["live_status"] == "live"


def test_is_live_room_recording_validates_uuid_and_fails_open(monkeypatch):
    import app.main as parser_main

    # Invalid UUID must fail closed to False without making an HTTP call.
    called = []
    monkeypatch.setattr(parser_main._http_client, "get", lambda *a, **kw: called.append(a))
    assert parser_main._is_live_room_recording("../not-a-uuid") is False
    assert called == []

    class _Resp:
        def __init__(self, code, payload):
            self.status_code = code
            self._payload = payload

        def json(self):
            return self._payload

    monkeypatch.setattr(
        parser_main._http_client,
        "get",
        lambda *a, **kw: _Resp(200, {"data": {"active": True}}),
    )
    assert parser_main._is_live_room_recording("11111111-1111-1111-1111-111111111111") is True

    def _boom(*a, **kw):
        raise RuntimeError("network down")

    monkeypatch.setattr(parser_main._http_client, "get", _boom)
    assert parser_main._is_live_room_recording("11111111-1111-1111-1111-111111111111") is False


def test_v160_ai_picker_thinking_refusal_and_fallback(tmp_path: Path, monkeypatch):
    ai_spec = importlib.util.spec_from_file_location("ai_picker_v160", ROOT / "services" / "media-worker" / "app" / "ai_picker.py")
    ai_picker = importlib.util.module_from_spec(ai_spec)
    assert ai_spec and ai_spec.loader
    ai_spec.loader.exec_module(ai_picker)

    assert ai_picker._should_disable_thinking("https://integrate.api.nvidia.com/v1", "qwen/qwen4-35b-a3b") is True
    assert ai_picker._should_disable_thinking("https://integrate.api.nvidia.com/v1", "z-ai/glm-5.3-flash") is True
    assert ai_picker._should_disable_thinking("https://integrate.api.nvidia.com/v1", "google/gemma-3-12b-it") is False
    assert ai_picker._is_gemini_openai_compat("https://generativelanguage.googleapis.com/v1beta/openai", "gemini-3.5-flash") is True
    assert ai_picker._looks_like_safety_refusal("I cannot fulfill this request due to explicit adult content.") is True
    assert ai_picker._looks_like_safety_refusal('{"selected": [1, 3]}') is False

    sheet = tmp_path / "sheet.jpg"
    sheet.write_bytes(b"\xff\xd8\xff\xe0" + b"0" * 64)
    calls = []

    def _fake_call(b64_img, prompt, total, count, api_base, api_key, model, timeout):
        calls.append(model)
        if model == "primary-model":
            return {"picked": None, "refused": True, "model": model}
        return {"picked": [2, 5], "refused": False, "model": model}

    monkeypatch.setattr(ai_picker, "_call_single_vision_model", _fake_call)
    res = ai_picker.pick_snapshots_with_ai_detailed(
        sheet,
        total=8,
        count=2,
        ai_config={
            "enabled": True,
            "api_base": "https://example.com/v1",
            "api_key": "k1",
            "model": "primary-model",
            "fallback_api_base": "https://fallback.example.com/v1",
            "fallback_api_key": "k2",
            "fallback_model": "fallback-model",
        },
    )
    assert calls == ["primary-model", "fallback-model"]
    assert res["picked"] == [2, 5]
    assert res["refused"] is False


def test_v160_huya_adapter_and_kuaishou_cookie_pool_status(tmp_path: Path):
    from adapters.platforms.live.huya.adapter import (
        HuyaLiveAdapter,
        _build_huya_anticode,
        _extract_huya_room_id,
        _select_huya_stream_url,
    )
    from adapters.platforms.live.kuaishou import adapter as ks_mod

    reg = PlatformRegistry()
    resolved = reg.resolve("https://www.huya.com/660000", media_kind="live")
    assert isinstance(resolved, HuyaLiveAdapter)
    assert _extract_huya_room_id("https://www.huya.com/660000") == "660000"
    assert _extract_huya_room_id("https://m.huya.com/uzi") == "uzi"

    anti = _build_huya_anticode("stream123", "fm=SFdYX2Zvbw==&ctype=huya_live&fs=bgct", 123456)
    assert "wsSecret=" in anti and "wsTime=" in anti and "ctype=huya_live" in anti
    stream = _select_huya_stream_url(
        [
            {
                "sStreamName": "stream123",
                "sFlvUrl": "http://tx.flv.huya.com/src",
                "sFlvUrlSuffix": "flv",
                "sFlvAntiCode": "fm=SFdYX2Zvbw==&ctype=huya_live",
            }
        ],
        123456,
    )
    assert stream and stream.startswith("https://tx.flv.huya.com/src/stream123.flv?")

    c1 = tmp_path / "c1.txt"
    c1.write_text(".live.kuaishou.com\tTRUE\t/\tTRUE\t0\tkuaishou.live.web_st\tabc123\n")
    pool = ks_mod.get_cookie_pool_status([("acc1", str(c1))])
    assert pool["total"] == 1
    assert pool["active"] == 1
    assert pool["accounts"][0]["label"] == "acc1"
    assert pool["accounts"][0]["status"] == "active"


def test_trim_media_lossless_and_worker_flow(tmp_path, monkeypatch):
    src = tmp_path / "recordings" / "sample.mp4"
    src.parent.mkdir(parents=True, exist_ok=True)
    # Generate a tiny 6-second synthetic MP4 with audio using ffmpeg.
    gen = subprocess.run(
        [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-f",
            "lavfi",
            "-i",
            "color=c=blue:s=320x240:r=25:d=6",
            "-f",
            "lavfi",
            "-i",
            "sine=frequency=440:duration=6",
            "-c:v",
            "libx264",
            "-g",
            "25",
            "-pix_fmt",
            "yuv420p",
            "-c:a",
            "aac",
            "-movflags",
            "+faststart",
            str(src),
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if gen.returncode != 0:
        pytest.skip(f"ffmpeg synthetic clip generation unavailable: {gen.stderr}")

    orig_size = src.stat().st_size
    orig_hash = ffmpeg_ops.sha256_file(src)

    # Direct ffmpeg_ops.trim_media_lossless check
    out = tmp_path / "out_clip.mp4"
    ffmpeg_ops.trim_media_lossless(src, out, 1.0, 4.0)
    assert out.is_file() and out.stat().st_size > 0
    info = ffmpeg_ops.verify_integrity(out)
    assert info["verified"] is True
    assert info["duration_seconds"] is not None and 2.0 <= info["duration_seconds"] <= 4.5
    # Original file must be completely untouched.
    assert src.stat().st_size == orig_size
    assert ffmpeg_ops.sha256_file(src) == orig_hash

    # Worker _trim_media_file end-to-end flow with mocked API callbacks
    mw_main = _load_media_worker_main(monkeypatch)
    monkeypatch.setattr(mw_main, "STORAGE_ROOT", tmp_path.resolve())
    registered = []
    job_updates = []
    new_id = "11111111-2222-3333-4444-555555555555"

    def _fake_register(payload):
        registered.append(payload)
        return new_id

    def _fake_update_trim(job_id, payload, retries=3):
        job_updates.append((job_id, payload))
        return True

    monkeypatch.setattr(mw_main, "_register_media", _fake_register)
    monkeypatch.setattr(mw_main, "_update_trim_job", _fake_update_trim)

    job_id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
    src_id = "99999999-8888-7777-6666-555555555555"
    user_id = "12345678-1234-1234-1234-1234567890ab"
    mw_main._handle_job(
        {
            "job_type": "media_trim",
            "job_id": job_id,
            "user_id": user_id,
            "source_media_id": src_id,
            "media_type": "recording",
            "source_type": "recording",
            "platform_code": "douyin",
            "source_url": "https://live.douyin.com/12345",
            "storage_path": "recordings/sample.mp4",
            "file_name": "sample.mp4",
            "orig_title": "测试主播",
            "title": "高光片段",
            "start_sec": 1.0,
            "end_sec": 4.0,
            "author": "测试主播",
            "author_url": "https://live.douyin.com/12345",
        }
    )

    assert len(registered) == 1
    reg = registered[0]
    assert reg["media_type"] == "recording"
    assert reg["source_type"] == "recording"
    assert "source_task_id" not in reg
    assert reg["platform_code"] == "douyin"
    assert reg["title"] == "高光片段"
    assert reg["metadata"]["author"] == "测试主播"
    assert reg["metadata"]["trimmed_from_media_id"] == src_id
    assert reg["metadata"]["trim_job_id"] == job_id
    assert reg.get("cover_path", "").startswith("covers/")
    assert (tmp_path / reg["storage_path"]).is_file()
    assert (tmp_path / reg["cover_path"]).is_file()
    assert job_updates[0][1]["status"] == "running"
    assert job_updates[-1][1]["status"] == "completed"
    assert job_updates[-1][1]["new_media_id"] == new_id
    # Original file still intact.
    assert src.stat().st_size == orig_size
    assert ffmpeg_ops.sha256_file(src) == orig_hash








