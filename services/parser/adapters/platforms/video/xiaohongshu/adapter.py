from __future__ import annotations

import json
import re
from typing import Any, Dict, List, Optional
from urllib.parse import urljoin, urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.cookie_checker import parse_cookie_file_with_domains
from app.impersonate import impersonate_request
from app.security import SSRFError, deadline_scope, validate_external_url
from schemas.models import ImageItem, ParseResult, VideoFormat

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)
URL_RE = re.compile(r"https?://[^\s<>\"'，。；！？]+")
STATE_RE = re.compile(r"window\.__INITIAL_STATE__\s*=\s*(\{.*?\})\s*</script>", re.S)


def _extract_url(raw: str) -> str:
    m = URL_RE.search((raw or "").strip())
    if m:
        return m.group(0).rstrip(".,;!?，。；！？)")
    return (raw or "").strip()


def _normalize_http(u: Any) -> Optional[str]:
    if not isinstance(u, str):
        return None
    s = u.strip().replace("\\u002F", "/")
    if s.startswith("//"):
        s = "https:" + s
    elif s.startswith("http://"):
        s = "https://" + s[len("http://"):]
    if s.startswith(("http://", "https://")):
        return s
    return None


def _parse_initial_state(html: str) -> Optional[Dict[str, Any]]:
    m = STATE_RE.search(html or "")
    if not m:
        return None
    raw = m.group(1)
    raw = re.sub(r":\s*undefined\b", ":null", raw)
    raw = re.sub(r"\bundefined\b", "null", raw)
    try:
        obj = json.loads(raw)
        return obj if isinstance(obj, dict) else None
    except ValueError:
        return None


def _extract_note_dict(state: Dict[str, Any], note_id: Optional[str]) -> Optional[Dict[str, Any]]:
    ndm = (state.get("note") or {}).get("noteDetailMap")
    if isinstance(ndm, dict) and ndm:
        if note_id and isinstance(ndm.get(note_id), dict):
            note = ndm[note_id].get("note")
            if isinstance(note, dict) and note:
                return note
        for entry in ndm.values():
            if isinstance(entry, dict) and isinstance(entry.get("note"), dict) and entry["note"]:
                return entry["note"]
    nd = ((state.get("noteData") or {}).get("data") or {}).get("noteData")
    if isinstance(nd, dict) and nd:
        return nd
    return None


def _build_from_note(safe_url: str, note: Dict[str, Any]) -> Optional[ParseResult]:
    note_id = str(note.get("noteId") or note.get("id") or "").strip()
    title = str(note.get("title") or "").strip()
    desc = str(note.get("desc") or "").strip()
    if not title:
        title = desc[:120].strip() if desc else (f"小红书笔记 {note_id}" if note_id else "小红书笔记")

    user = note.get("user") if isinstance(note.get("user"), dict) else {}
    author = str(user.get("nickname") or user.get("nickName") or "").strip() or None
    uid = str(user.get("userId") or user.get("userid") or user.get("id") or "").strip()
    author_url = f"https://www.xiaohongshu.com/user/profile/{uid}" if uid else None
    author_avatar = _normalize_http(user.get("avatar") or user.get("image") or user.get("images"))

    note_type = str(note.get("type") or "").lower()

    # 1. Video note
    video = note.get("video") if isinstance(note.get("video"), dict) else {}
    if note_type == "video" or video:
        play_urls: List[str] = []
        stream = ((video.get("media") or {}).get("stream")) if isinstance(video.get("media"), dict) else {}
        if isinstance(stream, dict):
            for codec in ("h264", "h265", "av1"):
                entries = stream.get(codec) or []
                if not isinstance(entries, list):
                    continue
                for e in entries:
                    if not isinstance(e, dict):
                        continue
                    mu = _normalize_http(e.get("masterUrl"))
                    if mu and mu not in play_urls:
                        play_urls.append(mu)
                    for bu in (e.get("backupUrls") or []):
                        nbu = _normalize_http(bu)
                        if nbu and nbu not in play_urls:
                            play_urls.append(nbu)
        origin_key = ((video.get("consumer") or {}).get("originVideoKey")) if isinstance(video.get("consumer"), dict) else None
        if isinstance(origin_key, str) and origin_key.strip():
            key_url = f"https://sns-video-bd.xhscdn.com/{origin_key.strip().lstrip('/')}"
            if key_url not in play_urls:
                play_urls.insert(0, key_url)

        if play_urls:
            img_list = note.get("imageList") or []
            thumb: Optional[str] = None
            if isinstance(img_list, list) and img_list and isinstance(img_list[0], dict):
                thumb = _normalize_http(img_list[0].get("urlDefault") or img_list[0].get("urlPre") or img_list[0].get("url"))
            capa = video.get("capa") if isinstance(video.get("capa"), dict) else {}
            dur = capa.get("duration") or ((video.get("media") or {}).get("video") or {}).get("duration")
            duration_sec = float(dur) if isinstance(dur, (int, float)) and dur > 0 else None
            if duration_sec and duration_sec > 36000:
                duration_sec = round(duration_sec / 1000.0, 2)
            return ParseResult(
                platform_code="xiaohongshu",
                media_kind="video",
                engine="xiaohongshu-native",
                source_url=safe_url,
                external_id=note_id or None,
                title=title,
                author=author,
                author_url=author_url,
                author_avatar=author_avatar,
                description=desc or None,
                thumbnail_url=thumb,
                duration_seconds=duration_sec,
                video_codec="h264",
                audio_codec="aac",
                item_count=1,
                formats=[VideoFormat(format_id="best", ext="mp4", format_note="无水印原画")],
                raw_summary={
                    "note_id": note_id,
                    "author_id": uid or None,
                    "play_url": play_urls[0],
                    "backup_play_urls": play_urls[1:],
                    "play_headers": {"User-Agent": PC_UA, "Referer": "https://www.xiaohongshu.com/"},
                },
            )

    # 2. Image / Gallery / Live Photo note
    image_list = note.get("imageList") or []
    items: List[ImageItem] = []
    live_count = 0
    if isinstance(image_list, list):
        for idx, img in enumerate(image_list, start=1):
            if not isinstance(img, dict):
                continue
            cands: List[str] = []
            for info_item in (img.get("infoList") or []):
                if isinstance(info_item, dict):
                    u = _normalize_http(info_item.get("url"))
                    if u and u not in cands:
                        cands.append(u)
            for k in ("urlDefault", "urlPre", "url"):
                u = _normalize_http(img.get(k))
                if u and u not in cands:
                    cands.append(u)
            if not cands:
                continue

            live_urls: List[str] = []
            if img.get("livePhoto"):
                lstream = img.get("stream") if isinstance(img.get("stream"), dict) else {}
                for codec in ("h264", "h265", "av1"):
                    for entry in (lstream.get(codec) or []):
                        if not isinstance(entry, dict):
                            continue
                        mu = _normalize_http(entry.get("masterUrl"))
                        if mu and mu not in live_urls:
                            live_urls.append(mu)
                        for bu in (entry.get("backupUrls") or []):
                            nbu = _normalize_http(bu)
                            if nbu and nbu not in live_urls:
                                live_urls.append(nbu)
            if live_urls:
                live_count += 1

            w = img.get("width") if isinstance(img.get("width"), int) else None
            h = img.get("height") if isinstance(img.get("height"), int) else None
            items.append(
                ImageItem(
                    index=idx,
                    url=cands[0],
                    preview_url=cands[-1],
                    backup_urls=cands[1:],
                    live_video_url=live_urls[0] if live_urls else None,
                    live_video_backup_urls=live_urls[1:],
                    is_live_photo=bool(live_urls),
                    filename=f"xhs_{note_id or 'img'}_{idx:02d}.jpg",
                    ext="jpg",
                    width=w,
                    height=h,
                )
            )

    if items:
        return ParseResult(
            platform_code="xiaohongshu",
            media_kind="gallery" if len(items) > 1 else "image",
            engine="xiaohongshu-native",
            source_url=safe_url,
            external_id=note_id or None,
            title=title,
            author=author,
            author_url=author_url,
            author_avatar=author_avatar,
            description=desc or None,
            thumbnail_url=items[0].url,
            item_count=len(items),
            items=items,
            raw_summary={
                "note_id": note_id,
                "author_id": uid or None,
                "has_live_photos": live_count > 0,
                "live_photo_count": live_count,
                "item_count": len(items),
            },
        )

    return None


def _parse_xiaohongshu_native(url: str, cookie_file: Optional[str] = None) -> Optional[ParseResult]:
    cleaned = _extract_url(url)
    safe_url = validate_external_url(cleaned, allow_private=config.allow_private_urls)
    cookie_entries = parse_cookie_file_with_domains(cookie_file) if cookie_file else []

    target_url = safe_url
    host = (urlparse(target_url).hostname or "").lower()
    r = None
    # Resolve xhslink.com short URLs without leaking user cookies to the
    # redirector host. impersonate_request follows redirects safely with SSRF
    # validation on every hop and exposes the canonical URL on r_short.url.
    if host == "xhslink.com" or host.endswith(".xhslink.com"):
        r_short = impersonate_request(
            "GET",
            target_url,
            headers={"User-Agent": PC_UA, "Accept-Language": "zh-CN,zh;q=0.9"},
            timeout=12.0,
        )
        resolved = str(r_short.url or "").strip()
        if resolved:
            target_url = validate_external_url(
                urljoin(target_url, resolved), allow_private=config.allow_private_urls
            )
        if not cookie_entries and r_short.status_code == 200:
            r = r_short

    m_id = re.search(r"/(?:explore|discovery/item|notes)/([0-9a-fA-F]{16,32})", target_url)
    note_id = m_id.group(1) if m_id else None

    if r is None:
        r = impersonate_request(
            "GET",
            target_url,
            headers={
                "User-Agent": PC_UA,
                "Accept-Language": "zh-CN,zh;q=0.9",
                "Referer": "https://www.xiaohongshu.com/explore",
            },
            cookie_entries=cookie_entries or None,
            default_cookie_domain=".xiaohongshu.com",
            timeout=15.0,
        )
    if r.status_code != 200:
        return None
    final_url = str(r.url or "")
    if "/404" in final_url and "xhs_sec_server" in final_url:
        return None

    state = _parse_initial_state(r.text or "")
    if not state:
        return None
    note = _extract_note_dict(state, note_id)
    if not note:
        return None
    return _build_from_note(safe_url, note)


class XiaohongshuVideoAdapter(BasePlatformAdapter):
    code = "xiaohongshu"
    name = "小红书"
    media_type = "video"
    engine_name = "xiaohongshu-native"
    version = "1.0.0"
    domains = ["xiaohongshu.com", "xhslink.com", "rednote.com"]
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
                native = _parse_xiaohongshu_native(url, cookie_file=cookie_file)
            if native is not None:
                return native
        except SSRFError:
            raise
        except Exception:
            pass
        try:
            return self.ytdlp.parse_video(_extract_url(url), platform_code=self.code, cookie_file=cookie_file)
        except Exception as exc:
            raise RuntimeError(
                "小红书解析失败（当前服务器 IP 可能触发小红书安全验证或笔记缺少 xsec_token，建议在平台管理中配置小红书 Cookie 或使用带 xsec_token 的分享短链重试）"
            ) from exc
