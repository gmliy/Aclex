"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import {
  Activity,
  ArrowRight,
  ArrowUpRight,
  FolderOpen,
  HardDrive,
  Link2,
  RefreshCw,
  Search,
  Settings,
  Tv,
  Upload,
  Video,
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
  EmptyState,
  PageHeader,
  StatusBadge,
  TableSkeleton,
} from "@/components/ui/primitives";
import { platformLabel, translateTaskType, translateWorkerType, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";

interface ContainerStat {
  service: string;
  name: string;
  state: string;
  cpu_percent: number;
  memory_used_mb: number;
  memory_limit_mb: number;
}

const CONTAINER_LABELS: Record<string, { zh: string; en: string }> = {
  web: { zh: "Web 前端", en: "Web UI" },
  api: { zh: "核心服务 (API + Web)", en: "Core (API + Web)" },
  parser: { zh: "解析与处理", en: "Parser & Worker" },
  recorder: { zh: "录制服务", en: "Recorder" },
  "media-worker": { zh: "媒体处理", en: "Media Worker" },
  scheduler: { zh: "调度服务", en: "Scheduler" },
  postgres: { zh: "PostgreSQL", en: "PostgreSQL" },
  redis: { zh: "Redis", en: "Redis" },
  "docker-socket-proxy": { zh: "Docker 代理", en: "Docker Proxy" },
};

interface ContainerStatsResponse {
  containers: ContainerStat[];
  uptime_seconds: number;
  sampled_at: string;
}

const STORAGE_LABELS: Record<string, { zh: string; en: string }> = {
  local: { zh: "仅本机", en: "Local Disk" },
  s3: { zh: "S3 对象存储", en: "S3" },
  r2: { zh: "Cloudflare R2", en: "Cloudflare R2" },
  openlist: { zh: "OpenList 网盘", en: "OpenList" },
};

interface OverviewData {
  today_parses: number;
  running_tasks: number;
  active_recordings: number;
  total_media_files: number;
  storage_used_bytes: number;
  disk_total_bytes?: number;
  disk_used_bytes?: number;
  disk_free_bytes?: number;
  recordings_disk_total_bytes?: number;
  recordings_disk_used_bytes?: number;
  recordings_disk_free_bytes?: number;
  storage_backend: string;
  storage_delete_local?: boolean;
  s3_configured: boolean;
  r2_configured?: boolean;
  openlist_configured?: boolean;
  queues: Record<string, number>;
  containers?: ContainerStat[];
  runtime: {
    go_version: string;
    num_cpu: number;
    num_goroutine: number;
    heap_alloc_mb: number;
    uptime_seconds: number;
  };
}

interface WorkerItem {
  id: string;
  worker_type: string;
  hostname: string;
  version: string;
  status: string;
  active_tasks: number;
  max_concurrency: number;
  last_heartbeat_at: string;
}

interface UnifiedTask {
  task_type: string;
  id: string;
  title: string;
  status: string;
  stage?: string;
  progress: number;
  file_size_bytes?: number;
  upload_speed_bps?: number;
  uploaded_bytes?: number;
  upload_provider?: string;
  streamer_name?: string;
  media_file_id?: string;
  platform_code?: string;
  file_name?: string;
  created_at: string;
}

function uploadProviderBadge(provider?: string): string {
  switch ((provider || "").toLowerCase()) {
    case "r2":
      return "R2";
    case "s3":
      return "S3";
    case "openlist":
      return "OpenList";
    default:
      return "";
  }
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

export default function DashboardPage() {
  const router = useRouter();
  const toast = useToast();
  const { locale, t } = useLocale();
  const tRef = useRef(t);
  tRef.current = t;

  const [overview, setOverview] = useState<OverviewData | null>(null);
  const [liveContainers, setLiveContainers] = useState<ContainerStat[] | null>(null);
  const [liveUptime, setLiveUptime] = useState<number | null>(null);
  const [liveSampledAt, setLiveSampledAt] = useState<string | null>(null);
  const [workers, setWorkers] = useState<WorkerItem[]>([]);
  const [tasks, setTasks] = useState<UnifiedTask[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [quickUrl, setQuickUrl] = useState("");
  const [quickParsing, setQuickParsing] = useState(false);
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
      const [ov, wk, tk] = await Promise.all([
        apiFetch<OverviewData>("/api/v1/system/overview", { signal: controller.signal }),
        apiFetch<WorkerItem[]>("/api/v1/workers", { signal: controller.signal }).catch((err) => {
          if (err instanceof Error && err.name === "AbortError") throw err;
          return { data: [] as WorkerItem[] };
        }),
        apiFetch<UnifiedTask[]>("/api/v1/tasks", { signal: controller.signal }),
      ]);
      if (controller.signal.aborted) return;
      setOverview(ov.data);
      if (ov.data.containers && ov.data.containers.length > 0) {
        setLiveContainers(ov.data.containers);
      }
      if (ov.data.runtime && typeof ov.data.runtime.uptime_seconds === "number") {
        setLiveUptime(ov.data.runtime.uptime_seconds);
      }
      setWorkers(wk.data || []);
      setTasks((tk.data || []).slice(0, 8));
    } catch (err) {
      if (err instanceof Error && err.name === "AbortError") return;
      if (!silent) {
        setError(err instanceof Error ? err.message : tRef.current("无法连接服务器", "Unable to connect to the server"));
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

  const hasContainers = Boolean(
    (liveContainers && liveContainers.length > 0) || (overview?.containers && overview.containers.length > 0)
  );
  useEffect(() => {
    if (!hasContainers) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let controller: AbortController | null = null;

    const scheduleNext = () => {
      if (!active) return;
      timer = setTimeout(poll, 3000);
    };

    const poll = async () => {
      if (!active) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") {
        scheduleNext();
        return;
      }
      controller?.abort();
      controller = new AbortController();
      try {
        const res = await apiFetch<ContainerStatsResponse>("/api/v1/system/containers", {
          signal: controller.signal,
        });
        if (!active || controller.signal.aborted) return;
        if (Array.isArray(res.data?.containers)) {
          setLiveContainers(res.data.containers);
        }
        if (typeof res.data?.uptime_seconds === "number") {
          setLiveUptime(res.data.uptime_seconds);
        }
        if (res.data?.sampled_at) {
          setLiveSampledAt(res.data.sampled_at);
        }
      } catch {
        // Silent retry
      } finally {
        scheduleNext();
      }
    };

    const handleVisibilityChange = () => {
      if (document.visibilityState === "visible" && active) {
        if (timer) clearTimeout(timer);
        poll();
      }
    };

    timer = setTimeout(poll, 3000);
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      active = false;
      if (timer) clearTimeout(timer);
      controller?.abort();
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [hasContainers]);

  const hasRunningUpload = tasks.some((task) => task.task_type === "upload" && task.status === "running");
  useEffect(() => {
    if (!hasRunningUpload) return;
    let active = true;
    let controller: AbortController | null = null;
    const pollTasks = async () => {
      if (!active || (typeof document !== "undefined" && document.visibilityState === "hidden")) return;
      controller?.abort();
      controller = new AbortController();
      try {
        const res = await apiFetch<UnifiedTask[]>("/api/v1/tasks", { signal: controller.signal });
        if (active && !controller.signal.aborted) {
          setTasks((res.data || []).slice(0, 8));
        }
      } catch {
        // silent
      }
    };
    const timer = setInterval(pollTasks, 1500);
    return () => {
      active = false;
      clearInterval(timer);
      controller?.abort();
    };
  }, [hasRunningUpload]);

  useEffect(() => {
    return subscribeTaskEvents(() => {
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

  const handleQuickParse = async (e: React.FormEvent) => {
    e.preventDefault();
    const url = quickUrl.trim();
    if (!url || quickParsing) return;
    setQuickParsing(true);
    try {
      await apiFetch("/api/v1/parser/video", {
        method: "POST",
        body: JSON.stringify({ url, media_kind: "auto" }),
      });
      setQuickUrl("");
      toast.success(t("已提交解析，正在跳转至媒体解析页查看结果…", "Parse queued — opening Media Parser…"));
      router.push("/parser");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("提交解析失败，请检查链接格式。", "Parse request failed."));
    } finally {
      setQuickParsing(false);
    }
  };

  const diskPct =
    overview && overview.disk_total_bytes && overview.disk_total_bytes > 0
      ? Math.min(100, Math.round(((overview.disk_used_bytes || 0) / overview.disk_total_bytes) * 100))
      : null;

  const storageSummary = overview
    ? (() => {
        const base = STORAGE_LABELS[overview.storage_backend]
          ? locale === "zh"
            ? STORAGE_LABELS[overview.storage_backend].zh
            : STORAGE_LABELS[overview.storage_backend].en
          : overview.storage_backend;
        if (overview.storage_backend === "local") return base;
        return overview.storage_delete_local
          ? t(`仅存 ${base}`, `${base} only`)
          : t(`本机 + ${base}`, `Local + ${base}`);
      })()
    : "—";

  const containers = liveContainers ?? overview?.containers ?? [];
  const totalCPU = containers.reduce((sum, c) => sum + (Number.isFinite(c.cpu_percent) ? c.cpu_percent : 0), 0);
  const totalMem = containers.reduce((sum, c) => sum + (Number.isFinite(c.memory_used_mb) ? c.memory_used_mb : 0), 0);
  const sampledTime = liveSampledAt
    ? new Date(liveSampledAt).toLocaleTimeString(locale === "zh" ? "zh-CN" : "en-US", { hour12: false })
    : null;

  return (
    <div className="space-y-6">
      <PageHeader
        title={t("仪表盘", "Dashboard")}
        description={t("系统运行概览、快捷解析入口与近期任务动态。", "System overview, quick link parsing, and recent activity.")}
        actions={
          <Button variant="outline" size="sm" onClick={() => load()} disabled={loading}>
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
            {t("刷新", "Refresh")}
          </Button>
        }
      />

      {error && (
        <Alert variant="error">
          {t("无法获取系统数据：", "Failed to fetch overview: ")}
          {error}
        </Alert>
      )}

      {/* Quick Parse Bar */}
      <form
        onSubmit={handleQuickParse}
        className="flex flex-col sm:flex-row items-stretch sm:items-center gap-2 rounded-xl border border-border-default bg-bg-secondary p-2"
      >
        <div className="relative flex-1 min-w-0">
          <Link2 className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
          <input
            type="text"
            aria-label={t("快速解析链接", "Quick parse URL")}
            value={quickUrl}
            onChange={(e) => setQuickUrl(e.target.value)}
            placeholder={t("粘贴视频、图集链接或分享文案，按回车立即解析…", "Paste a video or image URL and press Enter to parse…")}
            className="h-10 sm:h-9 w-full rounded-lg border border-transparent bg-bg-elevated pl-9 pr-3 text-base sm:text-sm text-fg-primary placeholder:text-fg-muted/75 focus:border-border-default transition-colors"
          />
        </div>
        <Button type="submit" disabled={quickParsing || !quickUrl.trim()} className="shrink-0">
          <Search className="h-3.5 w-3.5" aria-hidden="true" />
          {quickParsing ? t("解析中…", "Parsing…") : t("快速解析", "Parse")}
        </Button>
      </form>

      {/* Unified KPI Metric Strip */}
      <div className="grid grid-cols-2 lg:grid-cols-4 divide-y lg:divide-y-0 lg:divide-x divide-border-subtle rounded-xl border border-border-default bg-bg-elevated overflow-hidden">
        <Link
          href="/parser/history"
          className="group p-4 sm:p-5 hover:bg-bg-secondary/60 transition-colors border-r border-border-subtle lg:border-r-0"
        >
          <div className="flex items-center justify-between text-xs text-fg-muted">
            <span>{t("今日解析", "Today Parses")}</span>
            <Search className="h-3.5 w-3.5 text-fg-muted group-hover:text-fg-primary transition-colors" aria-hidden="true" />
          </div>
          <div className="mt-2.5 text-2xl font-semibold tracking-tight text-fg-primary tabular-nums">
            {overview ? overview.today_parses : "—"}
          </div>
          <div className="mt-1 text-[11px] text-fg-muted flex items-center gap-1">
            <span>{t("查看历史记录", "View history")}</span>
            <ArrowRight className="h-3 w-3 opacity-0 -translate-x-1 group-hover:opacity-100 group-hover:translate-x-0 transition-all" aria-hidden="true" />
          </div>
        </Link>

        <Link href="/live/monitor" className="group p-4 sm:p-5 hover:bg-bg-secondary/60 transition-colors">
          <div className="flex items-center justify-between text-xs text-fg-muted">
            <span>{t("正在录制", "Active Recordings")}</span>
            <span className="inline-flex items-center gap-1.5">
              {overview && overview.active_recordings > 0 && (
                <span className="h-2 w-2 rounded-full bg-status-danger animate-pulse" aria-hidden="true" />
              )}
              <Video className="h-3.5 w-3.5 text-fg-muted group-hover:text-fg-primary transition-colors" aria-hidden="true" />
            </span>
          </div>
          <div className="mt-2.5 text-2xl font-semibold tracking-tight text-fg-primary tabular-nums">
            {overview ? overview.active_recordings : "—"}
          </div>
          <div className="mt-1 text-[11px] text-fg-muted flex items-center gap-1">
            <span>
              {overview && overview.active_recordings > 0
                ? t("录制进行中", "Recording live")
                : t("进入开播监控", "Open live monitor")}
            </span>
            <ArrowRight className="h-3 w-3 opacity-0 -translate-x-1 group-hover:opacity-100 group-hover:translate-x-0 transition-all" aria-hidden="true" />
          </div>
        </Link>

        <Link
          href="/media"
          className="group p-4 sm:p-5 hover:bg-bg-secondary/60 transition-colors border-r border-border-subtle lg:border-r-0"
        >
          <div className="flex items-center justify-between text-xs text-fg-muted">
            <span>{t("媒体库文件", "Media Files")}</span>
            <FolderOpen className="h-3.5 w-3.5 text-fg-muted group-hover:text-fg-primary transition-colors" aria-hidden="true" />
          </div>
          <div className="mt-2.5 text-2xl font-semibold tracking-tight text-fg-primary tabular-nums">
            {overview ? overview.total_media_files : "—"}
          </div>
          <div className="mt-1 text-[11px] text-fg-muted flex items-center gap-1">
            <span>{t("管理与在线播放", "Browse library")}</span>
            <ArrowRight className="h-3 w-3 opacity-0 -translate-x-1 group-hover:opacity-100 group-hover:translate-x-0 transition-all" aria-hidden="true" />
          </div>
        </Link>

        <Link href="/media" className="group p-4 sm:p-5 hover:bg-bg-secondary/60 transition-colors">
          <div className="flex items-center justify-between text-xs text-fg-muted">
            <span>{t("已用存储", "Storage Used")}</span>
            <HardDrive className="h-3.5 w-3.5 text-fg-muted group-hover:text-fg-primary transition-colors" aria-hidden="true" />
          </div>
          <div className="mt-2.5 text-2xl font-semibold tracking-tight text-fg-primary tabular-nums">
            {overview ? formatBytes(overview.storage_used_bytes) : "—"}
          </div>
          {overview && overview.disk_total_bytes ? (
            <div className="mt-1.5 space-y-1">
              <div className="h-1 w-full rounded-full bg-bg-subtle overflow-hidden">
                <div
                  className={cn(
                    "h-full rounded-full transition-all",
                    (diskPct || 0) >= 85 ? "bg-status-danger" : (diskPct || 0) >= 70 ? "bg-status-warning" : "bg-fg-primary/70"
                  )}
                  style={{ width: `${Math.max(3, diskPct || 0)}%` }}
                />
              </div>
              <div className="text-[11px] text-fg-muted truncate tabular-nums">
                {t(
                  `系统盘 ${formatBytes(overview.disk_used_bytes || 0)} / ${formatBytes(overview.disk_total_bytes)}`,
                  `System disk ${formatBytes(overview.disk_used_bytes || 0)} / ${formatBytes(overview.disk_total_bytes)}`
                )}
              </div>
              {overview.recordings_disk_total_bytes ? (
                <div className="text-[11px] text-fg-muted truncate tabular-nums">
                  {t(
                    `录制盘 ${formatBytes(overview.recordings_disk_used_bytes || 0)} / ${formatBytes(overview.recordings_disk_total_bytes)}`,
                    `Recordings disk ${formatBytes(overview.recordings_disk_used_bytes || 0)} / ${formatBytes(overview.recordings_disk_total_bytes)}`
                  )}
                </div>
              ) : null}
            </div>
          ) : (
            <div className="mt-1 text-[11px] text-fg-muted">{storageSummary}</div>
          )}
        </Link>
      </div>

      {/* Main Workspace Grid */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6 items-start">
        {/* Left 7 columns: Recent Tasks + Workers */}
        <div className="lg:col-span-7 space-y-6 min-w-0">
          <Card className="overflow-hidden">
            <CardHeader className="flex-row items-center justify-between space-y-0">
              <CardTitle>{t("近期任务", "Recent Tasks")}</CardTitle>
              <Link
                href="/tasks"
                className="inline-flex items-center gap-1 text-xs font-medium text-fg-muted hover:text-fg-primary transition-colors"
              >
                {t("任务中心", "All Tasks")}
                <ArrowRight className="h-3 w-3" aria-hidden="true" />
              </Link>
            </CardHeader>
            <CardContent className="p-0">
              {loading && tasks.length === 0 ? (
                <TableSkeleton rows={4} cols={4} />
              ) : tasks.length === 0 ? (
                <EmptyState
                  title={t("暂无任务记录", "No recent tasks")}
                  description={t("录制或上传网盘时，实时进度会显示在这里。", "Active recordings and uploads will appear here.")}
                />
              ) : (
                <div className="divide-y divide-border-subtle">
                  {tasks.map((task) => {
                    const isUploading = task.task_type === "upload" && task.status === "running";
                    const pct = Math.min(100, Math.max(0, Number.isFinite(task.progress) ? task.progress : 0));
                    const speed = formatSpeed(task.upload_speed_bps);
                    const prov = uploadProviderBadge(task.upload_provider);
                    return (
                      <div
                        key={`${task.task_type}-${task.id}`}
                        onClick={task.media_file_id ? () => router.push(`/media?file=${task.media_file_id}`) : undefined}
                        className={cn(
                          "px-4 py-3 sm:px-5 transition-colors",
                          task.media_file_id && "cursor-pointer hover:bg-bg-secondary/60"
                        )}
                      >
                        <div className="flex items-start justify-between gap-3">
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center gap-1.5 min-w-0">
                              <span className="text-sm font-medium text-fg-primary truncate">{task.title}</span>
                              {task.media_file_id && (
                                <ArrowUpRight className="h-3.5 w-3.5 shrink-0 text-fg-muted" aria-hidden="true" />
                              )}
                            </div>
                            <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-fg-muted">
                              <span className="font-mono text-[11px] text-fg-secondary">
                                {platformLabel(task.platform_code) || translateTaskType(task.task_type, locale)}
                              </span>
                              {task.file_name && <span className="font-mono truncate max-w-[220px]">{task.file_name}</span>}
                              {task.streamer_name && task.streamer_name !== task.title && (
                                <span className="truncate">{task.streamer_name}</span>
                              )}
                            </div>
                          </div>
                          <div className="flex flex-col items-end gap-1 shrink-0">
                            <TaskStatusBadge task={task} t={t} />
                            <span className="text-[11px] text-fg-muted tabular-nums">{formatDateTime(task.created_at)}</span>
                          </div>
                        </div>

                        {isUploading && (
                          <div className="mt-2.5 space-y-1">
                            <div className="flex items-center gap-2">
                              <div
                                className="h-1.5 flex-1 overflow-hidden rounded-full bg-bg-subtle"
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
                              <span className="text-[11px] font-medium text-fg-secondary tabular-nums">{Math.round(pct)}%</span>
                            </div>
                            <div className="flex items-center justify-between gap-2 text-[11px] tabular-nums">
                              <span className="inline-flex items-center gap-1 font-medium text-status-success">
                                <Upload className="h-3 w-3" aria-hidden="true" />
                                {speed || t("计算速度中…", "Measuring…")}
                                {prov ? <span className="text-fg-muted font-normal">· {prov}</span> : null}
                              </span>
                              {task.file_size_bytes && task.file_size_bytes > 0 ? (
                                <span className="text-fg-muted">
                                  {formatBytes(task.uploaded_bytes || Math.round((pct / 100) * task.file_size_bytes))} /{" "}
                                  {formatBytes(task.file_size_bytes)}
                                </span>
                              ) : null}
                            </div>
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
            </CardContent>
          </Card>

          <Card className="overflow-hidden">
            <CardHeader className="flex-row items-center justify-between space-y-0">
              <CardTitle>{t("服务节点", "Worker Nodes")}</CardTitle>
              <span className="text-xs text-fg-muted tabular-nums">
                {t(`在线 ${workers.length} 个`, `${workers.length} active`)}
              </span>
            </CardHeader>
            <CardContent className="p-0">
              {loading && workers.length === 0 ? (
                <TableSkeleton rows={3} cols={4} />
              ) : workers.length === 0 ? (
                <EmptyState
                  title={t("暂无在线工作节点", "No active workers")}
                  description={t("后端服务启动后会自动注册心跳。", "Worker nodes register automatically on startup.")}
                />
              ) : (
                <div className="divide-y divide-border-subtle">
                  {workers.map((w) => (
                    <div key={w.id} className="flex flex-col sm:flex-row sm:items-center justify-between gap-2 px-4 py-3 sm:px-5">
                      <div className="min-w-0">
                        <div className="flex items-center gap-2">
                          <span className="text-xs font-medium text-fg-primary">{translateWorkerType(w.worker_type, locale)}</span>
                          <span className="font-mono text-[11px] text-fg-muted truncate">{w.id}</span>
                        </div>
                        <div className="mt-0.5 text-[11px] text-fg-muted tabular-nums">
                          {t("最近心跳：", "Heartbeat: ")}
                          {formatDateTime(w.last_heartbeat_at)}
                        </div>
                      </div>
                      <div className="flex items-center justify-between sm:justify-end gap-3 shrink-0">
                        <span className="text-xs text-fg-secondary tabular-nums">
                          {t("并发 ", "Load ")}
                          {w.active_tasks} / {w.max_concurrency <= 0 ? t("不限", "∞") : w.max_concurrency}
                        </span>
                        <StatusBadge status={w.status} />
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </CardContent>
          </Card>
        </div>

        {/* Right 5 columns: Quick Shortcuts + Runtime & Containers */}
        <div className="lg:col-span-5 space-y-6 min-w-0">
          <div className="grid grid-cols-2 gap-2.5">
            {[
              { href: "/live/rooms", label: t("添加直播间", "Live Rooms"), desc: t("管理自动录播", "Manage rooms"), icon: Tv },
              { href: "/live/monitor", label: t("开播监控", "Live Monitor"), desc: t("实时直播状态", "Live status"), icon: Activity },
              { href: "/media", label: t("媒体库", "Media Library"), desc: t("播放与转存", "Play & sync"), icon: FolderOpen },
              { href: "/settings", label: t("系统设置", "Settings"), desc: t("存储与密钥", "Storage & keys"), icon: Settings },
            ].map((item) => {
              const Icon = item.icon;
              return (
                <Link
                  key={item.href}
                  href={item.href}
                  className="group flex items-start gap-2.5 rounded-xl border border-border-default bg-bg-elevated p-3.5 hover:bg-bg-secondary/70 hover:border-fg-muted/40 transition-colors"
                >
                  <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-bg-secondary text-fg-secondary group-hover:text-fg-primary transition-colors">
                    <Icon className="h-4 w-4" aria-hidden="true" />
                  </div>
                  <div className="min-w-0">
                    <div className="text-xs font-semibold text-fg-primary truncate">{item.label}</div>
                    <div className="text-[11px] text-fg-muted truncate mt-0.5">{item.desc}</div>
                  </div>
                </Link>
              );
            })}
          </div>

          <Card>
            <CardHeader className="flex-row items-center justify-between space-y-0">
              <CardTitle>{t("系统运行状态", "System Runtime")}</CardTitle>
              {containers.length > 0 && (
                <span
                  className="inline-flex items-center gap-1.5 text-[11px] font-medium text-status-success"
                  title={sampledTime ? t(`实时刷新 · ${sampledTime}`, `Live · ${sampledTime}`) : t("每 3 秒刷新", "Updates every 3s")}
                >
                  <span className="h-1.5 w-1.5 rounded-full bg-status-success animate-pulse" aria-hidden="true" />
                  {t("实时监控", "Live")}
                </span>
              )}
            </CardHeader>
            <CardContent className="space-y-4">
              <div className="grid grid-cols-2 gap-3 rounded-lg bg-bg-secondary p-3 text-xs">
                <div>
                  <div className="text-fg-muted">{t("连续运行", "Uptime")}</div>
                  <div className="mt-1 font-semibold text-fg-primary tabular-nums">
                    {liveUptime !== null
                      ? formatDuration(liveUptime)
                      : overview?.runtime
                      ? formatDuration(overview.runtime.uptime_seconds)
                      : "—"}
                  </div>
                </div>
                <div>
                  <div className="text-fg-muted">{t("默认存储", "Storage")}</div>
                  <div className="mt-1 font-semibold text-fg-primary truncate">{storageSummary}</div>
                </div>
              </div>

              {containers.length > 0 && (
                <div className="space-y-2.5">
                  <div className="flex items-center justify-between text-xs text-fg-muted">
                    <span className="font-medium text-fg-secondary">
                      {t(`容器资源 (${containers.length})`, `Containers (${containers.length})`)}
                    </span>
                    <span className="tabular-nums text-[11px]">
                      CPU {totalCPU.toFixed(1)}% ·{" "}
                      {totalMem >= 1024 ? `${(totalMem / 1024).toFixed(2)} GB` : `${totalMem.toFixed(0)} MB`}
                    </span>
                  </div>

                  <div className="space-y-2.5">
                    {containers.map((c) => {
                      const label = CONTAINER_LABELS[c.service]
                        ? locale === "zh"
                          ? CONTAINER_LABELS[c.service].zh
                          : CONTAINER_LABELS[c.service].en
                        : c.service;
                      const cpu = Number.isFinite(c.cpu_percent) ? c.cpu_percent : 0;
                      const mem = Number.isFinite(c.memory_used_mb) ? c.memory_used_mb : 0;
                      const limit = Number.isFinite(c.memory_limit_mb) && c.memory_limit_mb > 0 ? c.memory_limit_mb : 0;
                      const memPct = limit > 0 ? Math.min(100, Math.max(2, (mem / limit) * 100)) : 0;
                      const isRunning = c.state === "running";
                      return (
                        <div key={c.name || c.service} className="space-y-1">
                          <div className="flex items-center justify-between gap-2 text-xs">
                            <span className="flex items-center gap-1.5 min-w-0 text-fg-secondary truncate">
                              <span
                                className={cn(
                                  "h-1.5 w-1.5 rounded-full shrink-0",
                                  isRunning ? "bg-emerald-500" : "bg-amber-500"
                                )}
                                aria-hidden="true"
                              />
                              <span className="truncate">{label}</span>
                            </span>
                            <div className="flex items-center gap-2 shrink-0 tabular-nums text-[11px]">
                              <span className={cpu >= 50 ? "font-medium text-status-warning" : "text-fg-muted"}>
                                {cpu.toFixed(1)}%
                              </span>
                              <span className="w-[62px] text-right font-medium text-fg-primary">
                                {mem.toFixed(0)} MB
                              </span>
                            </div>
                          </div>
                          {limit > 0 && (
                            <div className="h-1 w-full overflow-hidden rounded-full bg-bg-subtle">
                              <div
                                className={cn(
                                  "h-full rounded-full transition-all duration-500",
                                  memPct >= 85
                                    ? "bg-status-danger"
                                    : memPct >= 65
                                    ? "bg-status-warning"
                                    : "bg-fg-primary/55"
                                )}
                                style={{ width: `${memPct}%` }}
                              />
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                </div>
              )}
            </CardContent>
          </Card>
        </div>
      </div>
    </div>
  );
}
