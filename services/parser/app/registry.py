from __future__ import annotations

from typing import Dict, List, Optional, Tuple

from adapters.base import BasePlatformAdapter
from adapters.platforms.image.generic import GenericImageAdapter
from adapters.platforms.image.instagram import InstagramImageAdapter
from adapters.platforms.image.pinterest import PinterestImageAdapter
from adapters.platforms.image.pixiv import PixivImageAdapter
from adapters.platforms.live.bilibili import BilibiliLiveAdapter
from adapters.platforms.live.douyin import DouyinLiveAdapter
from adapters.platforms.live.douyu import DouyuLiveAdapter
from adapters.platforms.live.huya import HuyaLiveAdapter
from adapters.platforms.live.huajiao import HuajiaoLiveAdapter
from adapters.platforms.live.inke import InkeLiveAdapter
from adapters.platforms.live.jiuxiu import JiuxiuLiveAdapter
from adapters.platforms.live.kuaishou import KuaishouLiveAdapter
from adapters.platforms.live.longzhu import LongzhuLiveAdapter
from adapters.platforms.live.netease_cc import NeteaseCCLiveAdapter
from adapters.platforms.live.pandatv import PandaTVLiveAdapter
from adapters.platforms.live.soop import SoopLiveAdapter
from adapters.platforms.live.twitch import TwitchLiveAdapter
from adapters.platforms.live.v6cn import V6CNLiveAdapter
from adapters.platforms.live.youtube import YouTubeLiveAdapter
from adapters.platforms.live.yy import YYLiveAdapter
from adapters.platforms.video.bilibili import BilibiliVideoAdapter
from adapters.platforms.video.douyin import DouyinVideoAdapter
from adapters.platforms.video.generic import GenericVideoAdapter
from adapters.platforms.video.kuaishou import KuaishouVideoAdapter
from adapters.platforms.video.pipixia import PipixiaVideoAdapter
from adapters.platforms.video.tiktok import TikTokVideoAdapter
from adapters.platforms.video.twitch import TwitchVideoAdapter
from adapters.platforms.video.twitter import TwitterVideoAdapter
from adapters.platforms.video.weibo import WeiboVideoAdapter
from adapters.platforms.video.xiaohongshu import XiaohongshuVideoAdapter
from adapters.platforms.video.youtube import YouTubeVideoAdapter
from app.cookie_checker import validate_platform_cookie
from engines.gallerydl.engine import GalleryDlEngine
from engines.ytdlp.engine import YtDlpEngine


class PlatformRegistry:
    """Modular platform adapter registry with domain matching and generic fallback."""

    def __init__(self) -> None:
        self.ytdlp = YtDlpEngine()
        self.gallerydl = GalleryDlEngine()

        self.video_adapters: List[BasePlatformAdapter] = [
            YouTubeVideoAdapter(self.ytdlp, self.gallerydl),
            BilibiliVideoAdapter(self.ytdlp, self.gallerydl),
            DouyinVideoAdapter(self.ytdlp, self.gallerydl),
            KuaishouVideoAdapter(self.ytdlp, self.gallerydl),
            WeiboVideoAdapter(self.ytdlp, self.gallerydl),
            XiaohongshuVideoAdapter(self.ytdlp, self.gallerydl),
            PipixiaVideoAdapter(self.ytdlp, self.gallerydl),
            TikTokVideoAdapter(self.ytdlp, self.gallerydl),
            TwitchVideoAdapter(self.ytdlp, self.gallerydl),
            TwitterVideoAdapter(self.ytdlp, self.gallerydl),
        ]
        self.generic_video = GenericVideoAdapter(self.ytdlp, self.gallerydl)

        self.image_adapters: List[BasePlatformAdapter] = [
            InstagramImageAdapter(self.ytdlp, self.gallerydl),
            PinterestImageAdapter(self.ytdlp, self.gallerydl),
            PixivImageAdapter(self.ytdlp, self.gallerydl),
            DouyinVideoAdapter(self.ytdlp, self.gallerydl),
            KuaishouVideoAdapter(self.ytdlp, self.gallerydl),
            WeiboVideoAdapter(self.ytdlp, self.gallerydl),
            XiaohongshuVideoAdapter(self.ytdlp, self.gallerydl),
            PipixiaVideoAdapter(self.ytdlp, self.gallerydl),
        ]
        self.generic_image = GenericImageAdapter(self.ytdlp, self.gallerydl)

        self.live_adapters: List[BasePlatformAdapter] = [
            DouyinLiveAdapter(self.ytdlp, self.gallerydl),
            BilibiliLiveAdapter(self.ytdlp, self.gallerydl),
            KuaishouLiveAdapter(self.ytdlp, self.gallerydl),
            YYLiveAdapter(self.ytdlp, self.gallerydl),
            DouyuLiveAdapter(self.ytdlp, self.gallerydl),
            HuyaLiveAdapter(self.ytdlp, self.gallerydl),
            NeteaseCCLiveAdapter(self.ytdlp, self.gallerydl),
            LongzhuLiveAdapter(self.ytdlp, self.gallerydl),
            SoopLiveAdapter(self.ytdlp, self.gallerydl),
            PandaTVLiveAdapter(self.ytdlp, self.gallerydl),
            InkeLiveAdapter(self.ytdlp, self.gallerydl),
            HuajiaoLiveAdapter(self.ytdlp, self.gallerydl),
            V6CNLiveAdapter(self.ytdlp, self.gallerydl),
            JiuxiuLiveAdapter(self.ytdlp, self.gallerydl),
            TwitchLiveAdapter(self.ytdlp, self.gallerydl),
            YouTubeLiveAdapter(self.ytdlp, self.gallerydl),
        ]

    def resolve(self, url: str, media_kind: str = "video", platform_hint: Optional[str] = None) -> BasePlatformAdapter:
        kind = (media_kind or "video").strip().lower()
        if kind in ("image", "gallery"):
            pool = self.image_adapters
            fallback = self.generic_image
        elif kind == "live":
            pool = self.live_adapters
            fallback = self.generic_video
        else:
            pool = self.video_adapters
            fallback = self.generic_video

        if platform_hint:
            hint = platform_hint.strip().lower()
            for adapter in pool:
                # A hint only selects the adapter when the URL host actually
                # belongs to that platform; otherwise a look-alike short link
                # could make a cookie-bearing native adapter request an
                # attacker host. Mismatched hints fall through to domain
                # matching / generic below.
                if adapter.code == hint and adapter.matches(url):
                    return adapter

        for adapter in pool:
            if adapter.matches(url):
                return adapter
        # Auto-detect image-only platforms (Instagram, Pinterest, Pixiv) even when submitted in unified mode.
        if kind in ("video", "auto"):
            for adapter in self.image_adapters:
                if adapter.code not in ("douyin", "kuaishou", "weibo", "xiaohongshu", "pipixia") and adapter.matches(url):
                    return adapter
        return fallback

    def health_by_code(
        self,
        code: str,
        cookie_file: Optional[str] = None,
        labeled_cookie_files: Optional[List[Tuple[str, str]]] = None,
    ) -> Dict[str, object]:
        all_adapters = (
            self.video_adapters
            + [self.generic_video]
            + self.image_adapters
            + [self.generic_image]
            + self.live_adapters
        )
        norm_code = (code or "").strip().lower()
        matched = [a.health_check() for a in all_adapters if a.code == norm_code]
        if not matched:
            return {"code": code, "healthy": False, "error": "platform adapter not registered"}
        engine_healthy = all(m["healthy"] for m in matched)
        if not engine_healthy:
            return {"code": code, "healthy": False, "error": "底层解析引擎不可用", "adapters": matched}
        if labeled_cookie_files and len(labeled_cookie_files) > 1:
            valid_accounts: List[str] = []
            invalid_labels: List[str] = []
            first_error: Optional[str] = None
            for label, cf in labeled_cookie_files:
                res = validate_platform_cookie(norm_code, cf)
                if res.get("valid"):
                    acc = str(res.get("account") or label).strip()
                    valid_accounts.append(f"{label}({acc})" if acc and acc != label else label)
                else:
                    invalid_labels.append(label)
                    if not first_error and res.get("error"):
                        first_error = str(res["error"])
            total = len(labeled_cookie_files)
            valid_count = len(valid_accounts)
            if valid_count > 0:
                account_summary = "、".join(valid_accounts[:4])
                if len(valid_accounts) > 4:
                    account_summary += f" 等 {valid_count} 个账号"
                if invalid_labels:
                    msg = (
                        f"Cookie 池共 {total} 个，其中 {valid_count} 个有效（{account_summary}），"
                        f"{len(invalid_labels)} 个已失效（{'、'.join(invalid_labels)}），请及时更新失效账号"
                    )
                else:
                    msg = f"Cookie 池全部 {total} 个账号均有效（{account_summary}），支持轮询防限流"
                return {
                    "code": code,
                    "healthy": True,
                    "cookie_status": "valid" if not invalid_labels else "partial",
                    "account": account_summary,
                    "message": msg,
                    "error": None,
                    "adapters": matched,
                }
            return {
                "code": code,
                "healthy": False,
                "cookie_status": "expired",
                "account": None,
                "message": None,
                "error": first_error or f"Cookie 池全部 {total} 个账号均已失效（{'、'.join(invalid_labels)}），请重新导入 Cookie",
                "adapters": matched,
            }
        cookie_res = validate_platform_cookie(norm_code, cookie_file)
        return {
            "code": code,
            "healthy": bool(engine_healthy and cookie_res.get("valid")),
            "cookie_status": cookie_res.get("cookie_status"),
            "account": cookie_res.get("account"),
            "message": cookie_res.get("message"),
            "error": cookie_res.get("error"),
            "adapters": matched,
        }
