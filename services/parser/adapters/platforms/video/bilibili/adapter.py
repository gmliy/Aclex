from __future__ import annotations

import logging
import re
from typing import Optional

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.security import filter_external_url, request_capped
from schemas.models import ParseResult

logger = logging.getLogger(__name__)
_BVID_RE = re.compile(r"\b(BV[0-9A-Za-z]{10})\b")


class BilibiliVideoAdapter(BasePlatformAdapter):
    code = "bilibili"
    name = "Bilibili"
    media_type = "video"
    engine_name = "yt-dlp"
    version = "1.1.0"
    domains = ["bilibili.com", "b23.tv"]
    capabilities = {
        "video_parse": True,
        "video_download": True,
        "audio_extract": True,
        "subtitles": True,
        "cover": True,
        "cookie_recommended": True,
    }

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        res = super().parse(url, cookie_file=cookie_file)
        if not res.author_avatar:
            bvid_match = _BVID_RE.search(res.external_id or "") or _BVID_RE.search(res.source_url or "") or _BVID_RE.search(url or "")
            if bvid_match:
                try:
                    with httpx.Client(
                        follow_redirects=False,
                        timeout=httpx.Timeout(6.0, connect=4.0),
                        headers={"User-Agent": "Mozilla/5.0", "Referer": "https://www.bilibili.com/"},
                    ) as client:
                        resp = request_capped(
                            client,
                            "GET",
                            f"https://api.bilibili.com/x/web-interface/view?bvid={bvid_match.group(1)}",
                            max_bytes=262144,
                        )
                    if resp.status_code == 200:
                        data = (resp.json() or {}).get("data") or {}
                        owner = data.get("owner") or {}
                        face = owner.get("face")
                        if isinstance(face, str) and face.strip():
                            if face.startswith("//"):
                                face = "https:" + face
                            elif face.startswith("http://"):
                                face = "https://" + face[len("http://"):]
                            res.author_avatar = filter_external_url(face, allow_private=config.allow_private_urls)
                        mid = owner.get("mid")
                        if not res.author_url and mid:
                            res.author_url = f"https://space.bilibili.com/{mid}"
                except Exception:
                    logger.debug("bilibili video avatar enrichment skipped", exc_info=True)
        return res
