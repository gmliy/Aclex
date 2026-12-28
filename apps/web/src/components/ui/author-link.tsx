"use client";

import React, { useEffect, useState } from "react";
import { ArrowUpRight, User } from "lucide-react";
import { cn } from "@/lib/utils";
import { getApiBase, getAuthToken } from "@/lib/api";
import { platformLabel, useLocale } from "@/components/ui/locale-provider";

const avatarBlobCache = new Map<string, Promise<string | null>>();
const MAX_AVATAR_CACHE_ENTRIES = 256;

function fetchAuthenticatedAvatar(proxyPath: string): Promise<string | null> {
  const existing = avatarBlobCache.get(proxyPath);
  if (existing) return existing;
  if (avatarBlobCache.size >= MAX_AVATAR_CACHE_ENTRIES) {
    const firstKey = avatarBlobCache.keys().next().value;
    if (firstKey) avatarBlobCache.delete(firstKey);
  }
  const req = (async () => {
    try {
      const token = getAuthToken();
      const headers: Record<string, string> = {};
      if (token) headers.Authorization = `Bearer ${token}`;
      const res = await fetch(`${getApiBase()}${proxyPath}`, { headers });
      if (!res.ok) return null;
      const blob = await res.blob();
      if (!blob || blob.size === 0 || !blob.type.startsWith("image/")) return null;
      return URL.createObjectURL(blob);
    } catch {
      return null;
    }
  })();
  avatarBlobCache.set(proxyPath, req);
  req.then((val) => {
    if (!val) avatarBlobCache.delete(proxyPath);
  });
  return req;
}

function useAuthorAvatar(proxyPath?: string | null): string | null {
  const [blobUrl, setBlobUrl] = useState<string | null>(null);
  useEffect(() => {
    const path = (proxyPath || "").trim();
    if (!path) {
      setBlobUrl(null);
      return;
    }
    let active = true;
    fetchAuthenticatedAvatar(path).then((url) => {
      if (active) setBlobUrl(url);
    });
    return () => {
      active = false;
    };
  }, [proxyPath]);
  return blobUrl;
}

export interface AuthorLinkProps {
  name?: string | null;
  platformCode?: string | null;
  authorUrl?: string | null;
  authorId?: string | null;
  sourceUrl?: string | null;
  avatarProxyPath?: string | null;
  subtitle?: string | null;
  variant?: "pill" | "header" | "title";
  size?: "sm" | "md";
  statusDot?: "recording" | "live" | "none";
  className?: string;
}

function isSafeHttpUrl(raw?: string | null): string | null {
  const s = (raw || "").trim();
  if (!s) return null;
  try {
    const u = new URL(s);
    if (u.protocol === "http:" || u.protocol === "https:") {
      return u.toString();
    }
  } catch {
    // ignore malformed URL
  }
  return null;
}

function isMobileBrowser(): boolean {
  if (typeof navigator === "undefined") return false;
  const ua = navigator.userAgent || "";
  if (/iPhone|iPad|iPod|Android/i.test(ua)) return true;
  if (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1) return true;
  return false;
}

function extractFirstHandle(raw?: string | null): string {
  const s = (raw || "").trim().replace(/^@/, "");
  return /^[A-Za-z0-9_.-]{1,80}$/.test(s) ? s : "";
}

function extractDigits(raw?: string | null): string {
  const s = (raw || "").trim();
  return /^\d{2,32}$/.test(s) ? s : "";
}

function extractPathSegment(urlStr: string, pattern: RegExp): string {
  const m = urlStr.match(pattern);
  return m && m[1] ? m[1].trim() : "";
}

export function resolveAuthorLinks(opts: {
  platformCode?: string | null;
  authorUrl?: string | null;
  authorId?: string | null;
  sourceUrl?: string | null;
}): { webUrl: string | null; appUrl: string | null } {
  const plat = (opts.platformCode || "").trim().toLowerCase();
  const explicitWeb = isSafeHttpUrl(opts.authorUrl);
  const fallbackSource = isSafeHttpUrl(opts.sourceUrl);
  const rawId = (opts.authorId || "").trim();

  let webUrl = explicitWeb;
  if (!webUrl) {
    switch (plat) {
      case "douyin":
        if (rawId && !/^\d+$/.test(rawId) && rawId.startsWith("MS4w")) {
          webUrl = `https://www.douyin.com/user/${encodeURIComponent(rawId)}`;
        }
        break;
      case "kuaishou":
        if (rawId && extractFirstHandle(rawId)) {
          webUrl = `https://www.kuaishou.com/profile/${encodeURIComponent(rawId)}`;
        }
        break;
      case "bilibili":
        if (extractDigits(rawId)) {
          webUrl = `https://space.bilibili.com/${rawId}`;
        }
        break;
      case "twitter":
      case "x":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://x.com/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "instagram":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.instagram.com/${encodeURIComponent(extractFirstHandle(rawId))}/`;
        }
        break;
      case "tiktok":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.tiktok.com/@${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "twitch":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.twitch.tv/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "pixiv":
        if (extractDigits(rawId)) {
          webUrl = `https://www.pixiv.net/users/${rawId}`;
        }
        break;
      case "pinterest":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.pinterest.com/${encodeURIComponent(extractFirstHandle(rawId))}/`;
        }
        break;
      case "weibo":
        if (extractDigits(rawId)) {
          webUrl = `https://weibo.com/u/${extractDigits(rawId)}`;
        }
        break;
      case "xiaohongshu":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.xiaohongshu.com/user/profile/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "pipixia":
        if (extractDigits(rawId)) {
          webUrl = `https://h5.pipix.com/user/${extractDigits(rawId)}`;
        }
        break;
      case "yy":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.yy.com/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "douyu":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.douyu.com/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "huya":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.huya.com/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "netease_cc":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://cc.163.com/${encodeURIComponent(extractFirstHandle(rawId))}/`;
        }
        break;
      case "longzhu":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.longzhu.com/live/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "soop":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://play.sooplive.co.kr/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "pandatv":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.pandalive.co.kr/live/play/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "inke":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://mlive.inke.cn/app/hot/live?uid=${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "huajiao":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.huajiao.com/l/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "v6cn":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://v.6.cn/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      case "jiuxiu":
        if (extractFirstHandle(rawId)) {
          webUrl = `https://www.9xiu.com/${encodeURIComponent(extractFirstHandle(rawId))}`;
        }
        break;
      default:
        break;
    }
  }
  if (!webUrl) {
    webUrl = fallbackSource;
  }

  let appUrl: string | null = null;
  if (webUrl) {
    switch (plat) {
      case "douyin": {
        const numericUid = extractDigits(rawId);
        if (numericUid && !/live\.douyin\.com/i.test(webUrl)) {
          appUrl = `snssdk1128://user/profile/${numericUid}`;
        }
        break;
      }
      case "kuaishou": {
        const ksId =
          extractFirstHandle(rawId) ||
          extractPathSegment(webUrl, /\/(?:profile|u|user)\/([A-Za-z0-9_-]+)/i);
        if (ksId) {
          appUrl = `kwai://profile/${encodeURIComponent(ksId)}`;
        }
        break;
      }
      case "bilibili": {
        const liveRid = extractPathSegment(webUrl, /live\.bilibili\.com\/(\d+)/i);
        const spaceMid =
          extractPathSegment(webUrl, /space\.bilibili\.com\/(\d+)/i) ||
          extractDigits(rawId);
        if (liveRid) {
          appUrl = `bilibili://live/${liveRid}`;
        } else if (spaceMid) {
          appUrl = `bilibili://space/${spaceMid}`;
        }
        break;
      }
      case "twitter":
      case "x": {
        const handle =
          extractFirstHandle(rawId) ||
          extractPathSegment(webUrl, /(?:x\.com|twitter\.com)\/([A-Za-z0-9_]{1,30})(?:\/|$|\?)/i);
        if (handle && !["i", "home", "explore", "search", "status"].includes(handle.toLowerCase())) {
          appUrl = `twitter://user?screen_name=${encodeURIComponent(handle)}`;
        }
        break;
      }
      case "instagram": {
        const handle =
          extractFirstHandle(rawId) ||
          extractPathSegment(webUrl, /instagram\.com\/([A-Za-z0-9_.]{1,40})(?:\/|$|\?)/i);
        if (handle && !["p", "reel", "reels", "stories", "explore", "share"].includes(handle.toLowerCase())) {
          appUrl = `instagram://user?username=${encodeURIComponent(handle)}`;
        }
        break;
      }
      case "twitch": {
        const login =
          extractFirstHandle(rawId) ||
          extractPathSegment(webUrl, /twitch\.tv\/([A-Za-z0-9_]{2,30})(?:\/|$|\?)/i);
        if (login && !["videos", "clips", "directory"].includes(login.toLowerCase())) {
          appUrl = `twitch://stream/${encodeURIComponent(login)}`;
        }
        break;
      }
      case "pixiv": {
        const uid =
          extractPathSegment(webUrl, /pixiv\.net\/(?:[a-z]+\/)?users\/(\d+)/i) ||
          extractDigits(rawId);
        if (uid) {
          appUrl = `pixiv://users/${uid}`;
        }
        break;
      }
      case "pinterest": {
        const handle =
          extractFirstHandle(rawId) ||
          extractPathSegment(webUrl, /pinterest\.com\/([A-Za-z0-9_.-]{2,40})(?:\/|$|\?)/i);
        if (handle && !["pin", "ideas", "search"].includes(handle.toLowerCase())) {
          appUrl = `pinterest://user/${encodeURIComponent(handle)}`;
        }
        break;
      }
      case "weibo": {
        const uid =
          extractPathSegment(webUrl, /weibo\.(?:com|cn)\/(?:u|profile)\/(\d+)/i) ||
          extractDigits(rawId);
        if (uid) {
          appUrl = `sinaweibo://userinfo?uid=${uid}`;
        }
        break;
      }
      case "xiaohongshu": {
        const uid =
          extractPathSegment(webUrl, /xiaohongshu\.com\/user\/profile\/([A-Za-z0-9]+)/i) ||
          extractFirstHandle(rawId);
        if (uid) {
          appUrl = `xhsdiscover://user/${encodeURIComponent(uid)}`;
        }
        break;
      }
      case "pipixia": {
        const uid =
          extractPathSegment(webUrl, /pipix\.com\/user\/(\d+)/i) ||
          extractDigits(rawId);
        if (uid) {
          appUrl = `bds://user?user_id=${uid}`;
        }
        break;
      }
      case "douyu": {
        const rid =
          extractPathSegment(webUrl, /douyu\.com\/(\d+)/i) ||
          extractDigits(rawId);
        if (rid) {
          appUrl = `douyutvtest://?room_id=${rid}`;
        }
        break;
      }
      // YouTube and TikTok use OS Universal Links directly on HTTPS web URLs,
      // opening the native App automatically when installed and falling back to web smoothly.
      default:
        break;
    }
  }

  return { webUrl, appUrl };
}

export function openAuthorProfile(webUrl: string, appUrl: string | null) {
  if (!webUrl) return;
  if (!isMobileBrowser() || !appUrl) {
    window.open(webUrl, "_blank", "noopener,noreferrer");
    return;
  }

  let appOpened = false;
  const markOpened = () => {
    appOpened = true;
    cleanup();
  };
  const onVis = () => {
    if (document.hidden) markOpened();
  };
  const cleanup = () => {
    window.clearTimeout(timer);
    document.removeEventListener("visibilitychange", onVis);
    window.removeEventListener("pagehide", markOpened);
    window.removeEventListener("blur", markOpened);
  };

  document.addEventListener("visibilitychange", onVis);
  window.addEventListener("pagehide", markOpened, { once: true });
  window.addEventListener("blur", markOpened, { once: true });

  const timer = window.setTimeout(() => {
    cleanup();
    if (!appOpened && !document.hidden) {
      const w = window.open(webUrl, "_blank", "noopener,noreferrer");
      if (!w) {
        window.location.href = webUrl;
      }
    }
  }, 1100);

  window.location.href = appUrl;
}

function getMonogram(name: string): string {
  const cleaned = name.replace(/^[@#_\s]+/, "").trim();
  if (!cleaned) return "";
  const first = Array.from(cleaned)[0] || "";
  return /[A-Za-z0-9\u4e00-\u9fff\u3040-\u30ff\uac00-\ud7af]/.test(first) ? first.toUpperCase() : "";
}

export function AuthorLink({
  name,
  platformCode,
  authorUrl,
  authorId,
  sourceUrl,
  avatarProxyPath,
  subtitle,
  variant = "pill",
  size = "md",
  statusDot = "none",
  className,
}: AuthorLinkProps) {
  const { t } = useLocale();
  const avatarSrc = useAuthorAvatar(avatarProxyPath);
  const [imgFailed, setImgFailed] = useState(false);
  useEffect(() => {
    setImgFailed(false);
  }, [avatarSrc]);
  const displayName = (name || "").trim();
  if (!displayName) return null;

  const showImg = Boolean(avatarSrc && !imgFailed);

  const { webUrl, appUrl } = resolveAuthorLinks({
    platformCode,
    authorUrl,
    authorId,
    sourceUrl,
  });
  const monogram = getMonogram(displayName);
  const platName = platformLabel(platformCode || undefined);
  const tooltip = webUrl
    ? t(
        `前往 ${displayName}${platName ? ` 的 ${platName} 主页` : " 主页"}（手机端优先唤起 App）`,
        `Open ${displayName}${platName ? ` on ${platName}` : ""} (prefers native app on mobile)`
      )
    : displayName;

  const handleClick = (e: React.MouseEvent<HTMLAnchorElement>) => {
    if (!webUrl) return;
    e.stopPropagation();
    if (isMobileBrowser() && appUrl) {
      e.preventDefault();
      openAuthorProfile(webUrl, appUrl);
    }
  };

  if (variant === "header") {
    const avatarSize = size === "sm" ? "h-7 w-7 text-[11px]" : "h-8 w-8 text-xs";
    const avatarEl = (
      <span
        className={cn(
          "relative inline-flex shrink-0 items-center justify-center rounded-full border border-border-default bg-bg-secondary font-semibold text-fg-primary select-none transition-colors",
          webUrl && "group-hover/author:border-fg-primary/50 group-hover/author:bg-bg-subtle",
          avatarSize
        )}
        aria-hidden="true"
      >
        {showImg ? (
          // eslint-disable-next-line @next/next/no-img-element
          <img
            src={avatarSrc!}
            alt=""
            onError={() => setImgFailed(true)}
            className="h-full w-full rounded-full object-cover"
          />
        ) : monogram ? (
          monogram
        ) : (
          <User className="h-3.5 w-3.5 text-fg-muted" />
        )}
        {statusDot !== "none" && (
          <span
            className={cn(
              "absolute -bottom-0.5 -right-0.5 h-2.5 w-2.5 rounded-full ring-2 ring-bg-elevated",
              statusDot === "recording" ? "bg-status-danger animate-pulse" : "bg-status-success"
            )}
          />
        )}
      </span>
    );

    const textEl = (
      <span className="min-w-0 flex-1">
        <span className="flex items-center gap-1 min-w-0">
          <span
            className={cn(
              "truncate font-semibold text-fg-primary leading-tight",
              size === "sm" ? "text-[13px]" : "text-sm",
              webUrl && "group-hover/author:underline underline-offset-2 decoration-fg-muted/70"
            )}
          >
            {displayName}
          </span>
          {webUrl && (
            <ArrowUpRight
              className="h-3.5 w-3.5 shrink-0 text-fg-muted transition-transform duration-150 group-hover/author:text-fg-primary group-hover/author:translate-x-0.5 group-hover/author:-translate-y-0.5"
              aria-hidden="true"
            />
          )}
        </span>
        {subtitle && (
          <span className="block truncate text-[11px] text-fg-muted mt-0.5 leading-tight">
            {subtitle}
          </span>
        )}
      </span>
    );

    if (!webUrl) {
      return (
        <div className={cn("inline-flex items-center gap-2.5 min-w-0 max-w-full", className)} title={tooltip}>
          {avatarEl}
          {textEl}
        </div>
      );
    }

    return (
      <a
        href={webUrl}
        target="_blank"
        rel="noopener noreferrer"
        onClick={handleClick}
        title={tooltip}
        className={cn(
          "group/author inline-flex items-center gap-2.5 min-w-0 max-w-full rounded-lg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
          className
        )}
      >
        {avatarEl}
        {textEl}
      </a>
    );
  }

  if (variant === "title") {
    const avatarEl = (
      <span
        className={cn(
          "inline-flex h-5 w-5 shrink-0 items-center justify-center overflow-hidden rounded-full border border-border-default bg-bg-secondary text-[10px] font-semibold text-fg-primary select-none transition-colors",
          webUrl && !showImg && "group-hover/author:border-fg-primary/50 group-hover/author:bg-fg-primary group-hover/author:text-bg-primary",
          webUrl && showImg && "group-hover/author:border-fg-primary/50"
        )}
        aria-hidden="true"
      >
        {showImg ? (
          // eslint-disable-next-line @next/next/no-img-element
          <img
            src={avatarSrc!}
            alt=""
            onError={() => setImgFailed(true)}
            className="h-full w-full object-cover"
          />
        ) : monogram ? (
          monogram
        ) : (
          <User className="h-3 w-3 text-fg-muted" />
        )}
      </span>
    );

    const content = (
      <>
        {avatarEl}
        <span
          className={cn(
            "truncate text-sm font-semibold text-fg-primary leading-snug",
            webUrl && "group-hover/author:underline underline-offset-2 decoration-fg-muted/70"
          )}
        >
          {displayName}
        </span>
        {webUrl && (
          <ArrowUpRight
            className="h-3.5 w-3.5 shrink-0 text-fg-muted transition-transform duration-150 group-hover/author:text-fg-primary group-hover/author:translate-x-0.5 group-hover/author:-translate-y-0.5"
            aria-hidden="true"
          />
        )}
      </>
    );

    if (!webUrl) {
      return (
        <span className={cn("inline-flex items-center gap-1.5 min-w-0 max-w-full", className)} title={tooltip}>
          {content}
        </span>
      );
    }

    return (
      <a
        href={webUrl}
        target="_blank"
        rel="noopener noreferrer"
        onClick={handleClick}
        title={tooltip}
        className={cn(
          "group/author inline-flex items-center gap-1.5 min-w-0 max-w-full rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
          className
        )}
      >
        {content}
      </a>
    );
  }

  // variant === "pill"
  const inner = (
    <>
      <span
        className={cn(
          "inline-flex h-4 w-4 shrink-0 items-center justify-center overflow-hidden rounded-full bg-fg-primary/[0.08] text-[10px] font-semibold text-fg-primary select-none",
          webUrl && !showImg && "group-hover/author:bg-fg-primary group-hover/author:text-bg-primary transition-colors"
        )}
        aria-hidden="true"
      >
        {showImg ? (
          // eslint-disable-next-line @next/next/no-img-element
          <img
            src={avatarSrc!}
            alt=""
            onError={() => setImgFailed(true)}
            className="h-full w-full object-cover"
          />
        ) : monogram ? (
          monogram
        ) : (
          <User className="h-2.5 w-2.5" />
        )}
      </span>
      <span className="truncate font-medium text-fg-primary">{displayName}</span>
      {webUrl && (
        <ArrowUpRight
          className="h-3 w-3 shrink-0 text-fg-muted transition-transform duration-150 group-hover/author:text-fg-primary group-hover/author:translate-x-0.5 group-hover/author:-translate-y-0.5"
          aria-hidden="true"
        />
      )}
    </>
  );

  const pillClasses = cn(
    "group/author inline-flex items-center gap-1.5 max-w-full rounded-full border border-border-default/80 bg-bg-secondary/75 pl-1 pr-2 py-0.5 text-[11px] leading-tight transition-colors duration-150",
    webUrl && "hover:border-fg-muted/70 hover:bg-bg-secondary active:scale-[0.985] cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
    className
  );

  if (!webUrl) {
    return (
      <span className={pillClasses} title={tooltip}>
        {inner}
      </span>
    );
  }

  return (
    <a
      href={webUrl}
      target="_blank"
      rel="noopener noreferrer"
      onClick={handleClick}
      title={tooltip}
      className={pillClasses}
    >
      {inner}
    </a>
  );
}
