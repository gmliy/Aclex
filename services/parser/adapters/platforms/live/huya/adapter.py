from __future__ import annotations

import base64
import hashlib
import html
import json
import logging
import random
import re
import time
from typing import Any, Dict, List, Optional
from urllib.parse import parse_qs, urlencode, urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.impersonate import impersonate_request
from app.security import deadline_scope, redact_text, validate_external_url
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)
MOBILE_UA = (
    "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) "
    "AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)


def _extract_huya_room_id(url: str) -> Optional[str]:
    parsed = urlparse((url or "").strip())
    qs = parse_qs(parsed.query)
    for k in ("roomid", "roomId", "rid"):
        if qs.get(k) and qs[k][0].strip():
            return qs[k][0].strip()
    segs = [s for s in (parsed.path or "").split("/") if s]
    if not segs:
        return None
    if segs[0].lower() in ("g", "l", "video"):
        return None
    return segs[0].strip()


def _build_huya_anticode(stream_name: str, anti_code: str, uid: int) -> str:
    """Compute a valid Huya FLV/HLS anti-code query string from the stream metadata."""
    cleaned = html.unescape(anti_code or "")
    q = parse_qs(cleaned, keep_blank_values=True)
    fm_raw = (q.get("fm") or [""])[0]
    ctype = (q.get("ctype") or ["huya_live"])[0]
    fs = (q.get("fs") or [""])[0]
    if not fm_raw:
        return cleaned

    try:
        fm_decoded = base64.b64decode(fm_raw).decode("utf-8", errors="ignore")
        prefix = fm_decoded.split("_", 1)[0]
    except Exception:
        return cleaned

    seqid = str(uid + int(time.time() * 1000))
    ws_time = hex(int(time.time()) + 21600)[2:]
    h1 = hashlib.md5(f"{seqid}|{ctype}|100".encode("utf-8")).hexdigest()
    ws_secret = hashlib.md5(f"{prefix}_{uid}_{stream_name}_{h1}_{ws_time}".encode("utf-8")).hexdigest()

    params: Dict[str, str] = {
        "wsSecret": ws_secret,
        "wsTime": ws_time,
        "seqid": seqid,
        "ctype": ctype,
        "ver": "1",
        "t": "100",
        "u": str(uid),
    }
    if fs:
        params["fs"] = fs
    for keep_key in ("txyp", "sphdcdn", "sphdDC", "sphd", "ratio"):
        if q.get(keep_key) and q[keep_key][0]:
            params[keep_key] = q[keep_key][0]
    return urlencode(params)


def _select_huya_stream_url(stream_infos: List[Dict[str, Any]], uid: int) -> Optional[str]:
    if not stream_infos:
        return None
    # Prefer FLV (most reliable for FFmpeg live copy) and fallback to HLS.
    for info in stream_infos:
        if not isinstance(info, dict):
            continue
        stream_name = str(info.get("sStreamName") or "").strip()
        if not stream_name:
            continue
        flv_base = str(info.get("sFlvUrl") or "").strip()
        flv_suffix = str(info.get("sFlvUrlSuffix") or "flv").strip().lstrip(".")
        flv_anti = str(info.get("sFlvAntiCode") or "").strip()
        if flv_base:
            base = flv_base.replace("http://", "https://", 1) if flv_base.startswith("http://") else flv_base
            qs = _build_huya_anticode(stream_name, flv_anti, uid) if flv_anti else ""
            return f"{base}/{stream_name}.{flv_suffix}" + (f"?{qs}" if qs else "")

    for info in stream_infos:
        if not isinstance(info, dict):
            continue
        stream_name = str(info.get("sStreamName") or "").strip()
        if not stream_name:
            continue
        hls_base = str(info.get("sHlsUrl") or "").strip()
        hls_suffix = str(info.get("sHlsUrlSuffix") or "m3u8").strip().lstrip(".")
        hls_anti = str(info.get("sHlsAntiCode") or "").strip()
        if hls_base:
            base = hls_base.replace("http://", "https://", 1) if hls_base.startswith("http://") else hls_base
            qs = _build_huya_anticode(stream_name, hls_anti, uid) if hls_anti else ""
            return f"{base}/{stream_name}.{hls_suffix}" + (f"?{qs}" if qs else "")
    return None


class HuyaLiveAdapter(BasePlatformAdapter):
    code = "huya"
    name = "虎牙"
    media_type = "live"
    engine_name = "huya-native"
    version = "1.0.0"
    domains = ["huya.com", "www.huya.com", "m.huya.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self,
        room_url: str,
        quality: str = "best",
        cookie_file: Optional[str] = None,
        need_stream: bool = True,
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        room_id = _extract_huya_room_id(safe_url)
        if not room_id:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从虎牙链接提取房间号",
            )

        headers = {
            "User-Agent": MOBILE_UA,
            "Referer": f"https://m.huya.com/{room_id}",
        }
        try:
            with deadline_scope(config.parse_timeout_seconds):
                # Resolve non-numeric custom domain aliases (e.g. huya.com/uzi) to numeric profileRoom.
                numeric_rid = room_id
                if not numeric_rid.isdigit():
                    r_page = impersonate_request(
                        "GET",
                        f"https://www.huya.com/{room_id}",
                        headers={"User-Agent": PC_UA, "Referer": "https://www.huya.com/"},
                        timeout=10.0,
                    )
                    m_rid = re.search(r'"lProfileRoom"\s*:\s*(\d+)', r_page.text or "") or re.search(
                        r'"profileRoom"\s*:\s*(\d+)', r_page.text or ""
                    )
                    if m_rid:
                        numeric_rid = m_rid.group(1)

                r_api = impersonate_request(
                    "GET",
                    f"https://mp.huya.com/cache.php?m=Live&do=profileRoom&roomid={numeric_rid}",
                    headers=headers,
                    timeout=10.0,
                )
                if r_api.status_code != 200 or not r_api.text:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=f"虎牙房间接口异常 (HTTP {r_api.status_code})",
                    )
                payload = json.loads(r_api.text) or {}
                if payload.get("status") != 200:
                    msg = str(payload.get("message") or "虎牙房间不存在或不可访问")
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=msg,
                    )
                data = payload.get("data") if isinstance(payload.get("data"), dict) else {}
                profile = data.get("profileInfo") if isinstance(data.get("profileInfo"), dict) else {}
                live_data = data.get("liveData") if isinstance(data.get("liveData"), dict) else {}
                live_status = str(data.get("liveStatus") or "").upper()
                is_live = live_status == "ON"

                streamer_name = str(profile.get("nick") or live_data.get("nick") or "").strip() or None
                title = str(live_data.get("introduction") or live_data.get("roomName") or "").strip() or None
                avatar_url = str(profile.get("avatar180") or live_data.get("avatar180") or "").strip() or None
                if avatar_url and avatar_url.startswith("//"):
                    avatar_url = "https:" + avatar_url
                if avatar_url and not avatar_url.startswith(("http://", "https://")):
                    avatar_url = None
                viewer_raw = live_data.get("totalCount")
                viewer_count = int(viewer_raw) if isinstance(viewer_raw, (int, float)) and viewer_raw >= 0 else None

                if not is_live:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        viewer_count=viewer_count,
                        engine=self.engine_name,
                    )

                stream_url: Optional[str] = None
                if need_stream:
                    stream_obj = data.get("stream") if isinstance(data.get("stream"), dict) else {}
                    base_list = stream_obj.get("baseSteamInfoList") or stream_obj.get("baseStreamInfoList") or []
                    uid_raw = profile.get("uid") or live_data.get("uid")
                    uid = int(uid_raw) if isinstance(uid_raw, (int, float)) and int(uid_raw) > 0 else random.randint(10000000, 99999999)
                    if isinstance(base_list, list):
                        stream_url = _select_huya_stream_url(base_list, uid)
                    if not stream_url:
                        return LiveStreamInfo(
                            platform_code=self.code,
                            room_url=safe_url,
                            is_live=True,
                            title=title,
                            streamer_name=streamer_name,
                            avatar_url=avatar_url,
                            viewer_count=viewer_count,
                            engine=self.engine_name,
                            error="虎牙直播间已开播，但未提取到可用拉流地址",
                        )

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=True,
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    viewer_count=viewer_count,
                    stream_url=stream_url,
                    headers={"User-Agent": PC_UA, "Referer": "https://www.huya.com/"},
                    engine=self.engine_name,
                )
        except Exception as exc:
            logger.warning("huya check_live failed for %s: %s", redact_text(safe_url), redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error=f"虎牙直播检测失败：{redact_text(str(exc))[:200]}",
            )
