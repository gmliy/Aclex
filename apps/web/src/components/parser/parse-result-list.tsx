"use client";

import React, { useEffect, useState } from "react";
import Link from "next/link";
import { Check, CloudUpload, Copy, Download, Eye, Film, Image as ImageIcon, Music, Play, RefreshCw, RotateCcw, Sparkles, X } from "lucide-react";
import {
  buildParseMediaUrlWithToken,
  buildSignedParseMediaUrl,
  ParseMediaPart,
  requestStreamToken,
} from "@/lib/api";
import { copyTextToClipboard, formatDateTime } from "@/lib/utils";
import { Button, Card, CardContent, CardHeader, StatusBadge } from "@/components/ui/primitives";
import { platformLabel, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { ViewMode } from "@/components/ui/view-mode-toggle";
import { SaveStorageModal, StorageTargetKind } from "@/components/parser/save-storage-modal";
import { AuthorLink } from "@/components/ui/author-link";

export interface ParseTaskMediaItem {
  index?: number;
  url: string;
  preview_url?: string;
  backup_urls?: string[];
  live_video_url?: string;
  is_live_photo?: boolean;
  filename?: string;
  ext?: string;
}

export interface ParseTaskItem {
  id: string;
  source_url: string;
  media_kind?: string;
  platform_code?: string;
  engine?: string;
  status: string;
  progress: number;
  error_message?: string;
  result_summary?: {
    media_kind?: string;
    title?: string;
    author?: string;
    author_url?: string;
    author_avatar?: string;
    thumbnail_url?: string;
    duration_seconds?: number;
    resolution?: string;
    item_count?: number;
    formats?: Array<{ format_id: string; ext?: string; resolution?: string; format_note?: string }>;
    items?: ParseTaskMediaItem[];
    raw_summary?: {
      play_url?: string;
      author_id?: string;
      author_sec_uid?: string;
      has_live_photos?: boolean;
      live_photo_count?: number;
    };
    saved_storage?: {
      target?: string;
      status?: "saving" | "saved" | "failed";
      count?: number;
      media_file_ids?: string[];
      error?: string;
      updated_at?: string;
    };
  };
  created_at: string;
}

interface PreviewEntry {
  index: number;
  imageUrl: string;
  videoUrl?: string;
  isLivePhoto: boolean;
}

interface PreviewState {
  task: ParseTaskItem;
  isImage: boolean;
  entries: PreviewEntry[];
  videoUrl?: string;
}

type ClientPlatform = "android" | "ios" | "desktop";

function detectClientPlatform(): ClientPlatform {
  if (typeof navigator === "undefined") return "desktop";
  const ua = navigator.userAgent || "";
  if (/Android/i.test(ua)) return "android";
  if (/iPhone|iPad|iPod/i.test(ua)) return "ios";
  // iPadOS 13+ reports Macintosh in UA with touch points
  if (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1) return "ios";
  return "desktop";
}

function PreviewImageCard({
  entry,
  totalCount,
  clientPlatform,
  busy,
  onDownload,
}: {
  entry: PreviewEntry;
  totalCount: number;
  clientPlatform: ClientPlatform;
  busy: boolean;
  onDownload: (opts: { index: number; part?: ParseMediaPart }) => void;
}) {
  const { t } = useLocale();
  const [retryCount, setRetryCount] = useState(0);
  const [status, setStatus] = useState<"loading" | "loaded" | "error">("loading");
  const [playingLive, setPlayingLive] = useState(Boolean(entry.isLivePhoto && entry.videoUrl));

  const imgSrc = retryCount === 0 ? entry.imageUrl : `${entry.imageUrl}&_r=${retryCount}`;

  useEffect(() => {
    setStatus("loading");
  }, [imgSrc]);

  const handleImgError = () => {
    if (retryCount < 3) {
      const delayMs = (retryCount + 1) * 1200;
      window.setTimeout(() => {
        setRetryCount((c) => c + 1);
      }, delayMs);
    } else {
      setStatus("error");
    }
  };

  const handleManualRetry = () => {
    setStatus("loading");
    setRetryCount((c) => c + 1);
  };

  return (
    <div className="space-y-2 rounded-lg border border-border-subtle p-2 bg-bg-secondary/40">
      <div className="relative min-h-[180px] flex items-center justify-center rounded bg-bg-subtle/60 overflow-hidden">
        <span className="absolute top-2 right-2 z-10 rounded bg-black/60 px-1.5 py-0.5 text-[11px] font-medium text-white tabular-nums">
          {entry.index + 1} / {totalCount}
        </span>

        {entry.isLivePhoto && entry.videoUrl && (
          <button
            type="button"
            onClick={() => setPlayingLive((v) => !v)}
            className="absolute top-2 left-2 z-10 inline-flex items-center gap-1 rounded-full bg-black/70 px-2 py-0.5 text-[11px] font-medium text-amber-300 hover:bg-black/85 transition-colors"
            title={playingLive ? t("切回静态图", "Show still photo") : t("播放实况动态", "Play Live Photo")}
          >
            <Sparkles className="h-3 w-3" />
            {playingLive ? t("实况播放中", "LIVE Playing") : t("LIVE 实况", "LIVE")}
          </button>
        )}

        {playingLive && entry.videoUrl ? (
          <video
            src={entry.videoUrl}
            poster={entry.imageUrl}
            controls
            autoPlay
            muted
            loop
            playsInline
            className="w-full max-h-[60vh] object-contain rounded bg-black"
          />
        ) : status === "error" ? (
          <div className="flex flex-col items-center justify-center gap-2 py-10 px-4 text-center">
            <span className="text-xs text-fg-muted">{t("图片加载失败", "Failed to load image")}</span>
            <Button variant="outline" size="sm" onClick={handleManualRetry}>
              <RefreshCw className="h-3.5 w-3.5" />
              {t("重新加载", "Retry")}
            </Button>
          </div>
        ) : (
          <>
            {status === "loading" && (
              <div className="absolute inset-0 flex items-center justify-center text-xs text-fg-muted">
                <RefreshCw className="h-4 w-4 animate-spin mr-1.5" />
                {t("加载中...", "Loading...")}
              </div>
            )}
            {/* eslint-disable-next-line @next/next/no-img-element */}
            <img
              src={imgSrc}
              alt={`preview-${entry.index + 1}`}
              decoding="async"
              onLoad={() => setStatus("loaded")}
              onError={handleImgError}
              className={`w-full max-h-[60vh] object-contain rounded transition-opacity duration-200 ${
                status === "loaded" ? "opacity-100" : "opacity-0"
              }`}
            />
          </>
        )}
      </div>

      {entry.isLivePhoto && entry.videoUrl ? (
        clientPlatform === "android" ? (
          <div className="space-y-1.5">
            <Button
              variant="primary"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "motion" })}
            >
              <Sparkles className="h-3.5 w-3.5 shrink-0" />
              {t("下载实况图 (.jpg)", "Download Motion Photo (.jpg)")}
            </Button>
            <div className="grid grid-cols-2 gap-1.5">
              <Button
                variant="outline"
                size="sm"
                className="w-full px-2 text-xs"
                disabled={busy}
                onClick={() => onDownload({ index: entry.index, part: "video" })}
              >
                <Play className="h-3 w-3 shrink-0" />
                {t("实况视频", "Video")}
              </Button>
              <Button
                variant="outline"
                size="sm"
                className="w-full px-2 text-xs"
                disabled={busy}
                onClick={() => onDownload({ index: entry.index, part: "image" })}
              >
                <Download className="h-3 w-3 shrink-0" />
                {t("原图", "Still")}
              </Button>
            </div>
          </div>
        ) : clientPlatform === "ios" ? (
          <div className="grid grid-cols-3 gap-1.5">
            <Button
              variant="primary"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "video" })}
            >
              <Play className="h-3 w-3 shrink-0" />
              {t("实况视频", "Video")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "livp" })}
            >
              <Sparkles className="h-3 w-3 shrink-0" />
              {t("实况.livp", "LIVP")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "image" })}
            >
              <Download className="h-3 w-3 shrink-0" />
              {t("原图", "Still")}
            </Button>
          </div>
        ) : (
          <div className="grid grid-cols-2 gap-1.5">
            <Button
              variant="primary"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "motion" })}
            >
              <Sparkles className="h-3 w-3 shrink-0" />
              {t("安卓实况 .jpg", "Android .jpg")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "livp" })}
            >
              <Sparkles className="h-3 w-3 shrink-0" />
              {t("苹果 .livp", "Apple .livp")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "video" })}
            >
              <Play className="h-3 w-3 shrink-0" />
              {t("实况视频", "Video")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="w-full px-2 text-xs"
              disabled={busy}
              onClick={() => onDownload({ index: entry.index, part: "image" })}
            >
              <Download className="h-3 w-3 shrink-0" />
              {t("原图", "Still")}
            </Button>
          </div>
        )
      ) : (
        <Button
          variant="outline"
          size="sm"
          className="w-full"
          disabled={busy}
          onClick={() => onDownload({ index: entry.index })}
        >
          <Download className="h-3.5 w-3.5" />
          {totalCount > 1
            ? t(`下载第 ${entry.index + 1} 张`, `Download #${entry.index + 1}`)
            : t("下载", "Download")}
        </Button>
      )}
    </div>
  );
}

export function ParseTaskList({
  tasks,
  onError,
  onReparse,
  onSaved,
  viewMode = "list",
}: {
  tasks: ParseTaskItem[];
  onError: (msg: string) => void;
  onReparse?: (url: string) => void;
  onSaved?: () => void;
  viewMode?: ViewMode;
}) {
  const { t } = useLocale();
  const toast = useToast();
  const [busyId, setBusyId] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [preview, setPreview] = useState<PreviewState | null>(null);
  const [saveTargetTask, setSaveTargetTask] = useState<ParseTaskItem | null>(null);
  const [clientPlatform, setClientPlatform] = useState<ClientPlatform>("desktop");

  const handleCopyUrl = async (task: ParseTaskItem) => {
    const ok = await copyTextToClipboard(task.source_url);
    if (ok) {
      setCopiedId(task.id);
      toast.success(t("已复制原始链接", "Source URL copied"));
      window.setTimeout(() => setCopiedId((cur) => (cur === task.id ? null : cur)), 1600);
    } else {
      toast.error(t("复制失败，请手动复制", "Copy failed"));
    }
  };

  useEffect(() => {
    setClientPlatform(detectClientPlatform());
  }, []);

  useEffect(() => {
    if (!preview) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") setPreview(null);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [preview]);

  const isImageTask = (task: ParseTaskItem) => {
    const k = task.result_summary?.media_kind || task.media_kind || "video";
    return k === "image" || k === "gallery" || (task.result_summary?.items?.length || 0) > 0;
  };

  const hasDirectMedia = (task: ParseTaskItem) => {
    if (task.status !== "completed") return false;
    if ((task.result_summary?.items?.length || 0) > 0) return true;
    return Boolean(task.result_summary?.raw_summary?.play_url);
  };

  const countLivePhotos = (task: ParseTaskItem) => {
    const items = task.result_summary?.items || [];
    const fromItems = items.filter((it) => Boolean(it.is_live_photo && it.live_video_url)).length;
    if (fromItems > 0) return fromItems;
    return task.result_summary?.raw_summary?.live_photo_count || 0;
  };

  const openPreview = async (task: ParseTaskItem) => {
    if (busyId) return;
    setBusyId(`prev-${task.id}`);
    try {
      const img = isImageTask(task);
      // Mint ONE scoped stream token for the whole task instead of N sequential token requests.
      const ticket = await requestStreamToken("media", task.id);
      if (img) {
        const rawItems = task.result_summary?.items || [];
        const count = Math.max(1, rawItems.length);
        const entries: PreviewEntry[] = [];
        for (let i = 0; i < count; i++) {
          const item = rawItems[i];
          const isLive = Boolean(item?.is_live_photo && item?.live_video_url);
          entries.push({
            index: i,
            imageUrl: buildParseMediaUrlWithToken(task.id, ticket, { index: i }),
            videoUrl: isLive
              ? buildParseMediaUrlWithToken(task.id, ticket, { index: i, part: "video" })
              : undefined,
            isLivePhoto: isLive,
          });
        }
        setPreview({ task, isImage: true, entries });
      } else {
        const videoUrl = buildParseMediaUrlWithToken(task.id, ticket, { index: 0 });
        setPreview({ task, isImage: false, entries: [], videoUrl });
      }
    } catch (err) {
      onError(err instanceof Error ? err.message : t("加载预览失败", "Failed to load preview"));
    } finally {
      setBusyId(null);
    }
  };

  const directDownload = async (
    task: ParseTaskItem,
    opts?: { index?: number; all?: boolean; part?: ParseMediaPart; audioFormat?: "m4a" | "mp3"; liveMode?: "motion" | "livp" }
  ) => {
    if (busyId) return;
    const rawItems = task.result_summary?.items || [];
    const isMultiImg = !opts && rawItems.length > 1;
    const hasAnyLive = rawItems.some((it) => Boolean(it?.is_live_photo && it?.live_video_url));
    const singleLive = !opts && rawItems.length === 1 && Boolean(rawItems[0]?.is_live_photo && rawItems[0]?.live_video_url);
    const downloadAll = Boolean(opts?.all || isMultiImg);
    const idx = opts?.index ?? 0;
    const part = opts?.part ?? (singleLive ? (clientPlatform === "android" ? "motion" : "video") : undefined);
    const liveMode =
      opts?.liveMode ?? (downloadAll && hasAnyLive && clientPlatform === "android" ? "motion" : undefined);
    setBusyId(`dl-${task.id}-${downloadAll ? `all-${liveMode || "raw"}` : `${idx}-${part || "default"}`}`);
    try {
      const url = await buildSignedParseMediaUrl(task.id, {
        index: idx,
        all: downloadAll,
        part,
        audioFormat: opts?.audioFormat,
        liveMode,
        download: true,
      });
      // window.location.assign with Content-Disposition: attachment works reliably on iOS Safari after await.
      window.location.assign(url);
    } catch (err) {
      onError(err instanceof Error ? err.message : t("下载失败", "Download failed"));
    } finally {
      setBusyId(null);
    }
  };

  const storageTargetLabel = (target?: string) => {
    switch ((target || "").toLowerCase()) {
      case "openlist":
        return "OpenList";
      case "r2":
        return "R2";
      case "s3":
        return "S3";
      case "local":
      default:
        return t("本机", "Local");
    }
  };

  const renderSavedBadge = (task: ParseTaskItem) => {
    const saved = task.result_summary?.saved_storage;
    if (!saved || !saved.status) return null;
    const label = storageTargetLabel(saved.target);
    if (saved.status === "saving") {
      return (
        <span className="inline-flex items-center gap-1 rounded-md border border-status-info-border bg-status-info-bg px-1.5 py-0.5 text-[11px] font-medium text-status-info">
          <RefreshCw className="h-2.5 w-2.5 animate-spin" aria-hidden="true" />
          {t(`正在存至 ${label}…`, `Saving to ${label}…`)}
        </span>
      );
    }
    if (saved.status === "saved") {
      const firstId = saved.media_file_ids?.[0];
      const text = t(`已存至 ${label}`, `Saved to ${label}`);
      if (firstId) {
        return (
          <Link
            href={`/media?file=${encodeURIComponent(firstId)}`}
            className="inline-flex items-center gap-1 rounded-md border border-status-success-border bg-status-success-bg px-1.5 py-0.5 text-[11px] font-medium text-status-success hover:underline"
          >
            {text} →
          </Link>
        );
      }
      return (
        <span className="inline-flex items-center gap-1 rounded-md border border-status-success-border bg-status-success-bg px-1.5 py-0.5 text-[11px] font-medium text-status-success">
          {text}
        </span>
      );
    }
    if (saved.status === "failed") {
      return (
        <span
          className="inline-flex items-center gap-1 rounded-md border border-status-danger-border bg-status-danger-bg px-1.5 py-0.5 text-[11px] font-medium text-status-danger"
          title={saved.error || undefined}
        >
          {t(`存至 ${label} 失败`, `Save failed`)}
        </span>
      );
    }
    return null;
  };

  const renderDetailMeta = (task: ParseTaskItem) => {
    if (isImageTask(task)) {
      const cnt = task.result_summary?.item_count ?? task.result_summary?.items?.length;
      const liveCnt = countLivePhotos(task);
      if (cnt && liveCnt > 0) {
        return t(`${cnt} 张（含 ${liveCnt} 张实况）`, `${cnt} items (${liveCnt} Live)`);
      }
      return cnt ? t(`${cnt} 张图片`, `${cnt} images`) : "—";
    }
    const res = task.result_summary?.resolution;
    if (res) return res;
    return task.result_summary?.formats?.length
      ? t(`${task.result_summary.formats.length} 种格式`, `${task.result_summary.formats.length} formats`)
      : "—";
  };

  return (
    <>
      {viewMode === "grid" ? (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4 p-4">
          {tasks.map((task) => {
            const isImg = isImageTask(task);
            const ready = hasDirectMedia(task);
            const liveCnt = countLivePhotos(task);
            return (
              <Card key={task.id} className="flex flex-col justify-between overflow-hidden hover:border-fg-muted/60">
                <CardHeader className="flex-row items-center justify-between gap-2 space-y-0 py-3">
                  <span className="inline-flex items-center gap-1.5 text-xs font-medium text-fg-secondary min-w-0 truncate">
                    {liveCnt > 0 ? (
                      <Sparkles className="h-3.5 w-3.5 shrink-0 text-amber-500" aria-hidden="true" />
                    ) : isImg ? (
                      <ImageIcon className="h-3.5 w-3.5 shrink-0 text-blue-500" aria-hidden="true" />
                    ) : (
                      <Film className="h-3.5 w-3.5 shrink-0 text-emerald-500" aria-hidden="true" />
                    )}
                    <span className="truncate">
                      {liveCnt > 0 ? t("实况图", "Live Photo") : isImg ? t("图片", "Image") : t("视频", "Video")}
                      {" · "}
                      {platformLabel(task.platform_code) || t("自动识别", "auto")}
                    </span>
                  </span>
                  <StatusBadge status={task.status} />
                </CardHeader>
                <CardContent className="flex-1 flex flex-col justify-between space-y-3 pt-3.5">
                  <div className="space-y-1.5">
                    <div className="text-sm font-semibold text-fg-primary line-clamp-2 break-words">
                      {task.result_summary?.title || task.source_url}
                    </div>
                    {task.result_summary?.author && (
                      <div className="pt-0.5">
                        <AuthorLink
                          name={task.result_summary.author}
                          platformCode={task.platform_code}
                          authorUrl={task.result_summary.author_url}
                          authorId={task.result_summary.raw_summary?.author_id || task.result_summary.raw_summary?.author_sec_uid}
                          sourceUrl={task.source_url}
                          avatarProxyPath={task.result_summary.author_avatar ? `/api/v1/parser/tasks/${encodeURIComponent(task.id)}/media?kind=avatar` : undefined}
                          variant="pill"
                        />
                      </div>
                    )}
                    <div className="flex items-center gap-1.5 text-xs text-fg-muted">
                      <span className="truncate flex-1 font-mono">{task.source_url}</span>
                      <button
                        type="button"
                        onClick={() => handleCopyUrl(task)}
                        className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-fg-muted hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                        title={t("复制原链接", "Copy source URL")}
                        aria-label={t("复制原链接", "Copy source URL")}
                      >
                        {copiedId === task.id ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                      </button>
                    </div>
                    {task.error_message && (
                      <div className="rounded-lg border border-status-danger-border bg-status-danger-bg/60 px-2.5 py-1.5 text-xs text-status-danger break-words">
                        {task.error_message}
                      </div>
                    )}
                    {renderSavedBadge(task) && <div className="pt-0.5">{renderSavedBadge(task)}</div>}
                  </div>

                  <div className="space-y-2.5 pt-2 border-t border-border-subtle">
                    <div className="flex items-center justify-between gap-2 text-xs text-fg-muted tabular-nums">
                      <span className="truncate text-fg-secondary">{renderDetailMeta(task)}</span>
                      <span className="shrink-0">{formatDateTime(task.created_at)}</span>
                    </div>
                    {ready ? (
                      <div className="grid grid-cols-3 gap-1.5">
                        <Button variant="outline" size="sm" onClick={() => openPreview(task)} disabled={busyId !== null}>
                          <Eye className="h-3.5 w-3.5" aria-hidden="true" />
                          {t("预览", "Preview")}
                        </Button>
                        <Button variant="outline" size="sm" onClick={() => setSaveTargetTask(task)} disabled={busyId !== null}>
                          <CloudUpload className="h-3.5 w-3.5" aria-hidden="true" />
                          {t("存存储", "Save")}
                        </Button>
                        <Button variant="primary" size="sm" onClick={() => directDownload(task)} disabled={busyId !== null}>
                          <Download className="h-3.5 w-3.5" aria-hidden="true" />
                          {t("下载", "DL")}
                        </Button>
                      </div>
                    ) : task.status === "failed" && onReparse ? (
                      <Button variant="outline" size="sm" className="w-full" onClick={() => onReparse(task.source_url)}>
                        <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
                        {t("重新解析", "Retry Parse")}
                      </Button>
                    ) : null}
                  </div>
                </CardContent>
              </Card>
            );
          })}
        </div>
      ) : (
        <>
          <div className="md:hidden divide-y divide-border-subtle">
            {tasks.map((task) => {
              const isImg = isImageTask(task);
              const ready = hasDirectMedia(task);
              const liveCnt = countLivePhotos(task);
              return (
                <div key={task.id} className="p-4 space-y-2.5">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="text-sm font-medium text-fg-primary truncate">
                        {task.result_summary?.title || task.source_url}
                      </div>
                      {task.result_summary?.author && (
                        <div className="mt-1">
                          <AuthorLink
                            name={task.result_summary.author}
                            platformCode={task.platform_code}
                            authorUrl={task.result_summary.author_url}
                            authorId={task.result_summary.raw_summary?.author_id || task.result_summary.raw_summary?.author_sec_uid}
                            sourceUrl={task.source_url}
                            avatarProxyPath={task.result_summary.author_avatar ? `/api/v1/parser/tasks/${encodeURIComponent(task.id)}/media?kind=avatar` : undefined}
                            variant="pill"
                          />
                        </div>
                      )}
                      <div className="flex items-center gap-1 text-xs text-fg-muted mt-0.5">
                        <span className="truncate">{task.source_url}</span>
                        <button
                          type="button"
                          onClick={() => handleCopyUrl(task)}
                          className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                          aria-label={t("复制原链接", "Copy source URL")}
                        >
                          {copiedId === task.id ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                        </button>
                      </div>
                    </div>
                    <StatusBadge status={task.status} />
                  </div>
                  {task.error_message && (
                    <div className="text-xs text-status-danger break-words">{task.error_message}</div>
                  )}
                  {renderSavedBadge(task) && <div>{renderSavedBadge(task)}</div>}
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-fg-muted">
                    <span className="inline-flex items-center gap-1">
                      {liveCnt > 0 ? (
                        <Sparkles className="h-3.5 w-3.5 text-amber-500" />
                      ) : isImg ? (
                        <ImageIcon className="h-3.5 w-3.5" />
                      ) : (
                        <Film className="h-3.5 w-3.5" />
                      )}
                      {liveCnt > 0 ? t("实况图", "Live Photo") : isImg ? t("图片", "Image") : t("视频", "Video")} ·{" "}
                      {platformLabel(task.platform_code) || t("自动识别", "auto")} · {renderDetailMeta(task)}
                    </span>
                    <span>{formatDateTime(task.created_at)}</span>
                  </div>
                  {ready ? (
                    <div className="grid grid-cols-3 gap-1.5">
                      <Button variant="outline" size="sm" onClick={() => openPreview(task)} disabled={busyId !== null}>
                        <Eye className="h-3.5 w-3.5" aria-hidden="true" />
                        {t("预览", "Preview")}
                      </Button>
                      <Button variant="outline" size="sm" onClick={() => setSaveTargetTask(task)} disabled={busyId !== null}>
                        <CloudUpload className="h-3.5 w-3.5" aria-hidden="true" />
                        {t("存存储", "Save")}
                      </Button>
                      <Button variant="primary" size="sm" onClick={() => directDownload(task)} disabled={busyId !== null}>
                        <Download className="h-3.5 w-3.5" aria-hidden="true" />
                        {t("下载", "DL")}
                      </Button>
                    </div>
                  ) : task.status === "failed" && onReparse ? (
                    <Button variant="outline" size="sm" className="w-full" onClick={() => onReparse(task.source_url)}>
                      <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
                      {t("重新解析", "Retry Parse")}
                    </Button>
                  ) : null}
                </div>
              );
            })}
          </div>

          <div className="hidden md:block overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b border-border-subtle bg-bg-secondary/70 text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                  <th className="py-2.5 px-4 font-medium">{t("标题 / 用户名 / 链接", "Title / Author / URL")}</th>
                  <th className="py-2.5 px-4 font-medium">{t("类型 / 平台", "Type / Platform")}</th>
                  <th className="py-2.5 px-4 font-medium">{t("解析详情", "Details")}</th>
                  <th className="py-2.5 px-4 font-medium">{t("状态", "Status")}</th>
                  <th className="py-2.5 px-4 font-medium">{t("创建时间", "Created")}</th>
                  <th className="py-2.5 px-4 font-medium text-right">{t("操作", "Action")}</th>
                </tr>
              </thead>
              <tbody>
                {tasks.map((task) => {
                  const isImg = isImageTask(task);
                  const ready = hasDirectMedia(task);
                  const liveCnt = countLivePhotos(task);
                  return (
                    <tr
                      key={task.id}
                      className="border-b border-border-subtle last:border-0 hover:bg-bg-subtle/50 transition-colors"
                    >
                      <td className="py-2.5 px-4 max-w-md">
                        <div className="font-medium text-fg-primary truncate">
                          {task.result_summary?.title || task.source_url}
                        </div>
                        {task.result_summary?.author && (
                          <div className="mt-1">
                            <AuthorLink
                              name={task.result_summary.author}
                              platformCode={task.platform_code}
                              authorUrl={task.result_summary.author_url}
                              authorId={task.result_summary.raw_summary?.author_id || task.result_summary.raw_summary?.author_sec_uid}
                              sourceUrl={task.source_url}
                              avatarProxyPath={task.result_summary.author_avatar ? `/api/v1/parser/tasks/${encodeURIComponent(task.id)}/media?kind=avatar` : undefined}
                              variant="pill"
                            />
                          </div>
                        )}
                        <div className="flex items-center gap-1 text-xs text-fg-muted">
                          <span className="truncate">{task.source_url}</span>
                          <button
                            type="button"
                            onClick={() => handleCopyUrl(task)}
                            className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                            title={t("复制原链接", "Copy source URL")}
                            aria-label={t("复制原链接", "Copy source URL")}
                          >
                            {copiedId === task.id ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                          </button>
                        </div>
                        {task.error_message && (
                          <div className="text-xs text-status-danger mt-0.5">{task.error_message}</div>
                        )}
                        {renderSavedBadge(task) && <div className="mt-1">{renderSavedBadge(task)}</div>}
                      </td>
                      <td className="py-2.5 px-4 text-fg-secondary">
                        <span className="inline-flex items-center gap-1.5">
                          {liveCnt > 0 ? (
                            <Sparkles className="h-3.5 w-3.5 text-amber-500" />
                          ) : isImg ? (
                            <ImageIcon className="h-3.5 w-3.5 text-fg-muted" />
                          ) : (
                            <Film className="h-3.5 w-3.5 text-fg-muted" />
                          )}
                          <span>
                            {liveCnt > 0 ? t("实况图", "Live Photo") : isImg ? t("图片", "Image") : t("视频", "Video")} ·{" "}
                            {platformLabel(task.platform_code) || t("自动识别", "auto")}
                          </span>
                        </span>
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-secondary tabular-nums">
                        {renderDetailMeta(task)}
                      </td>
                      <td className="py-2.5 px-4">
                        <StatusBadge status={task.status} />
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-muted whitespace-nowrap">{formatDateTime(task.created_at)}</td>
                      <td className="py-2.5 px-4 text-right whitespace-nowrap">
                        {ready ? (
                          <div className="inline-flex items-center gap-1.5">
                            <Button variant="outline" size="sm" onClick={() => openPreview(task)} disabled={busyId !== null}>
                              <Eye className="h-3.5 w-3.5" aria-hidden="true" />
                              {t("预览", "Preview")}
                            </Button>
                            <Button
                              variant="outline"
                              size="sm"
                              onClick={() => setSaveTargetTask(task)}
                              disabled={busyId !== null}
                              title={t("下载到服务器 / 网盘 / R2 / S3", "Save to Server / OpenList / R2 / S3")}
                            >
                              <CloudUpload className="h-3.5 w-3.5" aria-hidden="true" />
                              {t("存存储", "Save")}
                            </Button>
                            <Button variant="primary" size="sm" onClick={() => directDownload(task)} disabled={busyId !== null}>
                              <Download className="h-3.5 w-3.5" aria-hidden="true" />
                              {t("下载", "Download")}
                            </Button>
                          </div>
                        ) : task.status === "failed" && onReparse ? (
                          <Button variant="outline" size="sm" onClick={() => onReparse(task.source_url)}>
                            <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
                            {t("重试", "Retry")}
                          </Button>
                        ) : (
                          <span className="text-xs text-fg-muted">—</span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </>
      )}

      {preview && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 backdrop-blur-sm p-3 sm:p-4 animate-modal-enter"
          role="dialog"
          aria-modal="true"
          onClick={() => setPreview(null)}
        >
          <div
            className="w-full max-w-3xl max-h-[90vh] overflow-y-auto rounded-xl border border-border-default bg-bg-elevated p-4 sm:p-5 shadow-modal pb-safe"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex items-center justify-between gap-3 pb-3 border-b border-border-subtle">
              <div className="min-w-0">
                <div className="text-sm font-semibold text-fg-primary truncate">
                  {preview.task.result_summary?.title || preview.task.source_url}
                </div>
                {preview.task.result_summary?.author && (
                  <div className="mt-1">
                    <AuthorLink
                      name={preview.task.result_summary.author}
                      platformCode={preview.task.platform_code}
                      authorUrl={preview.task.result_summary.author_url}
                      authorId={preview.task.result_summary.raw_summary?.author_id || preview.task.result_summary.raw_summary?.author_sec_uid}
                      sourceUrl={preview.task.source_url}
                      avatarProxyPath={preview.task.result_summary.author_avatar ? `/api/v1/parser/tasks/${encodeURIComponent(preview.task.id)}/media?kind=avatar` : undefined}
                      variant="pill"
                    />
                  </div>
                )}
              </div>
              <button
                type="button"
                onClick={() => setPreview(null)}
                className="flex h-8 w-8 items-center justify-center rounded-lg border border-border-default text-fg-secondary hover:bg-bg-subtle"
                aria-label={t("关闭预览", "Close preview")}
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <div className="mt-4">
              {preview.isImage ? (
                (() => {
                  const hasLiveEntries = preview.entries.some((e) => e.isLivePhoto && e.videoUrl);
                  return (
                    <div className="space-y-3">
                      {hasLiveEntries && clientPlatform === "ios" && (
                        <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-fg-secondary leading-relaxed">
                          <span className="font-medium text-fg-primary">
                            {t("iPhone 实况图保存说明：", "iPhone Live Photo Tip: ")}
                          </span>
                          {t(
                            "受 iOS Safari 限制，网页无法直接写入相册实况。建议下载「实况视频」用 intoLive / LivePo 一键转相册实况，或下载「实况.livp」通过百度网盘 / 夸克网盘导入还原。",
                            "iOS Safari cannot write Live Photos directly to Photos. Save the video and convert via intoLive/LivePo, or import the .livp bundle via a compatible app."
                          )}
                        </div>
                      )}
                      {preview.entries.length > 1 && (
                        hasLiveEntries && clientPlatform === "desktop" ? (
                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                            <Button
                              variant="primary"
                              size="sm"
                              className="w-full"
                              disabled={busyId !== null}
                              onClick={() => directDownload(preview.task, { all: true, liveMode: "motion" })}
                            >
                              <Sparkles className="h-3.5 w-3.5" />
                              {t(
                                `打包全部 ${preview.entries.length} 项（安卓实况 .jpg）`,
                                `Download All ${preview.entries.length} (Android Motion .jpg)`
                              )}
                            </Button>
                            <Button
                              variant="outline"
                              size="sm"
                              className="w-full"
                              disabled={busyId !== null}
                              onClick={() => directDownload(preview.task, { all: true })}
                            >
                              <Download className="h-3.5 w-3.5" />
                              {t(
                                `打包全部 ${preview.entries.length} 项（原图 + 实况视频）`,
                                `Download All ${preview.entries.length} (Still + Video)`
                              )}
                            </Button>
                          </div>
                        ) : (
                          <Button
                            variant="primary"
                            size="sm"
                            className="w-full"
                            disabled={busyId !== null}
                            onClick={() =>
                              directDownload(preview.task, {
                                all: true,
                                liveMode: hasLiveEntries && clientPlatform === "android" ? "motion" : undefined,
                              })
                            }
                          >
                            <Download className="h-3.5 w-3.5" />
                            {hasLiveEntries && clientPlatform === "android"
                              ? t(
                                  `一键打包下载全部 ${preview.entries.length} 项（ZIP，含安卓实况 .jpg）`,
                                  `Download All ${preview.entries.length} Items (ZIP, Android Motion .jpg)`
                                )
                              : t(
                                  `一键打包下载全部 ${preview.entries.length} 项（ZIP，含实况视频）`,
                                  `Download All ${preview.entries.length} Items (ZIP, includes Live Videos)`
                                )}
                          </Button>
                        )
                      )}
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        {preview.entries.map((entry) => (
                          <PreviewImageCard
                            key={`${preview.task.id}-${entry.index}`}
                            entry={entry}
                            totalCount={preview.entries.length}
                            clientPlatform={clientPlatform}
                            busy={busyId !== null}
                            onDownload={(opts) => directDownload(preview.task, opts)}
                          />
                        ))}
                      </div>
                    </div>
                  );
                })()
              ) : (
                <div className="space-y-3">
                  <video
                    src={preview.videoUrl}
                    controls
                    playsInline
                    preload="metadata"
                    className="w-full max-h-[65vh] rounded-lg bg-black"
                  />
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      className="w-full"
                      onClick={() => {
                        const tTask = preview.task;
                        setPreview(null);
                        setSaveTargetTask(tTask);
                      }}
                    >
                      <CloudUpload className="h-3.5 w-3.5" aria-hidden="true" />
                      {t("存至服务器/网盘", "Save to Cloud")}
                    </Button>
                    <Button
                      variant="outline"
                      size="sm"
                      className="w-full"
                      disabled={busyId !== null}
                      onClick={() => directDownload(preview.task, { index: 0, part: "audio", audioFormat: "m4a" })}
                    >
                      <Music className="h-3.5 w-3.5" aria-hidden="true" />
                      {t("提取音频 (.m4a)", "Extract Audio")}
                    </Button>
                    <Button
                      variant="primary"
                      size="sm"
                      className="w-full"
                      disabled={busyId !== null}
                      onClick={() => directDownload(preview.task, { index: 0 })}
                    >
                      <Download className="h-3.5 w-3.5" />
                      {t("下载视频", "Download Video")}
                    </Button>
                  </div>
                </div>
              )}
            </div>
          </div>
        </div>
      )}

      {saveTargetTask && (
        <SaveStorageModal
          taskId={saveTargetTask.id}
          title={saveTargetTask.result_summary?.title || saveTargetTask.source_url}
          hasLivePhotos={countLivePhotos(saveTargetTask) > 0}
          onClose={() => setSaveTargetTask(null)}
          onSubmitted={(target: StorageTargetKind) => {
            const label = storageTargetLabel(target);
            setSaveTargetTask(null);
            toast.success(
              target === "local"
                ? t("已开始下载到服务器媒体库，完成后将自动刷新。", "Saving to server Media Library…")
                : t(`已开始下载并上传至 ${label}，可在任务中心查看进度。`, `Saving & uploading to ${label}. Check Task Center for progress.`)
            );
            onSaved?.();
          }}
        />
      )}
    </>
  );
}
