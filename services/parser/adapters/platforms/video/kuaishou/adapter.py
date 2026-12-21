from __future__ import annotations

import json
import os
import re
import socket
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import parse_qs, urlparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import (
    PLATFORM_COOKIE_DOMAINS,
    CookieEntry,
    build_cookie_header,
    build_cookie_jar,
    parse_cookie_file_with_domains,
)
from app.security import (
    deadline_scope,
    get_with_validated_redirects,
    is_blocked_ip,
    request_capped,
    send_capped,
    validate_external_url,
)
from schemas.models import ImageItem, ParseResult, VideoFormat

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)
MOBILE_UA = (
    "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) "
    "AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)
URL_RE = re.compile(r"https?://[^\s<>\"']+")
INIT_STATE_RE = re.compile(r"window\.INIT_STATE\s*=\s*(\{.*?\})\s*;?\s*</script>", re.S)
PHOTO_ID_RE = re.compile(r"/(?:short-video|photo|fw/photo|fw/long-video|video)/([A-Za-z0-9_\-]+)")


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _extract_photo_id(url: str) -> Optional[str]:
    parsed = urlparse(url)
    qs = parse_qs(parsed.query or "")
    for key in ("photoId", "photo_id"):
        vals = qs.get(key)
        if vals and vals[0].strip():
            return vals[0].strip()
    m = PHOTO_ID_RE.search(parsed.path or "")
    if m:
        return m.group(1)
    return None


def _has_proxy_env() -> bool:
    return any(
        os.environ.get(k)
        for k in ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy")
    )


def _infer_image_ext(url: str, default: str = "jpg") -> str:
    clean_path = (url or "").split("?")[0].lower()
    for cand_ext in ("jpeg", "jpg", "png", "webp", "gif"):
        if clean_path.endswith("." + cand_ext):
            return "jpg" if cand_ext == "jpeg" else cand_ext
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


def _rank_image_urls(urls: List[str]) -> List[str]:
    """Deduplicate image URLs and prefer non-webp (.jpg/.jpeg/.png) for broadest iOS compatibility."""
    unique = _dedupe_urls(urls)

    def _score(u: str) -> Tuple[int, int]:
        ext = _infer_image_ext(u, default="")
        is_webp = 1 if ext == "webp" else 0
        # Prefer standard jpg/png over webp; preserve original order as tiebreaker
        return (is_webp, 0)

    return sorted(unique, key=_score)


def _all_http_urls(entries: Any) -> List[str]:
    out: List[str] = []
    if isinstance(entries, str):
        if entries.startswith(("http://", "https://")):
            out.append(entries.strip())
    elif isinstance(entries, dict):
        for key in ("url", "src", "playUrl", "videoUrl", "videoSrc", "livePhotoUrl", "live_photo_url", "photoUrl"):
            val = entries.get(key)
            if isinstance(val, str) and val.startswith(("http://", "https://")):
                out.append(val.strip())
        for key in ("url_list", "urlList", "urls", "backupUrl", "backupUrls", "mainMvUrls", "videoUrls"):
            val = entries.get(key)
            if val:
                out.extend(_all_http_urls(val))
    elif isinstance(entries, list):
        for entry in entries:
            out.extend(_all_http_urls(entry))
    return _dedupe_urls(out)


def _first_http_url(entries: Any) -> Optional[str]:
    urls = _all_http_urls(entries)
    return urls[0] if urls else None


def _normalize_cdn_hosts(raw_cdns: Any, defaults: Optional[List[str]] = None) -> List[str]:
    hosts: List[str] = []
    items = raw_cdns if isinstance(raw_cdns, list) else ([raw_cdns] if raw_cdns else [])
    for entry in items:
        host = ""
        if isinstance(entry, dict):
            host = str(entry.get("cdn") or entry.get("host") or entry.get("url") or "").strip()
        elif isinstance(entry, str):
            host = entry.strip()
        if not host:
            continue
        if not host.startswith(("http://", "https://")):
            host = f"https://{host}"
        host = host.rstrip("/")
        if host not in hosts:
            hosts.append(host)
    if not hosts and defaults:
        for d in defaults:
            h = d if d.startswith(("http://", "https://")) else f"https://{d}"
            h = h.rstrip("/")
            if h not in hosts:
                hosts.append(h)
    return hosts


def _expand_path_with_cdns(path: str, cdn_hosts: List[str]) -> List[str]:
    p = (path or "").strip()
    if not p:
        return []
    if p.startswith(("http://", "https://")):
        return [p]
    rel = p.lstrip("/")
    return [f"{host}/{rel}" for host in cdn_hosts if host]


def _extract_state_sections(
    html: str,
) -> Tuple[Optional[Dict[str, Any]], Optional[Dict[str, Any]], Optional[Dict[str, Any]], Optional[Dict[str, Any]]]:
    """Return (state_entry, photo_dict, atlas_dict, single_dict) from mobile share page window.INIT_STATE."""
    m = INIT_STATE_RE.search(html or "")
    if not m:
        return None, None, None, None
    try:
        state = json.loads(m.group(1))
    except Exception:
        return None, None, None, None
    if not isinstance(state, dict):
        return None, None, None, None

    state_entry: Optional[Dict[str, Any]] = None
    photo_dict: Optional[Dict[str, Any]] = None
    atlas_dict: Optional[Dict[str, Any]] = None
    single_dict: Optional[Dict[str, Any]] = None

    for val in state.values():
        if not isinstance(val, dict):
            continue
        if isinstance(val.get("photo"), dict) and photo_dict is None:
            state_entry = val
            photo_dict = val["photo"]
        if isinstance(val.get("atlas"), dict) and atlas_dict is None:
            atlas_dict = val["atlas"]
        if isinstance(val.get("single"), dict) and single_dict is None:
            single_dict = val["single"]

    if photo_dict:
        if atlas_dict is None and isinstance(photo_dict.get("atlas"), dict):
            atlas_dict = photo_dict["atlas"]
        ext_params = photo_dict.get("ext_params")
        if isinstance(ext_params, dict):
            if atlas_dict is None and isinstance(ext_params.get("atlas"), dict):
                atlas_dict = ext_params["atlas"]
            if single_dict is None and isinstance(ext_params.get("single"), dict):
                single_dict = ext_params["single"]

    return state_entry, photo_dict, atlas_dict, single_dict


def _extract_live_video_urls_from_obj(obj: Any, video_cdn_hosts: List[str]) -> List[str]:
    """Extract Live Photo motion video URLs from any Kuaishou atlas item, livePhoto object, or photo dict."""
    if not obj:
        return []
    urls: List[str] = []

    if isinstance(obj, str):
        s = obj.strip()
        if s.startswith(("http://", "https://")):
            urls.append(s)
        elif s and any(s.lower().split("?")[0].endswith(ext) for ext in (".mp4", ".mov", ".m4v")):
            urls.extend(_expand_path_with_cdns(s, video_cdn_hosts))
        return _dedupe_urls(urls)

    if isinstance(obj, list):
        for elem in obj:
            urls.extend(_extract_live_video_urls_from_obj(elem, video_cdn_hosts))
        return _dedupe_urls(urls)

    if not isinstance(obj, dict):
        return []

    # Direct video URL fields commonly used in Kuaishou live photo / atlas entries
    for key in (
        "livePhotoUrl",
        "live_photo_url",
        "videoUrl",
        "videoSrc",
        "liveVideoUrl",
        "live_video_url",
        "motionUrl",
        "mvUrl",
        "playUrl",
        "photoUrl",
    ):
        val = obj.get(key)
        if isinstance(val, str) and val.strip():
            urls.extend(_expand_path_with_cdns(val.strip(), video_cdn_hosts))
        elif isinstance(val, (list, dict)):
            urls.extend(_all_http_urls(val))

    for key in ("mainMvUrls", "videoUrls", "livePhotoUrls", "liveVideoUrls", "playUrls", "backupUrl", "backupUrls"):
        val = obj.get(key)
        if val:
            urls.extend(_all_http_urls(val))

    # Nested manifest
    if isinstance(obj.get("manifest"), dict):
        manifest_url, _ = _select_best_mp4_from_manifest(obj["manifest"])
        if manifest_url:
            urls.append(manifest_url)

    # Nested livePhoto / video dicts
    for nested_key in (
        "livePhoto",
        "live_photo",
        "livePhotoVideo",
        "livePhotoDetail",
        "motionPhoto",
        "video",
        "liveVideo",
        "motion",
    ):
        nested = obj.get(nested_key)
        if isinstance(nested, (dict, list, str)):
            nested_cdns = video_cdn_hosts
            if isinstance(nested, dict):
                extra_cdns = _normalize_cdn_hosts(nested.get("cdnList") or nested.get("cdn") or nested.get("videoCdnList"))
                if extra_cdns:
                    nested_cdns = extra_cdns + [h for h in video_cdn_hosts if h not in extra_cdns]
            urls.extend(_extract_live_video_urls_from_obj(nested, nested_cdns))

    return _dedupe_urls(urls)


def _extract_parallel_live_videos(
    idx: int,
    containers: List[Optional[Dict[str, Any]]],
    video_cdn_hosts: List[str],
) -> List[str]:
    """Check parallel arrays (e.g. atlas.livePhotos[idx], atlas.videoList[idx], photo.livePhotos[idx])."""
    for container in containers:
        if not isinstance(container, dict):
            continue
        for key in (
            "livePhotos",
            "livePhotoList",
            "livePhotoUrls",
            "livePhotoVideos",
            "videoList",
            "videos",
            "motionList",
            "motionVideos",
            "live_photos",
        ):
            arr = container.get(key)
            if isinstance(arr, list) and idx < len(arr):
                found = _extract_live_video_urls_from_obj(arr[idx], video_cdn_hosts)
                if found:
                    return found
            elif isinstance(arr, dict):
                # Sometimes keyed by string index "0", "1", ...
                for k_cand in (str(idx), str(idx + 1)):
                    if k_cand in arr:
                        found = _extract_live_video_urls_from_obj(arr[k_cand], video_cdn_hosts)
                        if found:
                            return found
    return []


def _build_atlas_result(
    safe_url: str,
    photo_id: str,
    title: str,
    author: Optional[str],
    atlas: Dict[str, Any],
    photo: Optional[Dict[str, Any]] = None,
    state_entry: Optional[Dict[str, Any]] = None,
) -> Optional[ParseResult]:
    raw_list = atlas.get("list") or atlas.get("imageList") or atlas.get("photos") or []
    if not isinstance(raw_list, list) or not raw_list:
        return None

    cdn_hosts = _normalize_cdn_hosts(
        atlas.get("cdnList") or atlas.get("cdn"),
        defaults=["tx2.a.yximgs.com", "p2.a.yximgs.com"],
    )
    video_cdn_hosts = _normalize_cdn_hosts(
        atlas.get("videoCdnList") or atlas.get("musicCdnList") or atlas.get("cdnList") or atlas.get("cdn"),
        defaults=["txmov2.a.kwimgs.com", "tymov2.a.kwimgs.com", "tx2.a.yximgs.com"],
    )
    ext_params = photo.get("ext_params") if isinstance(photo, dict) and isinstance(photo.get("ext_params"), dict) else None
    parallel_containers = [atlas, photo, ext_params, state_entry]

    sizes = atlas.get("size") if isinstance(atlas.get("size"), list) else []
    items: List[ImageItem] = []
    live_count = 0

    for idx, entry in enumerate(raw_list):
        img_candidates: List[str] = []
        live_video_candidates: List[str] = []
        w = h = None

        if isinstance(entry, str):
            img_candidates.extend(_expand_path_with_cdns(entry, cdn_hosts))
        elif isinstance(entry, dict):
            for k in ("url", "path", "imageUrl", "picUrl", "coverUrl"):
                val = entry.get(k)
                if isinstance(val, str) and val.strip():
                    img_candidates.extend(_expand_path_with_cdns(val, cdn_hosts))
            for k in ("urls", "urlList", "coverUrls"):
                if entry.get(k):
                    img_candidates.extend(_all_http_urls(entry[k]))
            if isinstance(entry.get("width"), int):
                w = entry["width"]
            elif isinstance(entry.get("w"), int):
                w = entry["w"]
            if isinstance(entry.get("height"), int):
                h = entry["height"]
            elif isinstance(entry.get("h"), int):
                h = entry["h"]
            live_video_candidates.extend(_extract_live_video_urls_from_obj(entry, video_cdn_hosts))

        if not live_video_candidates:
            live_video_candidates.extend(_extract_parallel_live_videos(idx, parallel_containers, video_cdn_hosts))

        ranked_imgs = _rank_image_urls(img_candidates)
        if not ranked_imgs:
            continue

        if (w is None or h is None) and idx < len(sizes) and isinstance(sizes[idx], dict):
            if w is None and isinstance(sizes[idx].get("w"), int):
                w = sizes[idx]["w"]
            if h is None and isinstance(sizes[idx].get("h"), int):
                h = sizes[idx]["h"]

        primary_img = ranked_imgs[0]
        ext = _infer_image_ext(primary_img, default="jpg")
        is_live = len(live_video_candidates) > 0
        if is_live:
            live_count += 1

        items.append(
            ImageItem(
                index=len(items) + 1,
                url=primary_img,
                preview_url=primary_img,
                backup_urls=ranked_imgs[1:],
                live_video_url=live_video_candidates[0] if is_live else None,
                live_video_backup_urls=live_video_candidates[1:] if is_live else [],
                is_live_photo=is_live,
                filename=f"kuaishou_{photo_id or 'atlas'}_{len(items) + 1:02d}.{ext}",
                ext=ext,
                width=w,
                height=h,
            )
        )

    if not items:
        return None
    author_id = str(
        photo.get("userEid")
        or photo.get("userId")
        or (state_entry.get("author", {}).get("id") if isinstance(state_entry, dict) and isinstance(state_entry.get("author"), dict) else "")
        or ""
    ).strip()
    author_url = f"https://www.kuaishou.com/profile/{author_id}" if author_id else None
    author_avatar = _first_http_url(photo.get("headUrl")) or _first_http_url(photo.get("headUrls")) or (
        _first_http_url(state_entry.get("author", {}).get("headerUrl"))
        if isinstance(state_entry, dict) and isinstance(state_entry.get("author"), dict)
        else None
    )
    return ParseResult(
        platform_code="kuaishou",
        media_kind="gallery" if len(items) > 1 else "image",
        engine="kuaishou-native",
        source_url=safe_url,
        external_id=photo_id or None,
        title=title,
        author=author,
        author_url=author_url,
        author_avatar=author_avatar,
        thumbnail_url=items[0].url,
        item_count=len(items),
        items=items,
        raw_summary={
            "photo_id": photo_id,
            "author_id": author_id or None,
            "type": "live_atlas" if live_count > 0 else "atlas",
            "item_count": len(items),
            "has_live_photos": live_count > 0,
            "live_photo_count": live_count,
        },
    )


def _build_single_picture_result(
    safe_url: str,
    photo_id: str,
    title: str,
    author: Optional[str],
    photo: Dict[str, Any],
    single_dict: Optional[Dict[str, Any]] = None,
    state_entry: Optional[Dict[str, Any]] = None,
    live_video_urls: Optional[List[str]] = None,
) -> Optional[ParseResult]:
    ext_params = photo.get("ext_params") if isinstance(photo.get("ext_params"), dict) else {}
    img_candidates: List[str] = []
    for key in ("coverUrls", "coverUrl", "webpCoverUrls", "imageUrls", "photoUrls"):
        if photo.get(key):
            img_candidates.extend(_all_http_urls(photo[key]))

    if isinstance(single_dict, dict):
        single_cdns = _normalize_cdn_hosts(
            single_dict.get("cdnList") or single_dict.get("cdn"),
            defaults=["p2.a.yximgs.com", "tx2.a.yximgs.com"],
        )
        for key in ("url", "path", "imageUrl", "coverUrl"):
            val = single_dict.get(key)
            if isinstance(val, str) and val.strip():
                img_candidates.extend(_expand_path_with_cdns(val, single_cdns))
        if isinstance(single_dict.get("list"), list):
            for entry in single_dict["list"]:
                if isinstance(entry, str):
                    img_candidates.extend(_expand_path_with_cdns(entry, single_cdns))
                elif isinstance(entry, dict):
                    p = str(entry.get("url") or entry.get("path") or "").strip()
                    if p:
                        img_candidates.extend(_expand_path_with_cdns(p, single_cdns))

    ranked_imgs = _rank_image_urls(img_candidates)
    if not ranked_imgs:
        return None

    w = photo.get("width") if isinstance(photo.get("width"), int) else (ext_params.get("w") if isinstance(ext_params.get("w"), int) else None)
    h = photo.get("height") if isinstance(photo.get("height"), int) else (ext_params.get("h") if isinstance(ext_params.get("h"), int) else None)
    primary_img = ranked_imgs[0]
    ext = _infer_image_ext(primary_img, default="jpg")

    live_videos = _dedupe_urls(live_video_urls or [])
    if not live_videos:
        video_cdns = _normalize_cdn_hosts(
            (single_dict.get("videoCdnList") if isinstance(single_dict, dict) else None)
            or (single_dict.get("musicCdnList") if isinstance(single_dict, dict) else None),
            defaults=["txmov2.a.kwimgs.com", "tymov2.a.kwimgs.com"],
        )
        for source in (photo.get("livePhoto"), ext_params.get("livePhoto"), single_dict, state_entry.get("livePhoto") if isinstance(state_entry, dict) else None):
            if source:
                live_videos.extend(_extract_live_video_urls_from_obj(source, video_cdns))
        live_videos = _dedupe_urls(live_videos)

    is_live = len(live_videos) > 0
    item = ImageItem(
        index=1,
        url=primary_img,
        preview_url=primary_img,
        backup_urls=ranked_imgs[1:],
        live_video_url=live_videos[0] if is_live else None,
        live_video_backup_urls=live_videos[1:] if is_live else [],
        is_live_photo=is_live,
        filename=f"kuaishou_{photo_id or 'image'}_01.{ext}",
        ext=ext,
        width=w,
        height=h,
    )
    author_id = str(
        photo.get("userEid")
        or photo.get("userId")
        or (state_entry.get("author", {}).get("id") if isinstance(state_entry, dict) and isinstance(state_entry.get("author"), dict) else "")
        or ""
    ).strip()
    author_url = f"https://www.kuaishou.com/profile/{author_id}" if author_id else None
    author_avatar = _first_http_url(photo.get("headUrl")) or _first_http_url(photo.get("headUrls")) or (
        _first_http_url(state_entry.get("author", {}).get("headerUrl"))
        if isinstance(state_entry, dict) and isinstance(state_entry.get("author"), dict)
        else None
    )
    return ParseResult(
        platform_code="kuaishou",
        media_kind="image",
        engine="kuaishou-native",
        source_url=safe_url,
        external_id=photo_id or None,
        title=title,
        author=author,
        author_url=author_url,
        author_avatar=author_avatar,
        thumbnail_url=primary_img,
        resolution=f"{w}x{h}" if w and h else None,
        item_count=1,
        items=[item],
        raw_summary={
            "photo_id": photo_id,
            "author_id": author_id or None,
            "type": "live_photo" if is_live else "single_picture",
            "item_count": 1,
            "has_live_photos": is_live,
            "live_photo_count": 1 if is_live else 0,
        },
    )


def _select_best_mp4_from_manifest(manifest: Any) -> Tuple[Optional[str], List[VideoFormat]]:
    formats: List[VideoFormat] = []
    candidates: List[Tuple[int, int, str]] = []
    if not isinstance(manifest, dict):
        return None, formats
    adapt_sets = manifest.get("adaptationSet") or []
    if isinstance(adapt_sets, dict):
        adapt_sets = [adapt_sets]
    for aset in adapt_sets if isinstance(adapt_sets, list) else []:
        if not isinstance(aset, dict):
            continue
        reps = aset.get("representation") or []
        for idx, rep in enumerate(reps if isinstance(reps, list) else []):
            if not isinstance(rep, dict):
                continue
            u = rep.get("url")
            if not isinstance(u, str) or not u.startswith(("http://", "https://")):
                u = _first_http_url(rep.get("backupUrl"))
            if not u:
                continue
            w = rep.get("width") if isinstance(rep.get("width"), int) else None
            h = rep.get("height") if isinstance(rep.get("height"), int) else None
            bitrate = rep.get("maxBitrate") or rep.get("avgBitrate") or 0
            bitrate_int = int(bitrate) if isinstance(bitrate, (int, float)) else 0
            label = str(rep.get("qualityLabel") or rep.get("qualityType") or f"v{idx}").strip()
            res_str = f"{w}x{h}" if w and h else None
            is_h265 = 1 if ("h265" in u.lower() or "hevc" in label.lower()) else 0
            candidates.append((0 if not is_h265 else -1, bitrate_int, u))
            formats.append(
                VideoFormat(
                    format_id=str(rep.get("id") or f"ks_{idx}"),
                    ext="mp4",
                    resolution=res_str,
                    width=w,
                    height=h,
                    vcodec="hevc" if is_h265 else "h264",
                    acodec="aac",
                    tbr=round(bitrate_int / 1000.0, 1) if bitrate_int > 0 else None,
                    format_note=label,
                )
            )
    if candidates:
        candidates.sort(key=lambda x: (x[0], x[1]), reverse=True)
        return candidates[0][2], formats
    return None, formats


def _parse_via_mobile_share(
    safe_url: str,
    cookies: Optional[httpx.Cookies] = None,
) -> Tuple[Optional[ParseResult], Optional[str], Optional[str]]:
    """Parse Kuaishou video, single picture, atlas, or Live Photo via mobile share page window.INIT_STATE."""
    target_url = safe_url
    initial_pid = _extract_photo_id(safe_url)
    initial_uid = _extract_user_id(safe_url)
    host = (urlparse(safe_url).hostname or "").lower()
    if initial_pid and host in ("www.kuaishou.com", "kuaishou.com"):
        target_url = f"https://v.m.chenzhongtech.com/fw/photo/{initial_pid}"

    with httpx.Client(
        follow_redirects=False,
        timeout=httpx.Timeout(18.0, connect=10.0),
        headers={"User-Agent": MOBILE_UA, "Referer": "https://v.kuaishou.com/"},
        cookies=cookies or None,
    ) as client:
        r = get_with_validated_redirects(client, target_url, allow_private=config.allow_private_urls)
        final_url = str(r.url)
        pid = _extract_photo_id(final_url) or initial_pid
        uid = _extract_user_id(final_url) or initial_uid

        # Normalize /fw/long-video/ -> /fw/photo/ if INIT_STATE is missing
        if r.status_code == 200 and (urlparse(final_url).path or "").startswith("/fw/long-video/"):
            _, p_check, a_check, _ = _extract_state_sections(r.text)
            if not p_check and not a_check:
                r = get_with_validated_redirects(
                    client,
                    final_url.replace("/fw/long-video/", "/fw/photo/"),
                    allow_private=config.allow_private_urls,
                )

        if r.status_code != 200:
            return None, pid, uid

        state_entry, photo, atlas, single_dict = _extract_state_sections(r.text)
        if not photo and not atlas:
            return None, pid, uid

        photo = photo or {}
        photo_id = str(photo.get("photoId") or pid or "").strip()
        uid = str(photo.get("userEid") or photo.get("userId") or uid or "").strip() or None
        caption = str(photo.get("caption") or "").strip() or (f"快手作品 {photo_id}" if photo_id else "快手作品")
        author = str(photo.get("userName") or "").strip() or None

        # 1. Multi-image atlas (including atlas with Live Photos)
        if atlas:
            atlas_res = _build_atlas_result(
                safe_url, photo_id, caption, author, atlas, photo=photo, state_entry=state_entry
            )
            if atlas_res is not None:
                return atlas_res, photo_id, uid

        # 2. Extract video URLs if present (used either for normal video OR Live Photo motion track)
        main_mv_urls = _all_http_urls(photo.get("mainMvUrls")) + _all_http_urls(photo.get("photoUrl"))
        manifest_url, formats = _select_best_mp4_from_manifest(photo.get("manifest"))
        if manifest_url:
            main_mv_urls.append(manifest_url)
        video_urls = _dedupe_urls(main_mv_urls)

        photo_type = str(photo.get("photoType") or "").strip().upper()
        is_single_flag = bool(photo.get("singlePicture")) or single_dict is not None or photo_type in (
            "SINGLE_PICTURE",
            "PICTURE",
            "IMAGE",
        )
        is_live_photo_type = (
            "LIVE_PHOTO" in photo_type
            or "LIVEPHOTO" in photo_type
            or bool(photo.get("livePhoto"))
            or bool((photo.get("ext_params") or {}).get("livePhoto"))
            or bool(state_entry and state_entry.get("livePhoto"))
        )

        # 3. Single picture or Single Live Photo (also fallback if no video URL exists at all)
        if is_live_photo_type or is_single_flag or not video_urls:
            single_live_videos = video_urls if (is_live_photo_type or (is_single_flag and video_urls)) else []
            single_res = _build_single_picture_result(
                safe_url,
                photo_id,
                caption,
                author,
                photo,
                single_dict=single_dict,
                state_entry=state_entry,
                live_video_urls=single_live_videos,
            )
            if single_res is not None:
                return single_res, photo_id, uid

        if not video_urls:
            return None, photo_id, uid

        play_url = video_urls[0]
        thumb = _first_http_url(photo.get("coverUrls")) or _first_http_url(photo.get("webpCoverUrls"))
        width = photo.get("width") if isinstance(photo.get("width"), int) else None
        height = photo.get("height") if isinstance(photo.get("height"), int) else None
        res_str = f"{width}x{height}" if width and height else None
        duration_ms = photo.get("duration")
        duration_sec = (
            round(float(duration_ms) / 1000.0, 2)
            if isinstance(duration_ms, (int, float)) and duration_ms > 0
            else None
        )
        if not formats:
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

        ks_author_id = str(photo.get("userEid") or photo.get("userId") or uid or "").strip()
        ks_author_url = f"https://www.kuaishou.com/profile/{ks_author_id}" if ks_author_id else None
        ks_author_avatar = _first_http_url(photo.get("headUrl")) or _first_http_url(photo.get("headUrls"))
        return (
            ParseResult(
                platform_code="kuaishou",
                media_kind="video",
                engine="kuaishou-native",
                source_url=safe_url,
                external_id=photo_id or None,
                title=caption,
                author=author,
                author_url=ks_author_url,
                author_avatar=ks_author_avatar,
                thumbnail_url=thumb,
                duration_seconds=duration_sec,
                resolution=res_str,
                video_codec="h264",
                audio_codec="aac",
                item_count=1,
                formats=formats,
                raw_summary={
                    "photo_id": photo_id,
                    "author_id": ks_author_id or None,
                    "play_url": play_url,
                    "backup_play_urls": video_urls[1:],
                },
            ),
            photo_id,
            uid,
        )


def _query_www_graphql_detail(photo_id: str, entries: List[CookieEntry]) -> Optional[Dict[str, Any]]:
    jar = build_cookie_jar(entries, PLATFORM_COOKIE_DOMAINS["kuaishou"])
    payload = {
        "operationName": "visionVideoDetail",
        "variables": {"photoId": photo_id, "page": "detail"},
        "query": (
            "query visionVideoDetail($photoId: String, $page: String) { "
            "visionVideoDetail(photoId: $photoId, page: $page) { "
            "status type author { id name headerUrl } "
            "photo { id duration caption likeCount coverUrl photoUrl "
            "manifest { adaptationSet { representation { url backupUrl qualityLabel width height maxBitrate } } } } "
            "} }"
        ),
    }
    headers = {
        "User-Agent": PC_UA,
        "Referer": f"https://www.kuaishou.com/short-video/{photo_id}",
        "Origin": "https://www.kuaishou.com",
        "Content-Type": "application/json",
    }

    def _parse_json(r: httpx.Response) -> Optional[Dict[str, Any]]:
        if r.status_code != 200:
            return None
        body = r.json() or {}
        detail = (body.get("data") or {}).get("visionVideoDetail")
        return detail if isinstance(detail, dict) else None

    if not _has_proxy_env():
        try:
            infos = socket.getaddrinfo("www.kuaishou.com", 443, family=socket.AF_INET, type=socket.SOCK_STREAM)
            resolved = list(dict.fromkeys(info[4][0] for info in infos))
        except OSError:
            resolved = []
        # DNS-rebinding guard: never dial a private/metadata address.
        ips = [ip for ip in resolved if not is_blocked_ip(ip)]
        if resolved and not ips:
            return None
        # Pinned-IP URL host cannot match the domain-bound jar; destination is
        # pinned by the filtered IP + SNI/Host, so pass www cookies explicitly.
        cookie_header = build_cookie_header(entries, "www.kuaishou.com", PLATFORM_COOKIE_DOMAINS["kuaishou"])
        for ip in ips[:4]:
            try:
                with httpx.Client(
                    follow_redirects=False,
                    timeout=httpx.Timeout(6.0, connect=2.5),
                    cookies=jar,
                ) as c:
                    req = c.build_request(
                        "POST",
                        f"https://{ip}/graphql",
                        headers={
                            **headers,
                            "Host": "www.kuaishou.com",
                            **({"Cookie": cookie_header} if cookie_header else {}),
                        },
                        json=payload,
                        extensions={"sni_hostname": "www.kuaishou.com"},
                    )
                    res = _parse_json(send_capped(c, req))
                    if res is not None:
                        return res
            except (httpx.TimeoutException, httpx.ConnectError):
                continue
        if ips:
            return None

    try:
        with httpx.Client(
            follow_redirects=False,
            timeout=httpx.Timeout(8.0, connect=3.5),
            cookies=jar,
        ) as c:
            return _parse_json(request_capped(c, "POST", "https://www.kuaishou.com/graphql", headers=headers, json=payload))
    except Exception:
        return None


def _parse_via_www_graphql(safe_url: str, photo_id: str, cookie_file: Optional[str]) -> Optional[ParseResult]:
    entries = parse_cookie_file_with_domains(cookie_file)
    if not entries:
        return None
    detail = _query_www_graphql_detail(photo_id, entries)
    if not detail:
        return None
    photo = detail.get("photo") or {}
    author_obj = detail.get("author") or {}
    if not isinstance(photo, dict):
        return None

    pid = str(photo.get("id") or photo_id).strip()
    caption = str(photo.get("caption") or "").strip() or f"快手作品 {pid}"
    author = str(author_obj.get("name") or "").strip() or None if isinstance(author_obj, dict) else None
    gql_author_id = str(author_obj.get("id") or "").strip() if isinstance(author_obj, dict) else ""
    gql_author_url = f"https://www.kuaishou.com/profile/{gql_author_id}" if gql_author_id else None
    gql_author_avatar = _first_http_url(author_obj.get("headerUrl")) if isinstance(author_obj, dict) else None
    thumb = _first_http_url(photo.get("coverUrl"))
    manifest_url, formats = _select_best_mp4_from_manifest(photo.get("manifest"))
    video_urls = _dedupe_urls(_all_http_urls(photo.get("photoUrl")) + ([manifest_url] if manifest_url else []))

    if not video_urls:
        # GraphQL fallback for single-picture posts when photoUrl/manifest is empty
        if thumb:
            ext = _infer_image_ext(thumb, default="jpg")
            return ParseResult(
                platform_code="kuaishou",
                media_kind="image",
                engine="kuaishou-native",
                source_url=safe_url,
                external_id=pid or None,
                title=caption,
                author=author,
                author_url=gql_author_url,
                thumbnail_url=thumb,
                item_count=1,
                items=[
                    ImageItem(
                        index=1,
                        url=thumb,
                        preview_url=thumb,
                        filename=f"kuaishou_{pid or 'image'}_01.{ext}",
                        ext=ext,
                    )
                ],
                raw_summary={"photo_id": pid, "author_id": gql_author_id or None, "type": "single_picture", "item_count": 1},
            )
        return None

    play_url = video_urls[0]
    duration_ms = photo.get("duration")
    duration_sec = (
        round(float(duration_ms) / 1000.0, 2)
        if isinstance(duration_ms, (int, float)) and duration_ms > 0
        else None
    )
    res_str = formats[0].resolution if formats else None
    if not formats:
        formats.append(
            VideoFormat(
                format_id="best",
                ext="mp4",
                resolution=res_str,
                vcodec="h264",
                acodec="aac",
                format_note="无水印原画",
            )
        )

    return ParseResult(
        platform_code="kuaishou",
        media_kind="video",
        engine="kuaishou-native",
        source_url=safe_url,
        external_id=pid or None,
        title=caption,
        author=author,
        author_url=gql_author_url,
        author_avatar=gql_author_avatar,
        thumbnail_url=thumb,
        duration_seconds=duration_sec,
        resolution=res_str,
        video_codec="h264",
        audio_codec="aac",
        item_count=1,
        formats=formats,
        raw_summary={"photo_id": pid, "author_id": gql_author_id or None, "play_url": play_url, "backup_play_urls": video_urls[1:]},
    )


def _extract_user_id(url: str) -> Optional[str]:
    parsed = urlparse(url or "")
    qs = parse_qs(parsed.query or "")
    for key in ("userId", "principalId", "user_id"):
        vals = qs.get(key)
        if vals and vals[0].strip():
            return vals[0].strip()
    return None


def _parse_via_live_feedbyid(
    safe_url: str,
    photo_id: str,
    user_id: Optional[str],
    cookies: Optional[httpx.Cookies] = None,
) -> Optional[ParseResult]:
    """Cookie-free fallback via live.kuaishou.com/live_api/profile/feedbyid."""
    if not photo_id or not user_id:
        return None
    try:
        with httpx.Client(
            follow_redirects=False,
            timeout=httpx.Timeout(12.0, connect=6.0),
            cookies=cookies or None,
        ) as client:
            r = get_with_validated_redirects(
                client,
                "https://live.kuaishou.com/live_api/profile/feedbyid",
                allow_private=config.allow_private_urls,
                params={"photoId": photo_id, "principalId": user_id},
                headers={
                    "User-Agent": PC_UA,
                    "Referer": f"https://live.kuaishou.com/profile/{user_id}",
                },
            )
            if r.status_code != 200:
                return None
            work = ((r.json() or {}).get("data") or {}).get("currentWork")
            if not isinstance(work, dict):
                return None
    except Exception:
        return None

    pid = str(work.get("id") or photo_id).strip()
    author_obj = work.get("author") if isinstance(work.get("author"), dict) else {}
    author = str(author_obj.get("name") or "").strip() or None
    feed_author_id = str(author_obj.get("id") or user_id or "").strip()
    feed_author_url = f"https://www.kuaishou.com/profile/{feed_author_id}" if feed_author_id else None
    feed_author_avatar = _first_http_url(author_obj.get("avatar")) or _first_http_url(author_obj.get("headurl")) or _first_http_url(author_obj.get("headerUrl"))
    caption = str(work.get("caption") or "").strip() or f"快手作品 {pid}"
    width = work.get("width") if isinstance(work.get("width"), int) else None
    height = work.get("height") if isinstance(work.get("height"), int) else None

    play_urls = _all_http_urls(work.get("playUrl"))
    img_urls = _rank_image_urls(_all_http_urls(work.get("imgUrls")) + _all_http_urls(work.get("poster")))
    work_type = str(work.get("workType") or "").strip().lower()

    if img_urls and (work_type in ("single", "vertical", "multiple", "atlas", "image") or not play_urls):
        items: List[ImageItem] = []
        raw_imgs = _dedupe_urls(_all_http_urls(work.get("imgUrls"))) or [img_urls[0]]
        for idx, u in enumerate(raw_imgs, start=1):
            ext = _infer_image_ext(u, default="jpg")
            is_live = bool(play_urls) and len(raw_imgs) == 1
            items.append(
                ImageItem(
                    index=idx,
                    url=u,
                    preview_url=u,
                    backup_urls=[x for x in img_urls if x != u] if len(raw_imgs) == 1 else [],
                    live_video_url=play_urls[0] if is_live else None,
                    live_video_backup_urls=play_urls[1:] if is_live else [],
                    is_live_photo=is_live,
                    filename=f"kuaishou_{pid}_{idx:02d}.{ext}",
                    ext=ext,
                    width=width,
                    height=height,
                )
            )
        return ParseResult(
            platform_code="kuaishou",
            media_kind="gallery" if len(items) > 1 else "image",
            engine="kuaishou-native",
            source_url=safe_url,
            external_id=pid or None,
            title=caption,
            author=author,
            author_url=feed_author_url,
            author_avatar=feed_author_avatar,
            thumbnail_url=items[0].url,
            resolution=f"{width}x{height}" if width and height else None,
            item_count=len(items),
            items=items,
            raw_summary={
                "photo_id": pid,
                "author_id": feed_author_id or None,
                "type": work_type or "single_picture",
                "item_count": len(items),
                "has_live_photos": any(it.is_live_photo for it in items),
                "live_photo_count": sum(1 for it in items if it.is_live_photo),
            },
        )

    if play_urls:
        res_str = f"{width}x{height}" if width and height else None
        return ParseResult(
            platform_code="kuaishou",
            media_kind="video",
            engine="kuaishou-native",
            source_url=safe_url,
            external_id=pid or None,
            title=caption,
            author=author,
            author_url=feed_author_url,
            author_avatar=feed_author_avatar,
            thumbnail_url=img_urls[0] if img_urls else None,
            resolution=res_str,
            video_codec="h264",
            audio_codec="aac",
            item_count=1,
            formats=[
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
            ],
            raw_summary={"photo_id": pid, "play_url": play_urls[0], "backup_play_urls": play_urls[1:]},
        )
    return None


class KuaishouVideoAdapter(BasePlatformAdapter):
    code = "kuaishou"
    name = "Kuaishou"
    media_type = "video"
    engine_name = "kuaishou-native"
    version = "1.3.0"
    domains = ["kuaishou.com", "v.kuaishou.com", "c.kuaishou.com", "chenzhongtech.com", "gifshow.com"]
    capabilities = {
        "video_parse": True,
        "video_download": True,
        "image_parse": True,
        "live_photo_parse": True,
        "cover": True,
        "cookie_recommended": True,
    }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        # Total deadline across mobile-share / feed / GraphQL attempts.
        with deadline_scope(config.parse_timeout_seconds):
            return self._parse_native_chain(url, cookie_file=cookie_file)

    def _parse_native_chain(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        cleaned = _extract_url(url)
        safe_url = validate_external_url(cleaned, allow_private=config.allow_private_urls)
        photo_id = _extract_photo_id(safe_url)
        user_id = _extract_user_id(safe_url)

        try:
            native, resolved_pid, resolved_uid = _parse_via_mobile_share(safe_url)
            if resolved_pid:
                photo_id = resolved_pid
            if resolved_uid:
                user_id = resolved_uid
            if native is not None:
                return native
        except Exception:
            pass

        # Retry mobile share with user cookies if available (domain-bound jar:
        # only kuaishou.com / chenzhongtech.com hosts ever receive them)
        entries = parse_cookie_file_with_domains(cookie_file) if cookie_file else []
        jar = build_cookie_jar(entries, PLATFORM_COOKIE_DOMAINS["kuaishou"]) if entries else None
        if entries:
            try:
                native_auth, resolved_pid, resolved_uid = _parse_via_mobile_share(safe_url, cookies=jar)
                if resolved_pid:
                    photo_id = resolved_pid
                if resolved_uid:
                    user_id = resolved_uid
                if native_auth is not None:
                    return native_auth
            except Exception:
                pass

        if photo_id and user_id:
            try:
                feed_res = _parse_via_live_feedbyid(safe_url, photo_id, user_id, cookies=jar)
                if feed_res is not None:
                    return feed_res
            except Exception:
                pass

        if photo_id:
            try:
                gql_res = _parse_via_www_graphql(safe_url, photo_id, cookie_file)
                if gql_res is not None:
                    return gql_res
            except Exception:
                pass

        raise RuntimeError("快手作品解析失败：未能提取到视频或图文直链，请确认作品链接有效（直播间请前往「直播监控」添加）")
