from __future__ import annotations

import json
import math
import shutil
from typing import Any, List, Optional

from app.config import config
from app.security import filter_external_url, redact_text, run_safe_command, validate_external_url
from schemas.models import ImageItem, ParseResult


def _safe_int(val: Any) -> Optional[int]:
    if isinstance(val, bool) or val is None:
        return None
    if isinstance(val, int):
        return val
    if isinstance(val, float):
        return int(round(val)) if math.isfinite(val) else None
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


def _safe_str(val: Any) -> Optional[str]:
    if val is None or isinstance(val, bool):
        return None
    if isinstance(val, str):
        return val if val else None
    if isinstance(val, (int, float)):
        return str(val)
    return None


def _extract_author(val: Any) -> Optional[str]:
    if isinstance(val, dict):
        extracted = val.get("name") or val.get("account") or val.get("username")
        return str(extracted) if extracted else None
    if val:
        return str(val)
    return None


class GalleryDlEngine:
    """Dedicated image and gallery extraction engine powered by gallery-dl."""

    name = "gallery-dl"

    def __init__(self) -> None:
        self._cached_version: Optional[str] = None

    def binary_path(self) -> Optional[str]:
        return shutil.which("gallery-dl")

    def version(self) -> str:
        if self._cached_version is not None:
            return self._cached_version
        if not self.binary_path():
            self._cached_version = "not_installed"
            return self._cached_version
        rc, out, _ = run_safe_command(["gallery-dl", "--version"], timeout=15)
        self._cached_version = out.strip() if rc == 0 else "unknown"
        return self._cached_version

    def parse_images(
        self,
        url: str,
        platform_code: str = "generic",
        cookie_file: Optional[str] = None,
    ) -> ParseResult:
        safe_url = validate_external_url(url, allow_private=config.allow_private_urls)
        args = ["gallery-dl", "--dump-json", "--no-download"]
        if config.gallerydl_parse_max_items > 0:
            args.extend(["--range", f"1-{config.gallerydl_parse_max_items}"])
        if cookie_file:
            args.extend(["--cookies", cookie_file])
        args.extend(["--", safe_url])

        rc, stdout, stderr = run_safe_command(args, timeout=config.parse_timeout_seconds)
        if rc != 0:
            raise RuntimeError(f"gallery-dl parse failed (exit {rc}): {redact_text((stderr or stdout).strip())[:400]}")

        try:
            raw_records = json.loads(stdout) if stdout.strip() else []
        except json.JSONDecodeError as exc:
            raise RuntimeError(f"gallery-dl returned invalid JSON output: {redact_text((stdout or stderr).strip())[:300]}") from exc
        if not isinstance(raw_records, list):
            raise RuntimeError("gallery-dl returned unexpected non-list JSON payload")
        result = self._normalize_gallery_result(raw_records, safe_url, platform_code)
        # Second-order SSRF: drop extractor-supplied item URLs that point at
        # private/metadata addresses or non-web ports before delivery.
        cache = {}
        had_items = bool(result.items)
        kept = []
        for item in result.items:
            item.url = filter_external_url(
                item.url, allow_private=config.allow_private_urls, cache=cache
            ) or ""
            if not item.url:
                continue
            item.preview_url = (
                filter_external_url(
                    item.preview_url, allow_private=config.allow_private_urls, cache=cache
                )
                or item.url
            )
            if item.live_video_url:
                item.live_video_url = filter_external_url(
                    item.live_video_url, allow_private=config.allow_private_urls, cache=cache
                )
                item.is_live_photo = bool(item.is_live_photo and item.live_video_url)
            item.index = len(kept) + 1
            kept.append(item)
        result.author_url = filter_external_url(
            result.author_url, allow_private=config.allow_private_urls, cache=cache
        )
        result.items = kept
        result.item_count = len(kept)
        result.thumbnail_url = kept[0].preview_url if kept else None
        result.raw_summary["item_count"] = len(kept)
        if had_items and not kept:
            raise RuntimeError("gallery-dl returned no usable media URLs")
        return result

    def _normalize_gallery_result(self, records: List[Any], source_url: str, platform_code: str) -> ParseResult:
        items: List[ImageItem] = []
        errors: List[str] = []
        title: Optional[str] = None
        author: Optional[str] = None
        author_url: Optional[str] = None
        author_avatar: Optional[str] = None
        author_handle: Optional[str] = None
        detected_platform = platform_code

        def _extract_profile_url(m: Dict[str, Any], plat: str) -> Optional[str]:
            for key in ("author_url", "uploader_url", "channel_url", "user_url"):
                u = _safe_str(m.get(key))
                if u and u.startswith(("http://", "https://")):
                    return u
            for obj_key in ("author", "user", "pinner"):
                obj = m.get(obj_key)
                if isinstance(obj, dict):
                    u = _safe_str(obj.get("url"))
                    if u and u.startswith(("http://", "https://")):
                        return u
            handle = (
                _safe_str(m.get("username"))
                or (
                    _safe_str(m.get("author", {}).get("name"))
                    if isinstance(m.get("author"), dict)
                    else None
                )
                or (
                    _safe_str(m.get("user", {}).get("name"))
                    if isinstance(m.get("user"), dict)
                    else None
                )
                or (
                    _safe_str(m.get("pinner", {}).get("username"))
                    if isinstance(m.get("pinner"), dict)
                    else None
                )
            )
            uid_val = (
                _safe_str(m.get("user", {}).get("id"))
                if isinstance(m.get("user"), dict)
                else _safe_str(m.get("author", {}).get("id")) if isinstance(m.get("author"), dict) else None
            )
            p = (plat or "").lower()
            if p == "instagram" and handle:
                return f"https://www.instagram.com/{handle.lstrip('@')}/"
            if p == "pinterest" and handle:
                return f"https://www.pinterest.com/{handle.lstrip('@')}/"
            if p in ("twitter", "x") and handle:
                return f"https://x.com/{handle.lstrip('@')}"
            if p == "pixiv" and uid_val and uid_val.isdigit():
                return f"https://www.pixiv.net/users/{uid_val}"
            return None

        def _extract_avatar(m: Dict[str, Any]) -> Optional[str]:
            for key in ("author_avatar", "avatar_url", "avatar", "profile_pic_url", "profile_image_url"):
                u = _safe_str(m.get(key))
                if u and u.startswith(("http://", "https://")):
                    return u
            for obj_key in ("user", "author", "owner", "pinner"):
                obj = m.get(obj_key)
                if not isinstance(obj, dict):
                    continue
                for k in ("profile_pic_url", "profile_image_url", "avatar_url", "avatar", "image_medium_url", "image_small_url"):
                    u = _safe_str(obj.get(k))
                    if u and u.startswith(("http://", "https://")):
                        return u
                piu = obj.get("profile_image_urls")
                if isinstance(piu, dict):
                    for k in ("medium", "px_170x170", "px_50x50"):
                        u = _safe_str(piu.get(k))
                        if u and u.startswith(("http://", "https://")):
                            return u
            return None

        for entry in records:
            if not isinstance(entry, list) or len(entry) < 2:
                continue
            code = entry[0]
            if code == -1:
                err_detail = entry[1] if len(entry) > 1 else "gallery-dl extractor error"
                errors.append(str(err_detail))
                continue
            # gallery-dl --dump-json format: [2, metadata_dict] for directory/post, [3, url, metadata_dict] for media item
            if code == 2 and isinstance(entry[1], dict):
                meta = entry[1]
                title = title or _safe_str(meta.get("title")) or _safe_str(meta.get("description"))
                author = (
                    author
                    or _extract_author(meta.get("author"))
                    or _extract_author(meta.get("username"))
                    or _extract_author(meta.get("user"))
                )
                if detected_platform == "generic" and meta.get("category"):
                    detected_platform = str(meta["category"]).lower()
                author_url = author_url or _extract_profile_url(meta, detected_platform)
                author_avatar = author_avatar or _extract_avatar(meta)
                author_handle = author_handle or _safe_str(meta.get("username"))
            elif code == 3 and len(entry) >= 3 and isinstance(entry[2], dict):
                img_url = str(entry[1])
                meta = entry[2]
                title = title or _safe_str(meta.get("title")) or _safe_str(meta.get("filename"))
                author = (
                    author
                    or _extract_author(meta.get("author"))
                    or _extract_author(meta.get("username"))
                )
                author_url = author_url or _extract_profile_url(meta, detected_platform)
                author_avatar = author_avatar or _extract_avatar(meta)
                author_handle = author_handle or _safe_str(meta.get("username"))
                live_video_url: Optional[str] = None
                is_live_photo = False
                ext = _safe_str(meta.get("extension"))
                if img_url.startswith("ytdl:"):
                    # Mixed photo+video carousels (e.g. Instagram) emit ytdl://
                    # pseudo-URLs alongside real direct CDN video_url + display_url
                    # in metadata. Recover them instead of dropping the video item.
                    direct_vid = _safe_str(meta.get("video_url"))
                    display_img = _safe_str(meta.get("display_url")) or _safe_str(meta.get("preview"))
                    if direct_vid and direct_vid.startswith(("http://", "https://")):
                        if display_img and display_img.startswith(("http://", "https://")):
                            img_url = display_img
                            live_video_url = direct_vid
                            is_live_photo = True
                            ext = "jpg"
                        else:
                            img_url = direct_vid
                            ext = ext or "mp4"
                items.append(
                    ImageItem(
                        index=len(items) + 1,
                        url=img_url,
                        preview_url=_safe_str(meta.get("preview")) or img_url,
                        live_video_url=live_video_url,
                        is_live_photo=is_live_photo,
                        filename=_safe_str(meta.get("filename")),
                        ext=ext,
                        width=_safe_int(meta.get("width")),
                        height=_safe_int(meta.get("height")),
                        filesize_bytes=_safe_int(meta.get("filesize")),
                    )
                )

        if not items and errors:
            raise RuntimeError(f"gallery-dl extraction error: {redact_text('; '.join(errors))[:400]}")

        media_kind = "gallery" if len(items) > 1 else "image"
        thumb = items[0].preview_url if items else None
        return ParseResult(
            platform_code=detected_platform,
            media_kind=media_kind,
            engine=self.name,
            source_url=source_url,
            title=title or f"{detected_platform} image collection",
            author=author,
            author_url=author_url,
            author_avatar=author_avatar,
            thumbnail_url=thumb,
            item_count=len(items),
            items=items,
            raw_summary={
                "extractor": detected_platform,
                "item_count": len(items),
                "author_id": author_handle or None,
            },
        )
