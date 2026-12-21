from __future__ import annotations

import logging
import re
from typing import List, Optional
from urllib.parse import parse_qs, urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import (
    PLATFORM_COOKIE_DOMAINS,
    build_cookie_jar,
    parse_cookie_file_with_domains,
)
from app.security import (
    filter_external_url,
    get_with_validated_redirects,
    redact_text,
    validate_external_url,
)
from schemas.models import ImageItem, ParseResult

logger = logging.getLogger(__name__)

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

_ARTWORK_ID_RE = re.compile(r"/(?:artworks|i)/(\d+)")


def _extract_illust_id(url: str) -> Optional[str]:
    parsed = urlparse(url or "")
    m = _ARTWORK_ID_RE.search(parsed.path or "")
    if m:
        return m.group(1)
    qs = parse_qs(parsed.query or "")
    illust_id = (qs.get("illust_id") or [None])[0]
    if illust_id and str(illust_id).isdigit():
        return str(illust_id)
    return None


def _ext_from_url(url: str) -> str:
    clean = (url or "").split("?", 1)[0].lower()
    if "." in clean.rsplit("/", 1)[-1]:
        ext = clean.rsplit(".", 1)[-1]
        if ext in ("jpg", "jpeg", "png", "webp", "gif"):
            return "jpg" if ext == "jpeg" else ext
    return "jpg"


class PixivImageAdapter(BasePlatformAdapter):
    code = "pixiv"
    name = "Pixiv"
    media_type = "image"
    engine_name = "pixiv-native"
    version = "1.1.0"
    domains = ["pixiv.net"]
    capabilities = {
        "image_parse": True,
        "image_download": True,
        "gallery": True,
        "original_image": True,
        "cookie_recommended": True,
    }

    def health_check(self):
        return {
            "code": self.code,
            "media_type": self.media_type,
            "engine": self.engine_name,
            "version": self.version,
            "healthy": True,
            "capabilities": self.capabilities,
        }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        safe_url = validate_external_url(url, allow_private=config.allow_private_urls)
        illust_id = _extract_illust_id(safe_url)
        if not illust_id:
            # Non-artwork URLs (e.g. user pages) fall back to gallery-dl if configured
            return self.gallerydl.parse_images(safe_url, platform_code=self.code, cookie_file=cookie_file)

        cookies = build_cookie_jar(
            parse_cookie_file_with_domains(cookie_file),
            PLATFORM_COOKIE_DOMAINS["pixiv"],
        )
        headers = {
            "User-Agent": PC_UA,
            "Referer": f"https://www.pixiv.net/artworks/{illust_id}",
            "Accept": "application/json",
        }
        with httpx.Client(
            follow_redirects=False,
            timeout=httpx.Timeout(15.0, connect=8.0),
            headers=headers,
            cookies=cookies,
        ) as client:
            r_meta = get_with_validated_redirects(
                client,
                f"https://www.pixiv.net/ajax/illust/{illust_id}",
                allow_private=config.allow_private_urls,
            )
            if r_meta.status_code != 200:
                raise RuntimeError(f"Pixiv 作品信息请求失败 (HTTP {r_meta.status_code})")
            meta_payload = r_meta.json() or {}
            if meta_payload.get("error"):
                msg = str(meta_payload.get("message") or "Pixiv 作品不可访问（可能需要登录 Cookie 查看受限作品）")
                raise RuntimeError(f"Pixiv 解析失败：{redact_text(msg)}")
            body = meta_payload.get("body") or {}

            r_pages = get_with_validated_redirects(
                client,
                f"https://www.pixiv.net/ajax/illust/{illust_id}/pages",
                allow_private=config.allow_private_urls,
            )
            pages_payload = r_pages.json() if r_pages.status_code == 200 else {}
            pages = (pages_payload.get("body") or []) if isinstance(pages_payload, dict) else []

            user_id_raw = str(body.get("userId") or "").strip()
            author_avatar = None
            if user_id_raw.isdigit():
                try:
                    r_user = get_with_validated_redirects(
                        client,
                        f"https://www.pixiv.net/ajax/user/{user_id_raw}",
                        allow_private=config.allow_private_urls,
                    )
                    if r_user.status_code == 200:
                        ub = (r_user.json() or {}).get("body") or {}
                        raw_av = ub.get("imageBig") or ub.get("image")
                        if isinstance(raw_av, str) and raw_av.strip():
                            author_avatar = filter_external_url(raw_av.strip(), allow_private=config.allow_private_urls)
                except Exception:
                    logger.debug("pixiv user avatar fetch skipped", exc_info=True)

        title = str(body.get("title") or body.get("illustTitle") or f"Pixiv #{illust_id}").strip()
        author = str(body.get("userName") or "").strip() or None
        user_id = str(body.get("userId") or "").strip()
        author_url = f"https://www.pixiv.net/users/{user_id}" if user_id.isdigit() else None
        description = str(body.get("description") or "").strip() or None

        cache = {}
        items: List[ImageItem] = []

        if isinstance(pages, list) and pages:
            max_items = config.gallerydl_parse_max_items if config.gallerydl_parse_max_items > 0 else 100
            for idx, page in enumerate(pages[:max_items]):
                if not isinstance(page, dict):
                    continue
                urls_obj = page.get("urls") or {}
                orig = filter_external_url(
                    urls_obj.get("original"), allow_private=config.allow_private_urls, cache=cache
                )
                regular = filter_external_url(
                    urls_obj.get("regular"), allow_private=config.allow_private_urls, cache=cache
                )
                primary = orig or regular
                if not primary:
                    continue
                backups = [u for u in (regular,) if u and u != primary]
                ext = _ext_from_url(primary)
                items.append(
                    ImageItem(
                        index=len(items) + 1,
                        url=primary,
                        preview_url=regular or primary,
                        backup_urls=backups,
                        filename=f"{illust_id}_p{idx}.{ext}",
                        ext=ext,
                        width=page.get("width") if isinstance(page.get("width"), int) else None,
                        height=page.get("height") if isinstance(page.get("height"), int) else None,
                    )
                )

        # Fallback to single-image urls block inside illust metadata if /pages was empty
        if not items and isinstance(body.get("urls"), dict):
            urls_obj = body["urls"]
            orig = filter_external_url(
                urls_obj.get("original"), allow_private=config.allow_private_urls, cache=cache
            )
            regular = filter_external_url(
                urls_obj.get("regular"), allow_private=config.allow_private_urls, cache=cache
            )
            primary = orig or regular
            if primary:
                ext = _ext_from_url(primary)
                items.append(
                    ImageItem(
                        index=1,
                        url=primary,
                        preview_url=regular or primary,
                        backup_urls=[u for u in (regular,) if u and u != primary],
                        filename=f"{illust_id}_p0.{ext}",
                        ext=ext,
                        width=body.get("width") if isinstance(body.get("width"), int) else None,
                        height=body.get("height") if isinstance(body.get("height"), int) else None,
                    )
                )

        if not items:
            if not cookie_file:
                raise RuntimeError("Pixiv 未返回可访问图片（R-18 或受限作品请先在平台管理配置包含 PHPSESSID 的 Pixiv Cookie）")
            raise RuntimeError("Pixiv 未返回可访问图片，请检查作品是否存在或 Cookie 是否有效")

        media_kind = "gallery" if len(items) > 1 else "image"
        return ParseResult(
            platform_code=self.code,
            media_kind=media_kind,
            engine=self.engine_name,
            source_url=safe_url,
            external_id=illust_id,
            title=title,
            author=author,
            author_url=author_url,
            author_avatar=author_avatar,
            description=description,
            thumbnail_url=items[0].preview_url or items[0].url,
            item_count=len(items),
            items=items,
            raw_summary={
                "extractor": "pixiv-ajax",
                "item_count": len(items),
                "illust_type": body.get("illustType"),
            },
        )
