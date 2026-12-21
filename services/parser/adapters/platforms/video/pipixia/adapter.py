from __future__ import annotations

import json
import re
from typing import Any, Dict, List, Optional
from urllib.parse import parse_qs, quote, unquote, urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.impersonate import impersonate_request
from app.security import SSRFError, deadline_scope, validate_external_url
from schemas.models import ImageItem, ParseResult, VideoFormat

MOBILE_UA = (
    "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) "
    "AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)
URL_RE = re.compile(r"https?://[^\s<>\"'，。；！？]+")
RENDER_DATA_RE = re.compile(r'<script[^>]+id=["\']RENDER_DATA["\'][^>]*>(.*?)</script>', re.S | re.I)


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _extract_urls_from_obj(obj: Any) -> List[str]:
    out: List[str] = []
    if not isinstance(obj, dict):
        return out
    for entry in (obj.get("url_list") or []):
        if isinstance(entry, dict):
            u = str(entry.get("url") or "").strip()
            if u.startswith(("http://", "https://")) and u not in out:
                out.append(u)
        elif isinstance(entry, str) and entry.startswith(("http://", "https://")) and entry not in out:
            out.append(entry)
    return out


def _extract_item_id(url: str) -> Optional[str]:
    parsed = urlparse(url)
    m = re.search(r"/item/(\d{10,24})", parsed.path or "")
    if m:
        return m.group(1)
    qs = parse_qs(parsed.query)
    for k in ("item_id", "cell_id"):
        if qs.get(k) and qs[k][0].isdigit():
            return qs[k][0]
    return None


def _is_clean_video_url(url: str) -> bool:
    """Whether a direct video URL is a platform *clean* (no-watermark) stream.

    Pipixia serves two kinds of CDN streams:
      - ``.../video/tos/hxsy/tos-hxsy-ve-xxxx`` -> watermarked ("hxsy" edge).
      - ``.../video/tos/cn/tos-cn-ve-xxxx`` / origin_video_download -> clean.
    The H5 share page frequently strips ``origin_video_download`` to null and
    falls back to a watermarked ``video_download``; never label that as clean.
    """
    try:
        path = urlparse(url).path or ""
    except Exception:
        return False
    return "/hxsy/" not in path


def _origin_video_urls(item: Dict[str, Any]) -> List[str]:
    """URLs of the genuine no-watermark master (origin_video_download)."""
    origin = item.get("origin_video_download")
    return _extract_urls_from_obj(origin) if isinstance(origin, dict) else []


def _fetch_clean_url_from_api(safe_url: str) -> Optional[str]:
    """Fetch a genuinely clean (no overlay, no branded tail) master from the
    configurable public resolver. Pipixia's native endpoints only serve a
    watermarked stream, so this resolver is the only way to get a clean source.
    Returns None on any error; callers fall back to the native stream.
    """
    endpoint = (config.pipixia_clean_api or "").strip()
    if not endpoint:
        return None
    try:
        sep = "&" if "?" in endpoint else "?"
        api_url = f"{endpoint}{sep}url={quote(safe_url, safe='')}"
        resp = impersonate_request(
            "GET",
            api_url,
            headers={"User-Agent": MOBILE_UA},
            timeout=float(config.pipixia_clean_api_timeout),
        )
        if resp.status_code != 200 or not resp.text:
            return None
        body = json.loads(resp.text) or {}
        if int(body.get("code") or 0) != 200:
            return None
        data = body.get("data") if isinstance(body.get("data"), dict) else {}
        raw = str(data.get("url") or "").strip()
        if not raw.startswith(("http://", "https://")):
            return None
        # Validate the returned URL before it ever leaves the parser (SSRF).
        return validate_external_url(raw, allow_private=config.allow_private_urls)
    except Exception:
        return None


def _author_clean_video_url(item: Dict[str, Any]) -> List[str]:
    """APP comment payloads sometimes carry the author's own clean re-upload
    in ``comments[].item`` (see Super.js / parse-video). Prefer those when the
    share page has no ``origin_video_download``.
    """
    author_obj = item.get("author") if isinstance(item.get("author"), dict) else {}
    author_id = str(author_obj.get("id_str") or author_obj.get("id") or "").strip()
    out: List[str] = []
    if not author_id:
        return out
    for c in item.get("comments") or []:
        if not isinstance(c, dict):
            continue
        ci = c.get("item") if isinstance(c.get("item"), dict) else (
            c.get("comment_info") if isinstance(c.get("comment_info"), dict) else {}
        )
        ca = ci.get("author") if isinstance(ci.get("author"), dict) else {}
        c_author = str(ca.get("id_str") or ca.get("id") or "").strip()
        if c_author and c_author != author_id:
            continue
        ci_video = ci.get("video") if isinstance(ci.get("video"), dict) else {}
        for k in ("video_high", "video_download"):
            for u in _extract_urls_from_obj(ci_video.get(k)):
                if _is_clean_video_url(u) and u not in out:
                    out.append(u)
    return out


def _build_title(item: Dict[str, Any], video: Dict[str, Any], item_id: str) -> str:
    """Pipixia often publishes video posts with an empty ``content``/``video.text``.
    Fall back through the share title (contains the author's name) before
    resorting to a generic ``皮皮虾 <id>`` placeholder.
    """
    share = item.get("share") if isinstance(item.get("share"), dict) else {}
    link = item.get("link") if isinstance(item.get("link"), dict) else {}
    for candidate in (
        item.get("content"),
        video.get("text"),
        video.get("title"),
        share.get("title"),
        link.get("title"),
        item.get("title"),
    ):
        text = str(candidate or "").strip()
        if text:
            return text
    return f"皮皮虾 {item_id}" if item_id else "皮皮虾作品"


def _build_from_item(safe_url: str, item: Dict[str, Any], fallback_id: str, clean_url: Optional[str] = None) -> Optional[ParseResult]:
    item_id = str(item.get("item_id_str") or item.get("item_id") or fallback_id).strip()
    video = item.get("video") if isinstance(item.get("video"), dict) else {}
    title = _build_title(item, video, item_id)

    author_obj = item.get("author") if isinstance(item.get("author"), dict) else {}
    author = str(author_obj.get("name") or "").strip() or None
    uid = str(author_obj.get("id_str") or author_obj.get("id") or "").strip()
    author_url = f"https://h5.pipix.com/user/{uid}" if uid else None
    avatar_urls = _extract_urls_from_obj(author_obj.get("avatar"))
    author_avatar = avatar_urls[0] if avatar_urls else None

    # 1. Image gallery post (note.multi_image)
    note = item.get("note") if isinstance(item.get("note"), dict) else {}
    multi_img = note.get("multi_image") or []
    if isinstance(multi_img, list) and multi_img:
        items: List[ImageItem] = []
        for idx, img in enumerate(multi_img, start=1):
            cands = _extract_urls_from_obj(img)
            if not cands:
                continue
            w = img.get("width") if isinstance(img, dict) and isinstance(img.get("width"), int) else None
            h = img.get("height") if isinstance(img, dict) and isinstance(img.get("height"), int) else None
            items.append(
                ImageItem(
                    index=idx,
                    url=cands[0],
                    preview_url=cands[0],
                    backup_urls=cands[1:],
                    filename=f"pipixia_{item_id}_{idx:02d}.jpg",
                    ext="jpg",
                    width=w,
                    height=h,
                )
            )
        if items:
            return ParseResult(
                platform_code="pipixia",
                media_kind="gallery" if len(items) > 1 else "image",
                engine="pipixia-native",
                source_url=safe_url,
                external_id=item_id or None,
                title=title,
                author=author,
                author_url=author_url,
                author_avatar=author_avatar,
                thumbnail_url=items[0].url,
                item_count=len(items),
                items=items,
                raw_summary={"item_id": item_id, "author_id": uid or None, "item_count": len(items)},
            )

    # 2. Video post. Priority:
    #   0) external clean resolver (genuinely no overlay/tail) -- strongest;
    #   1) origin_video_download -> genuine no-watermark master;
    #   2) author's own clean re-upload in APP comments;
    #   3) any clean video_high / video_download / video_fallback stream;
    #   4) watermarked stream as a last resort, but label it as such.
    clean_urls: List[str] = []
    if clean_url:
        clean_urls.append(clean_url)
    for candidate in (*_origin_video_urls(item), *_author_clean_video_url(item)):
        if candidate not in clean_urls:
            clean_urls.append(candidate)
    for candidate_obj in (
        video.get("video_high"),
        video.get("video_download"),
        video.get("video_fallback"),
    ):
        for u in _extract_urls_from_obj(candidate_obj):
            if _is_clean_video_url(u) and u not in clean_urls:
                clean_urls.append(u)

    watermarked_urls: List[str] = []
    for candidate_obj in (
        video.get("video_download"),
        video.get("video_high"),
        video.get("video_fallback"),
    ):
        for u in _extract_urls_from_obj(candidate_obj):
            if not _is_clean_video_url(u) and u not in watermarked_urls:
                watermarked_urls.append(u)

    play_urls = clean_urls + watermarked_urls
    is_clean = bool(clean_urls)

    if play_urls:
        cover_urls = _extract_urls_from_obj(video.get("cover_image")) or _extract_urls_from_obj(item.get("cover"))
        thumb = cover_urls[0] if cover_urls else None
        dur = video.get("duration") or item.get("duration")
        duration_sec = round(float(dur), 2) if isinstance(dur, (int, float)) and dur > 0 else None
        w = video.get("video_width") if isinstance(video.get("video_width"), int) else None
        h = video.get("video_height") if isinstance(video.get("video_height"), int) else None
        res_str = f"{w}x{h}" if w and h else None
        return ParseResult(
            platform_code="pipixia",
            media_kind="video",
            engine="pipixia-native",
            source_url=safe_url,
            external_id=item_id or None,
            title=title,
            author=author,
            author_url=author_url,
            author_avatar=author_avatar,
            thumbnail_url=thumb,
            duration_seconds=duration_sec,
            resolution=res_str,
            video_codec="h264",
            audio_codec="aac",
            item_count=1,
            formats=[
                VideoFormat(
                    format_id="best",
                    ext="mp4",
                    resolution=res_str,
                    width=w,
                    height=h,
                    format_note="无水印原画" if is_clean else "平台播放流（可能含水印）",
                )
            ],
            raw_summary={
                "item_id": item_id,
                "author_id": uid or None,
                "play_url": play_urls[0],
                "backup_play_urls": play_urls[1:],
                "watermarked_only": not is_clean,
                "play_headers": {"User-Agent": MOBILE_UA, "Referer": "https://h5.pipix.com/"},
            },
        )

    return None


def _extract_item_from_render_data(html: str) -> Optional[Dict[str, Any]]:
    if not html:
        return None
    m = RENDER_DATA_RE.search(html)
    if not m:
        return None
    raw = m.group(1).strip()
    if not raw:
        return None
    try:
        decoded = unquote(raw) if raw.startswith("%") else raw
        body = json.loads(decoded)
    except ValueError:
        return None
    if not isinstance(body, dict):
        return None
    detail = body.get("ppxItemDetail")
    if isinstance(detail, dict) and isinstance(detail.get("item"), dict):
        return detail["item"]
    if isinstance(body.get("item"), dict):
        return body["item"]
    return None


def _parse_pipixia_native(url: str) -> Optional[ParseResult]:
    cleaned = _extract_url(url)
    safe_url = validate_external_url(cleaned, allow_private=config.allow_private_urls)
    item_id = _extract_item_id(safe_url)

    # A watermarked stream is a last resort only. Prefer any source that yields
    # a genuine no-watermark master; remember the first watermarked result so a
    # post still parses if no clean master is exposed by any endpoint.
    watermarked_fallback: Optional[ParseResult] = None

    def consider(result: Optional[ParseResult]) -> Optional[ParseResult]:
        nonlocal watermarked_fallback
        if result is None:
            return None
        if not (result.raw_summary or {}).get("watermarked_only"):
            return result
        if watermarked_fallback is None:
            watermarked_fallback = result
        return None

    # Preferred: ask the configurable resolver for a genuinely clean master
    # (the native endpoints only serve a watermarked stream with a branded tail).
    clean_url = _fetch_clean_url_from_api(safe_url)

    # Fetch the share/item page directly (impersonate_request follows validated
    # redirects automatically and exposes the final URL on r_page.url).
    r_page = impersonate_request(
        "GET",
        safe_url,
        headers={"User-Agent": MOBILE_UA},
        timeout=15.0,
    )
    if not item_id and r_page.url:
        item_id = _extract_item_id(r_page.url)

    # Primary: SSR RENDER_DATA embedded directly in h5.pipix.com/ppx/item/<id>
    if r_page.status_code == 200 and r_page.text:
        item_from_ssr = _extract_item_from_render_data(r_page.text)
        if item_from_ssr:
            res = consider(_build_from_item(safe_url, item_from_ssr, item_id or "", clean_url))
            if res is not None:
                return res

    if not item_id:
        return watermarked_fallback

    # Pipixia's SSR edge is flaky: it intermittently serves a degraded shell
    # page whose RENDER_DATA has no ppxItemDetail.item. Note the shell still
    # contains the literal "ppxItemDetail" in its bootstrap JS, so presence of
    # that string is NOT a success signal -- retry until an item is actually
    # extracted before giving up. Empirically 1-3 attempts suffice most times.
    for attempt in range(6):
        r_ppx = impersonate_request(
            "GET",
            f"https://h5.pipix.com/ppx/item/{item_id}",
            headers={"User-Agent": MOBILE_UA},
            timeout=15.0,
        )
        if r_ppx.status_code == 200 and r_ppx.text:
            item_from_ppx = _extract_item_from_render_data(r_ppx.text)
            if item_from_ppx:
                res = consider(_build_from_item(safe_url, item_from_ppx, item_id, clean_url))
                if res is not None:
                    return res

    headers = {"User-Agent": MOBILE_UA, "Referer": f"https://h5.pipix.com/item/{item_id}"}

    # APP API: the comment payload often carries the author's own clean
    # re-upload (comments[].item.video.video_high) even when the H5 share page
    # exposes only a watermarked video_download. This is what third-party
    # de-watermark tools use to obtain the no-watermark master.
    try:
        r_app = impersonate_request(
            "GET",
            (
                f"https://api.pipix.com/bds/cell/cell_comment/?offset=0&cell_type=1"
                f"&api_version=1&cell_id={item_id}&ac=wifi&channel=huawei_1319_64"
                f"&aid=1319&app_name=super"
            ),
            headers={"User-Agent": MOBILE_UA},
            timeout=15.0,
        )
        if r_app.status_code == 200 and r_app.text:
            app_body = json.loads(r_app.text) or {}
            app_data = app_body.get("data") if isinstance(app_body.get("data"), dict) else {}
            for cc in (app_data.get("cell_comments") or []):
                if not isinstance(cc, dict):
                    continue
                ci = cc.get("comment_info") if isinstance(cc.get("comment_info"), dict) else {}
                app_item = ci.get("item") if isinstance(ci.get("item"), dict) else None
                if not isinstance(app_item, dict):
                    continue
                # Merge APP clean sources into the SSR item when available so
                # metadata (title/author/cover) stays consistent.
                if "comments" not in app_item:
                    app_item["comments"] = [
                        (x.get("comment_info") or {}).get("item")
                        for x in (app_data.get("cell_comments") or [])
                        if isinstance(x, dict)
                        and isinstance((x.get("comment_info") or {}).get("item"), dict)
                    ]
                res = consider(_build_from_item(safe_url, app_item, item_id, clean_url))
                if res is not None:
                    return res
    except Exception:
        pass

    # Fallback 1: cell_h5_comment (embeds full item object inside cell_comments[0].comment_info.item)
    r = impersonate_request(
        "GET",
        f"https://h5.pipix.com/bds/cell/cell_h5_comment/?cell_id={item_id}&aid=1319&app_name=super",
        headers=headers,
        timeout=15.0,
    )
    if r.status_code == 200 and r.text:
        try:
            body = json.loads(r.text) or {}
        except ValueError:
            body = {}
        data = body.get("data") if isinstance(body.get("data"), dict) else {}
        item_obj: Optional[Dict[str, Any]] = None
        if isinstance(data.get("data"), dict) and isinstance(data["data"].get("item"), dict):
            item_obj = data["data"]["item"]
        elif isinstance(data.get("item"), dict):
            item_obj = data["item"]
        else:
            for cc in (data.get("cell_comments") or []):
                if isinstance(cc, dict):
                    ci = cc.get("comment_info")
                    if isinstance(ci, dict) and isinstance(ci.get("item"), dict):
                        item_obj = ci["item"]
                        break
        if item_obj:
            res = consider(_build_from_item(safe_url, item_obj, item_id, clean_url))
            if res is not None:
                return res

    # Fallback 2: h5 webapi item detail
    r2 = impersonate_request(
        "GET",
        f"https://h5.pipix.com/bds/webapi/item/detail/?item_id={item_id}&source=share",
        headers=headers,
        timeout=12.0,
    )
    if r2.status_code == 200 and r2.text:
        try:
            body2 = json.loads(r2.text) or {}
            item2 = (body2.get("data") or {}).get("item")
            if isinstance(item2, dict):
                res = consider(_build_from_item(safe_url, item2, item_id, clean_url))
                if res is not None:
                    return res
        except ValueError:
            pass

    return watermarked_fallback


class PipixiaVideoAdapter(BasePlatformAdapter):
    code = "pipixia"
    name = "皮皮虾"
    media_type = "video"
    engine_name = "pipixia-native"
    version = "1.0.0"
    domains = ["pipix.com", "h5.pipix.com", "share.pipix.com"]
    capabilities = {
        "video_parse": True,
        "video_download": True,
        "image_parse": True,
        "image_download": True,
        "gallery": True,
        "cover": True,
    }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        try:
            with deadline_scope(config.parse_timeout_seconds):
                native = _parse_pipixia_native(url)
            if native is not None:
                return native
        except SSRFError:
            raise
        except Exception:
            pass
        return self.ytdlp.parse_video(_extract_url(url), platform_code=self.code, cookie_file=cookie_file)
