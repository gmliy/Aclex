from __future__ import annotations

import html as html_lib
import json
import re
import threading
import time
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import parse_qs, urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import parse_cookie_file_with_domains
from app.impersonate import impersonate_request
from app.security import deadline_scope, validate_external_url
from schemas.models import ImageItem, ParseResult, VideoFormat

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)
URL_RE = re.compile(r"https?://[^\s<>\"'，。；！？]+")
TAG_RE = re.compile(r"<[^>]+>")

_VISITOR_LOCK = threading.Lock()
_VISITOR_COOKIE: Optional[Tuple[str, str, float]] = None  # (sub, subp, expires_at)
_VISITOR_TTL = 1800.0


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _clean_text(raw: Optional[str]) -> str:
    if not raw:
        return ""
    text = TAG_RE.sub(" ", raw)
    text = html_lib.unescape(text)
    return re.sub(r"\s+", " ", text).strip()


def _get_visitor_cookies() -> Optional[Tuple[str, str]]:
    """Obtain an anonymous Weibo visitor SUB/SUBP cookie pair (cached 30m)."""
    global _VISITOR_COOKIE
    now = time.monotonic()
    with _VISITOR_LOCK:
        if _VISITOR_COOKIE and _VISITOR_COOKIE[2] > now:
            return _VISITOR_COOKIE[0], _VISITOR_COOKIE[1]
    try:
        resp = impersonate_request(
            "POST",
            "https://passport.weibo.com/visitor/genvisitor2",
            data={
                "cb": "visitor_gray_callback",
                "ver": "20250916",
                "request_id": "1",
                "tid": "",
                "from": "weibo",
                "webdriver": "false",
            },
            headers={
                "User-Agent": PC_UA,
                "Referer": "https://passport.weibo.com/visitor/visitor",
            },
            timeout=12.0,
        )
        m = re.search(r"(\{.*\})", resp.text or "", re.S)
        if m:
            payload = json.loads(m.group(1))
            data = payload.get("data") or {}
            sub = str(data.get("sub") or "").strip()
            subp = str(data.get("subp") or "").strip()
            if sub:
                with _VISITOR_LOCK:
                    _VISITOR_COOKIE = (sub, subp, time.monotonic() + _VISITOR_TTL)
                return sub, subp
    except Exception:
        pass
    return None


def _extract_weibo_ids(url: str) -> Tuple[Optional[str], Optional[str]]:
    """Return (bid_or_mid, tv_fid) extracted from a Weibo status/video URL."""
    parsed = urlparse(url)
    path = (parsed.path or "").strip("/")
    qs = parse_qs(parsed.query)

    # Video TV show: weibo.com/tv/show/1034:xxxx or video.weibo.com/show?fid=1034:xxxx
    m_tv = re.search(r"tv/show/(\d+:[A-Za-z0-9]+)", path)
    if m_tv:
        return None, m_tv.group(1)
    if qs.get("fid"):
        return None, qs["fid"][0]

    # Status / detail URLs:
    # weibo.com/<uid>/<bid>, weibo.com/status/<id>, m.weibo.cn/detail/<id>, m.weibo.cn/status/<id>
    m_detail = re.match(r"^(?:detail|status|statuses)/([A-Za-z0-9]+)", path)
    if m_detail:
        return m_detail.group(1), None
    m_user_post = re.match(r"^\d+/([A-Za-z0-9]+)$", path)
    if m_user_post:
        return m_user_post.group(1), None
    segs = [s for s in path.split("/") if s]
    if len(segs) >= 2 and segs[-1] not in ("home", "profile", "u"):
        if re.fullmatch(r"[A-Za-z0-9]{6,24}", segs[-1]):
            return segs[-1], None
    return None, None


def _normalize_http(u: Any) -> Optional[str]:
    if not isinstance(u, str):
        return None
    s = u.strip()
    if s.startswith("//"):
        s = "https:" + s
    if s.startswith(("http://", "https://")):
        return s
    return None


def _build_from_status(safe_url: str, status: Dict[str, Any]) -> Optional[ParseResult]:
    mid = str(status.get("mblogid") or status.get("idstr") or status.get("id") or "").strip()
    raw_text = status.get("text_raw") or status.get("text") or ""
    title = _clean_text(raw_text)[:180] or (f"微博 {mid}" if mid else "微博内容")

    user = status.get("user") if isinstance(status.get("user"), dict) else {}
    author = str(user.get("screen_name") or "").strip() or None
    uid = str(user.get("idstr") or user.get("id") or "").strip()
    author_url = f"https://weibo.com/u/{uid}" if uid else None
    author_avatar = (
        _normalize_http(user.get("avatar_hd"))
        or _normalize_http(user.get("avatar_large"))
        or _normalize_http(user.get("profile_image_url"))
    )

    # 1. Check image / gallery / Live Photo attachments (pic_infos / pics)
    pic_infos = status.get("pic_infos")
    pic_ids = status.get("pic_ids") or []
    items: List[ImageItem] = []
    live_count = 0

    if isinstance(pic_infos, dict) and pic_infos:
        ordered_ids = [pid for pid in pic_ids if pid in pic_infos]
        for pid in pic_infos.keys():
            if pid not in ordered_ids:
                ordered_ids.append(pid)
        for idx, pid in enumerate(ordered_ids, start=1):
            info = pic_infos.get(pid)
            if not isinstance(info, dict):
                continue
            cand_urls: List[str] = []
            w: Optional[int] = None
            h: Optional[int] = None
            for size_key in ("largest", "mw2000", "original", "large", "bmiddle"):
                sobj = info.get(size_key)
                if isinstance(sobj, dict):
                    u = _normalize_http(sobj.get("url"))
                    if u and u not in cand_urls:
                        cand_urls.append(u)
                        if w is None and isinstance(sobj.get("width"), int):
                            w = sobj.get("width")
                        if h is None and isinstance(sobj.get("height"), int):
                            h = sobj.get("height")
            if not cand_urls:
                continue
            live_vid = _normalize_http(info.get("video")) if info.get("type") == "livephoto" else None
            if live_vid:
                live_count += 1
            ext = "gif" if info.get("type") == "gif" else "jpg"
            items.append(
                ImageItem(
                    index=idx,
                    url=cand_urls[0],
                    preview_url=cand_urls[-1],
                    backup_urls=cand_urls[1:],
                    live_video_url=live_vid,
                    is_live_photo=bool(live_vid),
                    filename=f"weibo_{mid or 'img'}_{idx:02d}.{ext}",
                    ext=ext,
                    width=w,
                    height=h,
                )
            )

    if items:
        return ParseResult(
            platform_code="weibo",
            media_kind="gallery" if len(items) > 1 else "image",
            engine="weibo-native",
            source_url=safe_url,
            external_id=mid or None,
            title=title,
            author=author,
            author_url=author_url,
            author_avatar=author_avatar,
            thumbnail_url=items[0].url,
            item_count=len(items),
            items=items,
            raw_summary={
                "weibo_id": mid,
                "author_id": uid or None,
                "has_live_photos": live_count > 0,
                "live_photo_count": live_count,
                "item_count": len(items),
            },
        )

    # 2. Check video attachments (page_info.media_info)
    page_info = status.get("page_info") if isinstance(status.get("page_info"), dict) else {}
    media_info = page_info.get("media_info") if isinstance(page_info.get("media_info"), dict) else {}
    if media_info:
        play_urls: List[str] = []
        formats: List[VideoFormat] = []

        # Collect playback_list sorted by highest bitrate/quality
        pb_list = media_info.get("playback_list") or []
        if isinstance(pb_list, list):
            scored: List[Tuple[int, str, Optional[int], Optional[int], str]] = []
            for entry in pb_list:
                if not isinstance(entry, dict):
                    continue
                pi = entry.get("play_info") if isinstance(entry.get("play_info"), dict) else {}
                u = _normalize_http(pi.get("url"))
                if not u:
                    continue
                br = int(pi.get("bitrate") or 0)
                w = pi.get("width") if isinstance(pi.get("width"), int) else None
                h = pi.get("height") if isinstance(pi.get("height"), int) else None
                label = str((entry.get("meta") or {}).get("label") or pi.get("quality_desc") or "mp4")
                # Prefer H.264/MP4 over H.265 when bitrate is close for universal playback
                mime = str(pi.get("mime") or "").lower()
                is_h265 = "265" in label.lower() or "hevc" in str(pi.get("video_codecs") or "").lower()
                score = (0 if not is_h265 else -1, br if "mp4" in mime or ".mp4" in u else br // 2)
                scored.append((score[0] * 10_000_000 + score[1], u, w, h, label))
            scored.sort(key=lambda x: x[0], reverse=True)
            for _, u, w, h, label in scored:
                if u not in play_urls:
                    play_urls.append(u)
                    formats.append(
                        VideoFormat(
                            format_id=label,
                            ext="mp4",
                            resolution=f"{w}x{h}" if w and h else None,
                            width=w,
                            height=h,
                            format_note=label,
                        )
                    )

        for key in ("mp4_1080p_mp4", "mp4_720p_mp4", "mp4_hd_url", "stream_url_hd", "stream_url", "h5_url"):
            u = _normalize_http(media_info.get(key))
            if u and u not in play_urls:
                play_urls.append(u)

        if play_urls:
            thumb = (
                _normalize_http(page_info.get("page_pic"))
                or _normalize_http((page_info.get("page_pic") or {}).get("url") if isinstance(page_info.get("page_pic"), dict) else None)
                or _normalize_http(media_info.get("big_pic_info", {}).get("pic_big", {}).get("url") if isinstance(media_info.get("big_pic_info"), dict) else None)
            )
            dur = media_info.get("duration")
            duration_sec = float(dur) if isinstance(dur, (int, float)) and dur > 0 else None
            video_title = _clean_text(page_info.get("media_info", {}).get("next_title") or page_info.get("title") or "") or title
            if not formats:
                formats.append(VideoFormat(format_id="best", ext="mp4", format_note="微博视频"))
            res_str = formats[0].resolution if formats else None
            return ParseResult(
                platform_code="weibo",
                media_kind="video",
                engine="weibo-native",
                source_url=safe_url,
                external_id=mid or None,
                title=video_title,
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
                    "weibo_id": mid,
                    "author_id": uid or None,
                    "play_url": play_urls[0],
                    "backup_play_urls": play_urls[1:],
                    "play_headers": {"User-Agent": PC_UA, "Referer": "https://weibo.com/"},
                },
            )

    # 3. Retweet fallback: if original post has no media, inspect retweeted_status
    retweet = status.get("retweeted_status")
    if isinstance(retweet, dict):
        return _build_from_status(safe_url, retweet)

    return None


def _parse_weibo_native(url: str, cookie_file: Optional[str] = None) -> Optional[ParseResult]:
    cleaned = _extract_url(url)
    safe_url = validate_external_url(cleaned, allow_private=config.allow_private_urls)
    bid, tv_fid = _extract_weibo_ids(safe_url)

    cookie_entries = parse_cookie_file_with_domains(cookie_file) if cookie_file else []
    visitor_header: Dict[str, str] = {}
    if not cookie_entries:
        vis = _get_visitor_cookies()
        if vis:
            visitor_header["Cookie"] = f"SUB={vis[0]}; SUBP={vis[1]}"

    base_headers = {
        "User-Agent": PC_UA,
        "Referer": "https://weibo.com/",
        "Accept": "application/json, text/plain, */*",
        **visitor_header,
    }

    # Case A: TV show / video.weibo.com/show?fid=1034:...
    if tv_fid:
        r_tv = impersonate_request(
            "POST",
            f"https://weibo.com/tv/api/component?page=/tv/show/{tv_fid}",
            data={"data": json.dumps({"Component_Play_Playinfo": {"oid": tv_fid}})},
            headers={**base_headers, "Referer": f"https://weibo.com/tv/show/{tv_fid}", "Page-Referer": f"/tv/show/{tv_fid}"},
            cookie_entries=cookie_entries or None,
            default_cookie_domain=".weibo.com",
            timeout=15.0,
        )
        if r_tv.status_code == 200:
            body = json.loads(r_tv.text) or {}
            info = ((body.get("data") or {}).get("Component_Play_Playinfo")) or {}
            if isinstance(info, dict) and info.get("urls"):
                urls_map = info.get("urls") or {}
                play_urls = [u for u in (_normalize_http(v) for v in urls_map.values()) if u]
                if play_urls:
                    uid = str(info.get("user_id") or "").strip()
                    author = str(info.get("author") or info.get("nickname") or "").strip() or None
                    avatar = _normalize_http(info.get("avatar"))
                    thumb = _normalize_http(info.get("cover_image"))
                    title = _clean_text(info.get("title") or info.get("text")) or f"微博视频 {tv_fid}"
                    return ParseResult(
                        platform_code="weibo",
                        media_kind="video",
                        engine="weibo-native",
                        source_url=safe_url,
                        external_id=tv_fid,
                        title=title,
                        author=author,
                        author_url=f"https://weibo.com/u/{uid}" if uid else None,
                        author_avatar=avatar,
                        thumbnail_url=thumb,
                        item_count=1,
                        formats=[VideoFormat(format_id="best", ext="mp4", format_note="微博高清")],
                        raw_summary={
                            "weibo_id": tv_fid,
                            "author_id": uid or None,
                            "play_url": play_urls[0],
                            "backup_play_urls": play_urls[1:],
                            "play_headers": {"User-Agent": PC_UA, "Referer": "https://weibo.com/"},
                        },
                    )

    # Case B: Regular status / detail post
    if bid:
        r = impersonate_request(
            "GET",
            f"https://weibo.com/ajax/statuses/show?id={bid}&locale=zh-CN",
            headers=base_headers,
            cookie_entries=cookie_entries or None,
            default_cookie_domain=".weibo.com",
            timeout=15.0,
        )
        if r.status_code == 200:
            try:
                body = json.loads(r.text) or {}
            except ValueError:
                body = {}
            if isinstance(body, dict) and body.get("ok") == 1:
                res = _build_from_status(safe_url, body)
                if res is not None:
                    return res

    return None


class WeiboVideoAdapter(BasePlatformAdapter):
    code = "weibo"
    name = "微博"
    media_type = "video"
    engine_name = "weibo-native"
    version = "1.0.0"
    domains = ["weibo.com", "m.weibo.cn", "weibo.cn", "video.weibo.com"]
    capabilities = {
        "video_parse": True,
        "video_download": True,
        "image_parse": True,
        "image_download": True,
        "gallery": True,
        "live_photo_parse": True,
        "cover": True,
        "cookie_recommended": True,
    }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        try:
            with deadline_scope(config.parse_timeout_seconds):
                native = _parse_weibo_native(url, cookie_file=cookie_file)
            if native is not None:
                return native
        except Exception:
            pass
        return self.ytdlp.parse_video(_extract_url(url), platform_code=self.code, cookie_file=cookie_file)
