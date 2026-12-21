from __future__ import annotations

import json
import logging
import math
import re
import shutil
from typing import Any, Dict, List, Optional

from app.config import config
from app.security import filter_external_url, redact_text, run_safe_command, validate_external_url
from schemas.models import LiveStreamInfo, ParseResult, SubtitleInfo, VideoFormat

logger = logging.getLogger(__name__)

SAFE_FORMAT_RE = re.compile(r"^[a-zA-Z0-9_+/\[\]=<>.:\-\s]{1,120}$")


def _to_int(val: Any) -> Optional[int]:
    if isinstance(val, bool) or val is None:
        return None
    if isinstance(val, (int, float)) and math.isfinite(val):
        return int(round(val))
    if isinstance(val, str):
        s = val.strip()
        if not s:
            return None
        try:
            f = float(s)
            return int(round(f)) if math.isfinite(f) else None
        except ValueError:
            return None
    return None


def _to_float(val: Any) -> Optional[float]:
    if isinstance(val, bool) or val is None:
        return None
    if isinstance(val, (int, float)) and math.isfinite(val):
        return float(val)
    if isinstance(val, str):
        s = val.strip()
        if not s:
            return None
        try:
            f = float(s)
            return f if math.isfinite(f) else None
        except ValueError:
            return None
    return None


def _sanitize_headers(raw: Any) -> Dict[str, str]:
    if not isinstance(raw, dict):
        return {}
    cleaned: Dict[str, str] = {}
    for k, v in raw.items():
        if k is None or v is None:
            continue
        ks = str(k).replace("\r", "").replace("\n", "").strip()
        vs = str(v).replace("\r", "").replace("\n", "").strip()
        if ks and vs and ":" not in ks:
            cleaned[ks] = vs
    return cleaned


_COOKIE_ATTRS = frozenset({"domain", "path", "expires", "max-age", "secure", "httponly", "samesite", "priority"})
_TIKTOK_GUEST_COOKIE_KEYS = frozenset({"ttwid", "tt_csrf_token", "tt_chain_token"})


def _extract_tiktok_guest_cookie(raw_cookies: Any) -> str:
    """Extract only anonymous TikTok CDN guest tokens, unquoted, from yt-dlp's format cookies."""
    if not isinstance(raw_cookies, str) or not raw_cookies.strip():
        return ""
    pairs: Dict[str, str] = {}
    for part in raw_cookies.split(";"):
        part = part.strip()
        if "=" not in part:
            continue
        k, v = part.split("=", 1)
        kn = k.strip()
        if not kn or kn.lower() in _COOKIE_ATTRS or kn not in _TIKTOK_GUEST_COOKIE_KEYS:
            continue
        val = v.strip()
        if len(val) >= 2 and val[0] == '"' and val[-1] == '"':
            val = val[1:-1]
        val = val.replace("\r", "").replace("\n", "")
        if val:
            pairs[kn] = val
    return "; ".join(f"{k}={v}" for k, v in pairs.items())


def _extract_play_headers(data: Dict[str, Any], selected_url: Optional[str], platform_code: str) -> Dict[str, str]:
    """Build whitelisted upstream playback headers for formats that require extraction-session headers (e.g. TikTok)."""
    if (platform_code or "").strip().lower() != "tiktok":
        return {}
    chosen_fmt: Optional[Dict[str, Any]] = None
    formats = data.get("formats")
    if isinstance(formats, list) and selected_url:
        for f in formats:
            if isinstance(f, dict) and f.get("url") == selected_url:
                chosen_fmt = f
                break
    raw_hdrs = (chosen_fmt.get("http_headers") if chosen_fmt else None) or data.get("http_headers")
    sanitized = _sanitize_headers(raw_hdrs)
    out: Dict[str, str] = {}
    for key in ("User-Agent", "Referer"):
        for k, v in sanitized.items():
            if k.lower() == key.lower():
                out[key] = v
                break
    raw_ck = (chosen_fmt.get("cookies") if chosen_fmt else None) or data.get("cookies")
    guest_ck = _extract_tiktok_guest_cookie(raw_ck)
    if guest_ck:
        out["Cookie"] = guest_ck
    return out


class YtDlpEngine:
    """Stable CLI wrapper around yt-dlp for video parsing and live stream extraction."""

    name = "yt-dlp"

    def __init__(self) -> None:
        self._cached_version: Optional[str] = None

    def binary_path(self) -> Optional[str]:
        return shutil.which("yt-dlp")

    def version(self) -> str:
        if self._cached_version is not None:
            return self._cached_version
        if not self.binary_path():
            self._cached_version = "not_installed"
            return self._cached_version
        rc, out, _ = run_safe_command(["yt-dlp", "--version"], timeout=15)
        self._cached_version = out.strip() if rc == 0 else "unknown"
        return self._cached_version

    def parse_video(
        self,
        url: str,
        platform_code: str = "generic",
        cookie_file: Optional[str] = None,
    ) -> ParseResult:
        safe_url = validate_external_url(url, allow_private=config.allow_private_urls)
        data = self._extract(safe_url, cookie_file)
        if cookie_file and not self._has_playable_format(data):
            # A degraded/flagged cookie can make yt-dlp return only
            # storyboard formats (seen on YouTube) while the same URL parses
            # fine anonymously. Retry without the cookie and keep whichever
            # result actually has playable media.
            try:
                anon = self._extract(safe_url, None)
                if self._has_playable_format(anon):
                    data = anon
            except Exception:
                pass
        if not self._has_playable_format(data):
            # Never report success with only storyboard/thumbnail formats:
            # the caller would save a cover image / 404 instead of a video.
            raise RuntimeError(
                "no playable video format found (only storyboard/thumbnail formats); "
                "the platform may require a valid cookie or JS challenge solving"
            )
        result = self._normalize_video_result(data, safe_url, platform_code)
        # Second-order SSRF: extractor-supplied direct URLs are re-validated
        # before delivery; a blocked top candidate falls back to the next.
        cache: Dict[str, Optional[str]] = {}
        raw_play_candidates = self._direct_video_url_candidates(data)
        kept_play: List[str] = []
        for candidate in raw_play_candidates:
            safe_c = filter_external_url(
                candidate, allow_private=config.allow_private_urls, cache=cache
            )
            if safe_c and safe_c not in kept_play:
                kept_play.append(safe_c)
                if len(kept_play) >= 5:
                    break
        if raw_play_candidates and not kept_play:
            raise RuntimeError("all extractor direct URLs were blocked by SSRF policy")
        play_url = kept_play[0] if kept_play else None
        result.raw_summary["play_url"] = play_url
        if len(kept_play) > 1:
            result.raw_summary["backup_play_urls"] = kept_play[1:]

        # Preserve DASH video+audio pairs when no muxed format exists (e.g. Bilibili)
        # or when the best muxed format is low-res (<=480p) while an H.264/MP4 >=720p
        # DASH video+AAC audio pair is available (e.g. YouTube 1080p downloads).
        audio_kept: List[str] = []
        for ac in self._direct_audio_url_candidates(data):
            safe_a = filter_external_url(ac, allow_private=config.allow_private_urls, cache=cache)
            if safe_a and safe_a not in audio_kept:
                audio_kept.append(safe_a)
                if len(audio_kept) >= 4:
                    break
        if audio_kept:
            play_is_video_only, play_short_side = self._inspect_selected_play_format(data, play_url)
            mux_v_kept: List[str] = []
            mux_v_short_side = 0
            for vc, v_ss in self._mux_video_url_candidates(data):
                safe_v = filter_external_url(vc, allow_private=config.allow_private_urls, cache=cache)
                if safe_v and safe_v not in mux_v_kept:
                    if not mux_v_kept:
                        mux_v_short_side = v_ss
                    mux_v_kept.append(safe_v)
                    if len(mux_v_kept) >= 4:
                        break
            if play_is_video_only and play_url:
                result.raw_summary["needs_mux"] = True
                result.raw_summary["audio_url"] = audio_kept[0]
                if len(audio_kept) > 1:
                    result.raw_summary["backup_audio_urls"] = audio_kept[1:]
                result.raw_summary["mux_video_url"] = mux_v_kept[0] if mux_v_kept else play_url
                if len(mux_v_kept) > 1:
                    result.raw_summary["backup_mux_video_urls"] = mux_v_kept[1:]
            elif mux_v_kept and play_short_side > 0 and play_short_side <= 480 and mux_v_short_side >= 720:
                result.raw_summary["needs_mux"] = False
                result.raw_summary["mux_video_url"] = mux_v_kept[0]
                if len(mux_v_kept) > 1:
                    result.raw_summary["backup_mux_video_urls"] = mux_v_kept[1:]
                result.raw_summary["audio_url"] = audio_kept[0]
                if len(audio_kept) > 1:
                    result.raw_summary["backup_audio_urls"] = audio_kept[1:]

        play_headers = _extract_play_headers(data, play_url, result.platform_code)
        if play_headers:
            result.raw_summary["play_headers"] = play_headers

        result.thumbnail_url = filter_external_url(
            result.thumbnail_url, allow_private=config.allow_private_urls, cache=cache
        )
        result.author_url = filter_external_url(
            result.author_url, allow_private=config.allow_private_urls, cache=cache
        )
        result.author_avatar = filter_external_url(
            result.author_avatar, allow_private=config.allow_private_urls, cache=cache
        )
        return result

    def _extract(self, safe_url: str, cookie_file: Optional[str]) -> Dict[str, Any]:
        args = [
            "yt-dlp",
            "--dump-single-json",
            "--no-warnings",
            "--skip-download",
            "--no-playlist",
            # Metadata extraction must not fail just because yt-dlp's default
            # format selection finds nothing downloadable (e.g. YouTube with
            # a degraded cookie / SABR-only formats); formats are still listed.
            "--ignore-no-formats-error",
        ]
        if cookie_file:
            args.extend(["--cookies", cookie_file])
        args.extend(["--", safe_url])

        rc, stdout, stderr = run_safe_command(args, timeout=config.parse_timeout_seconds)
        if rc != 0:
            raise RuntimeError(f"yt-dlp parse failed (exit {rc}): {redact_text((stderr or stdout).strip())[:400]}")

        try:
            data = json.loads(stdout)
        except json.JSONDecodeError as exc:
            raise RuntimeError(f"yt-dlp returned invalid JSON output: {redact_text((stdout or stderr).strip())[:300]}") from exc
        if not isinstance(data, dict):
            raise RuntimeError("yt-dlp returned unexpected non-object JSON payload")
        return data

    @staticmethod
    def _is_storyboard_or_image(fmt: Dict[str, Any]) -> bool:
        ext = str(fmt.get("ext") or "").lower()
        proto = str(fmt.get("protocol") or "").lower()
        if ext in ("mhtml", "jpg", "jpeg", "png", "webp", "gif"):
            return True
        if "mhtml" in proto or "storyboard" in str(fmt.get("format_note") or "").lower():
            return True
        if str(fmt.get("vcodec") or "").lower() == "images":
            return True
        u = str(fmt.get("url") or "").lower()
        return "/sb/" in u or "storyboard" in u

    @staticmethod
    def _is_progressive_unknown(fmt: Dict[str, Any]) -> bool:
        # Instagram/X progressive MP4s report vcodec/acodec as None even
        # though they are muxed H.264+AAC files with real dimensions.
        if fmt.get("vcodec") is not None or fmt.get("acodec") is not None:
            return False
        if str(fmt.get("ext") or "").lower() not in ("mp4", "mov"):
            return False
        if str(fmt.get("format_id") or "").startswith("dash-"):
            return False
        u = str(fmt.get("url") or "").lower().split("?")[0]
        return u.endswith((".mp4", ".mov"))

    @classmethod
    def _is_playable_video_format(cls, fmt: Dict[str, Any]) -> bool:
        if not isinstance(fmt, dict) or cls._is_storyboard_or_image(fmt):
            return False
        u = fmt.get("url")
        if not isinstance(u, str) or not u.startswith(("http://", "https://")):
            return False
        if cls._is_progressive_unknown(fmt):
            return True
        if fmt.get("vcodec") is None and fmt.get("acodec") is None:
            # Live formats (FLV/TS/HLS) often carry no codec fields at all;
            # a known media extension is enough (storyboards excluded above).
            ext = str(fmt.get("ext") or "").lower()
            url_ext = u.lower().split("?")[0].rsplit(".", 1)[-1]
            return ext in ("mp4", "mov", "flv", "ts", "mkv", "webm", "m3u8", "mpd") or url_ext in (
                "mp4", "mov", "flv", "ts", "mkv", "webm", "m3u8", "mpd",
            )
        return fmt.get("vcodec") not in (None, "none")

    @classmethod
    def _has_playable_format(cls, data: Dict[str, Any]) -> bool:
        formats = data.get("formats")
        if isinstance(formats, list):
            for fmt in formats:
                if cls._is_playable_video_format(fmt):
                    return True
        direct = data.get("url")
        return (
            isinstance(direct, str)
            and direct.startswith(("http://", "https://"))
            and not cls._is_storyboard_or_image({"url": direct, "ext": direct.split("?")[0].rsplit(".", 1)[-1]})
        )

    def _normalize_video_result(self, data: Dict[str, Any], source_url: str, platform_code: str) -> ParseResult:
        formats: List[VideoFormat] = []
        raw_formats = data.get("formats")
        for f in raw_formats if isinstance(raw_formats, list) else []:
            if not isinstance(f, dict) or self._is_storyboard_or_image(f):
                continue
            width = _to_int(f.get("width"))
            height = _to_int(f.get("height"))
            res = f.get("resolution") or (f"{width}x{height}" if width and height else None)
            formats.append(
                VideoFormat(
                    format_id=str(f.get("format_id", "")),
                    ext=f.get("ext"),
                    resolution=res,
                    width=width,
                    height=height,
                    fps=_to_float(f.get("fps")),
                    vcodec=f.get("vcodec"),
                    acodec=f.get("acodec"),
                    filesize_bytes=_to_int(f.get("filesize") or f.get("filesize_approx")),
                    tbr=_to_float(f.get("tbr")),
                    format_note=f.get("format_note"),
                )
            )

        subtitles: List[SubtitleInfo] = []
        raw_subs = data.get("subtitles")
        if isinstance(raw_subs, dict):
            for lang, entries in raw_subs.items():
                first = entries[0] if isinstance(entries, list) and entries and isinstance(entries[0], dict) else {}
                subtitles.append(SubtitleInfo(lang=str(lang), ext=first.get("ext"), name=first.get("name"), auto_generated=False))
        raw_auto_subs = data.get("automatic_captions")
        if isinstance(raw_auto_subs, dict):
            for lang, entries in raw_auto_subs.items():
                first = entries[0] if isinstance(entries, list) and entries and isinstance(entries[0], dict) else {}
                subtitles.append(SubtitleInfo(lang=str(lang), ext=first.get("ext"), name=first.get("name"), auto_generated=True))

        detected_platform = platform_code
        if detected_platform == "generic" and data.get("extractor_key"):
            detected_platform = str(data["extractor_key"]).lower()

        uploader_id = str(data.get("uploader_id") or data.get("channel_id") or "").strip()
        resolved_author_url = data.get("uploader_url") or data.get("channel_url")
        if not resolved_author_url and uploader_id:
            if detected_platform == "bilibili" and uploader_id.isdigit():
                resolved_author_url = f"https://space.bilibili.com/{uploader_id}"
            elif detected_platform in ("twitter", "x"):
                resolved_author_url = f"https://x.com/{uploader_id.lstrip('@')}"
            elif detected_platform == "instagram":
                resolved_author_url = f"https://www.instagram.com/{uploader_id.lstrip('@')}/"
            elif detected_platform == "tiktok":
                resolved_author_url = f"https://www.tiktok.com/@{uploader_id.lstrip('@')}"
            elif detected_platform == "twitch":
                resolved_author_url = f"https://www.twitch.tv/{uploader_id.lstrip('@')}"

        resolved_author_avatar = (
            data.get("uploader_avatar")
            or data.get("channel_avatar")
            or data.get("avatar_url")
            or data.get("author_avatar")
        )
        if not isinstance(resolved_author_avatar, str) or not resolved_author_avatar.startswith(("http://", "https://")):
            resolved_author_avatar = None

        return ParseResult(
            platform_code=detected_platform,
            media_kind="video",
            engine=self.name,
            source_url=source_url,
            external_id=str(data.get("id")) if data.get("id") is not None else None,
            title=data.get("title"),
            author=data.get("uploader") or data.get("channel"),
            author_url=resolved_author_url,
            author_avatar=resolved_author_avatar,
            description=data.get("description"),
            thumbnail_url=data.get("thumbnail"),
            duration_seconds=_to_float(data.get("duration")),
            upload_date=data.get("upload_date"),
            resolution=data.get("resolution") or (f"{data.get('width')}x{data.get('height')}" if data.get("width") and data.get("height") else None),
            video_codec=data.get("vcodec"),
            audio_codec=data.get("acodec"),
            estimated_size_bytes=_to_int(data.get("filesize") or data.get("filesize_approx")),
            item_count=1,
            formats=formats,
            subtitles=subtitles,
            raw_summary={
                "extractor": data.get("extractor"),
                "author_id": uploader_id or None,
                "is_live": bool(data.get("is_live")),
                "view_count": data.get("view_count"),
                "like_count": data.get("like_count"),
                "play_url": self._resolve_direct_video_url(data),
            },
        )

    @classmethod
    def _resolve_direct_video_url(cls, data: Dict[str, Any]) -> Optional[str]:
        candidates = cls._direct_video_url_candidates(data)
        return candidates[0] if candidates else None

    @classmethod
    def _direct_video_url_candidates(cls, data: Dict[str, Any]) -> List[str]:
        """Pick a playable direct stream, compatibility first.

        Preference: short side <=1080, muxed audio+video, H.264 (iPhone
        Safari cannot play VP9/AV1 MP4), MP4 container, then resolution.
        Progressive MP4s with unknown codecs (Instagram/X) are treated as
        muxed H.264. Storyboard/thumbnail formats are never selected.
        """
        formats = data.get("formats")
        if isinstance(formats, list):
            candidates = []
            for fmt in formats:
                if not cls._is_playable_video_format(fmt):
                    continue
                u = str(fmt.get("url"))
                proto = str(fmt.get("protocol") or "").lower()
                if "m3u8" in proto or ".m3u8" in u.lower().split("?")[0]:
                    continue
                if fmt.get("acodec") == "none" and not cls._is_progressive_unknown(fmt):
                    muxed = 0  # video-only DASH stream, no sound
                elif fmt.get("acodec") not in (None, "none"):
                    muxed = 2
                else:
                    muxed = 2 if cls._is_progressive_unknown(fmt) else 1
                vcodec = str(fmt.get("vcodec") or "").lower()
                if vcodec.startswith(("avc1", "h264")):
                    codec_rank = 3
                elif cls._is_progressive_unknown(fmt):
                    codec_rank = 2
                elif vcodec.startswith(("vp09", "vp9")):
                    codec_rank = 1
                else:
                    codec_rank = 0  # av01 and anything else
                ext = str(fmt.get("ext") or "").lower()
                is_mp4 = 1 if ext in ("mp4", "mov") else 0
                width = _to_int(fmt.get("width")) or 0
                height = _to_int(fmt.get("height")) or 0
                short_side = min(width, height) if width and height else max(width, height)
                under_cap = 1 if short_side <= 1080 else 0
                size_rank = short_side if under_cap else -short_side
                tbr = _to_float(fmt.get("tbr")) or 0.0
                candidates.append(((under_cap, muxed, codec_rank, is_mp4, size_rank, tbr), u))
            if candidates:
                candidates.sort(key=lambda x: x[0], reverse=True)
                return [u for _rank, u in candidates]
        return YtDlpEngine._live_stream_url_candidates(data)

    @classmethod
    def _inspect_selected_play_format(cls, data: Dict[str, Any], play_url: Optional[str]) -> tuple[bool, int]:
        """Return (is_video_only, short_side) for the chosen play_url."""
        if not play_url:
            return False, 0
        formats = data.get("formats")
        if not isinstance(formats, list):
            return False, 0
        for fmt in formats:
            if not isinstance(fmt, dict) or fmt.get("url") != play_url:
                continue
            w = _to_int(fmt.get("width")) or 0
            h = _to_int(fmt.get("height")) or 0
            ss = min(w, h) if w and h else max(w, h)
            is_vonly = fmt.get("acodec") == "none" and not cls._is_progressive_unknown(fmt)
            return is_vonly, ss
        return False, 0

    @classmethod
    def _direct_audio_url_candidates(cls, data: Dict[str, Any]) -> List[str]:
        """Pick best HTTPS audio-only streams for DASH remuxing (AAC/M4A preferred for MP4 copy)."""
        formats = data.get("formats")
        if not isinstance(formats, list):
            return []
        candidates = []
        for fmt in formats:
            if not isinstance(fmt, dict) or cls._is_storyboard_or_image(fmt):
                continue
            if fmt.get("vcodec") not in (None, "none"):
                continue
            acodec = str(fmt.get("acodec") or "").lower()
            if not acodec or acodec == "none":
                continue
            u = fmt.get("url")
            if not isinstance(u, str) or not u.startswith(("http://", "https://")):
                continue
            proto = str(fmt.get("protocol") or "").lower()
            if "m3u8" in proto or ".m3u8" in u.lower().split("?")[0]:
                continue
            is_aac = 1 if acodec.startswith(("mp4a", "aac")) else 0
            ext = str(fmt.get("ext") or "").lower()
            is_m4a = 1 if ext in ("m4a", "mp4") else 0
            # Prefer non-DRC track when bitrate is tied
            not_drc = 0 if "-drc" in str(fmt.get("format_id") or "").lower() else 1
            abr = _to_float(fmt.get("abr")) or _to_float(fmt.get("tbr")) or 0.0
            candidates.append(((is_aac, is_m4a, not_drc, abr), u))
        candidates.sort(key=lambda x: x[0], reverse=True)
        return [u for _rank, u in candidates]

    @classmethod
    def _mux_video_url_candidates(cls, data: Dict[str, Any]) -> List[tuple[str, int]]:
        """Pick best HTTPS video-only streams (H.264/MP4 <=1080p preferred) for DASH remuxing."""
        formats = data.get("formats")
        if not isinstance(formats, list):
            return []
        candidates = []
        for fmt in formats:
            if not isinstance(fmt, dict) or not cls._is_playable_video_format(fmt):
                continue
            if fmt.get("acodec") != "none":
                continue
            u = str(fmt.get("url"))
            proto = str(fmt.get("protocol") or "").lower()
            if "m3u8" in proto or ".m3u8" in u.lower().split("?")[0]:
                continue
            vcodec = str(fmt.get("vcodec") or "").lower()
            if vcodec.startswith(("avc1", "h264")):
                codec_rank = 3
            elif vcodec.startswith(("hvc1", "hev1", "hevc")):
                codec_rank = 2
            elif vcodec.startswith(("vp09", "vp9")):
                codec_rank = 1
            else:
                codec_rank = 0
            ext = str(fmt.get("ext") or "").lower()
            is_mp4 = 1 if ext in ("mp4", "mov") else 0
            width = _to_int(fmt.get("width")) or 0
            height = _to_int(fmt.get("height")) or 0
            short_side = min(width, height) if width and height else max(width, height)
            under_cap = 1 if short_side <= 1080 else 0
            size_rank = short_side if under_cap else -short_side
            tbr = _to_float(fmt.get("tbr")) or 0.0
            candidates.append(((under_cap, codec_rank, is_mp4, size_rank, tbr), u, short_side))
        candidates.sort(key=lambda x: x[0], reverse=True)
        return [(u, ss) for _rank, u, ss in candidates]

    @classmethod
    def _resolve_live_stream_url(cls, data: Dict[str, Any]) -> Optional[str]:
        candidates = cls._live_stream_url_candidates(data)
        return candidates[0] if candidates else None

    @classmethod
    def _live_stream_url_candidates(cls, data: Dict[str, Any]) -> List[str]:
        def usable(fmt: Any) -> Optional[str]:
            if not isinstance(fmt, dict) or cls._is_storyboard_or_image(fmt):
                return None
            u = fmt.get("url") or fmt.get("manifest_url")
            if not isinstance(u, str) or not u.startswith(("http://", "https://")):
                return None
            if cls._is_storyboard_or_image({"url": u, "ext": u.split("?")[0].rsplit(".", 1)[-1]}):
                return None
            return u

        out: List[str] = []

        def _add(u: Optional[str]) -> None:
            if u and u not in out:
                out.append(u)

        direct = data.get("url") or data.get("manifest_url")
        if isinstance(direct, str) and direct.startswith(("http://", "https://")):
            if not cls._is_storyboard_or_image({"url": direct, "ext": direct.split("?")[0].rsplit(".", 1)[-1]}):
                _add(direct)
        formats = data.get("formats")
        req_formats = data.get("requested_formats")
        # Prefer a muxed stream so recordings/previews keep audio.
        if isinstance(formats, list):
            for fmt in reversed(formats):
                if cls._is_playable_video_format(fmt) and fmt.get("acodec") not in (None, "none"):
                    _add(usable(fmt))
        if isinstance(req_formats, list):
            for fmt in req_formats:
                if cls._is_playable_video_format(fmt):
                    _add(usable(fmt))
        if isinstance(formats, list):
            for fmt in reversed(formats):
                if cls._is_playable_video_format(fmt):
                    _add(usable(fmt))
        return out

    def extract_live_stream(
        self,
        room_url: str,
        platform_code: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url, allow_private=config.allow_private_urls)
        fmt = "best[vcodec!=none][acodec!=none]/best"
        if quality and quality != "best" and SAFE_FORMAT_RE.match(quality) and not quality.startswith("-"):
            fmt = quality
        args = [
            "yt-dlp",
            "--dump-single-json",
            "--no-warnings",
            "--skip-download",
            "-f",
            fmt,
        ]
        if cookie_file:
            args.extend(["--cookies", cookie_file])
        args.extend(["--", safe_url])

        rc, stdout, stderr = run_safe_command(args, timeout=config.parse_timeout_seconds)
        if rc != 0:
            err_msg = redact_text((stderr or stdout).strip())[:300]
            offline_markers = ("offline", "not live", "is not currently live", "未开播")
            is_offline = any(m in err_msg.lower() for m in offline_markers)
            return LiveStreamInfo(
                platform_code=platform_code,
                room_url=safe_url,
                is_live=False,
                engine=self.name,
                error=None if is_offline else err_msg,
            )

        try:
            data = json.loads(stdout)
        except json.JSONDecodeError as exc:
            logger.warning("yt-dlp returned invalid JSON: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=platform_code,
                room_url=safe_url,
                is_live=False,
                engine=self.name,
                error="直播流获取失败，请稍后重试",
            )
        if not isinstance(data, dict):
            return LiveStreamInfo(
                platform_code=platform_code,
                room_url=safe_url,
                is_live=False,
                engine=self.name,
                error="yt-dlp returned unexpected JSON payload",
            )
        is_live = bool(data.get("is_live")) or data.get("live_status") == "is_live"
        stream_url = None
        if is_live:
            cache: Dict[str, Optional[str]] = {}
            for candidate in self._live_stream_url_candidates(data):
                stream_url = filter_external_url(
                    candidate, allow_private=config.allow_private_urls, cache=cache
                )
                if stream_url:
                    break
        return LiveStreamInfo(
            platform_code=platform_code,
            room_url=safe_url,
            is_live=is_live,
            title=data.get("title"),
            streamer_name=data.get("uploader") or data.get("channel"),
            viewer_count=_to_int(data.get("concurrent_view_count")),
            stream_url=stream_url,
            headers=_sanitize_headers(data.get("http_headers")),
            engine=self.name,
        )
