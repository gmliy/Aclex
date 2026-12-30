"use client";

import React, { useEffect, useRef, useState } from "react";
import {
  CheckCircle2,
  ChevronLeft,
  ChevronRight,
  Download,
  Loader2,
  Music,
  Play,
  Scissors,
  X,
} from "lucide-react";
import {
  apiFetch,
  clearAuthToken,
  getApiBase,
  getAuthToken,
  requestStreamToken,
  subscribeTaskEvents,
  triggerMediaDownload,
} from "@/lib/api";
import { formatBytes, formatDuration } from "@/lib/utils";
import { Button, Input } from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";

export interface MediaPreviewItem {
  id: string;
  title: string;
  fileName?: string;
  mediaType: string;
  fileSizeBytes?: number;
  durationSeconds?: number | null;
}

interface MediaPlayerModalProps {
  item: MediaPreviewItem | null;
  onClose: () => void;
  onPrev?: () => void;
  onNext?: () => void;
  hasPrev?: boolean;
  hasNext?: boolean;
  onMediaMutated?: () => void;
  onSelectMedia?: (item: MediaPreviewItem) => void;
}

interface TrimJobState {
  jobId: string;
  status: "queued" | "running" | "completed" | "failed";
  title?: string;
  newMediaId?: string;
  newFileName?: string;
  newMediaType?: string;
  durationSeconds?: number;
  fileSizeBytes?: number;
  errorMessage?: string;
}

interface TrimJobAPIResponse {
  job_id: string;
  source_media_id: string;
  status: string;
  start_sec: number;
  end_sec: number;
  title?: string;
  new_media_id?: string;
  new_file_name?: string;
  new_media_type?: string;
  duration_seconds?: number;
  file_size_bytes?: number;
  error_message?: string;
}

function formatClock(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return "00:00";
  const rounded = Math.round(seconds * 10) / 10;
  const total = Math.floor(rounded);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const frac = Math.round((rounded - total) * 10);
  const suffix = frac > 0 && frac < 10 ? `.${frac}` : "";
  if (h > 0) {
    return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}${suffix}`;
  }
  return `${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}${suffix}`;
}

function parseClock(raw: string): number | null {
  const s = raw.trim();
  if (!s) return null;
  if (/^\d+(\.\d+)?$/.test(s)) {
    const v = Number(s);
    return Number.isFinite(v) && v >= 0 ? v : null;
  }
  const parts = s.split(":");
  if (parts.length !== 2 && parts.length !== 3) return null;
  if (parts.length === 2) {
    if (!/^\d+$/.test(parts[0]) || !/^\d+(\.\d+)?$/.test(parts[1])) return null;
    const mins = Number(parts[0]);
    const secs = Number(parts[1]);
    if (!Number.isFinite(mins) || !Number.isFinite(secs) || secs >= 60) return null;
    return mins * 60 + secs;
  }
  if (!/^\d+$/.test(parts[0]) || !/^\d+$/.test(parts[1]) || !/^\d+(\.\d+)?$/.test(parts[2])) return null;
  const hrs = Number(parts[0]);
  const mins = Number(parts[1]);
  const secs = Number(parts[2]);
  if (!Number.isFinite(hrs) || !Number.isFinite(mins) || !Number.isFinite(secs) || mins >= 60 || secs >= 60) {
    return null;
  }
  return hrs * 3600 + mins * 60 + secs;
}

export function MediaPlayerModal({
  item,
  onClose,
  onPrev,
  onNext,
  hasPrev = false,
  hasNext = false,
  onMediaMutated,
  onSelectMedia,
}: MediaPlayerModalProps) {
  const { t } = useLocale();
  const [playbackError, setPlaybackError] = useState(false);
  const [streamUrl, setStreamUrl] = useState<string | null>(null);
  const [mediaLoading, setMediaLoading] = useState(false);
  const [downloading, setDownloading] = useState(false);
  const [subtitleText, setSubtitleText] = useState<string | null>(null);
  const [subtitleLoading, setSubtitleLoading] = useState(false);

  const [trimOpen, setTrimOpen] = useState(false);
  const [currentTime, setCurrentTime] = useState(0);
  const [videoDuration, setVideoDuration] = useState<number | null>(null);
  const [startInput, setStartInput] = useState("00:00");
  const [endInput, setEndInput] = useState("");
  const [trimTitle, setTrimTitle] = useState("");
  const [trimSubmitting, setTrimSubmitting] = useState(false);
  const [trimError, setTrimError] = useState<string | null>(null);
  const [trimJob, setTrimJob] = useState<TrimJobState | null>(null);

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const audioRef = useRef<HTMLAudioElement | null>(null);
  const mutatedForJobRef = useRef<string | null>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const onPrevRef = useRef(onPrev);
  onPrevRef.current = onPrev;
  const onNextRef = useRef(onNext);
  onNextRef.current = onNext;
  const hasPrevRef = useRef(hasPrev);
  hasPrevRef.current = hasPrev;
  const hasNextRef = useRef(hasNext);
  hasNextRef.current = hasNext;
  const onMediaMutatedRef = useRef(onMediaMutated);
  onMediaMutatedRef.current = onMediaMutated;

  const isOpen = Boolean(item);
  const itemId = item?.id;
  const itemKind = (item?.mediaType || "video").toLowerCase();
  const itemDuration = item?.durationSeconds ?? null;

  useEffect(() => {
    setPlaybackError(false);
    setStreamUrl(null);
    setMediaLoading(false);
    setDownloading(false);
    setSubtitleText(null);
    setSubtitleLoading(false);
    setTrimOpen(false);
    setCurrentTime(0);
    setVideoDuration(typeof itemDuration === "number" && itemDuration > 0 ? itemDuration : null);
    setStartInput("00:00");
    setEndInput("");
    setTrimTitle("");
    setTrimSubmitting(false);
    setTrimError(null);
    setTrimJob(null);
    mutatedForJobRef.current = null;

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
  }, [itemId, itemKind, itemDuration]);

  // Track background trim job status via both SSE and lightweight fallback polling.
  const activeTrimJobId =
    trimJob && (trimJob.status === "queued" || trimJob.status === "running") ? trimJob.jobId : null;

  useEffect(() => {
    if (!activeTrimJobId) return;
    let stopped = false;

    const applyUpdate = (next: Omit<Partial<TrimJobState>, "status"> & { status?: string }) => {
      if (stopped) return;
      const st = next.status;
      if (st !== "queued" && st !== "running" && st !== "completed" && st !== "failed") return;
      setTrimJob((prev) => {
        if (!prev || prev.jobId !== activeTrimJobId) return prev;
        return {
          ...prev,
          status: st,
          title: next.title ?? prev.title,
          newMediaId: next.newMediaId ?? prev.newMediaId,
          newFileName: next.newFileName ?? prev.newFileName,
          newMediaType: next.newMediaType ?? prev.newMediaType,
          durationSeconds: next.durationSeconds ?? prev.durationSeconds,
          fileSizeBytes: next.fileSizeBytes ?? prev.fileSizeBytes,
          errorMessage: next.errorMessage ?? prev.errorMessage,
        };
      });
      if (st === "completed" && mutatedForJobRef.current !== activeTrimJobId) {
        mutatedForJobRef.current = activeTrimJobId;
        onMediaMutatedRef.current?.();
      }
    };

    const unsub = subscribeTaskEvents((ev) => {
      if (ev.task_type !== "media_trim" || ev.task_id !== activeTrimJobId) return;
      const payload = (ev.payload && typeof ev.payload === "object" ? ev.payload : {}) as Record<string, unknown>;
      applyUpdate({
        status: typeof ev.status === "string" ? ev.status : undefined,
        title: typeof payload.title === "string" ? payload.title : undefined,
        newMediaId: typeof payload.new_media_id === "string" ? payload.new_media_id : undefined,
        newFileName: typeof payload.new_file_name === "string" ? payload.new_file_name : undefined,
        newMediaType: typeof payload.new_media_type === "string" ? payload.new_media_type : undefined,
        durationSeconds: typeof payload.duration_seconds === "number" ? payload.duration_seconds : undefined,
        fileSizeBytes: typeof payload.file_size_bytes === "number" ? payload.file_size_bytes : undefined,
        errorMessage: typeof ev.message === "string" && ev.message ? ev.message : undefined,
      });
    }, 0);

    const pollOnce = async () => {
      if (stopped) return;
      try {
        const res = await apiFetch<TrimJobAPIResponse>(
          `/api/v1/media/trim-jobs/${encodeURIComponent(activeTrimJobId)}/status`
        );
        if (stopped || !res.data) return;
        applyUpdate({
          status: res.data.status,
          title: res.data.title,
          newMediaId: res.data.new_media_id,
          newFileName: res.data.new_file_name,
          newMediaType: res.data.new_media_type,
          durationSeconds: res.data.duration_seconds,
          fileSizeBytes: res.data.file_size_bytes,
          errorMessage: res.data.error_message,
        });
      } catch {
        // Ignore transient polling errors; SSE or next poll will catch up.
      }
    };

    const timer = window.setInterval(() => {
      void pollOnce();
    }, 2000);
    void pollOnce();

    return () => {
      stopped = true;
      unsub();
      window.clearInterval(timer);
    };
  }, [activeTrimJobId]);

  useEffect(() => {
    if (!isOpen) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      const inInput = Boolean(
        target &&
          (target.tagName === "INPUT" ||
            target.tagName === "TEXTAREA" ||
            target.tagName === "SELECT" ||
            target.isContentEditable)
      );
      if (e.key === "Escape") {
        onCloseRef.current();
        return;
      }
      if (inInput) return;
      if (e.key === "[" && hasPrevRef.current && onPrevRef.current) {
        e.preventDefault();
        onPrevRef.current();
        return;
      }
      if (e.key === "]" && hasNextRef.current && onNextRef.current) {
        e.preventDefault();
        onNextRef.current();
        return;
      }
      const mediaEl = videoRef.current || audioRef.current;
      if (!mediaEl) return;
      if (e.key === " " || e.code === "Space") {
        if (target?.tagName === "BUTTON") return;
        e.preventDefault();
        if (mediaEl.paused) {
          void mediaEl.play().catch(() => {});
        } else {
          mediaEl.pause();
        }
      } else if (e.key === "ArrowLeft") {
        e.preventDefault();
        mediaEl.currentTime = Math.max(0, mediaEl.currentTime - 10);
      } else if (e.key === "ArrowRight") {
        e.preventDefault();
        const dur = Number.isFinite(mediaEl.duration) ? mediaEl.duration : mediaEl.currentTime + 10;
        mediaEl.currentTime = Math.min(dur, mediaEl.currentTime + 10);
      } else if (e.key.toLowerCase() === "m") {
        e.preventDefault();
        mediaEl.muted = !mediaEl.muted;
      } else if (e.key.toLowerCase() === "f" && videoRef.current) {
        e.preventDefault();
        if (document.fullscreenElement) {
          void document.exitFullscreen().catch(() => {});
        } else {
          void videoRef.current.requestFullscreen?.().catch(() => {});
        }
      }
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
  const isVideo = !isImage && !isAudio && !isSubtitle;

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

  const toggleTrimPanel = () => {
    setTrimOpen((prev) => {
      const next = !prev;
      if (next && !endInput) {
        const dur =
          videoRef.current && Number.isFinite(videoRef.current.duration) && videoRef.current.duration > 0
            ? videoRef.current.duration
            : videoDuration;
        const cur = videoRef.current ? Math.floor(videoRef.current.currentTime) : 0;
        const suggestedStart = Math.max(0, cur);
        const suggestedEnd =
          dur && dur > 0
            ? Math.min(Math.floor(dur * 10) / 10, suggestedStart + 30)
            : suggestedStart + 30;
        setStartInput(formatClock(suggestedStart));
        setEndInput(formatClock(suggestedEnd > suggestedStart ? suggestedEnd : dur || 30));
      }
      return next;
    });
  };

  const captureCurrentSec = (): number => {
    const raw = videoRef.current ? videoRef.current.currentTime : currentTime;
    const clamped = videoDuration && videoDuration > 0 ? Math.min(raw, videoDuration) : raw;
    return Math.max(0, Math.floor(clamped * 10) / 10);
  };

  const handleSetStart = () => {
    setTrimError(null);
    setStartInput(formatClock(captureCurrentSec()));
  };

  const handleSetEnd = () => {
    setTrimError(null);
    setEndInput(formatClock(captureCurrentSec()));
  };

  const nudgeTrimTime = (which: "start" | "end", delta: number) => {
    setTrimError(null);
    const curVal = parseClock(which === "start" ? startInput : endInput) ?? 0;
    let next = Math.max(0, Math.round((curVal + delta) * 10) / 10);
    if (videoDuration && videoDuration > 0) {
      next = Math.min(next, Math.floor(videoDuration * 10) / 10);
    }
    if (which === "start") {
      setStartInput(formatClock(next));
    } else {
      setEndInput(formatClock(next));
    }
  };

  const parsedStart = parseClock(startInput);
  const parsedEnd = parseClock(endInput);
  const rangeError = (() => {
    if (parsedStart === null || parsedEnd === null) {
      return t("请输入有效时间（如 00:10 或 01:05:30）", "Enter valid times (e.g. 00:10 or 01:05:30)");
    }
    if (parsedEnd <= parsedStart) {
      return t("结束时间必须大于起始时间", "End time must be greater than start time");
    }
    if (parsedEnd - parsedStart < 0.5) {
      return t("裁剪片段时长不能小于 0.5 秒", "Clip length must be at least 0.5s");
    }
    if (videoDuration && videoDuration > 0 && parsedEnd > videoDuration + 0.05) {
      return t(
        `结束时间不能超过视频总时长 (${formatClock(videoDuration)})`,
        `End time cannot exceed duration (${formatClock(videoDuration)})`
      );
    }
    return null;
  })();

  const trimBusy =
    trimSubmitting || trimJob?.status === "queued" || trimJob?.status === "running";

  const handleSubmitTrim = async (e: React.FormEvent) => {
    e.preventDefault();
    if (trimBusy) return;
    if (rangeError || parsedStart === null || parsedEnd === null) {
      setTrimError(rangeError || t("请输入有效的裁剪时间范围", "Invalid trim range"));
      return;
    }
    const clampedEnd =
      videoDuration && videoDuration > 0 ? Math.min(parsedEnd, videoDuration) : parsedEnd;
    setTrimSubmitting(true);
    setTrimError(null);
    setTrimJob(null);
    mutatedForJobRef.current = null;
    try {
      const res = await apiFetch<TrimJobAPIResponse>(
        `/api/v1/media/${encodeURIComponent(item.id)}/trim`,
        {
          method: "POST",
          body: JSON.stringify({
            start_sec: parsedStart,
            end_sec: clampedEnd,
            title: trimTitle.trim(),
          }),
        }
      );
      if (res.data?.job_id) {
        setTrimJob({
          jobId: res.data.job_id,
          status: "queued",
          title: res.data.title || trimTitle.trim() || undefined,
        });
      }
    } catch (err) {
      setTrimError(err instanceof Error ? err.message : t("提交裁剪任务失败", "Failed to submit trim job"));
    } finally {
      setTrimSubmitting(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 backdrop-blur-sm p-2.5 sm:p-6 animate-modal-enter"
      role="dialog"
      aria-modal="true"
      aria-labelledby="media-player-title"
      onClick={onClose}
    >
      <div
        className="w-full max-w-4xl rounded-xl border border-border-default bg-bg-elevated shadow-modal overflow-hidden flex flex-col max-h-[92vh]"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between gap-3 px-3.5 sm:px-4 py-2.5 sm:py-3 border-b border-border-subtle">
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

        <div className="p-3 sm:p-4 bg-bg-secondary flex-1 min-h-0 overflow-auto flex flex-col items-center justify-center">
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
                  ref={audioRef}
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
                ref={videoRef}
                key={item.id}
                src={streamUrl}
                controls
                autoPlay
                playsInline
                preload="metadata"
                onLoadedMetadata={(e) => {
                  const d = e.currentTarget.duration;
                  if (Number.isFinite(d) && d > 0) {
                    setVideoDuration(d);
                  }
                }}
                onDurationChange={(e) => {
                  const d = e.currentTarget.duration;
                  if (Number.isFinite(d) && d > 0) {
                    setVideoDuration(d);
                  }
                }}
                onTimeUpdate={(e) => {
                  setCurrentTime(e.currentTarget.currentTime);
                }}
                onError={() => setPlaybackError(true)}
                className={`w-full rounded-lg bg-black outline-none ${
                  trimOpen ? "max-h-[38vh] sm:max-h-[52vh]" : "max-h-[70vh]"
                }`}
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

        {isVideo && trimOpen && (
          <form
            onSubmit={handleSubmitTrim}
            className="border-t border-border-subtle bg-bg-elevated px-3 sm:px-4 py-2.5 sm:py-3 space-y-2.5 max-h-[44vh] overflow-y-auto"
          >
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <div className="flex items-center gap-1.5 font-medium text-fg-primary">
                <Scissors className="h-3.5 w-3.5 text-fg-secondary" aria-hidden="true" />
                <span>{t("无损裁剪入库（保留原文件）", "Lossless Trim (keeps original)")}</span>
              </div>
              <div className="flex items-center gap-2 font-mono text-[11px] text-fg-muted tabular-nums">
                <span>
                  {t("当前", "Now")} {formatClock(currentTime)}
                  {videoDuration ? ` / ${formatClock(videoDuration)}` : ""}
                </span>
                {parsedStart !== null && parsedEnd !== null && parsedEnd > parsedStart && (
                  <span className="rounded bg-bg-subtle px-1.5 py-0.5 text-fg-primary">
                    {t("选区", "Clip")} {formatDuration(parsedEnd - parsedStart)}
                  </span>
                )}
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={handleSetStart}
                  disabled={trimBusy}
                  className="shrink-0 rounded-md border border-border-default bg-bg-secondary px-2 py-1.5 text-xs font-medium text-fg-primary hover:bg-bg-subtle disabled:opacity-50 whitespace-nowrap"
                >
                  {t("设为起点", "Set Start")}
                </button>
                <button
                  type="button"
                  onClick={() => nudgeTrimTime("start", -1)}
                  disabled={trimBusy}
                  aria-label={t("起点减1秒", "Start minus 1s")}
                  className="shrink-0 rounded-md border border-border-default bg-bg-elevated px-2 py-1.5 text-xs font-mono text-fg-secondary hover:bg-bg-subtle disabled:opacity-50"
                >
                  -1s
                </button>
                <Input
                  value={startInput}
                  onChange={(e) => {
                    setTrimError(null);
                    setStartInput(e.target.value);
                  }}
                  disabled={trimBusy}
                  aria-label={t("起始时间", "Start time")}
                  placeholder="00:00"
                  className="h-8 sm:h-8 min-w-0 flex-1 font-mono text-xs text-center px-2"
                />
                <button
                  type="button"
                  onClick={() => nudgeTrimTime("start", 1)}
                  disabled={trimBusy}
                  aria-label={t("起点加1秒", "Start plus 1s")}
                  className="shrink-0 rounded-md border border-border-default bg-bg-elevated px-2 py-1.5 text-xs font-mono text-fg-secondary hover:bg-bg-subtle disabled:opacity-50"
                >
                  +1s
                </button>
              </div>

              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={handleSetEnd}
                  disabled={trimBusy}
                  className="shrink-0 rounded-md border border-border-default bg-bg-secondary px-2 py-1.5 text-xs font-medium text-fg-primary hover:bg-bg-subtle disabled:opacity-50 whitespace-nowrap"
                >
                  {t("设为终点", "Set End")}
                </button>
                <button
                  type="button"
                  onClick={() => nudgeTrimTime("end", -1)}
                  disabled={trimBusy}
                  aria-label={t("终点减1秒", "End minus 1s")}
                  className="shrink-0 rounded-md border border-border-default bg-bg-elevated px-2 py-1.5 text-xs font-mono text-fg-secondary hover:bg-bg-subtle disabled:opacity-50"
                >
                  -1s
                </button>
                <Input
                  value={endInput}
                  onChange={(e) => {
                    setTrimError(null);
                    setEndInput(e.target.value);
                  }}
                  disabled={trimBusy}
                  aria-label={t("结束时间", "End time")}
                  placeholder="00:30"
                  className="h-8 sm:h-8 min-w-0 flex-1 font-mono text-xs text-center px-2"
                />
                <button
                  type="button"
                  onClick={() => nudgeTrimTime("end", 1)}
                  disabled={trimBusy}
                  aria-label={t("终点加1秒", "End plus 1s")}
                  className="shrink-0 rounded-md border border-border-default bg-bg-elevated px-2 py-1.5 text-xs font-mono text-fg-secondary hover:bg-bg-subtle disabled:opacity-50"
                >
                  +1s
                </button>
              </div>
            </div>

            <div className="flex flex-col sm:flex-row items-stretch sm:items-center gap-2">
              <Input
                value={trimTitle}
                onChange={(e) => setTrimTitle(e.target.value)}
                disabled={trimBusy}
                maxLength={200}
                placeholder={t("片段标题（可选，留空自动命名）", "Clip title (optional)")}
                className="h-8 sm:h-8 flex-1 text-xs"
              />
              <Button
                type="submit"
                variant="primary"
                size="sm"
                disabled={trimBusy || Boolean(rangeError)}
                className="shrink-0 whitespace-nowrap"
              >
                {trimBusy ? (
                  <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <Scissors className="h-3.5 w-3.5" aria-hidden="true" />
                )}
                {trimSubmitting
                  ? t("提交中…", "Submitting…")
                  : trimJob?.status === "queued" || trimJob?.status === "running"
                  ? t("后台裁剪中…", "Trimming…")
                  : t("提交裁剪", "Trim & Save")}
              </Button>
            </div>

            {(trimError || (rangeError && (startInput !== "00:00" || endInput !== ""))) && (
              <div className="rounded-md border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-xs text-status-danger">
                {trimError || rangeError}
              </div>
            )}

            {trimJob && (trimJob.status === "queued" || trimJob.status === "running") && (
              <div className="flex items-center gap-2 rounded-md border border-border-default bg-bg-secondary px-2.5 py-1.5 text-xs text-fg-secondary">
                <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0 text-fg-primary" aria-hidden="true" />
                <span>
                  {trimJob.status === "queued"
                    ? t("任务已入队，等待后台无损裁剪…", "Queued for lossless trimming…")
                    : t("正在执行 FFmpeg 无损流拷贝并提取封面入库…", "Running lossless FFmpeg copy and ingesting…")}
                </span>
              </div>
            )}

            {trimJob && trimJob.status === "completed" && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1.5 text-xs text-emerald-600 dark:text-emerald-400">
                <div className="flex items-center gap-1.5 min-w-0">
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                  <span className="truncate">
                    {t("无损裁剪完成，已自动入库！", "Trim completed and saved to Media Library!")}
                    {trimJob.fileSizeBytes ? ` (${formatBytes(trimJob.fileSizeBytes)})` : ""}
                  </span>
                </div>
                {trimJob.newMediaId && onSelectMedia && (
                  <button
                    type="button"
                    onClick={() =>
                      onSelectMedia({
                        id: trimJob.newMediaId!,
                        title: trimJob.title || item.title,
                        fileName: trimJob.newFileName,
                        mediaType: trimJob.newMediaType || item.mediaType,
                        fileSizeBytes: trimJob.fileSizeBytes,
                        durationSeconds: trimJob.durationSeconds,
                      })
                    }
                    className="inline-flex items-center gap-1 rounded border border-emerald-500/40 bg-bg-elevated px-2 py-0.5 text-xs font-medium text-emerald-600 dark:text-emerald-400 hover:bg-bg-subtle shrink-0"
                  >
                    <Play className="h-3 w-3" aria-hidden="true" />
                    {t("播放新片段", "Play Clip")}
                  </button>
                )}
              </div>
            )}

            {trimJob && trimJob.status === "failed" && (
              <div className="rounded-md border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-xs text-status-danger">
                {trimJob.errorMessage || t("后台裁剪失败，请稍后重试", "Trim failed. Please try again.")}
              </div>
            )}
          </form>
        )}

        <div className="flex flex-wrap items-center justify-between gap-1.5 sm:gap-2 px-3 sm:px-4 py-2.5 sm:py-3 border-t border-border-subtle bg-bg-elevated pb-safe">
          <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
            {(onPrev || onNext) && (
              <>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={onPrev}
                  disabled={!hasPrev}
                  title={t("上一条 ([)", "Previous ([)")}
                  aria-label={t("上一条", "Previous")}
                  className="px-2 sm:px-2.5 shrink-0"
                >
                  <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" />
                  <span className="hidden sm:inline">{t("上一条", "Prev")}</span>
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={onNext}
                  disabled={!hasNext}
                  title={t("下一条 (])", "Next (])")}
                  aria-label={t("下一条", "Next")}
                  className="px-2 sm:px-2.5 shrink-0"
                >
                  <span className="hidden sm:inline">{t("下一条", "Next")}</span>
                  <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
                </Button>
              </>
            )}
          </div>
          <div className="flex items-center gap-1.5 sm:gap-2 shrink-0 ml-auto">
            {isVideo && (
              <Button
                variant={trimOpen ? "secondary" : "outline"}
                size="sm"
                onClick={toggleTrimPanel}
                aria-expanded={trimOpen}
                className="px-2 sm:px-2.5 whitespace-nowrap shrink-0"
              >
                <Scissors className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{t("剪辑", "Trim")}</span>
              </Button>
            )}
            <Button
              variant="outline"
              size="sm"
              onClick={handleDownload}
              disabled={downloading}
              className="px-2 sm:px-2.5 whitespace-nowrap shrink-0"
            >
              <Download className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{downloading ? t("准备中…", "Preparing…") : t("下载原文件", "Download")}</span>
            </Button>
            <Button
              variant="primary"
              size="sm"
              onClick={onClose}
              className="px-2.5 sm:px-3 whitespace-nowrap shrink-0"
            >
              {t("关闭", "Close")}
            </Button>
          </div>
        </div>
      </div>
    </div>
  );
}
