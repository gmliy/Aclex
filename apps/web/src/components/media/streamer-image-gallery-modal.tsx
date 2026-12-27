"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ArrowLeft,
  CheckSquare,
  ChevronLeft,
  ChevronRight,
  CloudCheck,
  Download,
  Eye,
  Image as ImageIcon,
  RefreshCw,
  Square,
  Trash2,
  X,
} from "lucide-react";
import { apiFetch, buildSignedMediaUrl, triggerMediaDownload } from "@/lib/api";
import { cn, formatBytes, formatDateTime } from "@/lib/utils";
import { Button, ConfirmDialog } from "@/components/ui/primitives";
import { platformLabel, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { AuthorLink } from "@/components/ui/author-link";

export interface MediaImageGroupPreview {
  id: string;
  title: string;
  file_name: string;
  cover_path?: string | null;
  file_size_bytes: number;
  width?: number | null;
  height?: number | null;
  created_at: string;
}

export interface MediaImageGroup {
  group_key: string;
  platform_code: string;
  author: string;
  author_url?: string;
  author_id?: string;
  author_avatar?: string;
  avatar_media_id?: string;
  image_count: number;
  total_size_bytes: number;
  latest_created_at: string;
  preview_items: MediaImageGroupPreview[];
}

export interface GalleryImageItem {
  id: string;
  media_type: string;
  source_type: string;
  platform_code?: string;
  source_url?: string;
  title: string;
  file_name: string;
  cover_path?: string | null;
  file_size_bytes: number;
  width?: number | null;
  height?: number | null;
  upload_status?: string;
  created_at: string;
  metadata?: {
    author?: string;
    author_url?: string;
    author_id?: string;
    author_avatar?: string;
    captured_at_seconds?: number;
    snapshot_index?: number;
    snapshot_total?: number;
    upload?: {
      provider?: string;
      path?: string;
    };
  } | null;
}

export function SignedMediaImage({
  mediaId,
  preferAction = "cover",
  fallbackAction = "stream",
  alt,
  className,
}: {
  mediaId: string;
  preferAction?: "cover" | "stream";
  fallbackAction?: "cover" | "stream" | null;
  alt: string;
  className?: string;
}) {
  const [src, setSrc] = useState<string | null>(null);
  const [usedFallback, setUsedFallback] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let active = true;
    setSrc(null);
    setUsedFallback(false);
    setFailed(false);
    buildSignedMediaUrl(mediaId, preferAction)
      .then((url) => {
        if (active) setSrc(url);
      })
      .catch(() => {
        if (active && fallbackAction && fallbackAction !== preferAction) {
          setUsedFallback(true);
          buildSignedMediaUrl(mediaId, fallbackAction)
            .then((url) => {
              if (active) setSrc(url);
            })
            .catch(() => {
              if (active) setFailed(true);
            });
        } else if (active) {
          setFailed(true);
        }
      });
    return () => {
      active = false;
    };
  }, [mediaId, preferAction, fallbackAction]);

  const handleImgError = () => {
    if (!usedFallback && fallbackAction && fallbackAction !== preferAction) {
      setUsedFallback(true);
      buildSignedMediaUrl(mediaId, fallbackAction)
        .then((url) => setSrc(url))
        .catch(() => setFailed(true));
    } else {
      setFailed(true);
    }
  };

  if (failed) {
    return (
      <div className={cn("flex items-center justify-center bg-bg-secondary text-fg-muted/60", className)}>
        <ImageIcon className="h-6 w-6" aria-hidden="true" />
      </div>
    );
  }
  if (!src) {
    return <div className={cn("animate-pulse bg-bg-secondary", className)} />;
  }

  return (
    // eslint-disable-next-line @next/next/no-img-element
    <img
      src={src}
      alt={alt}
      loading="lazy"
      className={className}
      onError={handleImgError}
    />
  );
}

interface StreamerImageGalleryModalProps {
  group: MediaImageGroup | null;
  onClose: () => void;
  onMutated: () => void;
}

export function StreamerImageGalleryModal({
  group,
  onClose,
  onMutated,
}: StreamerImageGalleryModalProps) {
  const { t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const groupRef = useRef(group);
  groupRef.current = group;

  const groupKey = group?.group_key ?? null;

  const [items, setItems] = useState<GalleryImageItem[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [activeIndex, setActiveIndex] = useState<number | null>(null);
  const [lightboxSrc, setLightboxSrc] = useState<string | null>(null);
  const [lightboxLoading, setLightboxLoading] = useState(false);
  const [lightboxError, setLightboxError] = useState(false);
  const [lightboxFallbackTried, setLightboxFallbackTried] = useState(false);

  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [downloadingId, setDownloadingId] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<GalleryImageItem | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [batchDeleteIds, setBatchDeleteIds] = useState<string[] | null>(null);
  const [batchDeleting, setBatchDeleting] = useState(false);
  const [confirmDeleteGroup, setConfirmDeleteGroup] = useState(false);
  const [deletingGroup, setDeletingGroup] = useState(false);

  const touchStartXRef = useRef<number | null>(null);

  const fetchGroupPage = useCallback(
    async (targetGroup: MediaImageGroup, targetPage: number, append: boolean) => {
      if (append) {
        setLoadingMore(true);
      } else {
        setLoading(true);
        setLoadError(null);
      }
      try {
        const params = new URLSearchParams();
        params.set("media_type", "image");
        params.set("group_platform", targetGroup.platform_code || "");
        if (targetGroup.author) {
          params.set("group_author", targetGroup.author);
        } else {
          params.set("group_unassigned", "1");
        }
        params.set("sort", "newest");
        params.set("page", String(targetPage));
        params.set("page_size", "60");

        const res = await apiFetch<GalleryImageItem[]>(`/api/v1/media?${params.toString()}`);
        const list = res.data || [];
        const totalCount = res.meta?.total ?? list.length;
        const totalPages = res.meta?.total_pages ?? 1;
        setItems((prev) => (append ? [...prev, ...list] : list));
        setTotal(totalCount);
        setPage(targetPage);
        setHasMore(targetPage < totalPages);
      } catch (e) {
        setLoadError(e instanceof Error ? e.message : tRef.current("加载主播图片失败", "Failed to load streamer images"));
      } finally {
        setLoading(false);
        setLoadingMore(false);
      }
    },
    []
  );

  // Only reset & fetch when switching to a different streamer group (or closing).
  // Background SSE updates on the parent list refresh the `group` object reference
  // for the same `groupKey` and must NOT wipe active selection or lightbox state.
  useEffect(() => {
    const currentGroup = groupRef.current;
    if (!groupKey || !currentGroup) {
      setItems([]);
      setTotal(0);
      setActiveIndex(null);
      setSelectMode(false);
      setSelectedIds(new Set());
      setDeleteTarget(null);
      setBatchDeleteIds(null);
      setConfirmDeleteGroup(false);
      return;
    }
    setActiveIndex(null);
    setSelectMode(false);
    setSelectedIds(new Set());
    setBatchDeleteIds(null);
    setConfirmDeleteGroup(false);
    void fetchGroupPage(currentGroup, 1, false);
  }, [groupKey, fetchGroupPage]);

  const activeItem = activeIndex !== null ? items[activeIndex] ?? null : null;

  useEffect(() => {
    if (!activeItem) {
      setLightboxSrc(null);
      setLightboxLoading(false);
      setLightboxError(false);
      setLightboxFallbackTried(false);
      return;
    }
    let cancelled = false;
    setLightboxSrc(null);
    setLightboxLoading(true);
    setLightboxError(false);
    setLightboxFallbackTried(false);

    buildSignedMediaUrl(activeItem.id, "stream")
      .then((url) => {
        if (!cancelled) setLightboxSrc(url);
      })
      .catch(() => {
        if (!cancelled && activeItem.cover_path) {
          setLightboxFallbackTried(true);
          buildSignedMediaUrl(activeItem.id, "cover")
            .then((url) => {
              if (!cancelled) setLightboxSrc(url);
            })
            .catch(() => {
              if (!cancelled) setLightboxError(true);
            });
        } else if (!cancelled) {
          setLightboxError(true);
        }
      })
      .finally(() => {
        if (!cancelled) setLightboxLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [activeItem]);

  useEffect(() => {
    if (!groupKey) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (deleteTarget || batchDeleteIds || confirmDeleteGroup) return;
      if (e.key === "Escape") {
        if (activeIndex !== null) {
          setActiveIndex(null);
        } else {
          onCloseRef.current();
        }
      } else if (activeIndex !== null && e.key === "ArrowLeft") {
        e.preventDefault();
        setActiveIndex((idx) => (idx !== null && idx > 0 ? idx - 1 : idx));
      } else if (activeIndex !== null && e.key === "ArrowRight") {
        e.preventDefault();
        setActiveIndex((idx) => (idx !== null && idx < items.length - 1 ? idx + 1 : idx));
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [groupKey, activeIndex, items.length, deleteTarget, batchDeleteIds, confirmDeleteGroup]);

  if (!group) return null;

  const displayName = group.author || t("未归类图片", "Uncategorized Images");
  const allSelected = items.length > 0 && items.every((it) => selectedIds.has(it.id));

  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const toggleSelectAll = () => {
    if (allSelected) {
      setSelectedIds(new Set());
    } else {
      setSelectedIds(new Set(items.map((it) => it.id)));
    }
  };

  const handleDownload = async (item: GalleryImageItem) => {
    if (downloadingId) return;
    setDownloadingId(item.id);
    try {
      await triggerMediaDownload(item.id, item.file_name || item.title);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("下载图片失败", "Failed to download image"));
    } finally {
      setDownloadingId(null);
    }
  };

  const handleConfirmDelete = async () => {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    try {
      const targetId = deleteTarget.id;
      await apiFetch(`/api/v1/media/${encodeURIComponent(targetId)}`, { method: "DELETE" });
      setDeleteTarget(null);
      const nextItems = items.filter((it) => it.id !== targetId);
      setItems(nextItems);
      setTotal((n) => Math.max(0, n - 1));
      setSelectedIds((prev) => {
        if (!prev.has(targetId)) return prev;
        const next = new Set(prev);
        next.delete(targetId);
        return next;
      });
      if (activeIndex !== null) {
        if (nextItems.length === 0) {
          setActiveIndex(null);
        } else if (activeIndex >= nextItems.length) {
          setActiveIndex(nextItems.length - 1);
        }
      }
      toast.success(t("图片已删除。", "Image deleted."));
      onMutated();
      if (nextItems.length === 0 && !hasMore) {
        onClose();
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("删除图片失败", "Failed to delete image"));
    } finally {
      setDeleting(false);
    }
  };

  const handleBatchDelete = async () => {
    if (!batchDeleteIds || batchDeleteIds.length === 0 || batchDeleting) return;
    setBatchDeleting(true);
    try {
      const ids = batchDeleteIds;
      let totalDeleted = 0;
      for (let i = 0; i < ids.length; i += 200) {
        const chunk = ids.slice(i, i + 200);
        const res = await apiFetch<{ deleted_count: number; freed_bytes: number }>("/api/v1/media/batch-delete", {
          method: "POST",
          body: JSON.stringify({ ids: chunk }),
        });
        totalDeleted += res.data?.deleted_count ?? chunk.length;
      }
      setBatchDeleteIds(null);
      setSelectedIds(new Set());
      const idSet = new Set(ids);
      const nextItems = items.filter((it) => !idSet.has(it.id));
      setItems(nextItems);
      setTotal((n) => Math.max(0, n - totalDeleted));
      if (activeIndex !== null) {
        setActiveIndex(null);
      }
      toast.success(t(`已删除 ${totalDeleted} 张图片。`, `Deleted ${totalDeleted} images.`));
      onMutated();
      if (nextItems.length === 0 && !hasMore) {
        onClose();
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("批量删除失败", "Batch delete failed"));
    } finally {
      setBatchDeleting(false);
    }
  };

  const handleDeleteEntireGroup = async () => {
    if (!group || deletingGroup) return;
    setDeletingGroup(true);
    try {
      const res = await apiFetch<{ deleted_count: number; freed_bytes: number }>(
        "/api/v1/media/image-groups/delete",
        {
          method: "POST",
          body: JSON.stringify({
            platform_code: group.platform_code || "",
            author: group.author || "",
            unassigned: !group.author,
          }),
        }
      );
      setConfirmDeleteGroup(false);
      const count = res.data?.deleted_count ?? total;
      const freed = res.data?.freed_bytes ? `（释放 ${formatBytes(res.data.freed_bytes)}）` : "";
      toast.success(
        t(
          `已删除该分组全部 ${count} 张图片${freed}。`,
          `Deleted all ${count} images in this album${res.data?.freed_bytes ? ` (freed ${formatBytes(res.data.freed_bytes)})` : ""}.`
        )
      );
      onMutated();
      onClose();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("删除分组失败", "Failed to delete album"));
    } finally {
      setDeletingGroup(false);
    }
  };

  const handleLightboxError = () => {
    if (!lightboxFallbackTried && activeItem?.cover_path) {
      setLightboxFallbackTried(true);
      buildSignedMediaUrl(activeItem.id, "cover")
        .then((url) => setLightboxSrc(url))
        .catch(() => setLightboxError(true));
    } else {
      setLightboxError(true);
    }
  };

  return (
    <>
      <div
        className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-sm sm:p-4 animate-modal-enter"
        role="dialog"
        aria-modal="true"
        aria-label={displayName}
        onClick={onClose}
      >
        <div
          className="flex h-[94dvh] sm:h-[90vh] w-full max-w-5xl flex-col overflow-hidden rounded-t-2xl sm:rounded-2xl border border-border-default bg-bg-elevated shadow-modal"
          onClick={(e) => e.stopPropagation()}
        >
          {/* Modal Header */}
          <div className="flex items-center justify-between gap-2 px-4 py-3 border-b border-border-subtle bg-bg-elevated shrink-0">
            <div className="flex items-center gap-2.5 min-w-0 flex-1">
              {activeItem && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => setActiveIndex(null)}
                  className="shrink-0"
                  aria-label={t("返回相册列表", "Back to album")}
                >
                  <ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" />
                  <span className="hidden sm:inline">{t("相册", "Album")}</span>
                </Button>
              )}
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 min-w-0">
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
                    <span className="text-sm font-semibold text-fg-primary truncate">{displayName}</span>
                  )}
                  {group.platform_code && (
                    <span className="inline-flex shrink-0 items-center rounded-full border border-border-default px-2 py-0.5 text-[10px] font-medium text-fg-secondary">
                      {platformLabel(group.platform_code)}
                    </span>
                  )}
                </div>
                <div className="text-[11px] text-fg-muted mt-0.5 tabular-nums">
                  {activeIndex !== null
                    ? t(`第 ${activeIndex + 1} / ${items.length} 张（共 ${total} 张）`, `${activeIndex + 1} / ${items.length} (${total} total)`)
                    : t(`共 ${total || group.image_count} 张图片`, `${total || group.image_count} images`)}
                </div>
              </div>
            </div>

            <div className="flex items-center gap-1.5 shrink-0">
              {activeIndex === null && items.length > 0 && (
                <>
                  <Button
                    variant={selectMode ? "primary" : "outline"}
                    size="sm"
                    onClick={() => {
                      setSelectMode((prev) => !prev);
                      setSelectedIds(new Set());
                    }}
                  >
                    <CheckSquare className="h-3.5 w-3.5" aria-hidden="true" />
                    <span className="hidden sm:inline">{selectMode ? t("完成选择", "Done") : t("批量管理", "Select")}</span>
                  </Button>
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => setConfirmDeleteGroup(true)}
                    disabled={deletingGroup}
                    aria-label={t("删除整组图片", "Delete entire album")}
                    title={t("删除整组图片", "Delete entire album")}
                  >
                    <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                    <span className="hidden sm:inline">{t("删除本组", "Delete All")}</span>
                  </Button>
                </>
              )}
              <Button
                variant="ghost"
                size="sm"
                onClick={onClose}
                aria-label={t("关闭相册", "Close gallery")}
              >
                <X className="h-4 w-4" aria-hidden="true" />
              </Button>
            </div>
          </div>

          {/* Batch Selection Bar (Album Grid mode) */}
          {activeIndex === null && selectMode && (
            <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-2 border-b border-border-subtle bg-bg-secondary/80 shrink-0">
              <div className="flex items-center gap-2 text-xs font-medium text-fg-primary tabular-nums">
                <button
                  type="button"
                  onClick={toggleSelectAll}
                  className="inline-flex items-center gap-1.5 rounded-md border border-border-default bg-bg-elevated px-2.5 py-1 text-xs font-medium text-fg-primary hover:bg-bg-subtle"
                >
                  {allSelected ? <CheckSquare className="h-3.5 w-3.5 text-focus-ring" /> : <Square className="h-3.5 w-3.5" />}
                  {allSelected ? t("取消全选", "Clear All") : t("全选已加载", "Select All")}
                </button>
                <span className="text-fg-secondary">
                  {t(`已选 ${selectedIds.size} 张`, `${selectedIds.size} selected`)}
                </span>
              </div>
              <Button
                variant="danger"
                size="sm"
                disabled={selectedIds.size === 0 || batchDeleting}
                onClick={() => {
                  const snapshot = Array.from(selectedIds);
                  if (snapshot.length > 0) setBatchDeleteIds(snapshot);
                }}
              >
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                {t(`删除所选 (${selectedIds.size})`, `Delete (${selectedIds.size})`)}
              </Button>
            </div>
          )}

          {/* Body: either Lightbox Preview or Album Grid */}
          {activeItem !== null && activeIndex !== null ? (
            <div className="flex flex-1 min-h-0 flex-col bg-bg-secondary">
              {/* Fullscreen Image Stage */}
              <div
                className="relative flex flex-1 min-h-0 items-center justify-center overflow-hidden p-2 sm:p-4 select-none"
                onTouchStart={(e) => {
                  touchStartXRef.current = e.touches[0]?.clientX ?? null;
                }}
                onTouchEnd={(e) => {
                  if (touchStartXRef.current === null) return;
                  const endX = e.changedTouches[0]?.clientX ?? touchStartXRef.current;
                  const delta = endX - touchStartXRef.current;
                  touchStartXRef.current = null;
                  if (delta > 50 && activeIndex > 0) {
                    setActiveIndex(activeIndex - 1);
                  } else if (delta < -50 && activeIndex < items.length - 1) {
                    setActiveIndex(activeIndex + 1);
                  }
                }}
              >
                {activeIndex > 0 && (
                  <button
                    type="button"
                    onClick={() => setActiveIndex(activeIndex - 1)}
                    aria-label={t("上一张", "Previous image")}
                    className="absolute left-2 sm:left-4 z-10 inline-flex h-10 w-10 items-center justify-center rounded-full bg-black/55 text-white hover:bg-black/75 transition-colors"
                  >
                    <ChevronLeft className="h-5 w-5" aria-hidden="true" />
                  </button>
                )}

                {lightboxLoading ? (
                  <div className="flex items-center gap-2 text-xs text-fg-muted">
                    <RefreshCw className="h-4 w-4 animate-spin" aria-hidden="true" />
                    {t("正在加载高清大图…", "Loading HD image…")}
                  </div>
                ) : lightboxError || !lightboxSrc ? (
                  <div className="text-center space-y-2 px-4">
                    <ImageIcon className="h-10 w-10 mx-auto text-fg-muted/60" aria-hidden="true" />
                    <p className="text-xs text-fg-muted">
                      {t("图片加载失败，可尝试直接下载查看。", "Failed to load image preview. Try downloading instead.")}
                    </p>
                  </div>
                ) : (
                  // eslint-disable-next-line @next/next/no-img-element
                  <img
                    key={activeItem.id}
                    src={lightboxSrc}
                    alt={activeItem.file_name}
                    onError={handleLightboxError}
                    className="max-h-full max-w-full rounded-lg object-contain shadow-md"
                  />
                )}

                {activeIndex < items.length - 1 && (
                  <button
                    type="button"
                    onClick={() => setActiveIndex(activeIndex + 1)}
                    aria-label={t("下一张", "Next image")}
                    className="absolute right-2 sm:right-4 z-10 inline-flex h-10 w-10 items-center justify-center rounded-full bg-black/55 text-white hover:bg-black/75 transition-colors"
                  >
                    <ChevronRight className="h-5 w-5" aria-hidden="true" />
                  </button>
                )}
              </div>

              {/* Thumbnail Filmstrip */}
              {items.length > 1 && (
                <div className="flex items-center gap-1.5 overflow-x-auto px-3 py-2 border-t border-border-subtle bg-bg-elevated/80 shrink-0">
                  {items.map((it, idx) => (
                    <button
                      key={it.id}
                      type="button"
                      onClick={() => setActiveIndex(idx)}
                      className={cn(
                        "relative h-12 w-12 sm:h-14 sm:w-14 shrink-0 overflow-hidden rounded-md border-2 transition-all",
                        idx === activeIndex
                          ? "border-fg-primary ring-2 ring-fg-primary/25 scale-[1.03]"
                          : "border-transparent opacity-70 hover:opacity-100"
                      )}
                      aria-label={t(`切换到第 ${idx + 1} 张`, `View image ${idx + 1}`)}
                    >
                      <SignedMediaImage
                        mediaId={it.id}
                        preferAction={it.cover_path ? "cover" : "stream"}
                        fallbackAction="stream"
                        alt={it.file_name}
                        className="h-full w-full object-cover"
                      />
                    </button>
                  ))}
                </div>
              )}

              {/* Lightbox Footer Info & Actions */}
              <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5 px-4 py-3 border-t border-border-subtle bg-bg-elevated pb-safe shrink-0">
                <div className="min-w-0 space-y-0.5">
                  <div className="text-xs font-mono text-fg-primary truncate" title={activeItem.file_name}>
                    {activeItem.file_name}
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-[11px] text-fg-muted tabular-nums">
                    {activeItem.width && activeItem.height ? (
                      <span>{activeItem.width}×{activeItem.height}</span>
                    ) : null}
                    <span>{formatBytes(activeItem.file_size_bytes)}</span>
                    <span>{formatDateTime(activeItem.created_at)}</span>
                    {activeItem.upload_status === "synced" && (
                      <span className="inline-flex items-center gap-1 text-status-success">
                        <CloudCheck className="h-3 w-3" aria-hidden="true" />
                        {t("已同步云端", "Synced")}
                      </span>
                    )}
                  </div>
                </div>
                <div className="flex items-center gap-2 shrink-0">
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => handleDownload(activeItem)}
                    disabled={downloadingId === activeItem.id}
                    className="flex-1 sm:flex-none"
                  >
                    <Download className="h-3.5 w-3.5" aria-hidden="true" />
                    {downloadingId === activeItem.id ? t("准备下载…", "Downloading…") : t("下载原图", "Download")}
                  </Button>
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => setDeleteTarget(activeItem)}
                    className="flex-1 sm:flex-none"
                  >
                    <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                    {t("删除", "Delete")}
                  </Button>
                </div>
              </div>
            </div>
          ) : (
            /* Album Photo Grid View */
            <div className="flex-1 min-h-0 overflow-y-auto p-3 sm:p-4 pb-safe">
              {loading && items.length === 0 ? (
                <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 gap-3">
                  {Array.from({ length: 8 }).map((_, i) => (
                    <div key={i} className="aspect-[3/4] rounded-xl bg-bg-secondary animate-pulse" />
                  ))}
                </div>
              ) : loadError ? (
                <div className="py-16 text-center space-y-3">
                  <p className="text-sm text-status-danger">{loadError}</p>
                  <Button variant="outline" size="sm" onClick={() => fetchGroupPage(group, 1, false)}>
                    {t("重试", "Retry")}
                  </Button>
                </div>
              ) : items.length === 0 ? (
                <div className="py-16 text-center text-sm text-fg-muted">
                  {t("该主播暂无截图，下次直播录制完成后会自动生成。", "No snapshots for this streamer yet. They will be captured after the next recording.")}
                </div>
              ) : (
                <div className="space-y-4">
                  <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 gap-2.5 sm:gap-3">
                    {items.map((item, idx) => {
                      const selected = selectedIds.has(item.id);
                      return (
                        <div
                          key={item.id}
                          className={cn(
                            "group relative flex flex-col overflow-hidden rounded-xl border bg-bg-elevated transition-all",
                            selected
                              ? "border-fg-primary ring-2 ring-fg-primary/25"
                              : "border-border-default hover:border-fg-muted/60"
                          )}
                        >
                          <button
                            type="button"
                            onClick={() => {
                              if (selectMode) {
                                toggleSelect(item.id);
                              } else {
                                setActiveIndex(idx);
                              }
                            }}
                            className="relative aspect-[4/5] w-full overflow-hidden bg-bg-secondary focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring"
                            aria-label={t(`预览 ${item.file_name}`, `Preview ${item.file_name}`)}
                          >
                            <SignedMediaImage
                              mediaId={item.id}
                              preferAction={item.cover_path ? "cover" : "stream"}
                              fallbackAction="stream"
                              alt={item.file_name}
                              className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
                            />
                            {!selectMode && (
                              <div className="absolute inset-0 bg-black/0 group-hover:bg-black/25 transition-colors flex items-center justify-center">
                                <span className="opacity-0 group-hover:opacity-100 transition-opacity inline-flex h-9 w-9 items-center justify-center rounded-full bg-black/70 text-white">
                                  <Eye className="h-4 w-4" aria-hidden="true" />
                                </span>
                              </div>
                            )}
                            {selectMode && (
                              <span
                                className={cn(
                                  "absolute top-2 left-2 inline-flex h-6 w-6 items-center justify-center rounded-md border backdrop-blur-sm",
                                  selected
                                    ? "border-focus-ring bg-focus-ring text-white"
                                    : "border-white/40 bg-black/50 text-white"
                                )}
                              >
                                {selected ? <CheckSquare className="h-4 w-4" /> : <Square className="h-4 w-4" />}
                              </span>
                            )}
                            <div className="absolute bottom-1.5 right-1.5 flex items-center gap-1">
                              {item.upload_status === "synced" && (
                                <span
                                  className="rounded bg-black/70 p-1 text-emerald-400"
                                  title={t("已同步云端", "Synced to cloud")}
                                >
                                  <CloudCheck className="h-3 w-3" aria-hidden="true" />
                                </span>
                              )}
                              <span className="rounded bg-black/70 px-1.5 py-0.5 text-[10px] font-mono text-white tabular-nums">
                                {formatBytes(item.file_size_bytes)}
                              </span>
                            </div>
                          </button>

                          <div className="flex items-center justify-between gap-1 px-2 py-1.5 border-t border-border-subtle">
                            <span className="text-[10px] text-fg-muted truncate tabular-nums">
                              {formatDateTime(item.created_at)}
                            </span>
                            {!selectMode && (
                              <div className="flex items-center gap-1 shrink-0">
                                <button
                                  type="button"
                                  onClick={() => handleDownload(item)}
                                  disabled={downloadingId === item.id}
                                  aria-label={t(`下载 ${item.file_name}`, `Download ${item.file_name}`)}
                                  title={t("下载", "Download")}
                                  className="inline-flex h-7 w-7 items-center justify-center rounded-md text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary disabled:opacity-40"
                                >
                                  <Download className="h-3.5 w-3.5" aria-hidden="true" />
                                </button>
                                <button
                                  type="button"
                                  onClick={() => setDeleteTarget(item)}
                                  aria-label={t(`删除 ${item.file_name}`, `Delete ${item.file_name}`)}
                                  title={t("删除", "Delete")}
                                  className="inline-flex h-7 w-7 items-center justify-center rounded-md text-status-danger hover:bg-status-danger-bg"
                                >
                                  <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                                </button>
                              </div>
                            )}
                          </div>
                        </div>
                      );
                    })}
                  </div>

                  {hasMore && (
                    <div className="flex justify-center pt-2">
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={loadingMore}
                        onClick={() => fetchGroupPage(group, page + 1, true)}
                      >
                        <RefreshCw className={`h-3.5 w-3.5 ${loadingMore ? "animate-spin" : ""}`} aria-hidden="true" />
                        {loadingMore
                          ? t("加载中…", "Loading…")
                          : t(`加载更多（已显示 ${items.length}/${total}）`, `Load More (${items.length}/${total})`)}
                      </Button>
                    </div>
                  )}
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        title={t("删除图片", "Delete Image")}
        description={t(
          `确定删除「${deleteTarget?.file_name || ""}」吗？删除后无法恢复。`,
          `Delete "${deleteTarget?.file_name || ""}"? This cannot be undone.`
        )}
        confirmLabel={t("删除", "Delete")}
        variant="danger"
        loading={deleting}
        onConfirm={handleConfirmDelete}
        onCancel={() => setDeleteTarget(null)}
      />

      <ConfirmDialog
        open={Boolean(batchDeleteIds && batchDeleteIds.length > 0)}
        title={t("批量删除图片", "Batch Delete Images")}
        description={t(
          `确定删除已选中的 ${batchDeleteIds?.length ?? 0} 张图片吗？删除后无法恢复。`,
          `Delete all ${batchDeleteIds?.length ?? 0} selected images? This cannot be undone.`
        )}
        confirmLabel={t(`删除 ${batchDeleteIds?.length ?? 0} 张`, `Delete ${batchDeleteIds?.length ?? 0}`)}
        variant="danger"
        loading={batchDeleting}
        onConfirm={handleBatchDelete}
        onCancel={() => setBatchDeleteIds(null)}
      />

      <ConfirmDialog
        open={confirmDeleteGroup}
        title={t("删除整个主播分组", "Delete Streamer Album")}
        description={t(
          `确定删除「${displayName}」的全部 ${total || group.image_count} 张图片吗？删除后无法恢复。`,
          `Delete all ${total || group.image_count} images for "${displayName}"? This cannot be undone.`
        )}
        confirmLabel={t(`删除全部 (${total || group.image_count} 张)`, `Delete All (${total || group.image_count})`)}
        variant="danger"
        loading={deletingGroup}
        onConfirm={handleDeleteEntireGroup}
        onCancel={() => setConfirmDeleteGroup(false)}
      />
    </>
  );
}
