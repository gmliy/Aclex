"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ArrowLeft,
  CheckSquare,
  ChevronRight,
  CloudUpload,
  Download,
  Eye,
  Film,
  Folder,
  Image as ImageIcon,
  ImageDown,
  Images,
  MoreHorizontal,
  Music,
  Play,
  RefreshCw,
  RotateCcw,
  Search,
  Sparkles,
  Square,
  Trash2,
  Upload,
  X,
} from "lucide-react";
import { apiFetch, buildSignedMediaUrl, subscribeTaskEvents, triggerMediaCoverDownload, triggerMediaDownload } from "@/lib/api";
import { cn, formatBytes, formatDateTime, formatDuration, formatSpeed } from "@/lib/utils";
import {
  Alert,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  ConfirmDialog,
  EmptyState,
  Input,
  PageHeader,
  Pagination,
  SegmentedTabs,
  Select,
  StatusBadge,
  TableSkeleton,
} from "@/components/ui/primitives";
import { platformLabel, translateMediaType, useLocale } from "@/components/ui/locale-provider";
import { MediaPlayerModal, MediaPreviewItem } from "@/components/ui/media-player-modal";
import {
  MediaImageGroup,
  SignedMediaImage,
  StreamerImageGalleryModal,
} from "@/components/media/streamer-image-gallery-modal";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { AuthorLink } from "@/components/ui/author-link";

function PlatformBadge({ code }: { code?: string }) {
  if (!code) return null;
  const label = platformLabel(code);
  return (
    <span className="inline-flex shrink-0 items-center rounded-full border border-border-default px-2 py-0.5 text-[11px] font-medium text-fg-secondary">
      {label}
    </span>
  );
}

interface MediaUploadMeta {
  provider?: string;
  bucket?: string;
  path?: string;
  public_url?: string;
  status?: string;
  progress?: number;
  speed_bps?: number;
  uploaded_bytes?: number;
  stage?: string;
  error?: string;
  updated_at?: string;
}

interface MediaFile {
  id: string;
  media_type: string;
  source_type: string;
  platform_code?: string;
  source_url?: string;
  title: string;
  file_name: string;
  storage_backend?: string;
  cover_path?: string;
  file_ext?: string;
  file_size_bytes: number;
  duration_seconds?: number | null;
  integrity_status: string;
  created_at: string;
  upload_status?: string;
  metadata?: {
    author?: string;
    author_url?: string;
    author_id?: string;
    author_avatar?: string;
    stream_title?: string;
    trimmed_from_media_id?: string;
    trim_start_sec?: number;
    trim_end_sec?: number;
    upload?: MediaUploadMeta;
    openlist?: MediaUploadMeta;
  } | null;
}

function resolveMediaHeading(
  file: MediaFile
): { author: string; title: string; isRecording: boolean; isSnapshot: boolean } {
  const author = (file.metadata?.author || "").trim();
  const rawTitle = (file.title || "").trim();
  const isRecording = file.source_type === "recording" || file.media_type === "recording";
  const isSnapshot = file.source_type === "recording_snapshot";
  const isTrimmedClip = Boolean(file.metadata?.trimmed_from_media_id);

  // Live recordings and their auto snapshots only display the streamer username,
  // except trimmed highlight clips which also show their clip title underneath.
  if (isRecording || isSnapshot) {
    const sameAsAuthor = Boolean(rawTitle && author && rawTitle.toLowerCase() === author.toLowerCase());
    return {
      author: author || rawTitle,
      title: isRecording && isTrimmedClip && !sameAsAuthor ? rawTitle : "",
      isRecording,
      isSnapshot,
    };
  }

  const isSameAsAuthor = Boolean(rawTitle && author && rawTitle.toLowerCase() === author.toLowerCase());
  const title = isSameAsAuthor ? "" : rawTitle || (!author ? file.file_name : "");

  return { author, title, isRecording: false, isSnapshot: false };
}

function MediaIdentityBlock({
  file,
  layout,
  locale,
  t,
  onRetryUpload,
  onCancelUpload,
  retryingId,
  cancelingId,
}: {
  file: MediaFile;
  layout: "grid" | "mobile" | "table";
  locale: "zh" | "en";
  t: (zh: string, en: string) => string;
  onRetryUpload?: (file: MediaFile) => void;
  onCancelUpload?: (file: MediaFile) => void;
  retryingId?: string | null;
  cancelingId?: string | null;
}) {
  const { author, title, isRecording, isSnapshot } = resolveMediaHeading(file);
  const showBadges = layout !== "table";
  const typeLabel = isRecording
    ? t("直播录制", "Recording")
    : isSnapshot
    ? t("录播截图", "Live Snapshot")
    : translateMediaType(file.media_type, locale);

  return (
    <div className={cn("min-w-0", layout === "grid" ? "space-y-1.5" : "space-y-1")}>
      {/* Row 1: Username on top (falls back to title if no author) */}
      <div className="flex items-center min-w-0">
        {author ? (
          <AuthorLink
            name={author}
            platformCode={file.platform_code}
            authorUrl={file.metadata?.author_url}
            authorId={file.metadata?.author_id}
            sourceUrl={file.source_url}
            avatarProxyPath={file.metadata?.author_avatar ? `/api/v1/media/${encodeURIComponent(file.id)}/avatar` : undefined}
            variant="title"
          />
        ) : (
          <div
            className={cn(
              "text-sm font-semibold text-fg-primary leading-snug",
              layout === "grid" ? "line-clamp-2 break-words" : "truncate"
            )}
            title={title || file.file_name}
          >
            {title || file.file_name}
          </div>
        )}
      </div>

      {/* Row 2: Title directly underneath username */}
      {author && title && (
        <div
          className={cn(
            "text-[13px] text-fg-secondary leading-snug",
            layout === "table" ? "truncate" : "line-clamp-2 break-words"
          )}
          title={title}
        >
          {title}
        </div>
      )}

      {/* Row 3: Filename (subtle monospace) */}
      <div
        className="text-[11px] font-mono text-fg-muted/85 truncate"
        title={file.file_name}
      >
        {file.file_name}
      </div>

      {/* Row 4: Platform + source/type tags (grid & mobile) */}
      {showBadges && (
        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
          <PlatformBadge code={file.platform_code} />
          <span className="inline-flex items-center rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-secondary">
            {typeLabel}
          </span>
          {file.integrity_status !== "verified" && <StatusBadge status={file.integrity_status} />}
        </div>
      )}

      <UploadStatusLine
        file={file}
        t={t}
        onRetryUpload={onRetryUpload}
        onCancelUpload={onCancelUpload}
        retrying={retryingId === file.id}
        canceling={cancelingId === file.id}
      />
    </div>
  );
}

interface StorageTargetsConfig {
  openlist_configured: boolean;
  r2_configured: boolean;
  r2_bucket: string;
  r2_prefix: string;
  s3_configured: boolean;
  s3_bucket: string;
  s3_prefix: string;
}

type UploadProvider = "openlist" | "r2" | "s3";

interface OpenListDir {
  name: string;
  path: string;
}

type Translate = (zh: string, en: string) => string;

const downloadButtonClass =
  "inline-flex items-center justify-center gap-1.5 rounded-lg font-medium transition-colors duration-150 active:scale-[0.985] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40 focus-visible:ring-offset-2 focus-visible:ring-offset-bg-primary bg-bg-elevated text-fg-primary hover:bg-bg-secondary border border-border-default min-h-[38px] sm:min-h-0 sm:h-8 px-3 sm:px-2.5 text-xs disabled:opacity-45 disabled:pointer-events-none";

function MediaCoverThumb({
  mediaId,
  title,
  action = "cover",
  className,
  onClick,
  ariaLabel,
}: {
  mediaId: string;
  title: string;
  action?: "cover" | "stream";
  className: string;
  onClick: () => void;
  ariaLabel: string;
}) {
  const [src, setSrc] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let active = true;
    setFailed(false);
    buildSignedMediaUrl(mediaId, action)
      .then((url) => {
        if (active) setSrc(url);
      })
      .catch(() => {
        if (active) setFailed(true);
      });
    return () => {
      active = false;
    };
  }, [mediaId, action]);

  if (failed || !src) return null;

  return (
    <button
      type="button"
      onClick={onClick}
      className={`shrink-0 overflow-hidden rounded-md border border-border-subtle bg-bg-secondary ${className}`}
      aria-label={ariaLabel}
    >
      <img
        src={src}
        alt={title}
        loading="lazy"
        className="w-full h-full object-cover"
        onError={() => setFailed(true)}
      />
    </button>
  );
}

function providerLabel(provider: string | undefined, t: Translate): string {
  switch ((provider || "").toLowerCase()) {
    case "r2":
      return "Cloudflare R2";
    case "s3":
      return "S3";
    case "openlist":
    default:
      return t("网盘", "Drive");
  }
}

function UploadStatusLine({
  file,
  t,
  onRetryUpload,
  onCancelUpload,
  retrying,
  canceling,
}: {
  file: MediaFile;
  t: Translate;
  onRetryUpload?: (file: MediaFile) => void;
  onCancelUpload?: (file: MediaFile) => void;
  retrying?: boolean;
  canceling?: boolean;
}) {
  const meta = file.metadata?.upload || file.metadata?.openlist;
  const status = file.upload_status || meta?.status;
  if (!status || status === "local_only") return null;

  const targetName = providerLabel(meta?.provider || (file.metadata?.openlist ? "openlist" : undefined), t);
  let text: string;
  let className: string;
  if (status === "uploading") {
    const pct = typeof meta?.progress === "number" && meta.progress > 0 ? ` ${Math.round(meta.progress)}%` : "";
    const spd = formatSpeed(meta?.speed_bps);
    if (meta?.stage === "queued") {
      text = t(`排队等待上传至 ${targetName}…`, `Queued for upload to ${targetName}…`);
    } else if (meta?.stage === "retrying") {
      text = t(`上传至 ${targetName} 卡住，正在自动重试…`, `Upload to ${targetName} stalled, retrying…`);
    } else if (meta?.stage === "remote_transfer" && !spd) {
      text = t(
        `已传至 ${targetName}，网盘转存中…${pct}`,
        `Sent to ${targetName}, transferring to cloud…${pct}`
      );
    } else if (meta?.stage === "local_transfer") {
      text = t(
        `传送到 ${targetName} 中…${pct}${spd ? ` · ${spd}` : ""}`,
        `Sending to ${targetName}…${pct}${spd ? ` · ${spd}` : ""}`
      );
    } else {
      text = t(
        `上传到 ${targetName} 中…${pct}${spd ? ` · ${spd}` : ""}`,
        `Uploading to ${targetName}…${pct}${spd ? ` · ${spd}` : ""}`
      );
    }
    className = "text-emerald-600 dark:text-emerald-400 font-medium";
  } else if (status === "synced") {
    text = meta?.path
      ? t(`已上传到 ${targetName}：${meta.path}`, `Uploaded to ${targetName}: ${meta.path}`)
      : t(`已上传到 ${targetName}`, `Uploaded to ${targetName}`);
    className = "text-status-success";
  } else if (status === "upload_failed") {
    text = meta?.error
      ? t(`上传到 ${targetName} 失败：${meta.error}`, `Upload to ${targetName} failed: ${meta.error}`)
      : t(`上传到 ${targetName} 失败`, `Upload to ${targetName} failed`);
    className = "text-status-danger";
  } else {
    return null;
  }

  return (
    <div className="mt-0.5 space-y-1">
      <div className={`text-[11px] leading-tight truncate ${className}`} title={text}>
        {text}
      </div>
      {status === "uploading" && onCancelUpload && (
        <div className="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            disabled={canceling}
            onClick={(e) => {
              e.stopPropagation();
              onCancelUpload(file);
            }}
            className="inline-flex items-center gap-1 rounded border border-status-danger-border bg-status-danger-bg px-1.5 py-0.5 text-[11px] font-medium text-status-danger hover:opacity-90 disabled:opacity-50"
          >
            <X className="h-3 w-3" aria-hidden="true" />
            {canceling ? t("取消中…", "Canceling…") : t("取消上传", "Cancel Upload")}
          </button>
        </div>
      )}
      {status === "upload_failed" && (onRetryUpload || onCancelUpload) && (
        <div className="flex flex-wrap items-center gap-1.5">
          {onRetryUpload && (
            <button
              type="button"
              disabled={retrying || canceling}
              onClick={(e) => {
                e.stopPropagation();
                onRetryUpload(file);
              }}
              className="inline-flex items-center gap-1 rounded border border-border-default bg-bg-secondary px-1.5 py-0.5 text-[11px] font-medium text-fg-primary hover:bg-bg-subtle disabled:opacity-50"
            >
              <RotateCcw className={`h-3 w-3 ${retrying ? "animate-spin" : ""}`} aria-hidden="true" />
              {retrying ? t("重试中…", "Retrying…") : t("重试上传", "Retry Upload")}
            </button>
          )}
          {onCancelUpload && (
            <button
              type="button"
              disabled={retrying || canceling}
              onClick={(e) => {
                e.stopPropagation();
                onCancelUpload(file);
              }}
              className="inline-flex items-center gap-1 rounded border border-border-subtle px-1.5 py-0.5 text-[11px] font-medium text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary disabled:opacity-50"
            >
              <X className="h-3 w-3" aria-hidden="true" />
              {canceling ? t("处理中…", "Dismissing…") : t("取消", "Cancel")}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

function MediaMoreMenu({
  file,
  t,
  storageTargets,
  onUpload,
  onRetryUpload,
  onCancelUpload,
  onRecurate,
}: {
  file: MediaFile;
  t: Translate;
  storageTargets: StorageTargetsConfig;
  onUpload: (file: MediaFile, provider: UploadProvider) => void;
  onRetryUpload?: (file: MediaFile) => void;
  onCancelUpload?: (file: MediaFile) => void;
  onRecurate?: (file: MediaFile) => void;
}) {
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ top: number; right: number } | null>(null);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const buttonRef = useRef<HTMLButtonElement | null>(null);

  const close = useCallback(() => setOpen(false), []);

  const menuItems: { provider: UploadProvider; label: string; isObject: boolean }[] = [];
  if (storageTargets.openlist_configured || (!storageTargets.r2_configured && !storageTargets.s3_configured)) {
    menuItems.push({ provider: "openlist", label: t("上传到网盘", "Upload to OpenList"), isObject: false });
  }
  if (storageTargets.r2_configured) {
    menuItems.push({ provider: "r2", label: t("上传到 R2", "Upload to R2"), isObject: true });
  }
  if (storageTargets.s3_configured) {
    menuItems.push({ provider: "s3", label: t("上传到 S3", "Upload to S3"), isObject: true });
  }

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: MouseEvent | TouchEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) close();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") close();
    };
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("touchstart", onPointerDown);
    window.addEventListener("keydown", onKeyDown);
    // Fixed-position menu: close rather than drift when the page moves.
    window.addEventListener("scroll", close, true);
    window.addEventListener("resize", close);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("touchstart", onPointerDown);
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("scroll", close, true);
      window.removeEventListener("resize", close);
    };
  }, [open, close]);

  const isUploading = file.upload_status === "uploading";
  const isUploadFailed = file.upload_status === "upload_failed";

  const toggle = () => {
    if (open) {
      close();
      return;
    }
    const rect = buttonRef.current?.getBoundingClientRect();
    if (rect) {
      const extraRows = isUploading ? 1 : isUploadFailed ? 2 : 0;
      const menuHeight = Math.max(52, (menuItems.length + extraRows) * 44 + 14);
      const top =
        rect.bottom + 4 + menuHeight > window.innerHeight && rect.top > menuHeight + 8
          ? rect.top - menuHeight - 4
          : rect.bottom + 4;
      setPos({ top, right: Math.max(8, window.innerWidth - rect.right) });
    }
    setOpen(true);
  };

  const itemClass =
    "flex w-full items-center gap-2 px-3 py-2.5 text-left text-sm text-fg-primary hover:bg-bg-subtle disabled:opacity-40 disabled:pointer-events-none";

  return (
    <div ref={wrapRef} className="relative inline-flex align-middle">
      <button
        ref={buttonRef}
        type="button"
        onClick={toggle}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={t(`更多操作 ${file.file_name}`, `More actions for ${file.file_name}`)}
        title={t("更多操作", "More actions")}
        className="relative inline-flex h-[22px] w-7 shrink-0 items-center justify-center rounded-full border border-border-default bg-bg-elevated text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-all duration-150 active:scale-[0.98] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring focus-visible:ring-offset-2 focus-visible:ring-offset-bg-primary before:absolute before:-inset-y-2.5 before:inset-x-0 before:content-['']"
      >
        <MoreHorizontal className="h-4 w-4" aria-hidden="true" />
      </button>
      {open && pos && (
        <div
          role="menu"
          style={{ top: pos.top, right: pos.right }}
          className="fixed z-50 w-48 overflow-hidden rounded-lg border border-border-default bg-bg-elevated py-1 shadow-modal"
        >
          {isUploading && onCancelUpload && (
            <button
              type="button"
              role="menuitem"
              className="flex w-full items-center gap-2 px-3 py-2.5 text-left text-sm text-status-danger hover:bg-status-danger-bg"
              onClick={() => {
                close();
                onCancelUpload(file);
              }}
            >
              <X className="h-4 w-4 shrink-0" aria-hidden="true" />
              {t("取消上传", "Cancel Upload")}
            </button>
          )}
          {isUploadFailed && onRetryUpload && (
            <button
              type="button"
              role="menuitem"
              className={itemClass}
              onClick={() => {
                close();
                onRetryUpload(file);
              }}
            >
              <RotateCcw className="h-4 w-4 shrink-0 text-fg-muted" aria-hidden="true" />
              {t("重试上传", "Retry Upload")}
            </button>
          )}
          {isUploadFailed && onCancelUpload && (
            <button
              type="button"
              role="menuitem"
              className="flex w-full items-center gap-2 px-3 py-2.5 text-left text-sm text-status-danger hover:bg-status-danger-bg"
              onClick={() => {
                close();
                onCancelUpload(file);
              }}
            >
              <X className="h-4 w-4 shrink-0" aria-hidden="true" />
              {t("取消上传失败状态", "Dismiss Failed Upload")}
            </button>
          )}
          {file.source_type === "recording" && file.storage_backend === "local" && onRecurate && (
            <button
              type="button"
              role="menuitem"
              className={itemClass}
              onClick={() => {
                close();
                onRecurate(file);
              }}
            >
              <Sparkles className="h-4 w-4 shrink-0 text-amber-500" aria-hidden="true" />
              {t("AI 重挑封面/截图", "Re-curate Snapshots")}
            </button>
          )}
          {(isUploading || isUploadFailed) && menuItems.length > 0 && (
            <div className="my-1 border-t border-border-subtle" />
          )}
          {menuItems.map((item) => (
            <button
              key={item.provider}
              type="button"
              role="menuitem"
              disabled={isUploading}
              className={itemClass}
              onClick={() => {
                close();
                onUpload(file, item.provider);
              }}
            >
              {item.isObject ? (
                <CloudUpload className="h-4 w-4 shrink-0 text-fg-muted" aria-hidden="true" />
              ) : (
                <Upload className="h-4 w-4 shrink-0 text-fg-muted" aria-hidden="true" />
              )}
              {item.label}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

function ObjectStorageUploadDialog({
  file,
  provider,
  bucket,
  defaultPrefix,
  t,
  onClose,
  onUploaded,
}: {
  file: MediaFile;
  provider: "r2" | "s3";
  bucket: string;
  defaultPrefix: string;
  t: Translate;
  onClose: () => void;
  onUploaded: () => void;
}) {
  const [prefix, setPrefix] = useState(defaultPrefix || "");
  const [deleteLocal, setDeleteLocal] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !submittingRef.current) onCloseRef.current();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  const title = provider === "r2" ? t("上传到 Cloudflare R2", "Upload to Cloudflare R2") : t("上传到 S3", "Upload to S3");

  const confirmUpload = async () => {
    if (submitting) return;
    setSubmitting(true);
    submittingRef.current = true;
    setSubmitError(null);
    try {
      await apiFetch(`/api/v1/media/${encodeURIComponent(file.id)}/upload-storage`, {
        method: "POST",
        body: JSON.stringify({
          provider,
          prefix: prefix.trim(),
          delete_local: deleteLocal,
        }),
      });
      onUploaded();
    } catch (e) {
      setSubmitError(
        e instanceof Error ? e.message : t("上传失败", "Upload failed")
      );
      setSubmitting(false);
      submittingRef.current = false;
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center p-4"
      role="dialog"
      aria-modal="true"
      aria-label={title}
    >
      <div
        className="fixed inset-0 bg-black/55 backdrop-blur-[2px] transition-opacity duration-200"
        onClick={() => !submitting && onClose()}
      />
      <div className="relative z-10 flex max-h-[85dvh] w-full max-w-md flex-col rounded-xl border border-border-default bg-bg-elevated p-5 shadow-modal pb-safe animate-modal-enter">
        <h2 className="text-base font-semibold text-fg-primary">{title}</h2>
        <div className="mt-1 truncate font-mono text-xs text-fg-muted" title={file.file_name}>
          {file.file_name}
        </div>
        {bucket && (
          <div className="mt-2 text-xs text-fg-secondary">
            {t("目标存储桶：", "Target Bucket: ")}
            <span className="font-mono font-medium text-fg-primary">{bucket}</span>
          </div>
        )}

        <div className="mt-4">
          <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="obj-upload-prefix">
            {t("目录前缀（可选，留空保存到存储桶根目录）", "Folder Prefix (optional; leave empty for bucket root)")}
          </label>
          <Input
            id="obj-upload-prefix"
            placeholder="recordings"
            disabled={submitting}
            value={prefix}
            onChange={(e) => setPrefix(e.target.value)}
          />
        </div>

        <label className="mt-3 flex min-h-[36px] cursor-pointer items-center gap-2 text-sm text-fg-secondary">
          <input
            type="checkbox"
            className="h-4 w-4 accent-action-primary"
            checked={deleteLocal}
            disabled={submitting}
            onChange={(e) => setDeleteLocal(e.target.checked)}
          />
          {t("上传成功后删除本地文件", "Delete local file after successful upload")}
        </label>

        {submitError && (
          <div className="mt-2">
            <Alert variant="error">{submitError}</Alert>
          </div>
        )}

        <div className="mt-4 flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          <Button type="button" variant="outline" onClick={onClose} disabled={submitting}>
            {t("取消", "Cancel")}
          </Button>
          <Button type="button" variant="primary" onClick={confirmUpload} disabled={submitting}>
            <CloudUpload className="h-4 w-4" aria-hidden="true" />
            {submitting ? t("上传中…", "Uploading…") : t("开始上传", "Upload")}
          </Button>
        </div>
      </div>
    </div>
  );
}

function OpenListUploadDialog({
  file,
  t,
  onClose,
  onUploaded,
}: {
  file: MediaFile;
  t: Translate;
  onClose: () => void;
  onUploaded: () => void;
}) {
  const [currentPath, setCurrentPath] = useState("/");
  const [dirs, setDirs] = useState<OpenListDir[]>([]);
  const [loadingDirs, setLoadingDirs] = useState(true);
  const [dirError, setDirError] = useState<string | null>(null);
  const [deleteLocal, setDeleteLocal] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const submittingRef = useRef(false);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const tRef = useRef(t);
  tRef.current = t;

  const loadDirs = useCallback(async (path: string) => {
    setLoadingDirs(true);
    setDirError(null);
    try {
      const res = await apiFetch<{ path: string; dirs: OpenListDir[] }>(
        `/api/v1/openlist/dirs?path=${encodeURIComponent(path)}`
      );
      setCurrentPath(res.data?.path || path);
      setDirs(res.data?.dirs || []);
    } catch (e) {
      setDirs([]);
      setDirError(
        e instanceof Error
          ? e.message
          : tRef.current("加载网盘目录失败", "Failed to load drive directories")
      );
    } finally {
      setLoadingDirs(false);
    }
  }, []);

  useEffect(() => {
    loadDirs("/");
  }, [loadDirs]);

  useEffect(() => {
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !submittingRef.current) onCloseRef.current();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  const parentPath =
    currentPath === "/"
      ? null
      : currentPath.replace(/\/+$/, "").split("/").slice(0, -1).join("/") || "/";

  const confirmUpload = async () => {
    if (submitting) return;
    setSubmitting(true);
    submittingRef.current = true;
    setSubmitError(null);
    try {
      await apiFetch(`/api/v1/media/${encodeURIComponent(file.id)}/upload-openlist`, {
        method: "POST",
        body: JSON.stringify({ target_dir: currentPath, delete_local: deleteLocal }),
      });
      onUploaded();
    } catch (e) {
      setSubmitError(
        e instanceof Error ? e.message : t("上传到网盘失败", "Failed to upload to drive")
      );
      setSubmitting(false);
      submittingRef.current = false;
    }
  };

  const configHint = t(
    "还没配置 OpenList，先到系统设置里填写地址、用户名和密码。",
    "OpenList is not set up yet. Add its URL, username, and password in Settings first."
  );

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center p-4"
      role="dialog"
      aria-modal="true"
      aria-label={t("上传到网盘", "Upload to Drive")}
    >
      <div
        className="fixed inset-0 bg-black/55 backdrop-blur-[2px] transition-opacity duration-200"
        onClick={() => !submitting && onClose()}
      />
      <div className="relative z-10 flex max-h-[85dvh] w-full max-w-md flex-col rounded-xl border border-border-default bg-bg-elevated p-5 shadow-modal pb-safe animate-modal-enter">
        <h2 className="text-base font-semibold text-fg-primary">{t("上传到网盘", "Upload to Drive")}</h2>
        <div className="mt-1 truncate font-mono text-xs text-fg-muted" title={file.file_name}>
          {file.file_name}
        </div>

        <div className="mt-4 text-xs font-medium text-fg-secondary">
          {t("选择上传目录", "Choose upload directory")}
        </div>
        <div className="mt-1.5 flex items-center gap-2">
          <button
            type="button"
            disabled={!parentPath || loadingDirs || submitting}
            onClick={() => parentPath && loadDirs(parentPath)}
            aria-label={t("返回上级目录", "Go to parent directory")}
            title={t("返回上级", "Parent directory")}
            className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-default bg-bg-elevated text-fg-primary hover:bg-bg-subtle disabled:opacity-40 disabled:pointer-events-none focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring"
          >
            <ArrowLeft className="h-4 w-4" aria-hidden="true" />
          </button>
          <div className="min-w-0 flex-1 truncate font-mono text-sm text-fg-primary" title={currentPath}>
            {currentPath}
          </div>
        </div>

        <div className="mt-2 min-h-0 overflow-y-auto rounded-lg border border-border-subtle">
          {loadingDirs ? (
            <div className="flex items-center justify-center gap-2 px-3 py-8 text-sm text-fg-muted">
              <RefreshCw className="h-4 w-4 animate-spin" aria-hidden="true" />
              {t("加载目录中…", "Loading directories…")}
            </div>
          ) : dirError ? (
            <div className="space-y-2 p-3">
              <Alert variant="error">{dirError}</Alert>
              <p className="text-xs leading-relaxed text-fg-muted">{configHint}</p>
              <Button type="button" variant="outline" size="sm" onClick={() => loadDirs(currentPath)}>
                {t("重试", "Retry")}
              </Button>
            </div>
          ) : dirs.length === 0 ? (
            <div className="px-3 py-8 text-center text-sm text-fg-muted">
              {t("这里没有子目录，可直接上传到当前目录。", "No subfolders here. Upload to this folder.")}
            </div>
          ) : (
            <div className="divide-y divide-border-subtle">
              {dirs.map((d) => (
                <button
                  key={d.path}
                  type="button"
                  disabled={submitting}
                  onClick={() => loadDirs(d.path)}
                  className="flex w-full items-center gap-2 px-3 py-2.5 text-left text-sm text-fg-primary hover:bg-bg-subtle disabled:opacity-50"
                >
                  <Folder className="h-4 w-4 shrink-0 text-fg-muted" aria-hidden="true" />
                  <span className="min-w-0 flex-1 truncate">{d.name}</span>
                  <ChevronRight className="h-4 w-4 shrink-0 text-fg-muted" aria-hidden="true" />
                </button>
              ))}
            </div>
          )}
        </div>

        <label className="mt-3 flex min-h-[36px] cursor-pointer items-center gap-2 text-sm text-fg-secondary">
          <input
            type="checkbox"
            className="h-4 w-4 accent-action-primary"
            checked={deleteLocal}
            disabled={submitting}
            onChange={(e) => setDeleteLocal(e.target.checked)}
          />
          {t("上传成功后删除本地文件", "Delete local file after successful upload")}
        </label>

        {submitError && (
          <div className="mt-2 space-y-2">
            <Alert variant="error">{submitError}</Alert>
            <p className="text-xs leading-relaxed text-fg-muted">{configHint}</p>
          </div>
        )}

        <div className="mt-4 flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          <Button type="button" variant="outline" onClick={onClose} disabled={submitting}>
            {t("取消", "Cancel")}
          </Button>
          <Button
            type="button"
            variant="primary"
            onClick={confirmUpload}
            disabled={submitting || loadingDirs || Boolean(dirError)}
          >
            <Upload className="h-4 w-4" aria-hidden="true" />
            {submitting ? t("上传中…", "Uploading…") : t("上传到此目录", "Upload Here")}
          </Button>
        </div>
      </div>
    </div>
  );
}

function StreamerAlbumCollage({
  group,
  t,
}: {
  group: MediaImageGroup;
  t: Translate;
}) {
  const previews = group.preview_items.slice(0, 4);

  return (
    <div className="relative aspect-[4/3] w-full overflow-hidden bg-bg-secondary">
      {previews.length === 0 ? (
        <div className="flex h-full w-full items-center justify-center text-fg-muted/60">
          <ImageIcon className="h-9 w-9" aria-hidden="true" />
        </div>
      ) : previews.length === 1 ? (
        <SignedMediaImage
          mediaId={previews[0].id}
          preferAction={previews[0].cover_path ? "cover" : "stream"}
          fallbackAction="stream"
          alt={group.author || previews[0].file_name}
          className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
        />
      ) : previews.length === 2 ? (
        <div className="grid h-full w-full grid-cols-2 gap-0.5 bg-bg-elevated">
          {previews.map((item) => (
            <div key={item.id} className="relative h-full w-full overflow-hidden bg-bg-secondary">
              <SignedMediaImage
                mediaId={item.id}
                preferAction={item.cover_path ? "cover" : "stream"}
                fallbackAction="stream"
                alt={item.file_name}
                className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
              />
            </div>
          ))}
        </div>
      ) : previews.length === 3 ? (
        <div className="grid h-full w-full grid-cols-2 gap-0.5 bg-bg-elevated">
          <div className="relative h-full w-full overflow-hidden bg-bg-secondary">
            <SignedMediaImage
              mediaId={previews[0].id}
              preferAction={previews[0].cover_path ? "cover" : "stream"}
              fallbackAction="stream"
              alt={previews[0].file_name}
              className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
            />
          </div>
          <div className="grid h-full w-full grid-rows-2 gap-0.5">
            {previews.slice(1, 3).map((item) => (
              <div key={item.id} className="relative h-full w-full overflow-hidden bg-bg-secondary">
                <SignedMediaImage
                  mediaId={item.id}
                  preferAction={item.cover_path ? "cover" : "stream"}
                  fallbackAction="stream"
                  alt={item.file_name}
                  className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
                />
              </div>
            ))}
          </div>
        </div>
      ) : (
        <div className="grid h-full w-full grid-cols-2 grid-rows-2 gap-0.5 bg-bg-elevated">
          {previews.map((item) => (
            <div key={item.id} className="relative h-full w-full overflow-hidden bg-bg-secondary">
              <SignedMediaImage
                mediaId={item.id}
                preferAction={item.cover_path ? "cover" : "stream"}
                fallbackAction="stream"
                alt={item.file_name}
                className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
              />
            </div>
          ))}
        </div>
      )}

      <div className="pointer-events-none absolute inset-0 bg-gradient-to-t from-black/55 via-transparent to-transparent opacity-80 group-hover:opacity-95 transition-opacity" />
      <div className="absolute bottom-2 left-2 right-2 flex items-center justify-between gap-2">
        <span className="inline-flex items-center gap-1 rounded-full bg-black/75 px-2.5 py-0.5 text-[11px] font-medium text-white backdrop-blur-sm tabular-nums">
          <Images className="h-3 w-3" aria-hidden="true" />
          {t(`${group.image_count} 张`, `${group.image_count}`)}
        </span>
        <span className="rounded bg-black/75 px-1.5 py-0.5 text-[10px] font-mono font-medium text-white tabular-nums">
          {formatBytes(group.total_size_bytes)}
        </span>
      </div>
    </div>
  );
}

function MediaGridCover({
  file,
  onClick,
  ariaLabel,
}: {
  file: MediaFile;
  onClick: () => void;
  ariaLabel: string;
}) {
  const [src, setSrc] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const isImage = file.media_type === "image" || file.media_type === "cover";
  const isAudio = file.media_type === "audio";

  useEffect(() => {
    const action: "cover" | "stream" | null = file.cover_path ? "cover" : isImage ? "stream" : null;
    if (!action) {
      setSrc(null);
      return;
    }
    let active = true;
    setFailed(false);
    buildSignedMediaUrl(file.id, action)
      .then((url) => {
        if (active) setSrc(url);
      })
      .catch(() => {
        if (active) setFailed(true);
      });
    return () => {
      active = false;
    };
  }, [file.id, file.cover_path, isImage]);

  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={ariaLabel}
      className="group relative aspect-video w-full overflow-hidden bg-bg-secondary flex items-center justify-center focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring"
    >
      {src && !failed ? (
        // eslint-disable-next-line @next/next/no-img-element
        <img
          src={src}
          alt={file.title}
          loading="lazy"
          className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
          onError={() => setFailed(true)}
        />
      ) : (
        <div className="flex flex-col items-center justify-center gap-1.5 text-fg-muted/70">
          {isImage ? (
            <ImageIcon className="h-8 w-8" aria-hidden="true" />
          ) : isAudio ? (
            <Music className="h-8 w-8" aria-hidden="true" />
          ) : (
            <Film className="h-8 w-8" aria-hidden="true" />
          )}
          <span className="text-[11px] font-mono uppercase">{file.file_ext?.replace(/^\./, "") || file.media_type}</span>
        </div>
      )}
      <div className="absolute inset-0 bg-black/0 group-hover:bg-black/25 transition-colors flex items-center justify-center">
        <span className="opacity-0 group-hover:opacity-100 transition-opacity inline-flex h-10 w-10 items-center justify-center rounded-full bg-black/70 text-white shadow-dropdown">
          {isImage || file.media_type === "subtitle" ? (
            <Eye className="h-4 w-4" aria-hidden="true" />
          ) : (
            <Play className="h-4 w-4 ml-0.5" aria-hidden="true" />
          )}
        </span>
      </div>
      <div className="absolute bottom-2 right-2 flex items-center gap-1">
        {typeof file.duration_seconds === "number" && file.duration_seconds > 0 && (
          <span className="rounded bg-black/75 px-1.5 py-0.5 text-[10px] font-mono font-medium text-white tabular-nums">
            {formatDuration(file.duration_seconds)}
          </span>
        )}
        <span className="rounded bg-black/75 px-1.5 py-0.5 text-[10px] font-mono font-medium text-white tabular-nums">
          {formatBytes(file.file_size_bytes)}
        </span>
      </div>
    </button>
  );
}

export default function MediaLibraryPage() {
  const { locale, t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("media", "list");
  const [imageGrouping, setImageGrouping] = useState<"grouped" | "flat">("grouped");
  const [files, setFiles] = useState<MediaFile[]>([]);
  const [imageGroups, setImageGroups] = useState<MediaImageGroup[]>([]);
  const [activeImageGroup, setActiveImageGroup] = useState<MediaImageGroup | null>(null);
  const [deleteGroupTarget, setDeleteGroupTarget] = useState<MediaImageGroup | null>(null);
  const [deletingGroup, setDeletingGroup] = useState(false);
  const [loading, setLoading] = useState(true);
  const [mediaType, setMediaType] = useState("");
  const [platform, setPlatform] = useState("");
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [sort, setSort] = useState("newest");
  const [page, setPage] = useState(1);
  const [totalPages, setTotalPages] = useState(1);
  const [total, setTotal] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<MediaFile | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [confirmBatchDelete, setConfirmBatchDelete] = useState(false);
  const [batchDeleting, setBatchDeleting] = useState(false);
  const [downloadingId, setDownloadingId] = useState<string | null>(null);
  const [retryingUploadId, setRetryingUploadId] = useState<string | null>(null);
  const [cancelingUploadId, setCancelingUploadId] = useState<string | null>(null);
  const [previewItem, setPreviewItem] = useState<MediaPreviewItem | null>(null);
  const [uploadTarget, setUploadTarget] = useState<{ file: MediaFile; provider: UploadProvider } | null>(null);
  const [storageTargets, setStorageTargets] = useState<StorageTargetsConfig>({
    openlist_configured: false,
    r2_configured: false,
    r2_bucket: "",
    r2_prefix: "",
    s3_configured: false,
    s3_bucket: "",
    s3_prefix: "",
  });
  const abortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);
  const debouncedQueryRef = useRef(debouncedQuery);
  // ?file=<id> jump target from the task center: locate its page once,
  // then scroll to and briefly highlight the card/row.
  const [locateFileId, setLocateFileId] = useState<string | null>(null);
  const [highlightFileId, setHighlightFileId] = useState<string | null>(null);
  const [highlightFading, setHighlightFading] = useState(false);
  const highlightDoneRef = useRef(false);
  const highlightTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const highlightFadeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  // Fade the jump highlight out, then drop it. Timers live in refs so
  // list reloads (files/loading changes) can never cancel the fade.
  const clearHighlight = useCallback(() => {
    if (highlightTimerRef.current) {
      clearTimeout(highlightTimerRef.current);
      highlightTimerRef.current = null;
    }
    setHighlightFading(true);
    if (highlightFadeTimerRef.current) clearTimeout(highlightFadeTimerRef.current);
    highlightFadeTimerRef.current = setTimeout(() => {
      setHighlightFileId(null);
      setHighlightFading(false);
      highlightFadeTimerRef.current = null;
    }, 600);
  }, []);

  useEffect(() => {
    return () => {
      if (highlightTimerRef.current) clearTimeout(highlightTimerRef.current);
      if (highlightFadeTimerRef.current) clearTimeout(highlightFadeTimerRef.current);
    };
  }, []);

  // Any tap/click dismisses the highlight right away (without blocking
  // the click itself, so buttons keep working).
  useEffect(() => {
    if (!highlightFileId) return;
    const onPointerDown = () => {
      highlightDoneRef.current = true;
      clearHighlight();
    };
    document.addEventListener("pointerdown", onPointerDown);
    return () => document.removeEventListener("pointerdown", onPointerDown);
  }, [highlightFileId, clearHighlight]);

  useEffect(() => {
    apiFetch<{
      openlist_configured?: boolean;
      r2_configured?: boolean;
      r2_bucket?: string;
      r2_prefix?: string;
      s3_configured?: boolean;
      s3_bucket?: string;
      s3_prefix?: string;
    }>("/api/v1/auth/settings")
      .then((res) => {
        if (!res.data) return;
        setStorageTargets({
          openlist_configured: Boolean(res.data.openlist_configured),
          r2_configured: Boolean(res.data.r2_configured),
          r2_bucket: res.data.r2_bucket || "",
          r2_prefix: res.data.r2_prefix || "",
          s3_configured: Boolean(res.data.s3_configured),
          s3_bucket: res.data.s3_bucket || "",
          s3_prefix: res.data.s3_prefix || "",
        });
      })
      .catch(() => {});
  }, []);

  useEffect(() => {
    const fileId = new URLSearchParams(window.location.search).get("file");
    if (fileId) {
      setLocateFileId(fileId);
      setHighlightFileId(fileId);
    }
  }, []);

  useEffect(() => {
    const timer = setTimeout(() => {
      if (debouncedQueryRef.current !== query) {
        debouncedQueryRef.current = query;
        setDebouncedQuery(query);
        setPage(1);
      }
    }, 300);
    return () => clearTimeout(timer);
  }, [query]);

  const isImageGroupedMode = mediaType === "image" && imageGrouping === "grouped" && !locateFileId;

  const load = useCallback(async (silent = false) => {
    if (silent && inFlightRef.current) return;
    if (!silent) {
      abortRef.current?.abort();
    }
    const controller = new AbortController();
    abortRef.current = controller;
    inFlightRef.current = true;

    if (!silent) {
      setLoading(true);
      setError(null);
    }
    const params = new URLSearchParams();
    if (isImageGroupedMode) {
      if (platform) params.set("platform_code", platform);
      if (debouncedQuery.trim()) params.set("q", debouncedQuery.trim());
      if (sort) params.set("sort", sort);
      params.set("page", String(page));
      try {
        const res = await apiFetch<MediaImageGroup[]>(`/api/v1/media/image-groups?${params.toString()}`, {
          signal: controller.signal,
        });
        if (controller.signal.aborted) return;
        const groups = res.data || [];
        setImageGroups(groups);
        setFiles([]);
        setSelectedIds(new Set());
        setTotalPages(res.meta?.total_pages || 1);
        setTotal(res.meta?.total || 0);
        setActiveImageGroup((curr) => {
          if (!curr) return null;
          const updated = groups.find((g) => g.group_key === curr.group_key);
          return updated || curr;
        });
      } catch (e) {
        if (e instanceof Error && e.name === "AbortError") return;
        if (!silent) {
          setError(e instanceof Error ? e.message : tRef.current("加载主播图片相册失败", "Failed to load streamer image albums"));
        }
      } finally {
        if (abortRef.current === controller) {
          inFlightRef.current = false;
        }
        if (!controller.signal.aborted) {
          setLoading(false);
        }
      }
      return;
    }

    if (locateFileId) {
      params.set("file_id", locateFileId);
    } else {
      if (mediaType) params.set("media_type", mediaType);
      if (platform) params.set("platform_code", platform);
      if (debouncedQuery.trim()) params.set("q", debouncedQuery.trim());
      if (sort) params.set("sort", sort);
    }
    params.set("page", String(page));
    try {
      const res = await apiFetch<MediaFile[]>(`/api/v1/media?${params.toString()}`, {
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      const list = res.data || [];
      setFiles(list);
      setImageGroups([]);
      if (!silent) {
        setSelectedIds(new Set());
      } else {
        setSelectedIds((prev) => {
          if (prev.size === 0) return prev;
          const valid = new Set(list.map((f) => f.id));
          const next = new Set<string>();
          prev.forEach((id) => {
            if (valid.has(id)) next.add(id);
          });
          return next;
        });
      }
      setTotalPages(res.meta?.total_pages || 1);
      setTotal(res.meta?.total || 0);
      if (locateFileId) {
        if (res.meta?.page && res.meta.page !== page) setPage(res.meta.page);
        setLocateFileId(null);
      }
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载媒体文件失败", "Failed to load media files"));
      }
    } finally {
      if (abortRef.current === controller) {
        inFlightRef.current = false;
      }
      if (!controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, [mediaType, platform, debouncedQuery, sort, page, locateFileId, isImageGroupedMode]);

  const loadRef = useRef(load);
  loadRef.current = load;

  useEffect(() => {
    load();
    return () => {
      abortRef.current?.abort();
    };
  }, [load]);

  useEffect(() => {
    return subscribeTaskEvents((ev) => {
      if (ev.task_type === "media" || ev.task_type === "recording" || ev.task_type === "upload") {
        loadRef.current(true);
      }
    });
  }, []);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") loadRef.current(true);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);

  useEffect(() => {
    if (!highlightFileId || highlightDoneRef.current || loading) return;
    if (!files.some((f) => f.id === highlightFileId)) {
      // Locate finished but the file is gone: drop the highlight and the
      // ?file= param instead of leaving them stuck.
      if (!locateFileId) {
        highlightDoneRef.current = true;
        setHighlightFileId(null);
        const url = new URL(window.location.href);
        if (url.searchParams.has("file")) {
          url.searchParams.delete("file");
          window.history.replaceState(null, "", url.toString());
        }
      }
      return;
    }
    highlightDoneRef.current = true;
    const els = document.querySelectorAll(`[data-media-file-id="${highlightFileId}"]`);
    for (const el of Array.from(els)) {
      if ((el as HTMLElement).offsetParent !== null) {
        el.scrollIntoView({ behavior: "smooth", block: "center" });
        break;
      }
    }
    // Located: strip ?file= so a refresh does not highlight again.
    const url = new URL(window.location.href);
    if (url.searchParams.has("file")) {
      url.searchParams.delete("file");
      window.history.replaceState(null, "", url.toString());
    }
    // Start the fade timer here, held in a ref: reloads of the list must
    // not cancel it (that was the stuck-highlight bug).
    if (highlightTimerRef.current) clearTimeout(highlightTimerRef.current);
    highlightTimerRef.current = setTimeout(clearHighlight, 2500);
  }, [highlightFileId, files, loading, locateFileId, clearHighlight]);

  const hasUploading = files.some((f) => f.upload_status === "uploading");
  useEffect(() => {
    if (!hasUploading) return;
    const timer = setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      loadRef.current(true);
    }, 3000);
    return () => clearInterval(timer);
  }, [hasUploading]);

  const handleDownload = async (file: MediaFile) => {
    setDownloadingId(file.id);
    setError(null);
    try {
      await triggerMediaDownload(file.id, file.file_name || file.title);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("获取下载链接失败", "Failed to start download"));
    } finally {
      setDownloadingId(null);
    }
  };

  const handleDownloadCover = async (file: MediaFile) => {
    setError(null);
    try {
      await triggerMediaCoverDownload(file.id, `${file.title || file.id}_cover.jpg`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("下载封面失败", "Failed to download cover"));
    }
  };

  const handleRecurateSnapshots = async (file: MediaFile) => {
    try {
      const res = await apiFetch<{ message?: string }>(`/api/v1/media/${encodeURIComponent(file.id)}/re-curate-snapshots`, {
        method: "POST",
      });
      toast.success(res.data?.message || t("已提交 AI 重挑封面与截图任务。", "Snapshot re-curation queued."));
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("提交重新挑图失败", "Failed to queue re-curation"));
    }
  };

  const openStreamerSnapshots = (file: MediaFile) => {
    const author = (file.metadata?.author || file.title || "").trim();
    const platformCode = (file.platform_code || "").trim().toLowerCase();
    setActiveImageGroup({
      group_key: `${platformCode}::${author.toLowerCase()}`,
      platform_code: platformCode,
      author,
      author_url: file.metadata?.author_url || file.source_url || "",
      author_id: file.metadata?.author_id || "",
      author_avatar: file.metadata?.author_avatar || "",
      avatar_media_id: file.metadata?.author_avatar ? file.id : "",
      image_count: 0,
      total_size_bytes: 0,
      latest_created_at: file.created_at,
      preview_items: [],
    });
  };

  const confirmDeleteImageGroup = async () => {
    if (!deleteGroupTarget || deletingGroup) return;
    setDeletingGroup(true);
    try {
      const target = deleteGroupTarget;
      const res = await apiFetch<{ deleted_count: number; freed_bytes: number }>(
        "/api/v1/media/image-groups/delete",
        {
          method: "POST",
          body: JSON.stringify({
            platform_code: target.platform_code || "",
            author: target.author || "",
            unassigned: !target.author,
          }),
        }
      );
      setDeleteGroupTarget(null);
      setImageGroups((prev) => prev.filter((g) => g.group_key !== target.group_key));
      setTotal((n) => Math.max(0, n - 1));
      if (activeImageGroup?.group_key === target.group_key) {
        setActiveImageGroup(null);
      }
      const count = res.data?.deleted_count ?? target.image_count;
      const freed = res.data?.freed_bytes ? `（释放 ${formatBytes(res.data.freed_bytes)}）` : "";
      toast.success(
        t(
          `已删除该分组全部 ${count} 张图片${freed}。`,
          `Deleted all ${count} images in this album${res.data?.freed_bytes ? ` (freed ${formatBytes(res.data.freed_bytes)})` : ""}.`
        )
      );
      if (imageGroups.length <= 1 && page > 1) {
        setPage(page - 1);
      } else {
        void load(true);
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("删除分组失败", "Failed to delete album"));
    } finally {
      setDeletingGroup(false);
    }
  };

  const handleRetryUpload = async (file: MediaFile) => {
    if (retryingUploadId || cancelingUploadId) return;
    setRetryingUploadId(file.id);
    try {
      await apiFetch(`/api/v1/media/${encodeURIComponent(file.id)}/retry-upload`, {
        method: "POST",
        body: JSON.stringify({}),
      });
      toast.success(t("已开始重试上传，可在任务中心查看实时网速。", "Upload retry started. Check Task Center for live progress."));
      await loadRef.current(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("重试上传失败", "Failed to retry upload"));
    } finally {
      setRetryingUploadId(null);
    }
  };

  const handleCancelUpload = async (file: MediaFile) => {
    if (cancelingUploadId || retryingUploadId) return;
    setCancelingUploadId(file.id);
    const wasUploading = file.upload_status === "uploading";
    try {
      await apiFetch(`/api/v1/media/${encodeURIComponent(file.id)}/cancel-upload`, {
        method: "POST",
        body: JSON.stringify({}),
      });
      toast.success(
        wasUploading
          ? t("已取消上传，可随时重试或取消失败状态。", "Upload canceled. You can retry or dismiss anytime.")
          : t("已取消上传失败状态。", "Failed upload status cleared.")
      );
      await loadRef.current(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("取消上传失败", "Failed to cancel upload"));
    } finally {
      setCancelingUploadId(null);
    }
  };

  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const allSelected = files.length > 0 && files.every((f) => selectedIds.has(f.id));
  const selectedTotalBytes = files.reduce((sum, f) => (selectedIds.has(f.id) ? sum + (f.file_size_bytes || 0) : sum), 0);
  const toggleSelectAll = () => {
    if (allSelected) {
      setSelectedIds(new Set());
    } else {
      setSelectedIds(new Set(files.map((f) => f.id)));
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    setError(null);
    try {
      const deletedId = deleteTarget.id;
      await apiFetch(`/api/v1/media/${deletedId}`, { method: "DELETE" });
      setDeleteTarget(null);
      setFiles((prev) => prev.filter((item) => item.id !== deletedId));
      setTotal((n) => Math.max(0, n - 1));
      toast.success(t("媒体文件已删除。", "Media file deleted."));
      if (previewItem?.id === deletedId) {
        setPreviewItem(null);
      }
      if (files.length <= 1 && page > 1) {
        setPage(page - 1);
      } else {
        void load(true);
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("删除媒体文件失败", "Failed to delete media file"));
    } finally {
      setDeleting(false);
    }
  };

  const handleBatchDelete = async () => {
    if (selectedIds.size === 0 || batchDeleting) return;
    setBatchDeleting(true);
    try {
      const ids = Array.from(selectedIds);
      const res = await apiFetch<{ deleted_count: number; freed_bytes: number }>("/api/v1/media/batch-delete", {
        method: "POST",
        body: JSON.stringify({ ids }),
      });
      setConfirmBatchDelete(false);
      setSelectedIds(new Set());
      const idSet = new Set(ids);
      setFiles((prev) => prev.filter((item) => !idSet.has(item.id)));
      const count = res.data?.deleted_count ?? ids.length;
      setTotal((n) => Math.max(0, n - count));
      const freed = res.data?.freed_bytes ? `（释放 ${formatBytes(res.data.freed_bytes)}）` : "";
      toast.success(
        t(
          `已批量删除 ${count} 个媒体文件${freed}。`,
          `Deleted ${count} media files${res.data?.freed_bytes ? ` (freed ${formatBytes(res.data.freed_bytes)})` : ""}.`
        )
      );
      if (ids.length >= files.length && page > 1) {
        setPage(page - 1);
      } else {
        void load(true);
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("批量删除失败", "Batch delete failed"));
    } finally {
      setBatchDeleting(false);
    }
  };

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("媒体库", "Media Library")}
        description={t(
          "集中管理已保存的直播录播、视频、图片与音频，支持在线播放、下载、转存网盘与批量清理。",
          "Browse saved recordings, videos, images, and audio with playback, download, cloud upload, and batch delete."
        )}
        actions={
          <>
            {!isImageGroupedMode && <ViewModeToggle value={viewMode} onChange={setViewMode} />}
            <Button variant="outline" size="sm" onClick={() => load()} disabled={loading}>
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
              {t("刷新", "Refresh")}
            </Button>
          </>
        }
      />

      {error && <Alert variant="error">{error}</Alert>}

      <div className="space-y-3">
        <div className="flex flex-col lg:flex-row lg:items-center justify-between gap-3">
          <SegmentedTabs
            value={mediaType}
            onChange={(next) => {
              setMediaType(next);
              setPage(1);
            }}
            items={[
              { id: "", label: t("全部", "All") },
              { id: "recording", label: t("直播录播", "Recordings") },
              { id: "video", label: t("视频", "Videos") },
              { id: "image", label: t("图片", "Images") },
              { id: "audio", label: t("音频", "Audio") },
            ]}
          />
          <div className="flex flex-col sm:flex-row gap-2.5">
            <div className="relative flex-1 sm:w-56">
              <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
              <Input
                aria-label={t("搜索标题、用户名或文件名", "Search title, author, or filename")}
                className="pl-9"
                placeholder={t("搜索标题、用户名或文件名…", "Search title, author, filename…")}
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
            </div>
            <div className="grid grid-cols-2 sm:flex gap-2">
              <Select
                aria-label={t("按平台筛选", "Filter by platform")}
                className="w-full sm:w-36"
                value={platform}
                onChange={(e) => { setPlatform(e.target.value); setPage(1); }}
              >
                <option value="">{t("全部平台", "All Platforms")}</option>
                <option value="douyin">{t("抖音", "Douyin")}</option>
                <option value="kuaishou">{t("快手", "Kuaishou")}</option>
                <option value="bilibili">Bilibili</option>
                <option value="weibo">{t("微博", "Weibo")}</option>
                <option value="xiaohongshu">{t("小红书", "Xiaohongshu")}</option>
                <option value="pipixia">{t("皮皮虾", "Pipixia")}</option>
                <option value="yy">{t("YY直播", "YY")}</option>
                <option value="douyu">{t("斗鱼", "Douyu")}</option>
                <option value="huya">{t("虎牙", "Huya")}</option>
                <option value="netease_cc">{t("网易CC", "NetEase CC")}</option>
                <option value="longzhu">{t("龙珠", "Longzhu")}</option>
                <option value="soop">SOOP</option>
                <option value="pandatv">PandaTV</option>
                <option value="inke">{t("映客", "Inke")}</option>
                <option value="huajiao">{t("花椒", "Huajiao")}</option>
                <option value="v6cn">{t("六间房", "6.cn")}</option>
                <option value="jiuxiu">{t("九秀", "9xiu")}</option>
                <option value="twitch">Twitch</option>
                <option value="youtube">YouTube</option>
                <option value="tiktok">TikTok</option>
                <option value="twitter">X</option>
                <option value="instagram">Instagram</option>
                <option value="pinterest">Pinterest</option>
                <option value="pixiv">Pixiv</option>
              </Select>
              <Select
                aria-label={t("媒体排序方式", "Sort media files")}
                className="w-full sm:w-36"
                value={sort}
                onChange={(e) => { setSort(e.target.value); setPage(1); }}
              >
                <option value="newest">{t("最新优先", "Newest")}</option>
                <option value="oldest">{t("最早优先", "Oldest")}</option>
                <option value="size_desc">{t("体积最大", "Largest")}</option>
                <option value="size_asc">{t("体积最小", "Smallest")}</option>
              </Select>
            </div>
          </div>
        </div>
      </div>

      {selectedIds.size > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-fg-primary/25 bg-bg-secondary px-4 py-2.5">
          <div className="flex items-center gap-2 text-xs sm:text-sm font-medium text-fg-primary tabular-nums">
            <CheckSquare className="h-4 w-4 text-fg-primary" aria-hidden="true" />
            <span>
              {t(
                `已选 ${selectedIds.size} 个文件 · 共 ${formatBytes(selectedTotalBytes)}`,
                `${selectedIds.size} selected · ${formatBytes(selectedTotalBytes)}`
              )}
            </span>
          </div>
          <div className="flex items-center gap-2">
            <Button variant="outline" size="sm" onClick={toggleSelectAll}>
              {allSelected ? t("取消全选", "Deselect All") : t("全选本页", "Select Page")}
            </Button>
            <Button variant="danger" size="sm" onClick={() => setConfirmBatchDelete(true)} disabled={batchDeleting}>
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              {t("批量删除", "Delete Selected")}
            </Button>
          </div>
        </div>
      )}

      <Card>
        <CardHeader className="flex-row flex-wrap items-center justify-between gap-2 space-y-0">
          <CardTitle>
            {isImageGroupedMode
              ? t(`主播图片相册（${total || imageGroups.length}）`, `Streamer Albums (${total || imageGroups.length})`)
              : t(`已存储媒体文件（${total || files.length}）`, `Stored Media Files (${total || files.length})`)}
          </CardTitle>
          <div className="flex items-center gap-2.5">
            {mediaType === "image" && (
              <div className="inline-flex items-center rounded-lg border border-border-default bg-bg-secondary p-0.5 text-xs">
                <button
                  type="button"
                  onClick={() => {
                    if (imageGrouping !== "grouped") {
                      setImageGrouping("grouped");
                      setPage(1);
                    }
                  }}
                  className={cn(
                    "rounded-md px-2.5 py-1 font-medium transition-colors",
                    imageGrouping === "grouped"
                      ? "bg-bg-elevated text-fg-primary shadow-sm"
                      : "text-fg-secondary hover:text-fg-primary"
                  )}
                >
                  {t("按主播分组", "By Streamer")}
                </button>
                <button
                  type="button"
                  onClick={() => {
                    if (imageGrouping !== "flat") {
                      setImageGrouping("flat");
                      setPage(1);
                    }
                  }}
                  className={cn(
                    "rounded-md px-2.5 py-1 font-medium transition-colors",
                    imageGrouping === "flat"
                      ? "bg-bg-elevated text-fg-primary shadow-sm"
                      : "text-fg-secondary hover:text-fg-primary"
                  )}
                >
                  {t("单图列表", "All Photos")}
                </button>
              </div>
            )}
            {!isImageGroupedMode && files.length > 0 && (
              <button
                type="button"
                onClick={toggleSelectAll}
                className="inline-flex items-center gap-1.5 text-xs font-medium text-fg-secondary hover:text-fg-primary transition-colors"
              >
                {allSelected ? <CheckSquare className="h-3.5 w-3.5 text-focus-ring" /> : <Square className="h-3.5 w-3.5" />}
                {allSelected ? t("取消全选", "Clear") : t("全选本页", "Select all")}
              </button>
            )}
          </div>
        </CardHeader>
        <CardContent className="p-0">
          {isImageGroupedMode ? (
            loading && imageGroups.length === 0 ? (
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-4 p-4">
                {Array.from({ length: 4 }).map((_, i) => (
                  <div key={i} className="overflow-hidden rounded-xl border border-border-default bg-bg-elevated">
                    <div className="aspect-[4/3] w-full animate-pulse bg-bg-secondary" />
                    <div className="p-3.5 space-y-2">
                      <div className="h-4 w-2/3 animate-pulse rounded bg-bg-secondary" />
                      <div className="h-3 w-1/2 animate-pulse rounded bg-bg-secondary" />
                    </div>
                  </div>
                ))}
              </div>
            ) : imageGroups.length === 0 ? (
              <EmptyState
                title={t("暂无图片", "No images yet")}
                description={t(
                  "直播录制完成后自动截取的高清图片会自动按主播聚合显示在这里。",
                  "HD snapshots captured after live recordings will be grouped by streamer here."
                )}
              />
            ) : (
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-4 p-4">
                {imageGroups.map((group) => (
                  <div
                    key={group.group_key}
                    role="button"
                    tabIndex={0}
                    onClick={() => setActiveImageGroup(group)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter" || e.key === " ") {
                        e.preventDefault();
                        setActiveImageGroup(group);
                      }
                    }}
                    className="group flex flex-col overflow-hidden rounded-xl border border-border-default bg-bg-elevated text-left transition-all duration-150 hover:border-fg-muted/60 hover:shadow-card cursor-pointer focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring"
                  >
                    <StreamerAlbumCollage group={group} t={t} />
                    <div className="flex flex-1 flex-col justify-between gap-2.5 p-3.5">
                      <div className="space-y-1.5 min-w-0">
                        <div
                          className="flex items-center min-w-0"
                          onClick={(e) => {
                            if ((e.target as HTMLElement).closest("a")) {
                              e.stopPropagation();
                            }
                          }}
                        >
                          {group.author ? (
                            <AuthorLink
                              name={group.author}
                              platformCode={group.platform_code || undefined}
                              authorUrl={group.author_url}
                              authorId={group.author_id}
                              avatarProxyPath={
                                group.avatar_media_id
                                  ? `/api/v1/media/${encodeURIComponent(group.avatar_media_id)}/avatar`
                                  : undefined
                              }
                              variant="title"
                            />
                          ) : (
                            <span className="text-sm font-semibold text-fg-primary truncate">
                              {t("未归类图片", "Uncategorized Images")}
                            </span>
                          )}
                        </div>
                        <div className="flex flex-wrap items-center gap-1.5">
                          <PlatformBadge code={group.platform_code || undefined} />
                          <span className="inline-flex items-center rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-secondary">
                            {t("主播相册", "Album")}
                          </span>
                        </div>
                      </div>
                      <div className="flex items-center justify-between gap-2 pt-2 border-t border-border-subtle text-[11px] text-fg-muted">
                        <span className="tabular-nums truncate">{formatDateTime(group.latest_created_at)}</span>
                        <div className="flex items-center gap-2 shrink-0">
                          <span className="inline-flex items-center gap-1 font-medium text-fg-primary group-hover:underline">
                            <Eye className="h-3 w-3" aria-hidden="true" />
                            {t("查看全部", "View All")}
                          </span>
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              setDeleteGroupTarget(group);
                            }}
                            aria-label={t(`删除分组 ${group.author || "未归类图片"}`, `Delete album ${group.author || "Uncategorized"}`)}
                            title={t("删除整组图片", "Delete album")}
                            className="inline-flex items-center gap-1 rounded-md border border-status-danger-border bg-status-danger-bg px-2 py-1 text-[11px] font-medium text-status-danger hover:opacity-90 transition-opacity"
                          >
                            <Trash2 className="h-3 w-3" aria-hidden="true" />
                            {t("删除", "Delete")}
                          </button>
                        </div>
                      </div>
                    </div>
                  </div>
                ))}
              </div>
            )
          ) : loading && files.length === 0 ? (
            <TableSkeleton rows={5} cols={6} />
          ) : files.length === 0 ? (
            <EmptyState
              title={t("媒体库为空", "Media library is empty")}
              description={t("保存好的文件会显示在这里。", "Saved files will appear here.")}
            />
          ) : viewMode === "grid" ? (
            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-4 p-4">
              {files.map((f) => {
                const selected = selectedIds.has(f.id);
                const openPreviewModal = () =>
                  setPreviewItem({
                    id: f.id,
                    title: f.title,
                    fileName: f.file_name,
                    mediaType: f.media_type,
                    fileSizeBytes: f.file_size_bytes,
                    durationSeconds: f.duration_seconds,
                  });
                return (
                  <div
                    key={f.id}
                    data-media-file-id={f.id}
                    className={cn(
                      "media-jump-card flex flex-col overflow-hidden rounded-xl border bg-bg-elevated transition-colors duration-150",
                      selected ? "border-fg-primary ring-1 ring-fg-primary/20" : "border-border-default hover:border-fg-muted/50",
                      highlightFileId === f.id && !highlightFading ? "is-on" : ""
                    )}
                  >
                    <div className="relative">
                      <MediaGridCover
                        file={f}
                        onClick={openPreviewModal}
                        ariaLabel={t(`播放或预览 ${f.file_name}`, `Play or preview ${f.file_name}`)}
                      />
                      <button
                        type="button"
                        onClick={(e) => {
                          e.stopPropagation();
                          toggleSelect(f.id);
                        }}
                        aria-label={selected ? t("取消选择", "Deselect") : t("选择此文件", "Select file")}
                        className={cn(
                          "absolute top-2 left-2 z-10 inline-flex h-7 w-7 items-center justify-center rounded-lg border backdrop-blur-sm transition-colors",
                          selected
                            ? "border-focus-ring bg-focus-ring text-white"
                            : "border-white/30 bg-black/50 text-white/90 hover:bg-black/70"
                        )}
                      >
                        {selected ? <CheckSquare className="h-4 w-4" /> : <Square className="h-4 w-4" />}
                      </button>
                      <div className="absolute top-2 right-2 z-10">
                        <MediaMoreMenu
                          file={f}
                          t={t}
                          storageTargets={storageTargets}
                          onUpload={(file, provider) => setUploadTarget({ file, provider })}
                          onRetryUpload={handleRetryUpload}
                          onCancelUpload={handleCancelUpload}
                          onRecurate={handleRecurateSnapshots}
                        />
                      </div>
                    </div>
                    <div className="flex flex-1 flex-col justify-between p-3.5 space-y-2.5">
                      <MediaIdentityBlock
                        file={f}
                        layout="grid"
                        locale={locale}
                        t={t}
                        onRetryUpload={handleRetryUpload}
                        onCancelUpload={handleCancelUpload}
                        retryingId={retryingUploadId}
                        cancelingId={cancelingUploadId}
                      />
                      <div className="space-y-2 pt-2 border-t border-border-subtle">
                        <div className="text-[11px] text-fg-muted tabular-nums">{formatDateTime(f.created_at)}</div>
                        <div className="flex items-center gap-1.5">
                          <Button
                            variant="primary"
                            size="sm"
                            className="flex-1"
                            onClick={openPreviewModal}
                            aria-label={t(`播放或预览 ${f.file_name}`, `Play or preview ${f.file_name}`)}
                          >
                            {f.media_type === "image" || f.media_type === "cover" || f.media_type === "subtitle" ? (
                              <><Eye className="h-3.5 w-3.5" aria-hidden="true" /> {t("预览", "Preview")}</>
                            ) : (
                              <><Play className="h-3.5 w-3.5" aria-hidden="true" /> {t("播放", "Play")}</>
                            )}
                          </Button>
                          <button
                            type="button"
                            onClick={() => handleDownload(f)}
                            disabled={downloadingId === f.id}
                            className={downloadButtonClass}
                            aria-label={t(`下载 ${f.file_name}`, `Download ${f.file_name}`)}
                            title={t("下载", "Download")}
                          >
                            <Download className="h-3.5 w-3.5" aria-hidden="true" />
                          </button>
                          {f.media_type === "recording" || f.source_type === "recording" ? (
                            <button
                              type="button"
                              onClick={() => openStreamerSnapshots(f)}
                              className={downloadButtonClass}
                              aria-label={t(`查看截图 ${f.title}`, `View snapshots ${f.title}`)}
                              title={t("查看截图", "View Snapshots")}
                            >
                              <Images className="h-3.5 w-3.5" aria-hidden="true" />
                            </button>
                          ) : f.cover_path && f.media_type !== "image" ? (
                            <button
                              type="button"
                              onClick={() => handleDownloadCover(f)}
                              className={downloadButtonClass}
                              aria-label={t(`下载封面 ${f.title}`, `Download cover ${f.title}`)}
                              title={t("下载封面", "Download Cover")}
                            >
                              <ImageDown className="h-3.5 w-3.5" aria-hidden="true" />
                            </button>
                          ) : null}
                          <Button
                            variant="danger"
                            size="sm"
                            onClick={() => setDeleteTarget(f)}
                            aria-label={t(`删除 ${f.file_name}`, `Delete ${f.file_name}`)}
                            title={t("删除", "Delete")}
                          >
                            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                          </Button>
                        </div>
                      </div>
                    </div>
                  </div>
                );
              })}
            </div>
          ) : (
            <>
              <div className="md:hidden divide-y divide-border-subtle">
                {files.map((f) => (
                  <div
                    key={f.id}
                    data-media-file-id={f.id}
                    className={`p-4 space-y-2.5 media-jump-card ${
                      highlightFileId === f.id && !highlightFading ? "is-on" : ""
                    }`}
                  >
                    <div className="flex items-start gap-2.5">
                      <input
                        type="checkbox"
                        checked={selectedIds.has(f.id)}
                        onChange={() => toggleSelect(f.id)}
                        aria-label={t(`选择 ${f.file_name}`, `Select ${f.file_name}`)}
                        className="mt-1 h-4 w-4 shrink-0 rounded accent-focus-ring cursor-pointer"
                      />
                      {(f.cover_path || f.media_type === "image") && (
                        <MediaCoverThumb
                          mediaId={f.id}
                          title={f.title}
                          action={f.cover_path ? "cover" : "stream"}
                          className="w-20 h-14"
                          ariaLabel={t(`播放或预览 ${f.file_name}`, `Play or preview ${f.file_name}`)}
                          onClick={() =>
                            setPreviewItem({
                              id: f.id,
                              title: f.title,
                              fileName: f.file_name,
                              mediaType: f.media_type,
                              fileSizeBytes: f.file_size_bytes,
                              durationSeconds: f.duration_seconds,
                            })
                          }
                        />
                      )}
                      <div className="min-w-0 flex-1">
                        <div className="flex items-start justify-between gap-2">
                          <div className="min-w-0 flex-1">
                            <MediaIdentityBlock
                              file={f}
                              layout="mobile"
                              locale={locale}
                              t={t}
                              onRetryUpload={handleRetryUpload}
                              onCancelUpload={handleCancelUpload}
                              retryingId={retryingUploadId}
                              cancelingId={cancelingUploadId}
                            />
                          </div>
                          <div className="flex shrink-0 items-center gap-1.5">
                            <MediaMoreMenu
                              file={f}
                              t={t}
                              storageTargets={storageTargets}
                              onUpload={(file, provider) => setUploadTarget({ file, provider })}
                              onRetryUpload={handleRetryUpload}
                              onCancelUpload={handleCancelUpload}
                              onRecurate={handleRecurateSnapshots}
                            />
                          </div>
                        </div>
                      </div>
                    </div>
                    <div className="flex items-center justify-between text-xs text-fg-muted tabular-nums">
                      <span className="font-mono">
                        {typeof f.duration_seconds === "number" && f.duration_seconds > 0
                          ? `${formatDuration(f.duration_seconds)} · ${formatBytes(f.file_size_bytes)}`
                          : f.media_type === "recording"
                          ? formatBytes(f.file_size_bytes)
                          : `${translateMediaType(f.media_type, locale)} · ${formatBytes(f.file_size_bytes)}`}
                      </span>
                      <span>{formatDateTime(f.created_at)}</span>
                    </div>
                    <div className={`grid gap-2 pt-1 ${(f.media_type === "recording" || f.source_type === "recording" || (f.cover_path && f.media_type !== "image")) ? "grid-cols-2" : "grid-cols-3"}`}>
                      <Button
                        variant="primary"
                        size="sm"
                        onClick={() =>
                          setPreviewItem({
                            id: f.id,
                            title: f.title,
                            fileName: f.file_name,
                            mediaType: f.media_type,
                            fileSizeBytes: f.file_size_bytes,
                            durationSeconds: f.duration_seconds,
                          })
                        }
                        aria-label={t(`播放或预览 ${f.file_name}`, `Play or preview ${f.file_name}`)}
                      >
                        {f.media_type === "image" || f.media_type === "cover" || f.media_type === "subtitle" ? (
                          <><Eye className="h-3.5 w-3.5" aria-hidden="true" /> {t("预览", "Preview")}</>
                        ) : (
                          <><Play className="h-3.5 w-3.5" aria-hidden="true" /> {t("播放", "Play")}</>
                        )}
                      </Button>
                      <button
                        type="button"
                        onClick={() => handleDownload(f)}
                        disabled={downloadingId === f.id}
                        className={downloadButtonClass}
                        aria-label={t(`下载 ${f.file_name}`, `Download ${f.file_name}`)}
                      >
                        <Download className="h-3.5 w-3.5" aria-hidden="true" /> {t("下载", "Download")}
                      </button>
                      {f.media_type === "recording" || f.source_type === "recording" ? (
                        <button
                          type="button"
                          onClick={() => openStreamerSnapshots(f)}
                          className={downloadButtonClass}
                          aria-label={t(`查看截图 ${f.title}`, `View snapshots ${f.title}`)}
                        >
                          <Images className="h-3.5 w-3.5" aria-hidden="true" /> {t("查看截图", "Snapshots")}
                        </button>
                      ) : f.cover_path && f.media_type !== "image" ? (
                        <button
                          type="button"
                          onClick={() => handleDownloadCover(f)}
                          className={downloadButtonClass}
                          aria-label={t(`下载封面 ${f.title}`, `Download cover ${f.title}`)}
                        >
                          <ImageDown className="h-3.5 w-3.5" aria-hidden="true" /> {t("下载封面", "Cover")}
                        </button>
                      ) : null}
                      <Button variant="danger" size="sm" onClick={() => setDeleteTarget(f)} aria-label={t(`删除 ${f.file_name}`, `Delete ${f.file_name}`)}>
                        <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> {t("删除", "Delete")}
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
              <div className="hidden md:block overflow-x-auto">
                <table className="w-full text-sm border-separate border-spacing-0">
                  <thead>
                    <tr className="bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted [&>th]:border-b [&>th]:border-border-subtle">
                      <th className="py-2.5 pl-4 pr-2 w-10">
                        <input
                          type="checkbox"
                          checked={allSelected}
                          onChange={toggleSelectAll}
                          aria-label={t("全选本页文件", "Select all files on page")}
                          className="h-4 w-4 rounded accent-focus-ring cursor-pointer"
                        />
                      </th>
                      <th className="py-2.5 px-4 font-medium">{t("用户名 / 标题 / 文件名", "Author / Title / File")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("时长 / 类型", "Duration / Type")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("大小", "Size")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("完整性", "Integrity")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("创建时间", "Created")}</th>
                      <th className="py-2.5 px-4 font-medium text-right">{t("操作", "Actions")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {files.map((f) => (
                      <tr
                        key={f.id}
                        data-media-file-id={f.id}
                        className={`media-jump-row [&>td]:border-b [&>td]:border-border-subtle last:[&>td]:border-b-0 ${
                          highlightFileId === f.id && !highlightFading ? "is-on" : ""
                        }`}
                      >
                        <td className="py-2.5 pl-4 pr-2">
                          <input
                            type="checkbox"
                            checked={selectedIds.has(f.id)}
                            onChange={() => toggleSelect(f.id)}
                            aria-label={t(`选择 ${f.file_name}`, `Select ${f.file_name}`)}
                            className="h-4 w-4 rounded accent-focus-ring cursor-pointer"
                          />
                        </td>
                        <td className="py-2.5 px-4 max-w-md">
                          <div className="flex items-center gap-3 min-w-0">
                            {(f.cover_path || f.media_type === "image") && (
                              <MediaCoverThumb
                                mediaId={f.id}
                                title={f.title}
                                action={f.cover_path ? "cover" : "stream"}
                                className="w-16 h-10"
                                ariaLabel={t(`播放或预览 ${f.file_name}`, `Play or preview ${f.file_name}`)}
                                onClick={() =>
                                  setPreviewItem({
                                    id: f.id,
                                    title: f.title,
                                    fileName: f.file_name,
                                    mediaType: f.media_type,
                                    fileSizeBytes: f.file_size_bytes,
                                    durationSeconds: f.duration_seconds,
                                  })
                                }
                              />
                            )}
                            <div className="min-w-0 flex-1">
                              <MediaIdentityBlock
                                file={f}
                                layout="table"
                                locale={locale}
                                t={t}
                                onRetryUpload={handleRetryUpload}
                                onCancelUpload={handleCancelUpload}
                                retryingId={retryingUploadId}
                                cancelingId={cancelingUploadId}
                              />
                            </div>
                          </div>
                        </td>
                        <td className="py-2.5 px-4 text-xs font-mono text-fg-secondary tabular-nums">
                          {typeof f.duration_seconds === "number" && f.duration_seconds > 0
                            ? formatDuration(f.duration_seconds)
                            : f.media_type === "recording"
                            ? "—"
                            : translateMediaType(f.media_type, locale)}
                        </td>
                        <td className="py-2.5 px-4 text-xs text-fg-secondary tabular-nums">{formatBytes(f.file_size_bytes)}</td>
                        <td className="py-2.5 px-4"><div className="flex items-center gap-1.5"><PlatformBadge code={f.platform_code} />{f.integrity_status !== "verified" && <StatusBadge status={f.integrity_status} />}</div></td>
                        <td className="py-2.5 px-4 text-xs text-fg-muted">{formatDateTime(f.created_at)}</td>
                        <td className="py-2.5 px-4 text-right whitespace-nowrap space-x-1.5">
                          <Button
                            variant="primary"
                            size="sm"
                            onClick={() =>
                              setPreviewItem({
                                id: f.id,
                                title: f.title,
                                fileName: f.file_name,
                                mediaType: f.media_type,
                                fileSizeBytes: f.file_size_bytes,
                                durationSeconds: f.duration_seconds,
                              })
                            }
                            aria-label={t(`播放或预览 ${f.file_name}`, `Play or preview ${f.file_name}`)}
                            title={f.media_type === "image" || f.media_type === "cover" || f.media_type === "subtitle" ? t("预览", "Preview") : t("播放", "Play")}
                          >
                            {f.media_type === "image" || f.media_type === "cover" || f.media_type === "subtitle" ? (
                              <Eye className="h-3.5 w-3.5" aria-hidden="true" />
                            ) : (
                              <Play className="h-3.5 w-3.5" aria-hidden="true" />
                            )}
                          </Button>
                          <button
                            type="button"
                            onClick={() => handleDownload(f)}
                            disabled={downloadingId === f.id}
                            className={downloadButtonClass}
                            aria-label={t(`下载 ${f.file_name}`, `Download ${f.file_name}`)}
                            title={t("下载", "Download")}
                          >
                            <Download className="h-3.5 w-3.5" aria-hidden="true" />
                          </button>
                          {f.media_type === "recording" || f.source_type === "recording" ? (
                            <button
                              type="button"
                              onClick={() => openStreamerSnapshots(f)}
                              className={downloadButtonClass}
                              aria-label={t(`查看截图 ${f.title}`, `View snapshots ${f.title}`)}
                              title={t("查看截图", "View Snapshots")}
                            >
                              <Images className="h-3.5 w-3.5" aria-hidden="true" />
                            </button>
                          ) : f.cover_path && f.media_type !== "image" ? (
                            <button
                              type="button"
                              onClick={() => handleDownloadCover(f)}
                              className={downloadButtonClass}
                              aria-label={t(`下载封面 ${f.title}`, `Download cover ${f.title}`)}
                              title={t("下载封面", "Download Cover")}
                            >
                              <ImageDown className="h-3.5 w-3.5" aria-hidden="true" />
                            </button>
                          ) : null}
                          <Button
                            variant="danger"
                            size="sm"
                            onClick={() => setDeleteTarget(f)}
                            aria-label={t(`删除 ${f.file_name}`, `Delete ${f.file_name}`)}
                            title={t("删除", "Delete")}
                          >
                            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                          </Button>
                          <MediaMoreMenu
                            file={f}
                            t={t}
                            storageTargets={storageTargets}
                            onUpload={(file, provider) => setUploadTarget({ file, provider })}
                            onRetryUpload={handleRetryUpload}
                            onCancelUpload={handleCancelUpload}
                            onRecurate={handleRecurateSnapshots}
                          />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          )}
          <Pagination page={page} totalPages={totalPages} total={total} onPageChange={setPage} />
        </CardContent>
      </Card>

      {(() => {
        const idx = previewItem ? files.findIndex((f) => f.id === previewItem.id) : -1;
        const toPreview = (f: MediaFile): MediaPreviewItem => ({
          id: f.id,
          title: f.title,
          fileName: f.file_name,
          mediaType: f.media_type,
          fileSizeBytes: f.file_size_bytes,
          durationSeconds: f.duration_seconds,
        });
        return (
          <MediaPlayerModal
            item={previewItem}
            onClose={() => setPreviewItem(null)}
            hasPrev={idx > 0}
            hasNext={idx >= 0 && idx < files.length - 1}
            onPrev={idx > 0 ? () => setPreviewItem(toPreview(files[idx - 1])) : undefined}
            onNext={idx >= 0 && idx < files.length - 1 ? () => setPreviewItem(toPreview(files[idx + 1])) : undefined}
            onMediaMutated={() => void loadRef.current(true)}
            onSelectMedia={(next) => setPreviewItem(next)}
          />
        );
      })()}

      <StreamerImageGalleryModal
        group={activeImageGroup}
        onClose={() => setActiveImageGroup(null)}
        onMutated={() => void loadRef.current(true)}
      />

      {uploadTarget && uploadTarget.provider === "openlist" && (
        <OpenListUploadDialog
          file={uploadTarget.file}
          t={t}
          onClose={() => setUploadTarget(null)}
          onUploaded={() => {
            setUploadTarget(null);
            toast.success(t("已开始上传到 OpenList，可在任务中心查看实时网速。", "Upload to OpenList started. Check Task Center for live speed."));
            void load(true);
          }}
        />
      )}

      {uploadTarget && (uploadTarget.provider === "r2" || uploadTarget.provider === "s3") && (
        <ObjectStorageUploadDialog
          file={uploadTarget.file}
          provider={uploadTarget.provider}
          bucket={uploadTarget.provider === "r2" ? storageTargets.r2_bucket : storageTargets.s3_bucket}
          defaultPrefix={uploadTarget.provider === "r2" ? storageTargets.r2_prefix : storageTargets.s3_prefix}
          t={t}
          onClose={() => setUploadTarget(null)}
          onUploaded={() => {
            const label = uploadTarget.provider === "r2" ? "Cloudflare R2" : "S3";
            setUploadTarget(null);
            toast.success(t(`已开始上传到 ${label}，可在任务中心查看实时网速。`, `Upload to ${label} started. Check Task Center for live speed.`));
            void load(true);
          }}
        />
      )}

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        title={t("删除媒体文件", "Delete Media File")}
        description={t(
          `确定删除「${deleteTarget?.file_name || ""}」吗？删除后无法恢复。`,
          `Delete "${deleteTarget?.file_name || ""}"? This cannot be undone.`
        )}
        confirmLabel={t("删除文件", "Delete File")}
        variant="danger"
        loading={deleting}
        onConfirm={confirmDelete}
        onCancel={() => setDeleteTarget(null)}
      />

      <ConfirmDialog
        open={confirmBatchDelete}
        title={t("批量删除媒体文件", "Batch Delete Media Files")}
        description={t(
          `确定删除已选中的 ${selectedIds.size} 个媒体文件吗？删除后无法恢复。`,
          `Delete all ${selectedIds.size} selected media files? This cannot be undone.`
        )}
        confirmLabel={t(`删除 ${selectedIds.size} 个文件`, `Delete ${selectedIds.size} Files`)}
        variant="danger"
        loading={batchDeleting}
        onConfirm={handleBatchDelete}
        onCancel={() => setConfirmBatchDelete(false)}
      />

      <ConfirmDialog
        open={Boolean(deleteGroupTarget)}
        title={t("删除主播图片分组", "Delete Streamer Album")}
        description={t(
          `确定删除「${deleteGroupTarget?.author || t("未归类图片", "Uncategorized Images")}」的全部 ${deleteGroupTarget?.image_count || 0} 张图片吗？删除后无法恢复。`,
          `Delete all ${deleteGroupTarget?.image_count || 0} images for "${deleteGroupTarget?.author || "Uncategorized Images"}"? This cannot be undone.`
        )}
        confirmLabel={t(`删除全部 (${deleteGroupTarget?.image_count || 0} 张)`, `Delete All (${deleteGroupTarget?.image_count || 0})`)}
        variant="danger"
        loading={deletingGroup}
        onConfirm={confirmDeleteImageGroup}
        onCancel={() => setDeleteGroupTarget(null)}
      />
    </div>
  );
}
