from __future__ import annotations

import logging
from typing import Optional
from urllib.parse import urljoin, urlparse, urlunparse

import httpx

from adapters.base import BasePlatformAdapter
from app.config import config
from app.security import redact_text, request_capped, validate_external_url
from schemas.models import ParseResult

logger = logging.getLogger(__name__)

PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)


def _resolve_share_url(url: str) -> str:
    """Resolve an instagram.com/share/<code> link to its canonical post URL.

    Share links hide whether the target is a reel or a photo post, so the
    path-based routing below cannot tell. gallery-dl on a share link to a
    reel only yields ytdl:// pseudo URLs (filtered out as unusable), and
    the anonymous yt-dlp fallback then fails on audience-restricted reels
    that the logged-in cookie could have resolved. The redirect itself is
    public, so no cookie is sent; the target is SSRF-validated and must
    stay on instagram.com. Any failure returns the original URL.
    """
    try:
        with httpx.Client(follow_redirects=False, timeout=httpx.Timeout(10.0, connect=5.0)) as client:
            resp = request_capped(
                client,
                "GET",
                url,
                max_bytes=65536,
                truncate=True,
                headers={"User-Agent": PC_UA},
            )
        location = resp.headers.get("location")
        if not location:
            return url
        target = validate_external_url(
            urljoin(url, location), allow_private=config.allow_private_urls
        )
        parsed = urlparse(target)
        host = (parsed.hostname or "").rstrip(".").lower()
        if host != "instagram.com" and not host.endswith(".instagram.com"):
            return url
        # Drop tracking query (dmpr/jplx/...); the path identifies the post.
        return urlunparse((parsed.scheme, parsed.netloc, parsed.path, "", "", ""))
    except Exception as exc:
        logger.debug("instagram share resolve failed: %s", redact_text(str(exc)))
        return url


class InstagramImageAdapter(BasePlatformAdapter):
    code = 'instagram'
    name = 'Instagram'
    media_type = 'image'
    engine_name = 'gallery-dl'
    version = "1.0.0"
    domains = ['instagram.com']
    capabilities = {'image_parse': True, 'image_download': True, 'gallery': True, 'cookie_recommended': True}

    def parse(self, url: str, cookie_file: Optional[str] = None) -> ParseResult:
        path = (urlparse(url).path or "").lower()
        if "/share/" in path:
            url = _resolve_share_url(url)
            path = (urlparse(url).path or "").lower()
        is_video_path = "/reel/" in path or "/reels/" in path or "/tv/" in path
        errors: list[str] = []

        # Reels / IGTV are videos. gallery-dl returns them as ytdl:// pseudo
        # URLs that the media proxy cannot fetch (SSRF-blocked), so route
        # them to yt-dlp which resolves the real CDN URL. If the cookie
        # session is challenged/rate-limited, anonymous yt-dlp still works
        # for many public reels, so retry without the cookie.
        if is_video_path:
            for cf in (cookie_file, None):
                try:
                    return self.ytdlp.parse_video(url, platform_code=self.code, cookie_file=cf)
                except Exception as exc:
                    errors.append(str(exc))

        try:
            result = self.gallerydl.parse_images(url, platform_code=self.code, cookie_file=cookie_file)
        except Exception as exc:
            errors.append(str(exc))
            result = None

        if result is not None and result.items:
            # A single-video /p/ post recovered from gallery-dl's ytdl:// item
            # should still return a clean video ParseResult (via yt-dlp when
            # available, or directly from the recovered CDN video_url). Mixed
            # carousels (len > 1) keep all images + videos together.
            if len(result.items) == 1 and result.items[0].live_video_url:
                for cf in (cookie_file, None):
                    try:
                        return self.ytdlp.parse_video(url, platform_code=self.code, cookie_file=cf)
                    except Exception as exc:
                        errors.append(str(exc))
                only = result.items[0]
                return ParseResult(
                    platform_code=self.code,
                    media_kind="video",
                    engine=result.engine,
                    source_url=result.source_url,
                    title=result.title,
                    author=result.author,
                    author_url=result.author_url,
                    author_avatar=result.author_avatar,
                    thumbnail_url=only.preview_url or only.url,
                    resolution=f"{only.width}x{only.height}" if only.width and only.height else None,
                    item_count=1,
                    raw_summary={"extractor": "instagram", "play_url": only.live_video_url},
                )
            return result

        # gallery-dl found nothing usable (e.g. a /p/ video whose ytdl://
        # items were filtered out by the engine). Audience-restricted posts
        # need the logged-in cookie, so try it first; anonymous yt-dlp is
        # the fallback for when the cookie session itself is challenged.
        if not is_video_path:
            for cf in (cookie_file, None):
                try:
                    return self.ytdlp.parse_video(url, platform_code=self.code, cookie_file=cf)
                except Exception as exc:
                    errors.append(str(exc))

        detail = "; ".join(errors)[:400]
        raise RuntimeError(
            "Instagram parse failed: cookie session may be challenged or expired "
            "(re-login in the Instagram app, complete any verification, then re-export "
            f"the cookie in Platform Plugins). Detail: {detail}"
        )
