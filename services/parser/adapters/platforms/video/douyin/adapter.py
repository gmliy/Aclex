from __future__ import annotations

import json
import re
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import parse_qs, urljoin, urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.security import deadline_scope, get_with_validated_redirects, request_capped, validate_external_url
from schemas.models import ImageItem, ParseResult, VideoFormat

MOBILE_UA = (
    "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) "
    "AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)
ANDROID_MOBILE_UA = (
    "Mozilla/5.0 (Linux; Android 13; 2210132C Build/TKQ1.220829.002) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/123.0.0.0 Mobile Safari/537.36"
)
ROUTER_DATA_RE = re.compile(r"window\._ROUTER_DATA\s*=\s*(\{.*?\})\s*</script>", re.S)
URL_RE = re.compile(r"https?://[^\s<>\"']+")
AWEME_ID_RE = re.compile(r"/(?:video|note|slides)/(\d+)")


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _extract_aweme_id(url: str) -> Optional[str]:
    parsed = urlparse(url or "")
    qs = parse_qs(parsed.query or "")
    for key in ("modal_id", "aweme_id", "item_ids"):
        vals = qs.get(key)
        if vals and vals[0].strip().isdigit():
            return vals[0].strip()
    m = AWEME_ID_RE.search(parsed.path or "")
    if m:
        return m.group(1)
    return None


def _infer_image_ext(url: str, default: str = "jpg") -> str:
    clean_path = (url or "").split("?")[0].lower()
    for cand in ("jpeg", "jpg", "png", "webp", "gif"):
        if clean_path.endswith("." + cand):
            return "jpg" if cand == "jpeg" else cand
    return default


def _dedupe_urls(urls: List[str]) -> List[str]:
    seen = set()
    out: List[str] = []
    for u in urls:
        s = (u or "").strip()
        if not s or not s.startswith(("http://", "https://")) or s in seen:
            continue
        seen.add(s)
        out.append(s)
    return out


def _rank_douyin_image_urls(urls: List[str]) -> List[str]:
    """Rank Douyin image CDN URLs: prefer fast/reliable CDNs (p3-sign, p3-pc-sign, p9-sign, p11-sign) and non-webp (.jpeg)."""
    unique = _dedupe_urls(urls)

    def _score(u: str) -> Tuple[int, int, int]:
        host = (urlparse(u).hostname or "").lower()
        ext = _infer_image_ext(u, default="")
        is_webp = 1 if ext == "webp" else 0
        # Avoid China-mainland ISP-locked CDN nodes that frequently drop TLS handshakes from overseas servers
        labels = host.split(".")
        if any("-ex-" in label for label in labels):
            host_rank = 4
        elif host.startswith("p26-"):
            host_rank = 3
        elif host.startswith("p3-"):
            host_rank = 0
        elif host.startswith(("p9-", "p6-", "p11-")):
            host_rank = 1
        else:
            host_rank = 2
        # Prioritize reliable fast CDN first, then non-webp format
        return (host_rank, is_webp, 0)

    return sorted(unique, key=_score)


def _rank_douyin_video_urls(urls: List[str]) -> List[str]:
    """Rank Douyin video CDN URLs: prefer direct CDN streams (v3-dy-o / v5-dy / douyinvod) before redirect gateways."""
    unique = _dedupe_urls(urls)

    def _score(u: str) -> Tuple[int, int]:
        host = (urlparse(u).hostname or "").lower()
        first_label = host.split(".", 1)[0]
        if first_label == "v3-dy" or first_label.startswith("v3-dy-") or first_label == "v3-web" or first_label.startswith("v3-web-"):
            return (0, 0)
        if host == "zjcdn.com" or host.endswith(".zjcdn.com") or host == "douyinvod.com" or host.endswith(".douyinvod.com"):
            return (1, 0)
        if "/aweme/v1/play" in (urlparse(u).path or ""):
            return (2, 0)
        return (1, 1)

    return sorted(unique, key=_score)


def _extract_live_video_urls(img: Dict[str, Any]) -> List[str]:
    """Extract Live Photo motion video URLs from a Douyin image/slide entry."""
    video = img.get("video")
    if not isinstance(video, dict) or not video:
        return []

    raw_urls: List[str] = []

    def _collect_play_addr(pa: Any) -> None:
        if not isinstance(pa, dict):
            return
        for u in pa.get("url_list") or []:
            if isinstance(u, str) and u.startswith(("http://", "https://")):
                raw_urls.append(u.replace("/playwm/", "/play/"))

    # Prefer explicit H.264 stream first for universal iOS/Safari compatibility, then default play_addr
    _collect_play_addr(video.get("play_addr_h264"))
    _collect_play_addr(video.get("play_addr"))

    bit_rates = video.get("bit_rate")
    if isinstance(bit_rates, list):
        # Sort highest bitrate first, preferring non-HEVC (is_h265 == 0)
        sorted_brs = sorted(
            [b for b in bit_rates if isinstance(b, dict)],
            key=lambda b: (0 if not b.get("is_h265") else -1, int(b.get("bit_rate") or 0)),
            reverse=True,
        )
        for br in sorted_brs:
            _collect_play_addr(br.get("play_addr"))

    return _rank_douyin_video_urls(raw_urls)


def _extract_aweme_item(html: str) -> Optional[Dict[str, Any]]:
    m = ROUTER_DATA_RE.search(html or "")
    if not m:
        return None
    try:
        data = json.loads(m.group(1))
    except Exception:
        return None
    loader = data.get("loaderData") or {}
    for v in loader.values():
        if isinstance(v, dict) and isinstance(v.get("videoInfoRes"), dict):
            items = v["videoInfoRes"].get("item_list") or []
            if items and isinstance(items[0], dict):
                return items[0]
    return None


def _fetch_amemv_detail(client: httpx.Client, aweme_id: str) -> Optional[Dict[str, Any]]:
    """Query Douyin amemv detail API (cookie-free): returns full Live Photo video tracks (clip_type=5) + p3-pc-sign JPEGs."""
    try:
        r = get_with_validated_redirects(
            client,
            "https://api.amemv.com/aweme/v1/aweme/detail/",
            allow_private=config.allow_private_urls,
            params={
                "aweme_id": aweme_id,
                "aid": "6383",
                "device_platform": "web",
                "version_code": "190500",
                "version_name": "19.5.0",
            },
            headers={
                "User-Agent": ANDROID_MOBILE_UA,
                "Accept": "application/json, text/plain, */*",
            },
        )
        if r.status_code != 200:
            return None
        body = r.json() or {}
        detail = body.get("aweme_detail")
        if isinstance(detail, dict) and (detail.get("images") or detail.get("video")):
            return detail
    except Exception:
        pass
    return None


def _fetch_slides_info(client: httpx.Client, aweme_id: str) -> Optional[Dict[str, Any]]:
    """Query Douyin slidesinfo API as secondary fallback."""
    api_urls = [
        f"https://www.iesdouyin.com/web/api/v2/aweme/slidesinfo/?aweme_ids=%5B{aweme_id}%5D&request_source=200",
        f"https://www.iesdouyin.com/web/api/v2/aweme/slidesinfo/?aweme_ids=%5B{aweme_id}%5D",
    ]
    for api_url in api_urls:
        try:
            r = get_with_validated_redirects(client, api_url, allow_private=config.allow_private_urls)
            if r.status_code != 200:
                continue
            body = r.json() or {}
            details = body.get("aweme_details") or []
            if isinstance(details, list) and details and isinstance(details[0], dict):
                return details[0]
        except Exception:
            continue
    return None


def _build_parse_result(safe_url: str, item: Dict[str, Any]) -> Optional[ParseResult]:
    aweme_id = str(item.get("aweme_id") or "").strip()
    desc = (item.get("desc") or "").strip() or (f"抖音作品 {aweme_id}" if aweme_id else "抖音作品")
    author_obj = item.get("author") or {}
    author = author_obj.get("nickname") if isinstance(author_obj, dict) else None
    sec_uid = str(author_obj.get("sec_uid") or "").strip() if isinstance(author_obj, dict) else ""
    author_uid = str(author_obj.get("uid") or "").strip() if isinstance(author_obj, dict) else ""
    author_url = f"https://www.douyin.com/user/{sec_uid}" if sec_uid else None
    author_avatar: Optional[str] = None
    if isinstance(author_obj, dict):
        for av_key in ("avatar_thumb", "avatar_medium", "avatar_larger"):
            av_obj = author_obj.get(av_key)
            if isinstance(av_obj, dict):
                av_urls = [x for x in (av_obj.get("url_list") or []) if isinstance(x, str) and x.startswith("http")]
                if av_urls:
                    ranked_av = _rank_douyin_image_urls(av_urls)
                    author_avatar = ranked_av[0]
                    break
    images_raw = item.get("images") or []

    # Image / Gallery / Live Photo note or slides post
    if isinstance(images_raw, list) and len(images_raw) > 0:
        items: List[ImageItem] = []
        live_count = 0
        for idx, img in enumerate(images_raw, start=1):
            if not isinstance(img, dict):
                continue
            urls = img.get("url_list") or []
            ranked = _rank_douyin_image_urls([x for x in urls if isinstance(x, str)])
            if not ranked:
                continue
            primary_url = ranked[0]
            ext = _infer_image_ext(primary_url, default="jpg")

            live_videos = _extract_live_video_urls(img)
            is_live = len(live_videos) > 0
            if is_live:
                live_count += 1

            items.append(
                ImageItem(
                    index=len(items) + 1,
                    url=primary_url,
                    preview_url=primary_url,
                    backup_urls=ranked[1:],
                    live_video_url=live_videos[0] if is_live else None,
                    live_video_backup_urls=live_videos[1:] if is_live else [],
                    is_live_photo=is_live,
                    filename=f"douyin_{aweme_id or 'note'}_{len(items) + 1:02d}.{ext}",
                    ext=ext,
                    width=img.get("width") if isinstance(img.get("width"), int) else None,
                    height=img.get("height") if isinstance(img.get("height"), int) else None,
                )
            )
        if items:
            return ParseResult(
                platform_code="douyin",
                media_kind="gallery" if len(items) > 1 else "image",
                engine="douyin-native",
                source_url=safe_url,
                external_id=aweme_id or None,
                title=desc,
                author=author,
                author_url=author_url,
                author_avatar=author_avatar,
                thumbnail_url=items[0].url,
                item_count=len(items),
                items=items,
                raw_summary={
                    "aweme_id": aweme_id,
                    "author_id": author_uid or None,
                    "author_sec_uid": sec_uid or None,
                    "type": "live_photo_note" if live_count > 0 else "image_note",
                    "item_count": len(items),
                    "has_live_photos": live_count > 0,
                    "live_photo_count": live_count,
                },
            )

    # Video post
    video = item.get("video") or {}
    play_addr = video.get("play_addr") or {}
    raw_play_urls = [
        x.replace("/playwm/", "/play/")
        for x in (play_addr.get("url_list") or [])
        if isinstance(x, str) and x.startswith("http")
    ]
    # Also collect highest-bitrate H.264 bit_rate streams if present
    bit_rates = video.get("bit_rate")
    if isinstance(bit_rates, list):
        sorted_brs = sorted(
            [b for b in bit_rates if isinstance(b, dict)],
            key=lambda b: (0 if not b.get("is_h265") else -1, int(b.get("bit_rate") or 0)),
            reverse=True,
        )
        for br in sorted_brs:
            for u in ((br.get("play_addr") or {}).get("url_list") or []):
                if isinstance(u, str) and u.startswith("http"):
                    raw_play_urls.append(u.replace("/playwm/", "/play/"))

    play_urls = _rank_douyin_video_urls(raw_play_urls)
    play_url = play_urls[0] if play_urls else None

    cover_list = (video.get("cover") or {}).get("url_list") or []
    ranked_covers = _rank_douyin_image_urls([x for x in cover_list if isinstance(x, str)])
    thumb = ranked_covers[0] if ranked_covers else None

    duration_ms = video.get("duration") or item.get("duration")
    duration_sec = (
        round(float(duration_ms) / 1000.0, 2)
        if isinstance(duration_ms, (int, float)) and duration_ms > 0
        else None
    )
    width = video.get("width") if isinstance(video.get("width"), int) else None
    height = video.get("height") if isinstance(video.get("height"), int) else None
    res_str = f"{width}x{height}" if width and height else None

    formats: List[VideoFormat] = []
    if play_url:
        formats.append(
            VideoFormat(
                format_id="best",
                ext="mp4",
                resolution=res_str,
                width=width,
                height=height,
                vcodec="h264",
                acodec="aac",
                format_note="无水印原画",
            )
        )

    return ParseResult(
        platform_code="douyin",
        media_kind="video",
        engine="douyin-native",
        source_url=safe_url,
        external_id=aweme_id or None,
        title=desc,
        author=author,
        author_url=author_url,
        author_avatar=author_avatar,
        thumbnail_url=thumb,
        duration_seconds=duration_sec,
        resolution=res_str,
        video_codec="h264",
        audio_codec="aac",
        item_count=1,
        formats=formats,
        raw_summary={
            "aweme_id": aweme_id,
            "author_id": author_uid or None,
            "author_sec_uid": sec_uid or None,
            "play_url": play_url,
            "backup_play_urls": play_urls[1:],
        },
    )


def _fetch_douyin_detail_by_id(client: httpx.Client, aweme_id: str) -> Optional[Dict[str, Any]]:
    """Try api.amemv.com first (preserves ALL Live Photo video tracks + fast p3-pc-sign JPEGs), then slidesinfo."""
    detail = _fetch_amemv_detail(client, aweme_id)
    if detail:
        return detail
    return _fetch_slides_info(client, aweme_id)


def _parse_douyin_native(url: str) -> Optional[ParseResult]:
    cleaned = _extract_url(url)
    safe_url = validate_external_url(cleaned, allow_private=config.allow_private_urls)

    with httpx.Client(
        follow_redirects=False,
        timeout=httpx.Timeout(18.0, connect=8.0),
        headers={"User-Agent": MOBILE_UA},
    ) as client:
        aweme_id = _extract_aweme_id(safe_url)
        initial_html = ""
        final_url = safe_url

        # Resolve short share links (v.douyin.com) quickly via redirect location first
        host = (urlparse(safe_url).hostname or "").lower()
        if not aweme_id and host == "v.douyin.com":
            try:
                r_loc = request_capped(client, "GET", safe_url, max_bytes=65536, truncate=True)
                loc = r_loc.headers.get("location") or ""
                if loc:
                    # Validate the redirect target before trusting it (SSRF).
                    final_url = validate_external_url(
                        urljoin(safe_url, loc), allow_private=config.allow_private_urls
                    )
                    aweme_id = _extract_aweme_id(final_url)
            except Exception:
                pass

        # 1. Prefer api.amemv.com / slidesinfo first: returns full Live Photo video tracks + fast p3-pc-sign JPEG URLs
        if aweme_id:
            detail_item = _fetch_douyin_detail_by_id(client, aweme_id)
            if detail_item:
                res = _build_parse_result(safe_url, detail_item)
                if res is not None:
                    return res

        # 2. Fetch the target URL (or resolved URL) to extract SSR window._ROUTER_DATA
        r = get_with_validated_redirects(client, safe_url, allow_private=config.allow_private_urls)
        if r.status_code == 200:
            final_url = str(r.url)
            initial_html = r.text
            if not aweme_id:
                aweme_id = _extract_aweme_id(final_url)
                if aweme_id:
                    detail_item = _fetch_douyin_detail_by_id(client, aweme_id)
                    if detail_item:
                        res = _build_parse_result(safe_url, detail_item)
                        if res is not None:
                            return res

        item = _extract_aweme_item(initial_html)

        # 3. Retry clean share/note and share/video routes (Douyin SSR occasionally omits videoInfoRes on first try)
        if not item and aweme_id:
            routes = [
                f"https://www.iesdouyin.com/share/note/{aweme_id}/",
                f"https://www.iesdouyin.com/share/video/{aweme_id}/",
            ]
            for route in (routes[0], routes[1], routes[0]):
                try:
                    r_alt = get_with_validated_redirects(client, route, allow_private=config.allow_private_urls)
                    if r_alt.status_code == 200:
                        item = _extract_aweme_item(r_alt.text)
                        if item:
                            break
                except Exception:
                    continue

        if not item:
            return None

        return _build_parse_result(safe_url, item)


class DouyinVideoAdapter(BasePlatformAdapter):
    code = "douyin"
    name = "Douyin"
    media_type = "video"
    engine_name = "douyin-native"
    version = "1.4.0"
    domains = ["douyin.com", "v.douyin.com", "iesdouyin.com"]
    capabilities = {
        "video_parse": True,
        "video_download": True,
        "image_parse": True,
        "live_photo_parse": True,
        "cover": True,
        "cookie_recommended": True,
    }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        try:
            # Total deadline across the native adapter's chained requests;
            # the yt-dlp fallback below keeps its own subprocess timeout.
            with deadline_scope(config.parse_timeout_seconds):
                native = _parse_douyin_native(url)
            if native is not None:
                return native
        except Exception:
            pass
        return self.ytdlp.parse_video(_extract_url(url), platform_code=self.code, cookie_file=cookie_file)
