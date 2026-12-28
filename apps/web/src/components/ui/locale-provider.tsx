"use client";

import React, { createContext, useCallback, useContext, useEffect, useState } from "react";

export type Locale = "zh" | "en";

interface LocaleContextValue {
  locale: Locale;
  isZh: boolean;
  setLocale: (next: Locale) => void;
  toggleLocale: () => void;
  t: (zh: string, en: string) => string;
}

const STORAGE_KEY = "aclex_locale";

const LocaleContext = createContext<LocaleContextValue>({
  locale: "zh",
  isZh: true,
  setLocale: () => {},
  toggleLocale: () => {},
  t: (zh) => zh,
});

const STATUS_ZH: Record<string, string> = {
  completed: "已完成",
  verified: "已校验",
  online: "在线",
  busy: "忙碌",
  healthy: "正常",
  live: "直播中",
  recording: "录制中",
  stopping: "停止中",
  finalizing: "合并保存中",
  running: "运行中",
  info: "信息",
  queued: "排队中",
  pending: "等待中",
  paused: "已暂停",
  retrying: "重试中",
  warn: "警告",
  degraded: "异常",
  interrupted: "已中断",
  offline: "未开播",
  cancelled: "已取消",
  deleted: "已删除",
  failed: "失败",
  error: "错误",
  check_failed: "检测失败",
  unconfigured: "未配置",
  unknown: "未知",
};

const TASK_TYPE_ZH: Record<string, string> = {
  recording: "直播录制",
  upload: "云端转存",
  parse: "媒体解析",
  live_monitor: "开播监控",
  media: "媒体处理",
};

const WORKER_TYPE_ZH: Record<string, string> = {
  parser: "解析服务",
  downloader: "下载服务",
  recorder: "录制服务",
  media: "媒体处理",
  "media-worker": "媒体处理",
  scheduler: "调度服务",
};

const MEDIA_TYPE_ZH: Record<string, string> = {
  video: "视频",
  image: "图片",
  audio: "音频",
  recording: "录播",
  cover: "封面",
  subtitle: "字幕",
};

const TRIGGER_MODE_ZH: Record<string, string> = {
  auto: "自动",
  manual: "手动",
};

const CAPABILITY_LABELS: Record<string, { zh: string; en: string }> = {
  video_parse: { zh: "视频解析", en: "Video Parse" },
  video_download: { zh: "视频下载", en: "Video DL" },
  audio_extract: { zh: "音频提取", en: "Audio" },
  subtitles: { zh: "字幕", en: "Subtitles" },
  cover: { zh: "封面", en: "Cover" },
  live_status: { zh: "开播检测", en: "Live Check" },
  live_record: { zh: "直播录制", en: "Live Record" },
  image_parse: { zh: "图片解析", en: "Image Parse" },
  image_download: { zh: "图片下载", en: "Image DL" },
  gallery: { zh: "图集", en: "Gallery" },
  original_image: { zh: "原图", en: "Original" },
  cookie_recommended: { zh: "建议 Cookie", en: "Cookie Rec." },
};

export function translateCapability(key: string, locale: Locale): string {
  const entry = CAPABILITY_LABELS[(key || "").toLowerCase()];
  if (!entry) return key;
  return locale === "zh" ? entry.zh : entry.en;
}

export function translateStatus(status: string, locale: Locale): string {
  if (locale !== "zh") return status;
  const key = (status || "unknown").toLowerCase();
  return STATUS_ZH[key] || status;
}

const PLATFORM_LABELS: Record<string, string> = {
  douyin: "抖音",
  kuaishou: "快手",
  bilibili: "Bilibili",
  twitch: "Twitch",
  youtube: "YouTube",
  instagram: "Instagram",
  twitter: "X",
  tiktok: "TikTok",
  xiaohongshu: "小红书",
  weibo: "微博",
  pipixia: "皮皮虾",
  pixiv: "Pixiv",
  pinterest: "Pinterest",
  yy: "YY直播",
  huya: "虎牙",
  douyu: "斗鱼",
  netease_cc: "网易CC",
  longzhu: "龙珠",
  soop: "SOOP",
  pandatv: "PandaTV",
  inke: "映客",
  huajiao: "花椒",
  v6cn: "六间房",
  jiuxiu: "九秀",
};

export function platformLabel(code?: string | null): string {
  if (!code) return "";
  return PLATFORM_LABELS[code.toLowerCase()] || code;
}

export function translateTaskType(taskType: string, locale: Locale): string {
  if (locale !== "zh") return taskType;
  return TASK_TYPE_ZH[(taskType || "").toLowerCase()] || taskType;
}

export function translateWorkerType(workerType: string, locale: Locale): string {
  if (locale !== "zh") return workerType;
  return WORKER_TYPE_ZH[(workerType || "").toLowerCase()] || workerType;
}

export function translateMediaType(mediaType: string, locale: Locale): string {
  if (locale !== "zh") return mediaType;
  return MEDIA_TYPE_ZH[(mediaType || "").toLowerCase()] || mediaType;
}

export function translateTriggerMode(mode: string, locale: Locale): string {
  if (locale !== "zh") return mode;
  return TRIGGER_MODE_ZH[(mode || "").toLowerCase()] || mode;
}

function applyLocaleMeta(locale: Locale) {
  if (typeof document === "undefined") return;
  document.documentElement.lang = locale === "zh" ? "zh-CN" : "en";
  document.title =
    locale === "zh"
      ? "Aclex — 媒体解析与直播录制"
      : "Aclex — Media Parsing & Live Recording";
}

export function LocaleProvider({ children }: { children: React.ReactNode }) {
  const [locale, setLocaleState] = useState<Locale>("zh");

  useEffect(() => {
    let saved: Locale = "zh";
    try {
      const raw = localStorage.getItem(STORAGE_KEY);
      if (raw === "zh" || raw === "en") {
        saved = raw;
      }
    } catch {
      // ignore storage errors
    }
    setLocaleState(saved);
    applyLocaleMeta(saved);
  }, []);

  const setLocale = useCallback((next: Locale) => {
    setLocaleState(next);
    try {
      localStorage.setItem(STORAGE_KEY, next);
    } catch {
      // ignore storage errors
    }
    applyLocaleMeta(next);
  }, []);

  const toggleLocale = useCallback(() => {
    setLocale(locale === "zh" ? "en" : "zh");
  }, [locale, setLocale]);

  const t = useCallback(
    (zh: string, en: string) => (locale === "zh" ? zh : en),
    [locale]
  );

  return (
    <LocaleContext.Provider value={{ locale, isZh: locale === "zh", setLocale, toggleLocale, t }}>
      {children}
    </LocaleContext.Provider>
  );
}

export function useLocale() {
  return useContext(LocaleContext);
}
