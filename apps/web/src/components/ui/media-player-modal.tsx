"use client";

import React, { useEffect, useRef, useState } from "react";
import { Download, Music, X } from "lucide-react";
import { clearAuthToken, getApiBase, getAuthToken, requestStreamToken, triggerMediaDownload } from "@/lib/api";
import { formatBytes } from "@/lib/utils";
import { Button } from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";

export interface MediaPreviewItem {
  id: string;
  title: string;
  fileName?: string;
  mediaType: string;
  fileSizeBytes?: number;
}

interface MediaPlayerModalProps {
  item: MediaPreviewItem | null;
  onClose: () => void;
}

export function MediaPlayerModal({ item, onClose }: MediaPlayerModalProps) {
  const { t } = useLocale();
  const [playbackError, setPlaybackError] = useState(false);
  const [streamUrl, setStreamUrl] = useState<string | null>(null);
  const [mediaLoading, setMediaLoading] = useState(false);
  const [downloading, setDownloading] = useState(false);
  const [subtitleText, setSubtitleText] = useState<string | null>(null);
  const [subtitleLoading, setSubtitleLoading] = useState(false);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  const isOpen = Boolean(item);
  const itemId = item?.id;
  const itemKind = (item?.mediaType || "video").toLowerCase();

  useEffect(() => {
    setPlaybackError(false);
    setStreamUrl(null);
    setMediaLoading(false);
    setDownloading(false);
    setSubtitleText(null);
    setSubtitleLoading(false);

    if (!itemId) return;

    if (itemKind === "subtitle") {
      const controller = new AbortController();
      setSubtitleLoading(true);
      const token = getAuthToken();
      const headers = new Headers();
      if (token) {
        headers.set("Authorization", `Bearer ${token}`);
      }

      fetch(`${getApiBase()}/api/v1/media/${encodeURIComponent(itemId)}/stream`, {
        headers,
        cache: "no-store",
        signal: controller.signal,
      })
        .then(async (res) => {
          if (res.status === 401 && typeof window !== "undefined") {
            clearAuthToken();
            if (window.location.pathname !== "/login") {
              window.location.href = "/login";
            }
            return null;
          }
          if (!res.ok) {
            throw new Error(`Failed to load subtitle (${res.status})`);
          }
          const text = await res.text();
          const maxPreviewChars = 512 * 1024;
          return text.length > maxPreviewChars
            ? `${text.slice(0, maxPreviewChars)}\n\n... (preview truncated; download full file)`
            : text;
        })
        .then((text) => {
          if (text !== null && !controller.signal.aborted) {
            setSubtitleText(text);
          }
        })
        .catch((err) => {
          if (err instanceof Error && err.name === "AbortError") return;
          if (!controller.signal.aborted) {
            setPlaybackError(true);
          }
        })
        .finally(() => {
          if (!controller.signal.aborted) {
            setSubtitleLoading(false);
          }
        });

      return () => {
        controller.abort();
      };
    }

    let cancelled = false;
    setMediaLoading(true);
    requestStreamToken("media", itemId)
      .then((ticket) => {
        if (!cancelled) {
          setStreamUrl(
            `${getApiBase()}/api/v1/media/${encodeURIComponent(itemId)}/stream?token=${encodeURIComponent(ticket)}`
          );
        }
      })
      .catch(() => {
        if (!cancelled) {
          setPlaybackError(true);
        }
      })
      .finally(() => {
        if (!cancelled) {
          setMediaLoading(false);
        }
      });

    return () => {
      cancelled = true;
    };
  }, [itemId, itemKind]);

  useEffect(() => {
    if (!isOpen) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") onCloseRef.current();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [isOpen]);

  if (!item) return null;

  const kind = itemKind;
  const isImage = kind === "image" || kind === "cover";
  const isAudio = kind === "audio";
  const isSubtitle = kind === "subtitle";

  const handleDownload = async () => {
    if (downloading) return;
    setDownloading(true);
    try {
      await triggerMediaDownload(item.id, item.fileName || item.title);
    } catch {
      setPlaybackError(true);
    } finally {
      setDownloading(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 backdrop-blur-sm p-3 sm:p-6 animate-modal-enter"
      role="dialog"
      aria-modal="true"
      aria-labelledby="media-player-title"
      onClick={onClose}
    >
      <div
        className="w-full max-w-4xl rounded-xl border border-border-default bg-bg-elevated shadow-modal overflow-hidden flex flex-col max-h-[92vh]"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between gap-3 px-4 py-3 border-b border-border-subtle">
          <div className="min-w-0 flex-1">
            <h3 id="media-player-title" className="text-sm font-semibold text-fg-primary truncate">
              {item.title}
            </h3>
            {(item.fileName || item.fileSizeBytes !== undefined) && (
              <p className="text-xs text-fg-muted font-mono truncate mt-0.5">
                {[item.fileName, item.fileSizeBytes ? formatBytes(item.fileSizeBytes) : null]
                  .filter(Boolean)
                  .join(" · ")}
              </p>
            )}
          </div>
          <Button
            variant="ghost"
            size="sm"
            onClick={onClose}
            aria-label={t("关闭播放器", "Close player")}
            className="shrink-0"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </Button>
        </div>

        <div className="p-4 bg-bg-secondary flex-1 overflow-auto flex flex-col items-center justify-center">
          {isSubtitle ? (
            subtitleLoading ? (
              <div className="py-12 text-xs text-fg-muted">
                {t("正在加载字幕内容…", "Loading subtitle…")}
              </div>
            ) : subtitleText !== null ? (
              <pre className="w-full max-h-[70vh] overflow-auto rounded-lg border border-border-default bg-bg-elevated p-4 text-xs font-mono text-fg-primary whitespace-pre-wrap break-words leading-relaxed">
                {subtitleText}
              </pre>
            ) : null
          ) : mediaLoading ? (
            <div className="py-12 text-xs text-fg-muted">
              {t("正在加载媒体…", "Loading media…")}
            </div>
          ) : streamUrl ? (
            isImage ? (
              // eslint-disable-next-line @next/next/no-img-element
              <img
                src={streamUrl}
                alt={item.title}
                onError={() => setPlaybackError(true)}
                className="max-h-[70vh] w-auto max-w-full rounded-lg object-contain border border-border-subtle bg-bg-primary"
              />
            ) : isAudio ? (
              <div className="w-full max-w-lg rounded-xl border border-border-default bg-bg-elevated p-6 flex flex-col items-center gap-4">
                <div className="h-12 w-12 rounded-full bg-bg-subtle text-fg-primary flex items-center justify-center">
                  <Music className="h-5 w-5" aria-hidden="true" />
                </div>
                <audio
                  key={item.id}
                  src={streamUrl}
                  controls
                  autoPlay
                  preload="metadata"
                  onError={() => setPlaybackError(true)}
                  className="w-full"
                />
              </div>
            ) : (
              <video
                key={item.id}
                src={streamUrl}
                controls
                autoPlay
                playsInline
                preload="metadata"
                onError={() => setPlaybackError(true)}
                className="w-full max-h-[70vh] rounded-lg bg-black outline-none"
              />
            )
          ) : null}

          {playbackError && (
            <div className="mt-3 w-full rounded-lg border border-status-warning-border bg-status-warning-bg px-3.5 py-2.5 text-xs text-status-warning text-center">
              {t(
                "当前浏览器不支持直接解码此文件格式，请下载到本地播放器打开。",
                "This file format cannot be played in the browser. Download it to play locally."
              )}
            </div>
          )}
        </div>

        <div className="flex items-center justify-end gap-2 px-4 py-3 border-t border-border-subtle bg-bg-elevated pb-safe">
          <Button variant="outline" size="sm" onClick={handleDownload} disabled={downloading}>
            <Download className="h-3.5 w-3.5" aria-hidden="true" />
            {downloading ? t("准备下载…", "Preparing…") : t("下载原文件", "Download")}
          </Button>
          <Button variant="primary" size="sm" onClick={onClose}>
            {t("关闭", "Close")}
          </Button>
        </div>
      </div>
    </div>
  );
}
