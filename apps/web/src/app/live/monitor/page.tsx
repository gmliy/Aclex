"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";
import { Activity, Plus, Radio, RefreshCw, Search, Square, Tv, Video } from "lucide-react";
import { apiFetch, subscribeTaskEvents } from "@/lib/api";
import { cn, formatBytes, formatDateTime, formatDuration } from "@/lib/utils";
import {
  Alert,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  EmptyState,
  Input,
  PageHeader,
  SegmentedTabs,
  Select,
  StatusBadge,
  TableSkeleton,
} from "@/components/ui/primitives";
import { platformLabel, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { AuthorLink } from "@/components/ui/author-link";

interface LiveRoom {
  id: string;
  platform_code: string;
  room_id: string;
  room_url?: string;
  streamer_name?: string;
  room_title?: string;
  avatar_url?: string;
  monitor_enabled: boolean;
  auto_record: boolean;
  check_interval_seconds: number;
  live_status: string;
  last_checked_at?: string;
  next_check_at?: string;
  last_error?: string;
}

interface ActiveRecording {
  id: string;
  live_room_id: string;
  status: string;
  stage?: string;
  stream_title?: string;
  duration_seconds: number;
  file_size_bytes: number;
  reconnect_count: number;
  started_at?: string;
}

function isCapturingRec(rec?: ActiveRecording): boolean {
  return Boolean(rec && rec.stage !== "finalizing" && rec.stage !== "stopping");
}

type MonitorFilter = "all" | "recording" | "live" | "offline" | "error";

export default function LiveMonitorPage() {
  const { t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("live_monitor", "grid");
  const [rooms, setRooms] = useState<LiveRoom[]>([]);
  const [statusFilter, setStatusFilter] = useState<MonitorFilter>("all");
  const [filterPlatform, setFilterPlatform] = useState("");
  const [searchText, setSearchText] = useState("");
  const [activeRecMap, setActiveRecMap] = useState<Record<string, ActiveRecording>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [checkingId, setCheckingId] = useState<string | null>(null);
  const [startingId, setStartingId] = useState<string | null>(null);
  const [stoppingId, setStoppingId] = useState<string | null>(null);
  const [batchChecking, setBatchChecking] = useState(false);
  const [boostPollUntil, setBoostPollUntil] = useState(0);
  const abortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);
  const stoppedSessionIdsRef = useRef<Set<string>>(new Set());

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
      const [res, recRes] = await Promise.all([
        apiFetch<LiveRoom[]>("/api/v1/live/rooms", { signal: controller.signal }),
        apiFetch<ActiveRecording[]>("/api/v1/recordings?status=pending,queued,running,retrying&page=1&page_size=100", {
          signal: controller.signal,
        }).catch(() => ({ data: [] as ActiveRecording[] })),
      ]);
      if (controller.signal.aborted) return;
      setRooms(res.data || []);
      const map: Record<string, ActiveRecording> = {};
      const stillActiveIds = new Set<string>();
      for (const rec of recRes.data || []) {
        if (rec.status === "pending" || rec.status === "running" || rec.status === "queued" || rec.status === "retrying") {
          stillActiveIds.add(rec.id);
          const stage =
            rec.stage === "finalizing" || rec.stage === "stopping"
              ? rec.stage
              : stoppedSessionIdsRef.current.has(rec.id)
              ? "stopping"
              : rec.stage;
          if (rec.stage === "finalizing") {
            stoppedSessionIdsRef.current.delete(rec.id);
          }
          const existing = map[rec.live_room_id];
          if (!existing || (existing.stage === "finalizing" && stage !== "finalizing")) {
            map[rec.live_room_id] = { ...rec, stage };
          }
        }
      }
      for (const sid of Array.from(stoppedSessionIdsRef.current)) {
        if (!stillActiveIds.has(sid)) stoppedSessionIdsRef.current.delete(sid);
      }
      setActiveRecMap(map);
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载监控列表失败", "Failed to load monitored rooms"));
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

  useEffect(() => {
    return subscribeTaskEvents((ev) => {
      if (ev.task_type === "live_monitor" || ev.task_type === "recording") {
        loadRef.current(true);
      }
    });
  }, []);

  const hasActiveRec = Object.keys(activeRecMap).length > 0;
  const isBoostPolling = boostPollUntil > Date.now();
  useEffect(() => {
    if (!hasActiveRec && !isBoostPolling && rooms.length === 0) return;
    const intervalMs = isBoostPolling ? 2000 : hasActiveRec ? 3500 : 8000;
    const timer = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      loadRef.current(true);
      if (boostPollUntil > 0 && Date.now() >= boostPollUntil) {
        setBoostPollUntil(0);
      }
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [hasActiveRec, isBoostPolling, boostPollUntil, rooms.length]);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") loadRef.current(true);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);

  const checkNow = async (room: LiveRoom) => {
    if (checkingId === room.id) return;
    setCheckingId(room.id);
    try {
      await apiFetch(`/api/v1/live/rooms/${room.id}/check`, { method: "POST" });
      toast.info(t(`已提交「${room.streamer_name || room.room_id}」开播检测。`, `Check queued for ${room.streamer_name || room.room_id}.`));
      setBoostPollUntil(Date.now() + 18000);
      void load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("触发开播检测失败", "Failed to trigger live check"));
    } finally {
      setCheckingId(null);
    }
  };

  const batchCheckAll = async () => {
    if (batchChecking || filteredRooms.length === 0) return;
    setBatchChecking(true);
    let ok = 0;
    for (const r of filteredRooms) {
      try {
        await apiFetch(`/api/v1/live/rooms/${r.id}/check`, { method: "POST" });
        ok++;
      } catch {
        // continue
      }
    }
    setBatchChecking(false);
    setBoostPollUntil(Date.now() + 20000);
    toast.success(t(`已批量触发 ${ok} 个直播间的开播检测。`, `Queued checks for ${ok} rooms.`));
    void load(true);
  };

  const startRec = async (room: LiveRoom) => {
    if (startingId === room.id) return;
    setStartingId(room.id);
    try {
      await apiFetch<{ id: string }>("/api/v1/recordings", {
        method: "POST",
        body: JSON.stringify({ live_room_id: room.id, stream_quality: "best", output_format: "mp4" }),
      });
      toast.info(t(`已提交「${room.streamer_name || room.room_id}」录制请求，正在连接直播流…`, `Recording requested for ${room.streamer_name || room.room_id}…`));
      setBoostPollUntil(Date.now() + 20000);
      void load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("启动录制失败", "Failed to start recording"));
    } finally {
      setStartingId(null);
    }
  };

  const stopRec = async (room: LiveRoom, sessionId: string) => {
    if (stoppingId === sessionId) return;
    setStoppingId(sessionId);
    try {
      const stopRes = await apiFetch<{ stopped?: string; stage?: string }>(`/api/v1/recordings/${sessionId}/stop`, { method: "POST" });
      if (stopRes.data?.stage === "cancelled") {
        setActiveRecMap((prev) => {
          const next = { ...prev };
          delete next[room.id];
          return next;
        });
      } else {
        const nextStage = stopRes.data?.stage === "finalizing" ? "finalizing" : "stopping";
        if (nextStage === "stopping") {
          stoppedSessionIdsRef.current.add(sessionId);
        }
        setActiveRecMap((prev) => {
          const cur = prev[room.id];
          if (!cur || cur.id !== sessionId) return prev;
          return { ...prev, [room.id]: { ...cur, stage: nextStage } };
        });
      }
      if (room.monitor_enabled || room.auto_record) {
        await apiFetch(`/api/v1/live/rooms/${room.id}`, {
          method: "PATCH",
          body: JSON.stringify({ monitor_enabled: false, auto_record: false }),
        });
        setRooms((prev) =>
          prev.map((item) =>
            item.id === room.id ? { ...item, monitor_enabled: false, auto_record: false } : item
          )
        );
      }
      setBoostPollUntil(Date.now() + 20000);
      toast.success(t("已停止录制，正在自动合并保存为 MP4。", "Recording stopped; remuxing to MP4."));
      void load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("停止录制失败", "Failed to stop recording"));
    } finally {
      setStoppingId(null);
    }
  };

  const stats = useMemo(() => {
    let recording = 0;
    let live = 0;
    let offline = 0;
    let errCount = 0;
    let monitored = 0;
    let totalRecBytes = 0;
    for (const r of rooms) {
      if (r.monitor_enabled) monitored++;
      const rec = activeRecMap[r.id];
      if (isCapturingRec(rec)) {
        recording++;
        totalRecBytes += rec.file_size_bytes || 0;
      }
      if (r.live_status === "live") live++;
      else if (r.live_status === "check_failed") errCount++;
      else offline++;
    }
    return { all: rooms.length, monitored, recording, live, offline, errCount, totalRecBytes };
  }, [rooms, activeRecMap]);

  const filteredRooms = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return rooms
      .filter((r) => {
        if (statusFilter === "recording" && !activeRecMap[r.id]) return false;
        if (statusFilter === "live" && r.live_status !== "live") return false;
        if (statusFilter === "offline" && (r.live_status === "live" || r.live_status === "check_failed")) return false;
        if (statusFilter === "error" && r.live_status !== "check_failed") return false;
        if (filterPlatform && r.platform_code !== filterPlatform) return false;
        if (!q) return true;
        return [r.streamer_name, r.room_id, r.room_title]
          .filter(Boolean)
          .some((v) => String(v).toLowerCase().includes(q));
      })
      .sort((a, b) => {
        const aScore = activeRecMap[a.id] ? 2 : a.live_status === "live" ? 1 : 0;
        const bScore = activeRecMap[b.id] ? 2 : b.live_status === "live" ? 1 : 0;
        return bScore - aScore;
      });
  }, [rooms, statusFilter, activeRecMap, filterPlatform, searchText]);

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("开播监控", "Live Monitor")}
        description={t(
          "实时追踪关注主播的开播状态与录制进度，支持一键检测与快速启停。",
          "Monitor live availability and active recordings in real time."
        )}
        actions={
          <>
            <Link
              href="/live/rooms"
              className="inline-flex items-center justify-center gap-1.5 rounded-lg font-medium transition-colors bg-bg-elevated text-fg-primary hover:bg-bg-secondary border border-border-default min-h-[38px] sm:min-h-0 sm:h-8 px-3 sm:px-2.5 text-xs"
            >
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              {t("管理房间", "Rooms")}
            </Link>
            <ViewModeToggle value={viewMode} onChange={setViewMode} />
            <Button
              variant="outline"
              size="sm"
              onClick={batchCheckAll}
              disabled={loading || batchChecking || filteredRooms.length === 0}
            >
              <Radio className={`h-3.5 w-3.5 ${batchChecking ? "animate-pulse" : ""}`} aria-hidden="true" />
              {t("全部检测", "Check All")}
            </Button>
            <Button variant="outline" size="sm" onClick={() => load()} disabled={loading}>
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
              {t("刷新", "Refresh")}
            </Button>
          </>
        }
      />

      {error && <Alert variant="error">{error}</Alert>}

      {/* Unified Clickable Summary Strip */}
      <div className="grid grid-cols-3 divide-x divide-border-subtle rounded-xl border border-border-default bg-bg-elevated overflow-hidden">
        <button
          type="button"
          onClick={() => setStatusFilter(statusFilter === "recording" ? "all" : "recording")}
          className={cn(
            "p-3.5 sm:p-4 text-left transition-colors hover:bg-bg-secondary/60",
            statusFilter === "recording" && "bg-bg-secondary"
          )}
        >
          <div className="flex items-center justify-between gap-2 text-xs text-fg-muted">
            <span className="truncate">{t("正在录制", "Recording")}</span>
            <Video className={cn("h-3.5 w-3.5 shrink-0", stats.recording > 0 ? "text-status-danger" : "text-fg-muted")} aria-hidden="true" />
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="text-xl sm:text-2xl font-semibold tabular-nums text-fg-primary">{stats.recording}</span>
            {stats.totalRecBytes > 0 && (
              <span className="text-[11px] text-fg-muted tabular-nums truncate">{formatBytes(stats.totalRecBytes)}</span>
            )}
          </div>
        </button>

        <button
          type="button"
          onClick={() => setStatusFilter(statusFilter === "live" ? "all" : "live")}
          className={cn(
            "p-3.5 sm:p-4 text-left transition-colors hover:bg-bg-secondary/60",
            statusFilter === "live" && "bg-bg-secondary"
          )}
        >
          <div className="flex items-center justify-between gap-2 text-xs text-fg-muted">
            <span className="truncate">{t("正在直播", "Live Now")}</span>
            <Activity className={cn("h-3.5 w-3.5 shrink-0", stats.live > 0 ? "text-status-success" : "text-fg-muted")} aria-hidden="true" />
          </div>
          <div className="mt-1.5 text-xl sm:text-2xl font-semibold tabular-nums text-fg-primary">{stats.live}</div>
        </button>

        <button
          type="button"
          onClick={() => setStatusFilter("all")}
          className={cn(
            "p-3.5 sm:p-4 text-left transition-colors hover:bg-bg-secondary/60",
            statusFilter === "all" && "bg-bg-secondary"
          )}
        >
          <div className="flex items-center justify-between gap-2 text-xs text-fg-muted">
            <span className="truncate">{t("监控房间", "Monitored")}</span>
            <Tv className="h-3.5 w-3.5 shrink-0 text-fg-muted" aria-hidden="true" />
          </div>
          <div className="mt-1.5 flex items-baseline gap-1">
            <span className="text-xl sm:text-2xl font-semibold tabular-nums text-fg-primary">{stats.monitored}</span>
            <span className="text-xs text-fg-muted tabular-nums">/ {stats.all}</span>
          </div>
        </button>
      </div>

      {/* Filter & Search Row */}
      <div className="flex flex-col lg:flex-row lg:items-center justify-between gap-3">
        <SegmentedTabs
          value={statusFilter}
          onChange={setStatusFilter}
          items={[
            { id: "all", label: t("全部", "All"), count: stats.all },
            {
              id: "recording",
              label: t("录制中", "Recording"),
              count: stats.recording,
              dot: stats.recording > 0 ? "bg-status-danger animate-pulse" : undefined,
            },
            {
              id: "live",
              label: t("直播中", "Live"),
              count: stats.live,
              dot: stats.live > 0 ? "bg-status-success" : undefined,
            },
            { id: "offline", label: t("未开播", "Offline"), count: stats.offline },
            { id: "error", label: t("异常", "Error"), count: stats.errCount },
          ]}
        />

        <div className="flex flex-col sm:flex-row gap-2.5 lg:w-auto">
          <div className="relative flex-1 sm:w-56">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
            <Input
              aria-label={t("搜索主播", "Search streamer")}
              className="pl-9"
              placeholder={t("搜索主播名或标题…", "Search streamer or title…")}
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
            />
          </div>
          <Select
            aria-label={t("平台筛选", "Platform filter")}
            className="w-full sm:w-36 shrink-0"
            value={filterPlatform}
            onChange={(e) => setFilterPlatform(e.target.value)}
          >
            <option value="">{t("全部平台", "All Platforms")}</option>
            <option value="douyin">{t("抖音", "Douyin")}</option>
            <option value="kuaishou">{t("快手", "Kuaishou")}</option>
            <option value="bilibili">Bilibili</option>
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
          </Select>
        </div>
      </div>

      {loading && rooms.length === 0 ? (
        <Card>
          <TableSkeleton rows={4} cols={5} />
        </Card>
      ) : filteredRooms.length === 0 ? (
        <Card>
          <EmptyState
            icon={Activity}
            title={
              rooms.length === 0
                ? t("还没有配置监控直播间", "No monitored rooms yet")
                : statusFilter === "recording"
                ? t("当前没有正在录制的直播", "No active recordings right now")
                : t("没有符合条件的直播间", "No rooms match your filter")
            }
            description={
              rooms.length === 0
                ? t("先前往「直播间管理」添加主播链接。", "Add a streamer in Live Rooms first.")
                : t("可以切换到「全部」查看所有监控房间。", "Switch to All to see every monitored room.")
            }
            action={
              rooms.length === 0 ? (
                <Link
                  href="/live/rooms"
                  className="inline-flex items-center gap-1.5 rounded-lg bg-action-primary text-action-primary-fg px-3.5 py-2 text-xs font-medium hover:bg-action-primary-hover transition-colors"
                >
                  <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                  {t("去添加直播间", "Add Live Room")}
                </Link>
              ) : undefined
            }
          />
        </Card>
      ) : viewMode === "grid" ? (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
          {filteredRooms.map((r) => {
            const activeRec = activeRecMap[r.id];
            return (
              <Card
                key={r.id}
                className={cn(
                  "flex flex-col justify-between hover:border-fg-muted/50",
                  activeRec && "border-status-danger-border"
                )}
              >
                <CardHeader className="flex-row items-center justify-between gap-2 space-y-0 py-3">
                  <div className="min-w-0 flex-1">
                    <AuthorLink
                      name={r.streamer_name || r.room_id}
                      platformCode={r.platform_code}
                      authorUrl={r.room_url}
                      authorId={r.room_id}
                      avatarProxyPath={r.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(r.id)}/avatar` : undefined}
                      subtitle={`${platformLabel(r.platform_code)} · ${t(`每 ${r.check_interval_seconds} 秒`, `every ${r.check_interval_seconds}s`)}`}
                      variant="header"
                      statusDot={isCapturingRec(activeRec) ? "recording" : r.live_status === "live" ? "live" : "none"}
                    />
                  </div>
                  <div className="flex items-center gap-1 shrink-0">
                    {activeRec &&
                      (activeRec.stage === "finalizing" ? (
                        <StatusBadge status="finalizing" label={t("合并保存中", "Merging")} />
                      ) : activeRec.stage === "stopping" ? (
                        <StatusBadge status="stopping" label={t("停止中", "Stopping")} />
                      ) : (
                        <StatusBadge status="recording" label={t("录制中", "REC")} />
                      ))}
                    <StatusBadge status={r.live_status} />
                  </div>
                </CardHeader>
                <CardContent className="flex-1 flex flex-col justify-between space-y-3 text-xs text-fg-secondary pt-3.5">
                  <div className="space-y-2">
                    <div className="truncate">
                      <span className="text-fg-muted">{t("标题：", "Title: ")}</span>
                      <span className="text-fg-primary">{r.room_title || "—"}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2 text-[11px] text-fg-muted tabular-nums">
                      <div>
                        <div>{t("上次检测", "Last Check")}</div>
                        <div className="text-fg-secondary mt-0.5 truncate">{formatDateTime(r.last_checked_at)}</div>
                      </div>
                      <div>
                        <div>{t("下次检测", "Next Check")}</div>
                        <div className="text-fg-secondary mt-0.5 truncate">{formatDateTime(r.next_check_at)}</div>
                      </div>
                    </div>

                    {r.last_error && (
                      <div className="rounded-lg border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-status-danger break-words">
                        {r.last_error}
                      </div>
                    )}

                    {activeRec && (
                      <div
                        className={cn(
                          "rounded-lg border p-3 space-y-2",
                          activeRec.stage === "finalizing"
                            ? "border-status-info-border bg-status-info-bg/40"
                            : activeRec.stage === "stopping"
                            ? "border-status-warning-border bg-status-warning-bg/40"
                            : "border-status-danger-border bg-status-danger-bg/40"
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span
                            className={cn(
                              "inline-flex items-center gap-1.5 font-medium",
                              activeRec.stage === "finalizing"
                                ? "text-status-info"
                                : activeRec.stage === "stopping"
                                ? "text-status-warning"
                                : "text-status-danger"
                            )}
                          >
                            <span
                              className={cn(
                                "h-2 w-2 rounded-full animate-pulse",
                                activeRec.stage === "finalizing"
                                  ? "bg-status-info"
                                  : activeRec.stage === "stopping"
                                  ? "bg-status-warning"
                                  : "bg-status-danger"
                              )}
                              aria-hidden="true"
                            />
                            {activeRec.stage === "finalizing"
                              ? t("已停止，正在合并保存 MP4", "Stopped, merging MP4")
                              : activeRec.stage === "stopping"
                              ? t("正在停止录制", "Stopping recording")
                              : t("正在录制", "Recording")}
                          </span>
                          <span className="tabular-nums font-mono font-medium text-fg-primary">
                            {formatDuration(activeRec.duration_seconds)} · {formatBytes(activeRec.file_size_bytes)}
                          </span>
                        </div>
                        <div className="text-[11px] text-fg-muted tabular-nums">
                          {t("开始于 ", "Started ")}
                          {formatDateTime(activeRec.started_at)}
                          {activeRec.reconnect_count > 0
                            ? ` · ${t(`重连 ${activeRec.reconnect_count} 次`, `${activeRec.reconnect_count} reconnects`)}`
                            : ""}
                        </div>
                        {activeRec.stage === "finalizing" || activeRec.stage === "stopping" ? (
                          <Button variant="outline" size="sm" className="w-full" disabled>
                            {activeRec.stage === "finalizing" ? t("合并保存中…", "Merging…") : t("停止中…", "Stopping…")}
                          </Button>
                        ) : (
                          <Button
                            variant="danger"
                            size="sm"
                            className="w-full"
                            disabled={stoppingId === activeRec.id}
                            onClick={() => stopRec(r, activeRec.id)}
                          >
                            <Square className="h-3.5 w-3.5" aria-hidden="true" />
                            {stoppingId === activeRec.id ? t("停止中…", "Stopping…") : t("停止录制", "Stop Recording")}
                          </Button>
                        )}
                      </div>
                    )}
                  </div>

                  <div className={cn("grid gap-2 pt-2 border-t border-border-subtle", activeRec ? "grid-cols-1" : "grid-cols-2")}>
                    <Button variant="outline" size="sm" disabled={checkingId === r.id} onClick={() => checkNow(r)}>
                      <Radio className={`h-3.5 w-3.5 ${checkingId === r.id ? "animate-pulse" : ""}`} aria-hidden="true" />
                      {checkingId === r.id ? t("检测中…", "Checking…") : t("立即检测", "Check Now")}
                    </Button>
                    {!activeRec && (
                      <Button
                        variant={r.live_status === "live" ? "primary" : "outline"}
                        size="sm"
                        disabled={startingId === r.id}
                        onClick={() => startRec(r)}
                      >
                        <Video className="h-3.5 w-3.5" aria-hidden="true" />
                        {startingId === r.id ? t("启动中…", "Starting…") : t("开始录制", "Record")}
                      </Button>
                    )}
                  </div>
                </CardContent>
              </Card>
            );
          })}
        </div>
      ) : (
        <Card className="overflow-hidden">
          <CardContent className="p-0">
            <div className="md:hidden divide-y divide-border-subtle">
              {filteredRooms.map((r) => {
                const activeRec = activeRecMap[r.id];
                return (
                  <div key={r.id} className="p-4 space-y-2.5">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0 flex-1">
                        <AuthorLink
                          name={r.streamer_name || r.room_id}
                          platformCode={r.platform_code}
                          authorUrl={r.room_url}
                          authorId={r.room_id}
                          avatarProxyPath={r.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(r.id)}/avatar` : undefined}
                          subtitle={`${platformLabel(r.platform_code)} · ${r.room_title || "—"}`}
                          variant="header"
                          size="sm"
                          statusDot={isCapturingRec(activeRec) ? "recording" : r.live_status === "live" ? "live" : "none"}
                        />
                      </div>
                      <div className="flex items-center gap-1 shrink-0">
                        {activeRec &&
                          (activeRec.stage === "finalizing" ? (
                            <StatusBadge status="finalizing" label={t("合并保存中", "Merging")} />
                          ) : activeRec.stage === "stopping" ? (
                            <StatusBadge status="stopping" label={t("停止中", "Stopping")} />
                          ) : (
                            <StatusBadge status="recording" label={t("录制中", "REC")} />
                          ))}
                        <StatusBadge status={r.live_status} />
                      </div>
                    </div>
                    {activeRec && (
                      <div
                        className={cn(
                          "flex items-center justify-between rounded-lg border px-3 py-2 text-xs tabular-nums",
                          activeRec.stage === "finalizing"
                            ? "border-status-info-border bg-status-info-bg/40"
                            : activeRec.stage === "stopping"
                            ? "border-status-warning-border bg-status-warning-bg/40"
                            : "border-status-danger-border bg-status-danger-bg/40"
                        )}
                      >
                        <span
                          className={cn(
                            "font-medium",
                            activeRec.stage === "finalizing"
                              ? "text-status-info"
                              : activeRec.stage === "stopping"
                              ? "text-status-warning"
                              : "text-status-danger"
                          )}
                        >
                          {activeRec.stage === "finalizing"
                            ? t("合并保存中", "Merging MP4")
                            : activeRec.stage === "stopping"
                            ? t("停止中", "Stopping")
                            : t("录制进度", "Recording")}
                        </span>
                        <span className="font-mono text-fg-primary">
                          {formatDuration(activeRec.duration_seconds)} · {formatBytes(activeRec.file_size_bytes)}
                        </span>
                      </div>
                    )}
                    <div className="flex items-center justify-between text-[11px] text-fg-muted tabular-nums">
                      <span>{t("上次：", "Last: ")}{formatDateTime(r.last_checked_at)}</span>
                      <span>{t(`每 ${r.check_interval_seconds}s`, `${r.check_interval_seconds}s`)}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      <Button variant="outline" size="sm" disabled={checkingId === r.id} onClick={() => checkNow(r)}>
                        <Radio className="h-3.5 w-3.5" aria-hidden="true" />
                        {checkingId === r.id ? t("检测中…", "Checking…") : t("立即检测", "Check")}
                      </Button>
                      {activeRec ? (
                        activeRec.stage === "finalizing" || activeRec.stage === "stopping" ? (
                          <Button variant="outline" size="sm" disabled>
                            {activeRec.stage === "finalizing" ? t("合并保存中…", "Merging…") : t("停止中…", "Stopping…")}
                          </Button>
                        ) : (
                          <Button variant="danger" size="sm" disabled={stoppingId === activeRec.id} onClick={() => stopRec(r, activeRec.id)}>
                            <Square className="h-3.5 w-3.5" aria-hidden="true" /> {t("停止录制", "Stop")}
                          </Button>
                        )
                      ) : (
                        <Button
                          variant={r.live_status === "live" ? "primary" : "outline"}
                          size="sm"
                          disabled={startingId === r.id}
                          onClick={() => startRec(r)}
                        >
                          <Video className="h-3.5 w-3.5" aria-hidden="true" /> {t("开始录制", "Record")}
                        </Button>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
            <div className="hidden md:block overflow-x-auto">
              <table className="w-full text-sm">
                <thead>
                  <tr className="border-b border-border-subtle bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                    <th className="py-2.5 px-4 font-medium">{t("主播 / 直播标题", "Streamer / Title")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("平台", "Platform")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("直播状态", "Status")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("实时录制进度", "Active Recording")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("上次 / 下次检测", "Last / Next Check")}</th>
                    <th className="py-2.5 px-4 font-medium text-right">{t("操作", "Actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredRooms.map((r) => {
                    const activeRec = activeRecMap[r.id];
                    return (
                      <tr key={r.id} className="border-b border-border-subtle last:border-0 hover:bg-bg-secondary/60 transition-colors">
                        <td className="py-2.5 px-4 max-w-xs">
                          <AuthorLink
                            name={r.streamer_name || r.room_id}
                            platformCode={r.platform_code}
                            authorUrl={r.room_url}
                            authorId={r.room_id}
                            avatarProxyPath={r.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(r.id)}/avatar` : undefined}
                            subtitle={r.room_title || "—"}
                            variant="header"
                            size="sm"
                            statusDot={isCapturingRec(activeRec) ? "recording" : r.live_status === "live" ? "live" : "none"}
                          />
                          {r.last_error && <div className="text-[11px] text-status-danger truncate mt-1 pl-9">{r.last_error}</div>}
                        </td>
                        <td className="py-2.5 px-4 text-xs text-fg-secondary whitespace-nowrap">
                          <div>{platformLabel(r.platform_code)}</div>
                          <div className="text-[11px] text-fg-muted tabular-nums">{t(`每 ${r.check_interval_seconds}s`, `${r.check_interval_seconds}s`)}</div>
                        </td>
                        <td className="py-2.5 px-4">
                          <div className="flex flex-wrap items-center gap-1.5">
                            {activeRec &&
                              (activeRec.stage === "finalizing" ? (
                                <StatusBadge status="finalizing" label={t("合并保存中", "Merging")} />
                              ) : activeRec.stage === "stopping" ? (
                                <StatusBadge status="stopping" label={t("停止中", "Stopping")} />
                              ) : (
                                <StatusBadge status="recording" label={t("录制中", "REC")} />
                              ))}
                            <StatusBadge status={r.live_status} />
                          </div>
                        </td>
                        <td className="py-2.5 px-4 text-xs tabular-nums whitespace-nowrap">
                          {activeRec ? (
                            <div className="space-y-0.5">
                              <div
                                className={cn(
                                  "font-mono font-medium",
                                  activeRec.stage === "finalizing"
                                    ? "text-status-info"
                                    : activeRec.stage === "stopping"
                                    ? "text-status-warning"
                                    : "text-status-danger"
                                )}
                              >
                                {formatDuration(activeRec.duration_seconds)} · {formatBytes(activeRec.file_size_bytes)}
                              </div>
                              <div className="text-[11px] text-fg-muted">
                                {activeRec.stage === "finalizing"
                                  ? t("已停止，正在合并保存 MP4…", "Stopped, merging MP4…")
                                  : activeRec.stage === "stopping"
                                  ? t("正在停止录制…", "Stopping recording…")
                                  : formatDateTime(activeRec.started_at)}
                                {activeRec.stage !== "finalizing" && activeRec.stage !== "stopping" && activeRec.reconnect_count > 0
                                  ? ` · ${t(`重连 ${activeRec.reconnect_count}`, `${activeRec.reconnect_count} rec.`)}`
                                  : ""}
                              </div>
                            </div>
                          ) : (
                            <span className="text-fg-muted">—</span>
                          )}
                        </td>
                        <td className="py-2.5 px-4 text-xs text-fg-muted whitespace-nowrap tabular-nums">
                          <div>{formatDateTime(r.last_checked_at)}</div>
                          <div className="text-[11px] opacity-75">{formatDateTime(r.next_check_at)}</div>
                        </td>
                        <td className="py-2.5 px-4 text-right whitespace-nowrap space-x-1.5">
                          <Button variant="outline" size="sm" disabled={checkingId === r.id} onClick={() => checkNow(r)}>
                            <Radio className={`h-3.5 w-3.5 ${checkingId === r.id ? "animate-pulse" : ""}`} aria-hidden="true" />
                            {checkingId === r.id ? t("检测中", "Checking") : t("检测", "Check")}
                          </Button>
                          {activeRec ? (
                            activeRec.stage === "finalizing" || activeRec.stage === "stopping" ? (
                              <Button variant="outline" size="sm" disabled>
                                {activeRec.stage === "finalizing" ? t("合并中", "Merging") : t("停止中", "Stopping")}
                              </Button>
                            ) : (
                              <Button variant="danger" size="sm" disabled={stoppingId === activeRec.id} onClick={() => stopRec(r, activeRec.id)}>
                                <Square className="h-3.5 w-3.5" aria-hidden="true" />
                                {stoppingId === activeRec.id ? t("停止中", "Stopping") : t("停止", "Stop")}
                              </Button>
                            )
                          ) : (
                            <Button
                              variant={r.live_status === "live" ? "primary" : "outline"}
                              size="sm"
                              disabled={startingId === r.id}
                              onClick={() => startRec(r)}
                            >
                              <Video className="h-3.5 w-3.5" aria-hidden="true" />
                              {startingId === r.id ? t("启动中", "Starting") : t("录制", "Record")}
                            </Button>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </CardContent>
        </Card>
      )}
    </div>
  );
}
