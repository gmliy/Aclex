"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Clock, Download, HardDrive, Play, RefreshCw, RotateCcw, Search, Square, Trash2, Video } from "lucide-react";
import { apiFetch, subscribeTaskEvents, triggerMediaDownload } from "@/lib/api";
import { formatBytes, formatDateTime, formatDuration } from "@/lib/utils";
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
  StatusBadge,
  TableSkeleton,
} from "@/components/ui/primitives";
import { platformLabel, translateTriggerMode, useLocale } from "@/components/ui/locale-provider";
import { MediaPlayerModal, MediaPreviewItem } from "@/components/ui/media-player-modal";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { AuthorLink } from "@/components/ui/author-link";

interface RecordingSession {
  id: string;
  live_room_id: string;
  platform_code: string;
  room_id?: string;
  room_url?: string;
  streamer_name?: string;
  avatar_url?: string;
  trigger_mode: string;
  status: string;
  stream_title?: string;
  output_format: string;
  duration_seconds: number;
  file_size_bytes: number;
  reconnect_count: number;
  final_media_file_id?: string;
  error_message?: string;
  started_at?: string;
  created_at: string;
}

type RecFilter = "all" | "completed" | "failed" | "other";

export default function LiveRecordingsPage() {
  const { locale, t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("live_recordings", "list");
  const [sessions, setSessions] = useState<RecordingSession[]>([]);
  const [loading, setLoading] = useState(true);
  const [page, setPage] = useState(1);
  const [totalPages, setTotalPages] = useState(1);
  const [total, setTotal] = useState(0);
  const [filter, setFilter] = useState<RecFilter>("all");
  const [searchText, setSearchText] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);
  const [downloadingId, setDownloadingId] = useState<string | null>(null);
  const [stoppingId, setStoppingId] = useState<string | null>(null);
  const [retryingMergeId, setRetryingMergeId] = useState<string | null>(null);
  const [previewItem, setPreviewItem] = useState<MediaPreviewItem | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);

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
    try {
      const res = await apiFetch<RecordingSession[]>(
        `/api/v1/recordings?status=completed,failed,cancelled,interrupted&page=${page}`,
        { signal: controller.signal }
      );
      if (controller.signal.aborted) return;
      const finishedOnly = res.data || [];
      setSessions(finishedOnly);
      setTotalPages(res.meta?.total_pages || 1);
      setTotal(res.meta?.total ?? finishedOnly.length);
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载录制记录失败", "Failed to load recording sessions"));
      }
    } finally {
      if (abortRef.current === controller) {
        inFlightRef.current = false;
      }
      if (!controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, [page]);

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
      if (ev.task_type === "recording" || ev.task_type === "media") loadRef.current(true);
    });
  }, []);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") loadRef.current(true);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);

  const stopSession = async (id: string) => {
    if (stoppingId === id) return;
    setStoppingId(id);
    try {
      await apiFetch(`/api/v1/recordings/${id}/stop`, { method: "POST" });
      toast.success(t("已发送停止录制请求。", "Stop recording requested."));
      void load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("停止录制失败", "Failed to stop recording"));
    } finally {
      setStoppingId(null);
    }
  };

  const retryMergeSession = async (id: string) => {
    if (retryingMergeId) return;
    setRetryingMergeId(id);
    try {
      const res = await apiFetch<{ message?: string }>(`/api/v1/recordings/${id}/retry-merge`, { method: "POST" });
      toast.success(res.data?.message || t("已重新提交录播分片合并。", "Re-queued recording merge."));
      void load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("重新合并失败", "Failed to retry merge"));
    } finally {
      setRetryingMergeId(null);
    }
  };

  const handleDownload = async (session: RecordingSession) => {
    if (!session.final_media_file_id) return;
    setDownloadingId(session.final_media_file_id);
    try {
      await triggerMediaDownload(
        session.final_media_file_id,
        session.stream_title || session.streamer_name || session.id
      );
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("获取下载链接失败", "Failed to start download"));
    } finally {
      setDownloadingId(null);
    }
  };

  const deleteRecordDirect = async (target: RecordingSession) => {
    if (deletingId) return;
    setDeletingId(target.id);
    try {
      const deletedMediaId = target.final_media_file_id;
      await apiFetch(`/api/v1/recordings/${target.id}`, { method: "DELETE" });
      setSessions((prev) => prev.filter((item) => item.id !== target.id));
      setTotal((n) => Math.max(0, n - 1));
      toast.success(t("录制记录已删除，媒体库文件不受影响。", "Record deleted; media file kept."));
      if (deletedMediaId && previewItem?.id === deletedMediaId) {
        setPreviewItem(null);
      }
      if (sessions.length <= 1 && page > 1) {
        setPage(page - 1);
      } else {
        void load(true);
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("删除录制记录失败", "Failed to delete recording record"));
    } finally {
      setDeletingId(null);
    }
  };

  const handleClear = async () => {
    if (clearing) return;
    setClearing(true);
    try {
      const res = await apiFetch<{ deleted: number }>("/api/v1/recordings", { method: "DELETE" });
      setConfirmClear(false);
      setSessions([]);
      setTotal(0);
      toast.success(
        t(
          `已清空 ${res.data?.deleted ?? 0} 条录制记录（视频文件仍保留在媒体库）。`,
          `Cleared ${res.data?.deleted ?? 0} recording records (videos remain in Media Library).`
        )
      );
      if (page !== 1) {
        setPage(1);
      } else {
        void load(true);
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("清空录制记录失败", "Failed to clear recording history"));
    } finally {
      setClearing(false);
    }
  };

  const isActive = (status: string) => ["pending", "queued", "running", "retrying"].includes(status);

  const counts = useMemo(() => {
    let completed = 0;
    let failed = 0;
    let other = 0;
    let totalBytes = 0;
    let totalDuration = 0;
    for (const s of sessions) {
      if (s.status === "completed") completed++;
      else if (s.status === "failed") failed++;
      else other++;
      totalBytes += s.file_size_bytes || 0;
      totalDuration += s.duration_seconds || 0;
    }
    return { all: sessions.length, completed, failed, other, totalBytes, totalDuration };
  }, [sessions]);

  const filteredSessions = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return sessions.filter((s) => {
      if (filter === "completed" && s.status !== "completed") return false;
      if (filter === "failed" && s.status !== "failed") return false;
      if (filter === "other" && (s.status === "completed" || s.status === "failed")) return false;
      if (!q) return true;
      return [s.streamer_name, s.stream_title, s.platform_code, s.id]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q));
    });
  }, [sessions, filter, searchText]);

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("录制记录", "Live Recordings")}
        description={t(
          "查看历史录制会话，支持在线回放与下载。删除记录不会删除媒体库中的视频文件。",
          "Browse finished recordings with playback and download. Deleting a record keeps the video file."
        )}
        actions={
          <>
            <ViewModeToggle value={viewMode} onChange={setViewMode} />
            <Button
              variant="outline"
              size="sm"
              onClick={() => setConfirmClear(true)}
              disabled={loading || clearing || sessions.length === 0}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              {t("清空记录", "Clear")}
            </Button>
            <Button variant="outline" size="sm" onClick={() => load()} disabled={loading}>
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
              {t("刷新", "Refresh")}
            </Button>
          </>
        }
      />

      {error && <Alert variant="error">{error}</Alert>}

      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <SegmentedTabs
          value={filter}
          onChange={setFilter}
          items={[
            { id: "all", label: t("本页全部", "All"), count: counts.all },
            { id: "completed", label: t("已完成", "Completed"), count: counts.completed },
            { id: "failed", label: t("失败", "Failed"), count: counts.failed },
            { id: "other", label: t("已取消/中断", "Other"), count: counts.other },
          ]}
        />
        <div className="relative sm:w-64">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
          <Input
            aria-label={t("搜索录制记录", "Search recordings")}
            className="pl-9"
            placeholder={t("搜索主播、标题或平台…", "Search streamer, title, platform…")}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
          />
        </div>
      </div>

      <Card className="overflow-hidden">
        <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
          <CardTitle>{t(`录制记录（共 ${total} 条）`, `Recordings (${total})`)}</CardTitle>
          {sessions.length > 0 && (
            <span className="text-xs text-fg-muted tabular-nums">
              {t(
                `本页累计 ${formatDuration(counts.totalDuration)} · ${formatBytes(counts.totalBytes)}`,
                `Page total: ${formatDuration(counts.totalDuration)} · ${formatBytes(counts.totalBytes)}`
              )}
            </span>
          )}
        </CardHeader>
        <CardContent className="p-0">
          {loading && sessions.length === 0 ? (
            <TableSkeleton rows={4} cols={7} />
          ) : filteredSessions.length === 0 ? (
            <EmptyState
              icon={Video}
              title={sessions.length === 0 ? t("暂无录制记录", "No recordings yet") : t("没有符合条件的录制记录", "No matching recordings")}
              description={t("直播录制结束后会自动整理并显示在这里。", "Completed recording sessions will appear here.")}
            />
          ) : viewMode === "grid" ? (
            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4 p-4">
              {filteredSessions.map((s) => (
                <Card key={s.id} className="flex flex-col justify-between hover:border-fg-muted/50">
                  <CardHeader className="flex-row items-start justify-between gap-2 space-y-0 py-3">
                    <div className="min-w-0 flex-1">
                      <AuthorLink
                        name={s.streamer_name || platformLabel(s.platform_code)}
                        platformCode={s.platform_code}
                        authorUrl={s.room_url}
                        authorId={s.room_id}
                        avatarProxyPath={s.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(s.live_room_id)}/avatar` : undefined}
                        subtitle={`${platformLabel(s.platform_code)} · ${translateTriggerMode(s.trigger_mode, locale)}`}
                        variant="header"
                      />
                    </div>
                    <StatusBadge status={s.status} />
                  </CardHeader>
                  <CardContent className="flex-1 flex flex-col justify-between space-y-3 pt-3.5">
                    <div className="space-y-2">
                      <div className="text-sm text-fg-primary line-clamp-2 break-words" title={s.stream_title || s.id}>
                        {s.stream_title || s.id}
                      </div>
                      {s.error_message && (
                        <div className="rounded-lg border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-xs text-status-danger break-words">
                          {s.error_message}
                        </div>
                      )}
                      <div className="flex flex-wrap items-center gap-1.5 text-xs text-fg-secondary tabular-nums">
                        <span className="inline-flex items-center gap-1 rounded-md bg-bg-secondary px-2 py-0.5">
                          <Clock className="h-3 w-3 text-fg-muted" aria-hidden="true" />
                          {formatDuration(s.duration_seconds)}
                        </span>
                        <span className="inline-flex items-center gap-1 rounded-md bg-bg-secondary px-2 py-0.5">
                          <HardDrive className="h-3 w-3 text-fg-muted" aria-hidden="true" />
                          {formatBytes(s.file_size_bytes)}
                        </span>
                        {s.reconnect_count > 0 && (
                          <span className="inline-flex items-center gap-1 rounded-md bg-bg-secondary px-2 py-0.5">
                            <RotateCcw className="h-3 w-3 text-fg-muted" aria-hidden="true" />
                            {t(`重连 ${s.reconnect_count}`, `${s.reconnect_count} rec.`)}
                          </span>
                        )}
                      </div>
                    </div>
                    <div className="space-y-2.5 pt-2 border-t border-border-subtle">
                      <div className="text-[11px] text-fg-muted tabular-nums">
                        {formatDateTime(s.started_at || s.created_at)}
                      </div>
                      <div className="flex items-center gap-1.5">
                        {isActive(s.status) ? (
                          <Button variant="danger" size="sm" className="w-full" disabled={stoppingId === s.id} onClick={() => stopSession(s.id)}>
                            <Square className="h-3.5 w-3.5" aria-hidden="true" />
                            {stoppingId === s.id ? t("停止中…", "Stopping…") : t("停止录制", "Stop Recording")}
                          </Button>
                        ) : (
                          <>
                            {s.final_media_file_id && (
                              <>
                                <Button
                                  variant="primary"
                                  size="sm"
                                  className="flex-1"
                                  onClick={() =>
                                    setPreviewItem({
                                      id: s.final_media_file_id!,
                                      title: s.stream_title || s.streamer_name || s.id,
                                      mediaType: "recording",
                                      fileSizeBytes: s.file_size_bytes,
                                      durationSeconds: s.duration_seconds,
                                    })
                                  }
                                >
                                  <Play className="h-3.5 w-3.5" aria-hidden="true" /> {t("播放", "Play")}
                                </Button>
                                <Button
                                  variant="outline"
                                  size="sm"
                                  onClick={() => handleDownload(s)}
                                  disabled={downloadingId === s.final_media_file_id}
                                  title={t("下载", "Download")}
                                  aria-label={t("下载", "Download")}
                                >
                                  <Download className="h-3.5 w-3.5" aria-hidden="true" />
                                </Button>
                              </>
                            )}
                            {(s.status === "failed" || s.status === "interrupted") && !s.final_media_file_id && (
                              <Button
                                variant="outline"
                                size="sm"
                                className="flex-1"
                                disabled={retryingMergeId === s.id}
                                onClick={() => retryMergeSession(s.id)}
                                title={t("使用保留的 .ts 临时分片重新合并", "Retry merging preserved .ts segments")}
                              >
                                <RotateCcw className={`h-3.5 w-3.5 ${retryingMergeId === s.id ? "animate-spin" : ""}`} aria-hidden="true" />
                                {retryingMergeId === s.id ? t("提交中…", "Retrying…") : t("重新合并", "Retry Merge")}
                              </Button>
                            )}
                            <Button
                              variant="danger"
                              size="sm"
                              className={s.final_media_file_id || ((s.status === "failed" || s.status === "interrupted") && !s.final_media_file_id) ? "" : "flex-1"}
                              disabled={deletingId === s.id}
                              onClick={() => deleteRecordDirect(s)}
                              title={t("仅删除记录（保留视频文件）", "Delete record only")}
                            >
                              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                              {!s.final_media_file_id && s.status !== "failed" && s.status !== "interrupted" && (deletingId === s.id ? t("删除中…", "Deleting…") : t("删除记录", "Delete"))}
                            </Button>
                          </>
                        )}
                      </div>
                    </div>
                  </CardContent>
                </Card>
              ))}
            </div>
          ) : (
            <>
              <div className="md:hidden divide-y divide-border-subtle">
                {filteredSessions.map((s) => (
                  <div key={s.id} className="p-4 space-y-2.5">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0 flex-1">
                        <AuthorLink
                          name={s.streamer_name || platformLabel(s.platform_code)}
                          platformCode={s.platform_code}
                          authorUrl={s.room_url}
                          authorId={s.room_id}
                          avatarProxyPath={s.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(s.live_room_id)}/avatar` : undefined}
                          subtitle={s.stream_title || s.id}
                          variant="header"
                          size="sm"
                        />
                      </div>
                      <StatusBadge status={s.status} />
                    </div>
                    {s.error_message && <div className="text-xs text-status-danger break-words">{s.error_message}</div>}
                    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-fg-muted tabular-nums">
                      <span className="font-mono">
                        {translateTriggerMode(s.trigger_mode, locale)} · {formatDuration(s.duration_seconds)} · {formatBytes(s.file_size_bytes)}
                      </span>
                      <span>
                        {t("重连 ", "Rec. ")}
                        {s.reconnect_count}
                      </span>
                    </div>
                    <div className="text-[11px] text-fg-muted tabular-nums">{formatDateTime(s.started_at || s.created_at)}</div>
                    <div className="flex flex-wrap gap-2 pt-1">
                      {isActive(s.status) ? (
                        <Button variant="danger" size="sm" className="w-full" disabled={stoppingId === s.id} onClick={() => stopSession(s.id)}>
                          <Square className="h-3.5 w-3.5" aria-hidden="true" />
                          {stoppingId === s.id ? t("停止中…", "Stopping…") : t("停止录制", "Stop")}
                        </Button>
                      ) : (
                        <>
                          {s.final_media_file_id && (
                            <>
                              <Button
                                variant="primary"
                                size="sm"
                                className="flex-1"
                                onClick={() =>
                                  setPreviewItem({
                                    id: s.final_media_file_id!,
                                    title: s.stream_title || s.streamer_name || s.id,
                                    mediaType: "recording",
                                    fileSizeBytes: s.file_size_bytes,
                                    durationSeconds: s.duration_seconds,
                                  })
                                }
                              >
                                <Play className="h-3.5 w-3.5" aria-hidden="true" /> {t("播放", "Play")}
                              </Button>
                              <Button
                                variant="outline"
                                size="sm"
                                className="flex-1"
                                onClick={() => handleDownload(s)}
                                disabled={downloadingId === s.final_media_file_id}
                              >
                                <Download className="h-3.5 w-3.5" aria-hidden="true" /> {t("下载", "Download")}
                              </Button>
                            </>
                          )}
                          {(s.status === "failed" || s.status === "interrupted") && !s.final_media_file_id && (
                            <Button
                              variant="outline"
                              size="sm"
                              className="flex-1"
                              disabled={retryingMergeId === s.id}
                              onClick={() => retryMergeSession(s.id)}
                            >
                              <RotateCcw className={`h-3.5 w-3.5 ${retryingMergeId === s.id ? "animate-spin" : ""}`} aria-hidden="true" />
                              {retryingMergeId === s.id ? t("提交中…", "Retrying…") : t("重新合并", "Retry Merge")}
                            </Button>
                          )}
                          <Button
                            variant="danger"
                            size="sm"
                            className="flex-1"
                            disabled={deletingId === s.id}
                            onClick={() => deleteRecordDirect(s)}
                          >
                            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                            {deletingId === s.id ? t("删除中…", "Deleting…") : t("删除记录", "Delete")}
                          </Button>
                        </>
                      )}
                    </div>
                  </div>
                ))}
              </div>
              <div className="hidden md:block overflow-x-auto">
                <table className="w-full text-sm">
                  <thead>
                    <tr className="border-b border-border-subtle bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                      <th className="py-2.5 px-4 font-medium">{t("主播 / 标题", "Streamer / Title")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("触发方式", "Trigger")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("时长 / 大小", "Duration / Size")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("重连", "Reconnects")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("状态", "Status")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("开始时间", "Started")}</th>
                      <th className="py-2.5 px-4 font-medium text-right">{t("操作", "Actions")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {filteredSessions.map((s) => (
                      <tr key={s.id} className="border-b border-border-subtle last:border-0 hover:bg-bg-secondary/60 transition-colors">
                        <td className="py-2.5 px-4 max-w-xs">
                          <AuthorLink
                            name={s.streamer_name || platformLabel(s.platform_code)}
                            platformCode={s.platform_code}
                            authorUrl={s.room_url}
                            authorId={s.room_id}
                            avatarProxyPath={s.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(s.live_room_id)}/avatar` : undefined}
                            subtitle={s.stream_title || s.id}
                            variant="header"
                            size="sm"
                          />
                          {s.error_message && <div className="text-xs text-status-danger mt-1 pl-9">{s.error_message}</div>}
                        </td>
                        <td className="py-2.5 px-4 text-xs text-fg-secondary">{translateTriggerMode(s.trigger_mode, locale)}</td>
                        <td className="py-2.5 px-4 text-xs text-fg-secondary tabular-nums">
                          {formatDuration(s.duration_seconds)} · {formatBytes(s.file_size_bytes)}
                        </td>
                        <td className="py-2.5 px-4 text-xs text-fg-secondary tabular-nums">{s.reconnect_count}</td>
                        <td className="py-2.5 px-4"><StatusBadge status={s.status} /></td>
                        <td className="py-2.5 px-4 text-xs text-fg-muted tabular-nums whitespace-nowrap">{formatDateTime(s.started_at || s.created_at)}</td>
                        <td className="py-2.5 px-4 text-right whitespace-nowrap space-x-1.5">
                          {isActive(s.status) ? (
                            <Button variant="danger" size="sm" disabled={stoppingId === s.id} onClick={() => stopSession(s.id)}>
                              <Square className="h-3.5 w-3.5" aria-hidden="true" />
                              {stoppingId === s.id ? t("停止中", "Stopping") : t("停止", "Stop")}
                            </Button>
                          ) : (
                            <>
                              {s.final_media_file_id && (
                                <>
                                  <Button
                                    variant="primary"
                                    size="sm"
                                    onClick={() =>
                                      setPreviewItem({
                                        id: s.final_media_file_id!,
                                        title: s.stream_title || s.streamer_name || s.id,
                                        mediaType: "recording",
                                        fileSizeBytes: s.file_size_bytes,
                                        durationSeconds: s.duration_seconds,
                                      })
                                    }
                                    aria-label={t("在线播放", "Play")}
                                    title={t("在线播放", "Play")}
                                  >
                                    <Play className="h-3.5 w-3.5" aria-hidden="true" />
                                  </Button>
                                  <Button
                                    variant="outline"
                                    size="sm"
                                    onClick={() => handleDownload(s)}
                                    disabled={downloadingId === s.final_media_file_id}
                                    aria-label={t("下载", "Download")}
                                    title={t("下载", "Download")}
                                  >
                                    <Download className="h-3.5 w-3.5" aria-hidden="true" />
                                  </Button>
                                </>
                              )}
                              {(s.status === "failed" || s.status === "interrupted") && !s.final_media_file_id && (
                                <Button
                                  variant="outline"
                                  size="sm"
                                  disabled={retryingMergeId === s.id}
                                  onClick={() => retryMergeSession(s.id)}
                                  aria-label={t("重新合并", "Retry merge")}
                                  title={t("使用保留的 .ts 分片重新合并", "Retry merge from preserved segments")}
                                >
                                  <RotateCcw className={`h-3.5 w-3.5 ${retryingMergeId === s.id ? "animate-spin" : ""}`} aria-hidden="true" />
                                </Button>
                              )}
                              <Button
                                variant="danger"
                                size="sm"
                                disabled={deletingId === s.id}
                                onClick={() => deleteRecordDirect(s)}
                                aria-label={t("删除记录", "Delete record")}
                                title={t("仅删除记录（保留视频文件）", "Delete record only")}
                              >
                                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                              </Button>
                            </>
                          )}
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

      <MediaPlayerModal
        item={previewItem}
        onClose={() => setPreviewItem(null)}
        onSelectMedia={(next) => setPreviewItem(next)}
      />

      <ConfirmDialog
        open={confirmClear}
        title={t("清空录制记录", "Clear Recording History")}
        description={t(
          "将清除所有已结束的录制历史记录。正在进行的录制和媒体库中的视频文件不受影响。",
          "This clears all finished recording history without affecting active recordings or Media Library files."
        )}
        confirmLabel={t("确认清空", "Clear")}
        cancelLabel={t("取消", "Cancel")}
        variant="danger"
        loading={clearing}
        onConfirm={handleClear}
        onCancel={() => setConfirmClear(false)}
      />
    </div>
  );
}
