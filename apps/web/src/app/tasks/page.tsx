"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useRouter } from "next/navigation";
import {
  ArrowUpRight,
  Clock,
  CloudUpload,
  ListTodo,
  RefreshCw,
  RotateCcw,
  Search,
  Trash2,
  Upload,
  Video,
  X,
} from "lucide-react";
import { apiFetch, subscribeTaskEvents } from "@/lib/api";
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
  StatusBadge,
  TableSkeleton,
} from "@/components/ui/primitives";
import { platformLabel, translateTaskType, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { AuthorLink } from "@/components/ui/author-link";

const PAGE_SIZE = 24;

interface UnifiedTask {
  task_type: string;
  id: string;
  title: string;
  status: string;
  stage?: string;
  progress: number;
  duration_seconds?: number;
  file_size_bytes?: number;
  upload_speed_bps?: number;
  uploaded_bytes?: number;
  upload_provider?: string;
  upload_stage?: string;
  streamer_name?: string;
  author_url?: string;
  author_id?: string;
  source_url?: string;
  avatar_proxy_path?: string;
  media_file_id?: string;
  platform_code?: string;
  error_message?: string;
  file_name?: string;
  created_at: string;
}

type TaskFilter = "all" | "active" | "recording" | "upload" | "failed";

function formatRecordingDuration(seconds: number | undefined, t: (zh: string, en: string) => string): string {
  const s = Math.max(0, Math.floor(Number.isFinite(seconds) ? (seconds as number) : 0));
  if (s < 60) return t(`${s} 秒`, `${s}s`);
  const m = Math.floor(s / 60);
  if (m < 60) return t(`${m} 分钟`, `${m} min`);
  const h = Math.floor(m / 60);
  return t(`${h} 小时 ${m % 60} 分`, `${h}h ${m % 60}m`);
}

function uploadProviderLabel(provider: string | undefined, t: (zh: string, en: string) => string): string {
  switch ((provider || "").toLowerCase()) {
    case "r2":
      return "Cloudflare R2";
    case "s3":
      return "S3";
    case "openlist":
      return "OpenList";
    default:
      return t("远程存储", "Remote");
  }
}

function taskProgressLabel(task: UnifiedTask, t: (zh: string, en: string) => string): string {
  if (task.task_type === "recording") {
    if (task.status === "running" && task.stage === "finalizing") {
      return `${t("合并保存中 · ", "Merging · ")}${formatRecordingDuration(task.duration_seconds, t)} · ${formatBytes(task.file_size_bytes)}`;
    }
    if (task.status === "running" && task.stage === "stopping") {
      return `${t("停止中 · ", "Stopping · ")}${formatRecordingDuration(task.duration_seconds, t)} · ${formatBytes(task.file_size_bytes)}`;
    }
    const prefix = task.status === "running" ? t("已录 ", "Recorded ") : t("时长 ", "Duration ");
    return `${prefix}${formatRecordingDuration(task.duration_seconds, t)} · ${formatBytes(task.file_size_bytes)}`;
  }
  if (task.status !== "running") {
    const dur =
      task.duration_seconds && task.duration_seconds > 0
        ? `${t("时长 ", "Duration ")}${formatRecordingDuration(task.duration_seconds, t)} · `
        : "";
    return `${dur}${formatBytes(task.file_size_bytes)}`;
  }
  const pct = Math.min(100, Math.max(0, Number.isFinite(task.progress) ? task.progress : 0));
  if (task.file_size_bytes && task.file_size_bytes > 0) {
    const sent = task.uploaded_bytes || Math.round((pct / 100) * task.file_size_bytes);
    return `${Math.round(pct)}% · ${formatBytes(sent)} / ${formatBytes(task.file_size_bytes)}`;
  }
  return `${t("进度 ", "Progress ")}${Math.round(pct)}%`;
}

function UploadLiveMeta({
  task,
  t,
  onCancel,
  onRetry,
  canceling,
  retrying,
}: {
  task: UnifiedTask;
  t: (zh: string, en: string) => string;
  onCancel?: (mediaId: string, isFailed?: boolean) => void;
  onRetry?: (mediaId: string) => void;
  canceling?: boolean;
  retrying?: boolean;
}) {
  if (task.task_type !== "upload") return null;

  if (task.status === "failed") {
    return (
      <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
        {onRetry && (
          <button
            type="button"
            disabled={retrying || canceling}
            onClick={(e) => {
              e.stopPropagation();
              onRetry(task.media_file_id || task.id);
            }}
            className="inline-flex items-center gap-1 rounded border border-border-default bg-bg-secondary px-2 py-0.5 text-[11px] font-medium text-fg-primary hover:bg-bg-subtle disabled:opacity-50"
          >
            <RotateCcw className={`h-3 w-3 ${retrying ? "animate-spin" : ""}`} aria-hidden="true" />
            {retrying ? t("重试中…", "Retrying…") : t("重试上传", "Retry Upload")}
          </button>
        )}
        {onCancel && (
          <button
            type="button"
            disabled={retrying || canceling}
            onClick={(e) => {
              e.stopPropagation();
              onCancel(task.media_file_id || task.id, true);
            }}
            className="inline-flex items-center gap-1 rounded border border-status-danger-border bg-status-danger-bg px-2 py-0.5 text-[11px] font-medium text-status-danger hover:opacity-90 disabled:opacity-50"
          >
            <X className="h-3 w-3" aria-hidden="true" />
            {canceling ? t("处理中…", "Dismissing…") : t("取消", "Cancel")}
          </button>
        )}
      </div>
    );
  }

  if (task.status !== "running") return null;
  const pct = Math.min(100, Math.max(0, Number.isFinite(task.progress) ? task.progress : 0));
  const speedStr = formatSpeed(task.upload_speed_bps);
  const totalBytes = task.file_size_bytes || 0;
  const uploadedBytes = task.uploaded_bytes || Math.round((pct / 100) * totalBytes);
  const etaSeconds =
    task.upload_speed_bps && task.upload_speed_bps > 0 && totalBytes > uploadedBytes
      ? Math.ceil((totalBytes - uploadedBytes) / task.upload_speed_bps)
      : null;
  const stageLabel =
    task.upload_stage === "queued"
      ? t("排队等待上传…", "Queued for upload…")
      : task.upload_stage === "retrying"
      ? t("上传卡住，正在自动重试…", "Upload stalled, retrying…")
      : task.upload_stage === "local_transfer"
      ? t("传送至 OpenList…", "Sending to OpenList…")
      : task.upload_stage === "remote_transfer"
      ? speedStr || t("网盘后台转存中…", "Transferring to cloud drive…")
      : speedStr || t("计算速度中…", "Measuring…");

  return (
    <div className="space-y-1.5">
      <div
        className="h-1.5 w-full overflow-hidden rounded-full bg-bg-subtle"
        role="progressbar"
        aria-valuenow={Math.round(pct)}
        aria-valuemin={0}
        aria-valuemax={100}
      >
        <div
          className="h-full rounded-full bg-emerald-600 dark:bg-emerald-500 transition-all duration-300"
          style={{ width: `${pct}%` }}
        />
      </div>
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-[11px] tabular-nums">
        <span className="inline-flex items-center gap-1 font-medium text-status-success">
          <Upload className="h-3 w-3" aria-hidden="true" />
          {stageLabel}
        </span>
        {task.upload_provider && (
          <span className="text-fg-muted">{uploadProviderLabel(task.upload_provider, t)}</span>
        )}
        {etaSeconds !== null && etaSeconds > 0 && etaSeconds < 86400 && (
          <span className="inline-flex items-center gap-0.5 text-fg-muted">
            <Clock className="h-3 w-3" aria-hidden="true" />
            {t(`剩余 ${formatDuration(etaSeconds)}`, `${formatDuration(etaSeconds)} left`)}
          </span>
        )}
        {onCancel && (
          <button
            type="button"
            disabled={canceling}
            onClick={(e) => {
              e.stopPropagation();
              onCancel(task.media_file_id || task.id);
            }}
            className="inline-flex items-center gap-0.5 rounded px-1.5 py-0.5 text-[11px] font-medium text-status-danger hover:bg-status-danger-bg disabled:opacity-50"
          >
            <X className="h-3 w-3" aria-hidden="true" />
            {canceling ? t("取消中…", "Canceling…") : t("取消上传", "Cancel")}
          </button>
        )}
      </div>
    </div>
  );
}

function TaskStatusBadge({ task, t }: { task: UnifiedTask; t: (zh: string, en: string) => string }) {
  if (task.status === "running" && task.task_type === "recording") {
    if (task.stage === "finalizing") {
      return <StatusBadge status="finalizing" label={t("合并保存中", "Merging")} />;
    }
    if (task.stage === "stopping") {
      return <StatusBadge status="stopping" label={t("停止中", "Stopping")} />;
    }
    return <StatusBadge status="recording" label={t("录制中", "Recording")} />;
  }
  if (task.status === "running" && task.task_type === "upload") {
    return <StatusBadge status="running" label={t("上传中", "Uploading")} />;
  }
  if (task.status === "completed" && task.task_type === "upload") {
    return <StatusBadge status="completed" label={t("已上传", "Uploaded")} />;
  }
  return <StatusBadge status={task.status} />;
}

/**
 * Unifies the visual hierarchy across all task types (uploading, uploaded,
 * recording, completed) in consistent order: Streamer -> Title -> Filename.
 */
function resolveTaskIdentity(task: UnifiedTask) {
  const streamer = (task.streamer_name || "").trim();
  const title = (task.title || "").trim();
  const fileName = (task.file_name || "").trim();

  const primary = streamer || title || fileName;
  const secondary =
    streamer && title && title.toLowerCase() !== streamer.toLowerCase() ? title : "";
  const tertiary =
    fileName &&
    fileName !== primary &&
    fileName !== secondary
      ? fileName
      : "";

  return { streamer, primary, secondary, tertiary };
}

function TaskIdentity({
  task,
  layout,
}: {
  task: UnifiedTask;
  layout: "grid" | "mobile" | "table";
}) {
  const { streamer, primary, secondary, tertiary } = resolveTaskIdentity(task);

  return (
    <div className={cn("min-w-0", layout === "table" ? "space-y-1" : "space-y-1.5")}>
      <div
        className={cn(
          "flex gap-1.5 min-w-0",
          layout === "grid" ? "items-start justify-between gap-2" : "items-center"
        )}
      >
        {streamer ? (
          <AuthorLink
            name={streamer}
            platformCode={task.platform_code}
            authorUrl={task.author_url}
            authorId={task.author_id}
            sourceUrl={task.source_url}
            avatarProxyPath={task.avatar_proxy_path}
            statusDot={task.task_type === "recording" && task.status === "running" ? "recording" : "none"}
            variant="title"
          />
        ) : (
          <div
            className={cn(
              "text-sm font-semibold text-fg-primary leading-snug min-w-0",
              layout === "table" ? "truncate" : "line-clamp-2 break-words"
            )}
            title={primary}
          >
            {primary}
          </div>
        )}
        {task.media_file_id && layout !== "mobile" && (
          <ArrowUpRight
            className={cn(
              "shrink-0 text-fg-muted",
              layout === "grid" ? "h-4 w-4 mt-0.5" : "h-3.5 w-3.5 opacity-60"
            )}
            aria-hidden="true"
          />
        )}
      </div>
      {secondary && (
        <div
          className={cn(
            "text-xs text-fg-secondary leading-snug",
            layout === "table" ? "truncate" : "line-clamp-2 break-words"
          )}
          title={secondary}
        >
          {secondary}
        </div>
      )}
      {tertiary && (
        <div className="text-xs text-fg-muted font-mono truncate" title={tertiary}>
          {tertiary}
        </div>
      )}
    </div>
  );
}

export default function TasksPage() {
  const router = useRouter();
  const { locale, t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("tasks", "list");
  const [tasks, setTasks] = useState<UnifiedTask[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [filter, setFilter] = useState<TaskFilter>("all");
  const [searchText, setSearchText] = useState("");
  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);
  const [cancelingId, setCancelingId] = useState<string | null>(null);
  const [retryingId, setRetryingId] = useState<string | null>(null);
  const [page, setPage] = useState(1);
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
      const res = await apiFetch<UnifiedTask[]>("/api/v1/tasks", { signal: controller.signal });
      if (controller.signal.aborted) return;
      setTasks(res.data || []);
    } catch (err) {
      if (err instanceof Error && err.name === "AbortError") return;
      if (!silent) {
        setError(err instanceof Error ? err.message : tRef.current("加载任务列表失败", "Failed to load tasks"));
      }
    } finally {
      if (abortRef.current === controller) {
        inFlightRef.current = false;
      }
      if (!controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, []);

  const loadRef = useRef(load);
  loadRef.current = load;

  useEffect(() => {
    load();
    return () => {
      abortRef.current?.abort();
    };
  }, [load]);

  const handleCancelUpload = useCallback(
    async (mediaId: string, isFailed = false) => {
      if (!mediaId || cancelingId || retryingId) return;
      setCancelingId(mediaId);
      try {
        await apiFetch(`/api/v1/media/${encodeURIComponent(mediaId)}/cancel-upload`, {
          method: "POST",
          body: JSON.stringify({}),
        });
        toast.success(
          isFailed
            ? tRef.current("已取消失败的上传任务", "Failed upload dismissed")
            : tRef.current("已取消上传，可随时重试或取消", "Upload canceled")
        );
        await loadRef.current(true);
      } catch (err) {
        toast.error(err instanceof Error ? err.message : tRef.current("取消上传失败", "Failed to cancel upload"));
      } finally {
        setCancelingId(null);
      }
    },
    [cancelingId, retryingId, toast]
  );

  const handleRetryUpload = useCallback(
    async (mediaId: string) => {
      if (!mediaId || retryingId || cancelingId) return;
      setRetryingId(mediaId);
      try {
        await apiFetch(`/api/v1/media/${encodeURIComponent(mediaId)}/retry-upload`, {
          method: "POST",
          body: JSON.stringify({}),
        });
        toast.success(tRef.current("已开始重试上传", "Upload retry started"));
        await loadRef.current(true);
      } catch (err) {
        toast.error(err instanceof Error ? err.message : tRef.current("重试上传失败", "Failed to retry upload"));
      } finally {
        setRetryingId(null);
      }
    },
    [retryingId, cancelingId, toast]
  );

  const hasRunningUpload = tasks.some((task) => task.task_type === "upload" && task.status === "running");
  const hasRunningRecording = tasks.some(
    (task) => task.task_type === "recording" && ["running", "queued", "retrying", "pending"].includes(task.status)
  );

  useEffect(() => {
    if (!hasRunningUpload && !hasRunningRecording) return;
    const interval = hasRunningUpload ? 1500 : 4000;
    const timer = setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      loadRef.current(true);
    }, interval);
    return () => clearInterval(timer);
  }, [hasRunningUpload, hasRunningRecording]);

  useEffect(() => {
    return subscribeTaskEvents((ev) => {
      if (ev.task_type === "parse") return;
      loadRef.current(true);
    });
  }, []);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") loadRef.current(true);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);

  const handleClear = async () => {
    if (clearing) return;
    setClearing(true);
    setError(null);
    try {
      const res = await apiFetch<{ deleted: number }>("/api/v1/tasks", { method: "DELETE" });
      setConfirmClear(false);
      toast.success(
        t(
          `已清空 ${res.data?.deleted ?? 0} 条已结束的任务记录。`,
          `Cleared ${res.data?.deleted ?? 0} finished task records.`
        )
      );
      setPage(1);
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("清空任务记录失败", "Failed to clear task records"));
    } finally {
      setClearing(false);
    }
  };

  const counts = useMemo(() => {
    let active = 0;
    let recording = 0;
    let upload = 0;
    let failed = 0;
    let totalUploadSpeed = 0;
    for (const item of tasks) {
      if (["running", "queued", "retrying", "pending"].includes(item.status)) active++;
      if (item.task_type === "recording") recording++;
      if (item.task_type === "upload") {
        upload++;
        if (item.status === "running" && item.upload_speed_bps) {
          totalUploadSpeed += item.upload_speed_bps;
        }
      }
      if (item.status === "failed") failed++;
    }
    return { all: tasks.length, active, recording, upload, failed, totalUploadSpeed };
  }, [tasks]);

  const filteredTasks = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return tasks.filter((item) => {
      if (filter === "active" && !["running", "queued", "retrying", "pending"].includes(item.status)) return false;
      if (filter === "recording" && item.task_type !== "recording") return false;
      if (filter === "upload" && item.task_type !== "upload") return false;
      if (filter === "failed" && item.status !== "failed") return false;
      if (!q) return true;
      return [item.title, item.file_name, item.streamer_name, item.platform_code]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q));
    });
  }, [tasks, filter, searchText]);

  const totalPages = Math.max(1, Math.ceil(filteredTasks.length / PAGE_SIZE));
  const currentPage = Math.min(page, totalPages);
  const pageTasks = filteredTasks.slice((currentPage - 1) * PAGE_SIZE, currentPage * PAGE_SIZE);

  useEffect(() => {
    if (page > totalPages) setPage(totalPages);
  }, [page, totalPages]);

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("任务中心", "Task Center")}
        description={t(
          "实时追踪直播录制与网盘/对象存储转存任务。点击已关联文件的任务可直达媒体库定位。",
          "Track live recordings and cloud uploads in real time. Click linked tasks to jump to Media Library."
        )}
        actions={
          <>
            <ViewModeToggle value={viewMode} onChange={setViewMode} />
            <Button
              variant="outline"
              size="sm"
              onClick={() => setConfirmClear(true)}
              disabled={loading || clearing || tasks.length === 0}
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

      {/* Active Activity Strip */}
      {counts.active > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-border-default bg-bg-secondary px-4 py-2.5 text-xs">
          <div className="flex items-center gap-2 text-fg-primary font-medium">
            <span className="h-2 w-2 rounded-full bg-status-success animate-pulse" aria-hidden="true" />
            <span>{t(`当前有 ${counts.active} 个任务正在执行`, `${counts.active} active task${counts.active > 1 ? "s" : ""} running`)}</span>
          </div>
          {counts.totalUploadSpeed > 0 && (
            <div className="inline-flex items-center gap-1.5 font-medium text-status-success tabular-nums">
              <Upload className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{t("总上传速率：", "Total speed: ")}{formatSpeed(counts.totalUploadSpeed)}</span>
            </div>
          )}
        </div>
      )}

      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <SegmentedTabs
          value={filter}
          onChange={(next) => {
            setFilter(next);
            setPage(1);
          }}
          items={[
            { id: "all", label: t("全部", "All"), count: counts.all },
            {
              id: "active",
              label: t("进行中", "Active"),
              count: counts.active,
              dot: counts.active > 0 ? "bg-status-success animate-pulse" : undefined,
            },
            { id: "recording", label: t("录制", "Recordings"), count: counts.recording },
            { id: "upload", label: t("上传", "Uploads"), count: counts.upload },
            {
              id: "failed",
              label: t("失败", "Failed"),
              count: counts.failed,
              dot: counts.failed > 0 ? "bg-status-danger" : undefined,
            },
          ]}
        />
        <div className="relative sm:w-64">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
          <Input
            aria-label={t("搜索任务", "Search tasks")}
            className="pl-9"
            placeholder={t("搜索标题、文件名或主播…", "Search title, file, streamer…")}
            value={searchText}
            onChange={(e) => {
              setSearchText(e.target.value);
              setPage(1);
            }}
          />
        </div>
      </div>

      {loading && tasks.length === 0 ? (
        <Card>
          <TableSkeleton rows={5} cols={5} />
        </Card>
      ) : filteredTasks.length === 0 ? (
        <Card>
          <EmptyState
            icon={ListTodo}
            title={tasks.length === 0 ? t("当前暂无任务", "No tasks yet") : t("没有符合筛选条件的任务", "No matching tasks")}
            description={t("直播录制和云端上传任务会实时汇集在这里。", "Live recordings and cloud transfer tasks appear here.")}
          />
        </Card>
      ) : viewMode === "grid" ? (
        <>
          <div className="grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-3 gap-4">
            {pageTasks.map((task) => {
              const isUpload = task.task_type === "upload";
              return (
                <Card
                  key={`${task.task_type}-${task.id}`}
                  className={cn(
                    "flex flex-col justify-between overflow-hidden",
                    task.media_file_id && "cursor-pointer hover:border-fg-muted/50"
                  )}
                  onClick={task.media_file_id ? () => router.push(`/media?file=${task.media_file_id}`) : undefined}
                >
                  <CardHeader className="flex-row items-center justify-between gap-2 space-y-0 py-3">
                    <div className="inline-flex items-center gap-1.5 min-w-0 text-xs font-medium text-fg-secondary">
                      {isUpload ? (
                        <CloudUpload className="h-3.5 w-3.5 shrink-0 text-fg-muted" aria-hidden="true" />
                      ) : (
                        <Video className="h-3.5 w-3.5 shrink-0 text-fg-muted" aria-hidden="true" />
                      )}
                      <span className="truncate font-mono">
                        {platformLabel(task.platform_code) || translateTaskType(task.task_type, locale)}
                      </span>
                    </div>
                    <TaskStatusBadge task={task} t={t} />
                  </CardHeader>
                  <CardContent className="flex-1 flex flex-col justify-between space-y-3 pt-3.5">
                    <div className="space-y-1.5">
                      <TaskIdentity task={task} layout="grid" />
                      {task.error_message && (
                        <div className="rounded-lg border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-xs text-status-danger break-words">
                          {task.error_message}
                        </div>
                      )}
                    </div>

                    <div className="space-y-2 pt-2 border-t border-border-subtle">
                      <UploadLiveMeta task={task} t={t} onCancel={handleCancelUpload} onRetry={handleRetryUpload} canceling={cancelingId === (task.media_file_id || task.id)} retrying={retryingId === (task.media_file_id || task.id)} />
                      <div className="flex items-center justify-between gap-2 text-xs text-fg-muted tabular-nums">
                        <span className="truncate text-fg-secondary">{taskProgressLabel(task, t)}</span>
                        <span className="shrink-0">{formatDateTime(task.created_at)}</span>
                      </div>
                    </div>
                  </CardContent>
                </Card>
              );
            })}
          </div>
          {totalPages > 1 && (
            <Card className="overflow-hidden">
              <Pagination page={currentPage} totalPages={totalPages} total={filteredTasks.length} onPageChange={setPage} />
            </Card>
          )}
        </>
      ) : (
        <Card className="overflow-hidden">
          <CardHeader className="flex-row items-center justify-between space-y-0">
            <CardTitle>{t(`任务列表（${filteredTasks.length}）`, `Tasks (${filteredTasks.length})`)}</CardTitle>
          </CardHeader>
          <CardContent className="p-0">
            <div className="md:hidden divide-y divide-border-subtle">
              {pageTasks.map((task) => (
                <div
                  key={`${task.task_type}-${task.id}`}
                  className={cn("p-4 space-y-2", task.media_file_id && "cursor-pointer active:bg-bg-secondary")}
                  onClick={task.media_file_id ? () => router.push(`/media?file=${task.media_file_id}`) : undefined}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono text-xs text-fg-muted">
                      {platformLabel(task.platform_code) || translateTaskType(task.task_type, locale)}
                    </span>
                    <TaskStatusBadge task={task} t={t} />
                  </div>
                  <TaskIdentity task={task} layout="mobile" />
                  {task.error_message && <div className="text-xs text-status-danger break-words">{task.error_message}</div>}
                  <UploadLiveMeta task={task} t={t} onCancel={handleCancelUpload} onRetry={handleRetryUpload} canceling={cancelingId === (task.media_file_id || task.id)} retrying={retryingId === (task.media_file_id || task.id)} />
                  <div className="flex items-center justify-between text-xs text-fg-muted tabular-nums">
                    <span>{taskProgressLabel(task, t)}</span>
                    <span>{formatDateTime(task.created_at)}</span>
                  </div>
                </div>
              ))}
            </div>
            <div className="hidden md:block overflow-x-auto">
              <table className="w-full text-sm">
                <thead>
                  <tr className="border-b border-border-subtle bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                    <th className="py-2.5 px-4 font-medium">{t("类型 / 平台", "Type / Platform")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("目标任务", "Target")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("进度 / 速率", "Progress / Speed")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("状态", "Status")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("创建时间", "Created")}</th>
                  </tr>
                </thead>
                <tbody>
                  {pageTasks.map((task) => (
                    <tr
                      key={`${task.task_type}-${task.id}`}
                      className={cn(
                        "border-b border-border-subtle last:border-0 hover:bg-bg-secondary/60 transition-colors",
                        task.media_file_id && "cursor-pointer"
                      )}
                      onClick={task.media_file_id ? () => router.push(`/media?file=${task.media_file_id}`) : undefined}
                    >
                      <td className="py-2.5 px-4 font-mono text-xs text-fg-secondary whitespace-nowrap">
                        {platformLabel(task.platform_code) || translateTaskType(task.task_type, locale)}
                      </td>
                      <td className="py-2.5 px-4 max-w-md">
                        <TaskIdentity task={task} layout="table" />
                        {task.error_message && <div className="text-xs text-status-danger mt-0.5 break-words">{task.error_message}</div>}
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-secondary tabular-nums min-w-[210px]">
                        <div>{taskProgressLabel(task, t)}</div>
                        <div className="mt-1.5 max-w-[240px]">
                          <UploadLiveMeta task={task} t={t} onCancel={handleCancelUpload} onRetry={handleRetryUpload} canceling={cancelingId === (task.media_file_id || task.id)} retrying={retryingId === (task.media_file_id || task.id)} />
                        </div>
                      </td>
                      <td className="py-2.5 px-4">
                        <TaskStatusBadge task={task} t={t} />
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-muted whitespace-nowrap tabular-nums">{formatDateTime(task.created_at)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Pagination page={currentPage} totalPages={totalPages} total={filteredTasks.length} onPageChange={setPage} />
          </CardContent>
        </Card>
      )}

      <ConfirmDialog
        open={confirmClear}
        title={t("清空任务记录", "Clear Finished Tasks")}
        description={t(
          "将清除所有已完成、失败或已取消的任务记录。正在运行中的任务与媒体库文件不受影响。",
          "This clears completed, failed, and cancelled task records. Active tasks and saved media files remain intact."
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
