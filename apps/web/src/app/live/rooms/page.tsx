"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Check,
  Copy,
  ExternalLink,
  Pencil,
  Plus,
  Radio,
  RefreshCw,
  Search,
  Square,
  Trash2,
  Tv,
  Video,
  X,
} from "lucide-react";
import { apiFetch, subscribeTaskEvents } from "@/lib/api";
import { cn, copyTextToClipboard, detectLivePlatformFromUrl, formatDateTime } from "@/lib/utils";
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
  SegmentedTabs,
  Select,
  StatusBadge,
  TableSkeleton,
  ToggleSwitch,
} from "@/components/ui/primitives";
import { platformLabel, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { AuthorLink } from "@/components/ui/author-link";

interface RoomRecordRules {
  skip_ai_snapshot?: boolean;
  target_dir?: string;
  schedule_start?: string;
  schedule_end?: string;
}

interface LiveRoom {
  id: string;
  platform_code: string;
  room_id: string;
  room_url: string;
  streamer_name?: string;
  room_title?: string;
  avatar_url?: string;
  monitor_enabled: boolean;
  auto_record: boolean;
  check_interval_seconds: number;
  record_rules?: RoomRecordRules;
  live_status: string;
  last_checked_at?: string;
  last_error?: string;
}

interface RecordingItem {
  id: string;
  live_room_id: string;
  status: string;
  stage?: string;
  error_message?: string;
}

interface ActiveRecInfo {
  id: string;
  stage?: string;
}

function isCapturingRec(rec?: ActiveRecInfo): boolean {
  return Boolean(rec && rec.stage !== "finalizing" && rec.stage !== "stopping");
}

type RoomStatusFilter = "all" | "recording" | "live" | "monitored" | "offline_err";

const INTERVAL_PRESETS = [30, 60, 120, 180, 300, 600] as const;

export default function LiveRoomsPage() {
  const { t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("live_rooms", "list");
  const [rooms, setRooms] = useState<LiveRoom[]>([]);
  const [statusFilter, setStatusFilter] = useState<RoomStatusFilter>("all");
  const [filterPlatform, setFilterPlatform] = useState("");
  const [searchText, setSearchText] = useState("");
  const [showAddForm, setShowAddForm] = useState(false);
  const [autoDetectedHint, setAutoDetectedHint] = useState<string | null>(null);
  const [activeRecMap, setActiveRecMap] = useState<Record<string, ActiveRecInfo>>({});
  const [loading, setLoading] = useState(true);
  const [platformCode, setPlatformCode] = useState("douyin");
  const [roomUrl, setRoomUrl] = useState("");
  const [streamerName, setStreamerName] = useState("");
  const [intervalSec, setIntervalSec] = useState("60");
  const [error, setError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<LiveRoom | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [editIntervalTarget, setEditIntervalTarget] = useState<LiveRoom | null>(null);
  const [editIntervalValue, setEditIntervalValue] = useState("");
  const [editScheduleStart, setEditScheduleStart] = useState("");
  const [editScheduleEnd, setEditScheduleEnd] = useState("");
  const [editTargetDir, setEditTargetDir] = useState("");
  const [editSkipAI, setEditSkipAI] = useState(false);
  const [editIntervalError, setEditIntervalError] = useState<string | null>(null);
  const [savingInterval, setSavingInterval] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [busyRoomId, setBusyRoomId] = useState<string | null>(null);
  const [checkingRoomId, setCheckingRoomId] = useState<string | null>(null);
  const [batchBusy, setBatchBusy] = useState(false);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [checkFeedback, setCheckFeedback] = useState<Record<string, { type: "live" | "offline" | "error"; text: string }>>({});
  const [boostPollUntil, setBoostPollUntil] = useState(0);
  const abortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);
  const stoppedSessionIdsRef = useRef<Set<string>>(new Set());
  const startedSessionIdsRef = useRef<Set<string>>(new Set());
  const initializedAddFormRef = useRef(false);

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
      const needsRecentFailed = startedSessionIdsRef.current.size > 0;
      const [res, activeRes, failedRes] = await Promise.all([
        apiFetch<LiveRoom[]>("/api/v1/live/rooms", { signal: controller.signal }),
        apiFetch<RecordingItem[]>("/api/v1/recordings?status=pending,queued,running,retrying&page=1&page_size=100", {
          signal: controller.signal,
        }).catch(() => ({ data: [] as RecordingItem[] })),
        needsRecentFailed
          ? apiFetch<RecordingItem[]>("/api/v1/recordings?status=failed&page=1&page_size=20", {
              signal: controller.signal,
            }).catch(() => ({ data: [] as RecordingItem[] }))
          : Promise.resolve({ data: [] as RecordingItem[] }),
      ]);
      if (controller.signal.aborted) return;
      const list = res.data || [];
      setRooms(list);
      if (!initializedAddFormRef.current) {
        initializedAddFormRef.current = true;
        if (list.length === 0) setShowAddForm(true);
      }
      const map: Record<string, ActiveRecInfo> = {};
      const stillActiveIds = new Set<string>();
      for (const rec of activeRes.data || []) {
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
            map[rec.live_room_id] = { id: rec.id, stage };
          }
        }
      }
      for (const rec of failedRes.data || []) {
        if (startedSessionIdsRef.current.has(rec.id)) {
          startedSessionIdsRef.current.delete(rec.id);
          const msg = rec.error_message || "";
          const isOffline = msg.toLowerCase().includes("offline") || msg.toLowerCase().includes("unavailable");
          toast.error(
            isOffline
              ? tRef.current("主播当前未开播，暂时无法录制。", "Streamer is offline right now.")
              : tRef.current(`录制启动失败：${msg || "未知错误"}`, `Recording failed: ${msg || "unknown error"}`)
          );
        }
      }
      for (const sid of Array.from(startedSessionIdsRef.current)) {
        if (!stillActiveIds.has(sid)) startedSessionIdsRef.current.delete(sid);
      }
      for (const sid of Array.from(stoppedSessionIdsRef.current)) {
        if (!stillActiveIds.has(sid)) stoppedSessionIdsRef.current.delete(sid);
      }
      setActiveRecMap(map);
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载直播间列表失败", "Failed to load rooms"));
      }
    } finally {
      if (abortRef.current === controller) {
        inFlightRef.current = false;
      }
      if (!controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, [toast]);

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
      if (ev.task_type === "recording" || ev.task_type === "live_monitor") {
        loadRef.current(true);
      }
    });
  }, []);

  const isBoostPolling = boostPollUntil > Date.now();
  const shouldPoll = rooms.some((r) => r.monitor_enabled) || Object.keys(activeRecMap).length > 0 || isBoostPolling;
  useEffect(() => {
    if (!shouldPoll) return;
    const intervalMs = isBoostPolling ? 2000 : 3500;
    const timer = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      loadRef.current(true);
      if (boostPollUntil > 0 && Date.now() >= boostPollUntil) {
        setBoostPollUntil(0);
      }
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [shouldPoll, isBoostPolling, boostPollUntil]);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") loadRef.current(true);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);

  useEffect(() => {
    if (!editIntervalTarget) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !savingInterval) {
        setEditIntervalTarget(null);
        setEditIntervalError(null);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [editIntervalTarget, savingInterval]);

  const openEditInterval = (room: LiveRoom) => {
    setEditIntervalTarget(room);
    setEditIntervalValue(String(room.check_interval_seconds || 60));
    setEditScheduleStart(room.record_rules?.schedule_start || "");
    setEditScheduleEnd(room.record_rules?.schedule_end || "");
    setEditTargetDir(room.record_rules?.target_dir || "");
    setEditSkipAI(Boolean(room.record_rules?.skip_ai_snapshot));
    setEditIntervalError(null);
  };

  const saveEditInterval = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editIntervalTarget || savingInterval) return;
    const parsed = parseInt(editIntervalValue.trim(), 10);
    if (!Number.isFinite(parsed) || parsed < 15 || parsed > 86400) {
      setEditIntervalError(t("请输入 15 到 86400 之间的秒数。", "Please enter a value between 15 and 86400 seconds."));
      return;
    }
    const hhmmRe = /^([01]\d|2[0-3]):[0-5]\d$/;
    const sStart = editScheduleStart.trim();
    const sEnd = editScheduleEnd.trim();
    if ((sStart && !sEnd) || (!sStart && sEnd)) {
      setEditIntervalError(t("监控时间段的开始与结束时间需同时填写或同时留空。", "Both start and end times are required for a schedule window, or leave both empty."));
      return;
    }
    if (sStart && (!hhmmRe.test(sStart) || !hhmmRe.test(sEnd))) {
      setEditIntervalError(t("监控时间格式需为 HH:MM（如 20:00）。", "Schedule time must use HH:MM format (e.g. 20:00)."));
      return;
    }
    const nextRules: RoomRecordRules = {
      skip_ai_snapshot: editSkipAI,
      target_dir: editTargetDir.trim(),
      schedule_start: sStart,
      schedule_end: sEnd,
    };
    setSavingInterval(true);
    setEditIntervalError(null);
    try {
      await apiFetch(`/api/v1/live/rooms/${editIntervalTarget.id}`, {
        method: "PATCH",
        body: JSON.stringify({
          check_interval_seconds: parsed,
          record_rules: nextRules,
        }),
      });
      const targetId = editIntervalTarget.id;
      const targetName = editIntervalTarget.streamer_name || editIntervalTarget.room_id;
      setRooms((prev) =>
        prev.map((item) =>
          item.id === targetId
            ? { ...item, check_interval_seconds: parsed, record_rules: nextRules }
            : item
        )
      );
      setEditIntervalTarget(null);
      toast.success(
        t(`已保存「${targetName}」的监控与录制规则`, `Saved monitoring & recording rules for ${targetName}`)
      );
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("保存房间配置失败", "Failed to save room settings"));
    } finally {
      setSavingInterval(false);
    }
  };

  const handleRoomUrlChange = (val: string) => {
    setRoomUrl(val);
    const detected = detectLivePlatformFromUrl(val);
    if (detected && detected !== platformCode) {
      setPlatformCode(detected);
      setAutoDetectedHint(platformLabel(detected));
    } else if (!val.trim()) {
      setAutoDetectedHint(null);
    }
  };

  const addRoom = async (e: React.FormEvent) => {
    e.preventDefault();
    if (submitting || !roomUrl.trim()) return;
    setSubmitting(true);
    try {
      const res = await apiFetch<LiveRoom>("/api/v1/live/rooms", {
        method: "POST",
        body: JSON.stringify({
          platform_code: platformCode,
          room_url: roomUrl.trim(),
          streamer_name: streamerName.trim() || undefined,
          check_interval_seconds: Math.max(15, parseInt(intervalSec, 10) || 60),
          auto_record: true,
          monitor_enabled: true,
        }),
      });
      setRoomUrl("");
      setStreamerName("");
      setAutoDetectedHint(null);
      setShowAddForm(false);
      if (statusFilter !== "all" && statusFilter !== "monitored") {
        setStatusFilter("all");
      }
      if (filterPlatform && filterPlatform !== platformCode) {
        setFilterPlatform("");
      }
      if (searchText.trim()) {
        setSearchText("");
      }
      if (res.data?.id) {
        const created = res.data;
        setRooms((prev) => [created, ...prev.filter((r) => r.id !== created.id)]);
      }
      setBoostPollUntil(Date.now() + 18000);
      toast.success(t("直播间已添加并自动开始检测。", "Live room added and live check started."));
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("添加直播间失败", "Failed to add live room"));
    } finally {
      setSubmitting(false);
    }
  };

  const toggleMonitor = async (room: LiveRoom) => {
    if (busyRoomId === room.id) return;
    setBusyRoomId(room.id);
    const next = !room.monitor_enabled;
    try {
      await apiFetch(`/api/v1/live/rooms/${room.id}`, {
        method: "PATCH",
        body: JSON.stringify({ monitor_enabled: next, auto_record: next }),
      });
      setRooms((prev) =>
        prev.map((item) => (item.id === room.id ? { ...item, monitor_enabled: next, auto_record: next } : item))
      );
      if (next) setBoostPollUntil(Date.now() + 15000);
      toast.success(
        next
          ? t(`已开启「${room.streamer_name || room.room_id}」自动监控录制`, `Auto monitor enabled for ${room.streamer_name || room.room_id}`)
          : t(`已关闭「${room.streamer_name || room.room_id}」自动监控录制`, `Auto monitor disabled for ${room.streamer_name || room.room_id}`)
      );
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("更新监控配置失败", "Failed to update live room"));
    } finally {
      setBusyRoomId(null);
    }
  };

  const triggerCheck = async (room: LiveRoom) => {
    const id = room.id;
    if (busyRoomId === id || checkingRoomId === id) return;
    setCheckingRoomId(id);
    setCheckFeedback((prev) => {
      const next = { ...prev };
      delete next[id];
      return next;
    });
    const prevCheckedAt = room.last_checked_at || "";
    try {
      await apiFetch(`/api/v1/live/rooms/${id}/check`, { method: "POST" });
      let updated: LiveRoom | undefined;
      for (let i = 0; i < 35; i++) {
        await new Promise((r) => window.setTimeout(r, 1000));
        const res = await apiFetch<LiveRoom[]>("/api/v1/live/rooms");
        const list = res.data || [];
        setRooms(list);
        const found = list.find((item) => item.id === id);
        if (found && found.last_checked_at && found.last_checked_at !== prevCheckedAt) {
          updated = found;
          break;
        }
      }
      if (updated) {
        if (updated.live_status === "live") {
          const titleSuffix = updated.room_title ? `（${updated.room_title}）` : "";
          const msg = t(`检测结果：当前正在直播${titleSuffix}`, `Result: Live now${titleSuffix}`);
          setCheckFeedback((prev) => ({ ...prev, [id]: { type: "live", text: msg } }));
          toast.success(`${updated.streamer_name || updated.room_id}：${t("正在直播", "Live now")}`);
        } else if (updated.live_status === "offline") {
          const msg = t("检测结果：当前未开播", "Result: Currently offline");
          setCheckFeedback((prev) => ({ ...prev, [id]: { type: "offline", text: msg } }));
          toast.info(`${updated.streamer_name || updated.room_id}：${t("未开播", "Offline")}`);
        } else {
          const msg = t(
            `检测失败：${updated.last_error || "暂无法获取直播状态"}`,
            `Check failed: ${updated.last_error || "unable to fetch live status"}`
          );
          setCheckFeedback((prev) => ({ ...prev, [id]: { type: "error", text: msg } }));
          toast.error(msg);
        }
      } else {
        setCheckFeedback((prev) => ({
          ...prev,
          [id]: {
            type: "offline",
            text: t("检测请求已提交，结果稍后自动更新。", "Check queued; status will update shortly."),
          },
        }));
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("提交开播检测失败", "Failed to queue live status check");
      setCheckFeedback((prev) => ({ ...prev, [id]: { type: "error", text: msg } }));
      toast.error(msg);
    } finally {
      setCheckingRoomId(null);
    }
  };

  const batchCheckFiltered = async () => {
    if (batchBusy || filteredRooms.length === 0) return;
    setBatchBusy(true);
    let okCount = 0;
    for (const r of filteredRooms) {
      try {
        await apiFetch(`/api/v1/live/rooms/${r.id}/check`, { method: "POST" });
        okCount++;
      } catch {
        // continue
      }
    }
    setBatchBusy(false);
    toast.success(
      t(`已对 ${okCount} 个直播间提交开播检测，状态将陆续更新。`, `Queued live checks for ${okCount} rooms.`)
    );
    window.setTimeout(() => loadRef.current(true), 2500);
  };

  const batchSetMonitor = async (enable: boolean) => {
    const targets = filteredRooms.filter((r) => r.monitor_enabled !== enable);
    if (batchBusy || targets.length === 0) {
      toast.info(
        enable
          ? t("当前筛选直播间均已开启监控。", "All filtered rooms are already monitored.")
          : t("当前筛选直播间均已暂停监控。", "All filtered rooms are already paused.")
      );
      return;
    }
    setBatchBusy(true);
    let okCount = 0;
    for (const r of targets) {
      try {
        await apiFetch(`/api/v1/live/rooms/${r.id}`, {
          method: "PATCH",
          body: JSON.stringify({ monitor_enabled: enable, auto_record: enable }),
        });
        okCount++;
      } catch {
        // continue
      }
    }
    await load(true);
    setBatchBusy(false);
    toast.success(
      enable
        ? t(`已开启 ${okCount} 个直播间的自动监控录制。`, `Enabled monitoring for ${okCount} rooms.`)
        : t(`已暂停 ${okCount} 个直播间的自动监控录制。`, `Paused monitoring for ${okCount} rooms.`)
    );
  };

  const startRec = async (id: string) => {
    if (busyRoomId === id) return;
    setBusyRoomId(id);
    try {
      const res = await apiFetch<{ id: string }>("/api/v1/recordings", {
        method: "POST",
        body: JSON.stringify({ live_room_id: id, stream_quality: "best", output_format: "mp4" }),
      });
      if (res.data?.id) {
        startedSessionIdsRef.current.add(res.data.id);
        setActiveRecMap((prev) => ({ ...prev, [id]: { id: res.data.id, stage: "recording" } }));
      }
      toast.info(t("已提交录制请求，正在连接直播流…", "Recording requested, connecting to stream…"));
      setBoostPollUntil(Date.now() + 20000);
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("启动录制失败", "Failed to start recording"));
    } finally {
      setBusyRoomId(null);
    }
  };

  const stopRec = async (room: LiveRoom, sessionId: string) => {
    if (busyRoomId === room.id) return;
    setBusyRoomId(room.id);
    try {
      const stopRes = await apiFetch<{ stopped?: string; stage?: string }>(`/api/v1/recordings/${sessionId}/stop`, { method: "POST" });
      startedSessionIdsRef.current.delete(sessionId);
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
        setActiveRecMap((prev) => ({ ...prev, [room.id]: { id: sessionId, stage: nextStage } }));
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
      toast.success(
        t(
          room.monitor_enabled
            ? "已停止录制并暂停监控，正在合并保存 MP4。"
            : "已停止录制，正在合并保存为 MP4。",
          room.monitor_enabled
            ? "Recording stopped & monitoring paused (remuxing MP4)."
            : "Recording stopped; remuxing to MP4."
        )
      );
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("停止录制失败", "Failed to stop recording"));
    } finally {
      setBusyRoomId(null);
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    try {
      const removedId = deleteTarget.id;
      await apiFetch(`/api/v1/live/rooms/${removedId}`, { method: "DELETE" });
      setDeleteTarget(null);
      setRooms((prev) => prev.filter((r) => r.id !== removedId));
      toast.success(t("直播间已移除。", "Live room removed."));
      void load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("删除直播间失败", "Failed to delete live room"));
    } finally {
      setDeleting(false);
    }
  };

  const handleCopyUrl = async (room: LiveRoom) => {
    const ok = await copyTextToClipboard(room.room_url);
    if (ok) {
      setCopiedId(room.id);
      toast.success(t("已复制直播间链接", "Room URL copied"));
      window.setTimeout(() => setCopiedId((cur) => (cur === room.id ? null : cur)), 1600);
    }
  };

  const counts = useMemo(() => {
    let recording = 0;
    let live = 0;
    let monitored = 0;
    let offlineErr = 0;
    for (const r of rooms) {
      if (isCapturingRec(activeRecMap[r.id])) recording++;
      if (r.live_status === "live") live++;
      if (r.monitor_enabled) monitored++;
      if (r.live_status === "offline" || r.live_status === "check_failed") offlineErr++;
    }
    return { all: rooms.length, recording, live, monitored, offlineErr };
  }, [rooms, activeRecMap]);

  const filteredRooms = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return rooms
      .filter((r) => {
        if (statusFilter === "recording" && !activeRecMap[r.id]) return false;
        if (statusFilter === "live" && r.live_status !== "live") return false;
        if (statusFilter === "monitored" && !r.monitor_enabled) return false;
        if (statusFilter === "offline_err" && r.live_status !== "offline" && r.live_status !== "check_failed") return false;
        if (filterPlatform && r.platform_code !== filterPlatform) return false;
        if (!q) return true;
        return [r.streamer_name, r.room_id, r.room_title, r.room_url]
          .filter(Boolean)
          .some((v) => String(v).toLowerCase().includes(q));
      })
      .sort((a, b) => {
        const aRec = activeRecMap[a.id] ? 2 : a.live_status === "live" ? 1 : 0;
        const bRec = activeRecMap[b.id] ? 2 : b.live_status === "live" ? 1 : 0;
        return bRec - aRec;
      });
  }, [rooms, statusFilter, activeRecMap, filterPlatform, searchText]);

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("直播间管理", "Live Rooms")}
        description={t(
          "管理关注的主播房间，粘贴链接自动识别平台并开启开播自动录制。",
          "Manage tracked streamers. Pasting a URL auto-detects the platform."
        )}
        actions={
          <>
            <Button variant="primary" size="sm" onClick={() => setShowAddForm((v) => !v)}>
              {showAddForm ? <X className="h-3.5 w-3.5" aria-hidden="true" /> : <Plus className="h-3.5 w-3.5" aria-hidden="true" />}
              {showAddForm ? t("收起添加", "Close Form") : t("添加直播间", "Add Room")}
            </Button>
            <ViewModeToggle value={viewMode} onChange={setViewMode} />
            <Button
              variant="outline"
              size="sm"
              onClick={batchCheckFiltered}
              disabled={loading || batchBusy || filteredRooms.length === 0}
            >
              <Radio className={`h-3.5 w-3.5 ${batchBusy ? "animate-pulse" : ""}`} aria-hidden="true" />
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

      {showAddForm && (
        <Card className="bg-bg-secondary/40">
          <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
            <div className="flex items-center gap-2">
              <CardTitle>{t("添加直播间", "Add Live Room")}</CardTitle>
              {autoDetectedHint && (
                <span className="rounded-full bg-status-success-bg border border-status-success-border px-2 py-0.5 text-[11px] font-medium text-status-success">
                  {t(`已自动识别：${autoDetectedHint}`, `Detected: ${autoDetectedHint}`)}
                </span>
              )}
            </div>
          </CardHeader>
          <CardContent>
            <form onSubmit={addRoom} className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-12 gap-3 items-center">
              <Select
                aria-label={t("平台", "Platform")}
                className="w-full lg:col-span-2"
                value={platformCode}
                onChange={(e) => {
                  setPlatformCode(e.target.value);
                  setAutoDetectedHint(null);
                }}
              >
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
              <Input
                aria-label={t("直播间链接或房间号", "Live room URL or ID")}
                className="sm:col-span-2 lg:col-span-4"
                placeholder={t("粘贴直播间链接或主播ID（B站支持 UID:数字）", "Paste live room URL or ID (Bilibili: UID:number)")}
                value={roomUrl}
                onChange={(e) => handleRoomUrlChange(e.target.value)}
              />
              <Input
                aria-label={t("主播备注名", "Streamer name")}
                className="lg:col-span-2"
                placeholder={t("主播名称（选填）", "Streamer name (opt)")}
                value={streamerName}
                onChange={(e) => setStreamerName(e.target.value)}
              />
              <Input
                aria-label={t("检测间隔（秒）", "Check interval in seconds")}
                className="lg:col-span-2"
                type="text"
                inputMode="numeric"
                placeholder={t("间隔秒数（默认 60）", "Interval (s, default 60)")}
                value={intervalSec}
                onChange={(e) => setIntervalSec(e.target.value.replace(/[^0-9]/g, ""))}
                title={t("开播检测间隔（秒，最低 15 秒）", "Check interval (seconds, min 15)")}
              />
              <Button className="sm:col-span-2 lg:col-span-2 w-full" type="submit" disabled={submitting || !roomUrl.trim()}>
                <Plus className="h-4 w-4" aria-hidden="true" />
                {submitting ? t("添加中…", "Adding…") : t("确认添加", "Add Room")}
              </Button>
            </form>
          </CardContent>
        </Card>
      )}

      {/* Filter & Search Toolbar */}
      <div className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <SegmentedTabs
            value={statusFilter}
            onChange={setStatusFilter}
            items={[
              { id: "all", label: t("全部", "All"), count: counts.all },
              {
                id: "recording",
                label: t("录制中", "Recording"),
                count: counts.recording,
                dot: counts.recording > 0 ? "bg-status-danger animate-pulse" : undefined,
              },
              {
                id: "live",
                label: t("直播中", "Live"),
                count: counts.live,
                dot: counts.live > 0 ? "bg-status-success" : undefined,
              },
              { id: "monitored", label: t("已开监控", "Monitored"), count: counts.monitored },
              { id: "offline_err", label: t("未开播/异常", "Offline/Err"), count: counts.offlineErr },
            ]}
          />
          {filteredRooms.length > 0 && (
            <div className="flex items-center gap-1.5">
              <Button variant="ghost" size="sm" disabled={batchBusy} onClick={() => batchSetMonitor(true)}>
                {t("全部开启监控", "Enable All")}
              </Button>
              <Button variant="ghost" size="sm" disabled={batchBusy} onClick={() => batchSetMonitor(false)}>
                {t("全部暂停", "Pause All")}
              </Button>
            </div>
          )}
        </div>

        <div className="flex flex-col sm:flex-row gap-2.5">
          <div className="relative flex-1 min-w-0">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
            <Input
              aria-label={t("搜索直播间", "Search rooms")}
              className="pl-9"
              placeholder={t("搜索主播名、房间号或标题…", "Search streamer, room ID, or title…")}
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
            />
          </div>
          <Select
            aria-label={t("按平台筛选", "Filter by platform")}
            className="w-full sm:w-40 shrink-0"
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
          <TableSkeleton rows={4} cols={6} />
        </Card>
      ) : filteredRooms.length === 0 ? (
        <Card>
          <EmptyState
            icon={Tv}
            title={
              rooms.length === 0
                ? t("还没有添加直播间", "No live rooms yet")
                : statusFilter === "recording"
                ? t("当前没有正在录制的直播间", "No active recordings")
                : t("没有符合筛选条件的直播间", "No matching rooms")
            }
            description={
              rooms.length === 0
                ? t("点击右上角「添加直播间」，粘贴主播链接即可开始自动监控。", "Click Add Room above to start monitoring streamers.")
                : t("尝试切换状态筛选或清空搜索关键词。", "Try adjusting filters or clearing the search box.")
            }
          />
        </Card>
      ) : viewMode === "grid" ? (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
          {filteredRooms.map((r) => {
            const activeRec = activeRecMap[r.id];
            const capturing = isCapturingRec(activeRec);
            return (
              <Card
                key={r.id}
                className={cn(
                  "flex flex-col justify-between hover:border-fg-muted/50",
                  capturing && "border-status-danger-border",
                  activeRec?.stage === "finalizing" && "border-status-info-border"
                )}
              >
                <CardHeader className="flex-row items-start justify-between gap-2 space-y-0 py-3">
                  <div className="min-w-0 flex-1">
                    <AuthorLink
                      name={r.streamer_name || r.room_id}
                      platformCode={r.platform_code}
                      authorUrl={r.room_url}
                      authorId={r.room_id}
                      avatarProxyPath={r.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(r.id)}/avatar` : undefined}
                      subtitle={`${platformLabel(r.platform_code)} · ${t(`每 ${r.check_interval_seconds} 秒`, `every ${r.check_interval_seconds}s`)}`}
                      variant="header"
                      statusDot={capturing ? "recording" : r.live_status === "live" ? "live" : "none"}
                    />
                  </div>
                  <div className="flex flex-wrap items-center justify-end gap-1 shrink-0">
                    {activeRec &&
                      (activeRec.stage === "finalizing" ? (
                        <StatusBadge status="finalizing" label={t("合并中", "Merging")} />
                      ) : activeRec.stage === "stopping" ? (
                        <StatusBadge status="stopping" label={t("停止中", "Stopping")} />
                      ) : (
                        <StatusBadge status="recording" label={t("录制中", "REC")} />
                      ))}
                    <StatusBadge status={r.live_status} />
                  </div>
                </CardHeader>
                <CardContent className="flex-1 flex flex-col justify-between space-y-3 pt-3.5">
                  <div className="space-y-2">
                    <div className="flex items-center gap-1 text-xs text-fg-muted">
                      <span className="truncate flex-1 font-mono" title={r.room_url}>
                        {r.room_url}
                      </span>
                      <button
                        type="button"
                        onClick={() => handleCopyUrl(r)}
                        className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                        title={t("复制链接", "Copy URL")}
                      >
                        {copiedId === r.id ? <Check className="h-3 w-3 text-status-success" /> : <Copy className="h-3 w-3" />}
                      </button>
                      {/^https?:\/\//i.test(r.room_url) && (
                        <a
                          href={r.room_url}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                          title={t("打开直播间", "Open room")}
                        >
                          <ExternalLink className="h-3 w-3" />
                        </a>
                      )}
                    </div>
                    <div className="flex items-center justify-between gap-2 text-[11px] text-fg-muted tabular-nums">
                      <span>
                        {t("上次检测：", "Last check: ")}
                        {formatDateTime(r.last_checked_at)}
                      </span>
                      <button
                        type="button"
                        onClick={() => openEditInterval(r)}
                        className="inline-flex items-center gap-1 rounded-md border border-border-default bg-bg-secondary px-1.5 py-0.5 text-[11px] text-fg-secondary hover:border-fg-muted/50 hover:text-fg-primary transition-colors shrink-0"
                        title={t("修改检测间隔", "Edit check interval")}
                      >
                        {t(`每 ${r.check_interval_seconds} 秒`, `${r.check_interval_seconds}s`)}
                        <Pencil className="h-2.5 w-2.5" aria-hidden="true" />
                      </button>
                    </div>
                    {checkFeedback[r.id] ? (
                      <div
                        className={cn(
                          "rounded-lg border px-2.5 py-1.5 text-xs break-words",
                          checkFeedback[r.id].type === "live"
                            ? "border-status-success-border bg-status-success-bg text-status-success"
                            : checkFeedback[r.id].type === "error"
                            ? "border-status-danger-border bg-status-danger-bg text-status-danger"
                            : "border-border-subtle bg-bg-secondary text-fg-secondary"
                        )}
                      >
                        {checkFeedback[r.id].text}
                      </div>
                    ) : r.live_status === "check_failed" && r.last_error ? (
                      <div className="rounded-lg border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-xs text-status-danger break-words">
                        {r.last_error}
                      </div>
                    ) : null}
                  </div>

                  <div className="space-y-2.5 pt-2 border-t border-border-subtle">
                    <div className="flex items-center justify-between rounded-lg bg-bg-secondary px-3 py-2">
                      <span className={cn("text-xs", r.monitor_enabled ? "font-medium text-fg-primary" : "text-fg-muted")}>
                        {r.monitor_enabled ? t("自动监控录制：已开启", "Auto Monitor: On") : t("自动监控录制：已暂停", "Auto Monitor: Off")}
                      </span>
                      <ToggleSwitch
                        checked={r.monitor_enabled}
                        onChange={() => toggleMonitor(r)}
                        disabled={busyRoomId === r.id}
                        ariaLabel={t("切换自动监控录制", "Toggle auto monitoring")}
                        size="sm"
                      />
                    </div>
                    <div className="grid grid-cols-3 gap-1.5">
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={busyRoomId === r.id || checkingRoomId === r.id}
                        onClick={() => triggerCheck(r)}
                      >
                        <Radio className={`h-3.5 w-3.5 ${checkingRoomId === r.id ? "animate-pulse" : ""}`} aria-hidden="true" />
                        {checkingRoomId === r.id ? t("检测中", "Checking") : t("检测", "Check")}
                      </Button>
                      {activeRec ? (
                        activeRec.stage === "finalizing" || activeRec.stage === "stopping" ? (
                          <Button variant="outline" size="sm" disabled>
                            {activeRec.stage === "finalizing" ? t("合并中", "Merging") : t("停止中", "Stopping")}
                          </Button>
                        ) : (
                          <Button variant="danger" size="sm" disabled={busyRoomId === r.id} onClick={() => stopRec(r, activeRec.id)}>
                            <Square className="h-3.5 w-3.5" aria-hidden="true" /> {t("停止", "Stop")}
                          </Button>
                        )
                      ) : (
                        <Button variant="outline" size="sm" disabled={busyRoomId === r.id} onClick={() => startRec(r.id)}>
                          <Video className="h-3.5 w-3.5" aria-hidden="true" /> {t("录制", "Record")}
                        </Button>
                      )}
                      <Button variant="outline" size="sm" disabled={busyRoomId === r.id} onClick={() => setDeleteTarget(r)}>
                        <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> {t("删除", "Delete")}
                      </Button>
                    </div>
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
              {filteredRooms.map((r) => (
                <div key={r.id} className="p-4 space-y-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <AuthorLink
                        name={r.streamer_name || r.room_id}
                        platformCode={r.platform_code}
                        authorUrl={r.room_url}
                        authorId={r.room_id}
                        avatarProxyPath={r.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(r.id)}/avatar` : undefined}
                        variant="header"
                        size="sm"
                        statusDot={isCapturingRec(activeRecMap[r.id]) ? "recording" : r.live_status === "live" ? "live" : "none"}
                      />
                      <div className="flex items-center gap-1 text-xs text-fg-muted mt-1.5">
                        <span className="truncate font-mono">{r.room_url}</span>
                        <button
                          type="button"
                          onClick={() => handleCopyUrl(r)}
                          className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded text-fg-muted hover:text-fg-primary"
                          aria-label={t("复制直播间链接", "Copy room URL")}
                        >
                          {copiedId === r.id ? <Check className="h-3 w-3 text-status-success" /> : <Copy className="h-3 w-3" />}
                        </button>
                      </div>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0">
                      {activeRecMap[r.id] &&
                        (activeRecMap[r.id].stage === "finalizing" ? (
                          <StatusBadge status="finalizing" label={t("合并中", "Merging")} />
                        ) : activeRecMap[r.id].stage === "stopping" ? (
                          <StatusBadge status="stopping" label={t("停止中", "Stopping")} />
                        ) : (
                          <StatusBadge status="recording" label={t("录制中", "REC")} />
                        ))}
                      <StatusBadge status={r.live_status} />
                    </div>
                  </div>
                  <div className="flex items-center justify-between gap-2 text-xs text-fg-muted tabular-nums">
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span className="truncate">{platformLabel(r.platform_code)}</span>
                      <span aria-hidden="true">·</span>
                      <button
                        type="button"
                        onClick={() => openEditInterval(r)}
                        className="inline-flex items-center gap-1 rounded-md border border-border-default bg-bg-secondary px-2 py-0.5 text-xs text-fg-secondary hover:border-fg-muted/50 hover:text-fg-primary active:bg-bg-subtle transition-colors shrink-0"
                        aria-label={t(`修改「${r.streamer_name || r.room_id}」检测间隔`, `Edit check interval for ${r.streamer_name || r.room_id}`)}
                      >
                        {t(`每 ${r.check_interval_seconds} 秒`, `every ${r.check_interval_seconds}s`)}
                        <Pencil className="h-3 w-3" aria-hidden="true" />
                      </button>
                    </div>
                    <span className="shrink-0">{formatDateTime(r.last_checked_at)}</span>
                  </div>
                  {checkFeedback[r.id] ? (
                    <div
                      className={cn(
                        "rounded-lg border px-3 py-2 text-xs break-words",
                        checkFeedback[r.id].type === "live"
                          ? "border-status-success-border bg-status-success-bg text-status-success"
                          : checkFeedback[r.id].type === "error"
                          ? "border-status-danger-border bg-status-danger-bg text-status-danger"
                          : "border-border-subtle bg-bg-secondary text-fg-secondary"
                      )}
                    >
                      {checkFeedback[r.id].text}
                    </div>
                  ) : r.live_status === "check_failed" && r.last_error ? (
                    <div className="rounded-lg border border-status-danger-border bg-status-danger-bg px-3 py-2 text-xs text-status-danger break-words">
                      {r.last_error}
                    </div>
                  ) : null}
                  <div className="flex items-center justify-between rounded-lg bg-bg-secondary px-3 py-2">
                    <span className={cn("text-xs", r.monitor_enabled ? "font-medium text-fg-primary" : "text-fg-muted")}>
                      {r.monitor_enabled ? t("自动监控录制：已开启", "Auto Monitor: On") : t("自动监控录制：已暂停", "Auto Monitor: Off")}
                    </span>
                    <ToggleSwitch
                      checked={r.monitor_enabled}
                      onChange={() => toggleMonitor(r)}
                      disabled={busyRoomId === r.id}
                      ariaLabel={t("切换自动监控录制", "Toggle auto monitoring")}
                      size="sm"
                    />
                  </div>
                  <div className="grid grid-cols-3 gap-2">
                    <Button variant="outline" size="sm" disabled={busyRoomId === r.id || checkingRoomId === r.id} onClick={() => triggerCheck(r)}>
                      <Radio className={`h-3.5 w-3.5 ${checkingRoomId === r.id ? "animate-pulse" : ""}`} aria-hidden="true" />
                      {checkingRoomId === r.id ? t("检测中", "Checking") : t("检测", "Check")}
                    </Button>
                    {activeRecMap[r.id] ? (
                      activeRecMap[r.id].stage === "finalizing" || activeRecMap[r.id].stage === "stopping" ? (
                        <Button variant="outline" size="sm" disabled>
                          {activeRecMap[r.id].stage === "finalizing" ? t("合并中", "Merging") : t("停止中", "Stopping")}
                        </Button>
                      ) : (
                        <Button variant="danger" size="sm" disabled={busyRoomId === r.id} onClick={() => stopRec(r, activeRecMap[r.id].id)}>
                          <Square className="h-3.5 w-3.5" aria-hidden="true" /> {t("停止", "Stop")}
                        </Button>
                      )
                    ) : (
                      <Button variant="outline" size="sm" disabled={busyRoomId === r.id} onClick={() => startRec(r.id)}>
                        <Video className="h-3.5 w-3.5" aria-hidden="true" /> {t("录制", "Record")}
                      </Button>
                    )}
                    <Button variant="outline" size="sm" disabled={busyRoomId === r.id} onClick={() => setDeleteTarget(r)}>
                      <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> {t("删除", "Delete")}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
            <div className="hidden md:block overflow-x-auto">
              <table className="w-full text-sm">
                <thead>
                  <tr className="border-b border-border-subtle bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                    <th className="py-2.5 px-4 font-medium">{t("主播 / 房间地址", "Room")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("平台", "Platform")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("直播状态", "Status")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("自动监控", "Auto Monitor")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("上次检测", "Last Checked")}</th>
                    <th className="py-2.5 px-4 font-medium text-right">{t("操作", "Actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredRooms.map((r) => (
                    <tr key={r.id} className="border-b border-border-subtle last:border-0 hover:bg-bg-secondary/60 transition-colors">
                      <td className="py-2.5 px-4">
                        <AuthorLink
                          name={r.streamer_name || r.room_id}
                          platformCode={r.platform_code}
                          authorUrl={r.room_url}
                          authorId={r.room_id}
                          avatarProxyPath={r.avatar_url ? `/api/v1/live/rooms/${encodeURIComponent(r.id)}/avatar` : undefined}
                          variant="header"
                          size="sm"
                          statusDot={isCapturingRec(activeRecMap[r.id]) ? "recording" : r.live_status === "live" ? "live" : "none"}
                        />
                        <div className="flex items-center gap-1 text-xs text-fg-muted max-w-xs mt-1 pl-9">
                          <span className="truncate font-mono">{r.room_url}</span>
                          <button
                            type="button"
                            onClick={() => handleCopyUrl(r)}
                            className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                            title={t("复制链接", "Copy URL")}
                          >
                            {copiedId === r.id ? <Check className="h-3 w-3 text-status-success" /> : <Copy className="h-3 w-3" />}
                          </button>
                          {/^https?:\/\//i.test(r.room_url) && (
                            <a
                              href={r.room_url}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                              title={t("打开直播间", "Open room")}
                            >
                              <ExternalLink className="h-3 w-3" />
                            </a>
                          )}
                        </div>
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-secondary">
                        <div>{platformLabel(r.platform_code)}</div>
                        <button
                          type="button"
                          onClick={() => openEditInterval(r)}
                          className="mt-1 inline-flex items-center gap-1 rounded border border-border-default bg-bg-secondary px-1.5 py-0.5 text-[11px] text-fg-muted hover:border-fg-muted/50 hover:text-fg-primary tabular-nums transition-colors"
                          title={t("点击修改检测间隔", "Click to edit check interval")}
                        >
                          {t(`每 ${r.check_interval_seconds}s`, `${r.check_interval_seconds}s`)}
                          <Pencil className="h-2.5 w-2.5" aria-hidden="true" />
                        </button>
                      </td>
                      <td className="py-2.5 px-4">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {activeRecMap[r.id] &&
                            (activeRecMap[r.id].stage === "finalizing" ? (
                              <StatusBadge status="finalizing" label={t("合并中", "Merging")} />
                            ) : activeRecMap[r.id].stage === "stopping" ? (
                              <StatusBadge status="stopping" label={t("停止中", "Stopping")} />
                            ) : (
                              <StatusBadge status="recording" label={t("录制中", "REC")} />
                            ))}
                          <StatusBadge status={r.live_status} />
                        </div>
                        {checkFeedback[r.id] ? (
                          <div
                            className={cn(
                              "text-[11px] mt-1 max-w-[220px] break-words",
                              checkFeedback[r.id].type === "live"
                                ? "text-status-success"
                                : checkFeedback[r.id].type === "error"
                                ? "text-status-danger"
                                : "text-fg-muted"
                            )}
                          >
                            {checkFeedback[r.id].text}
                          </div>
                        ) : r.live_status === "check_failed" && r.last_error ? (
                          <div className="text-[11px] mt-1 max-w-[220px] break-words text-status-danger">{r.last_error}</div>
                        ) : null}
                      </td>
                      <td className="py-2.5 px-4 whitespace-nowrap">
                        <div className="inline-flex items-center gap-2">
                          <ToggleSwitch
                            checked={r.monitor_enabled}
                            onChange={() => toggleMonitor(r)}
                            disabled={busyRoomId === r.id}
                            ariaLabel={t("切换自动监控录制", "Toggle auto monitoring")}
                            size="sm"
                          />
                          <span className={cn("text-xs", r.monitor_enabled ? "text-fg-primary font-medium" : "text-fg-muted")}>
                            {r.monitor_enabled ? t("开启", "On") : t("暂停", "Off")}
                          </span>
                        </div>
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-muted whitespace-nowrap tabular-nums">
                        {formatDateTime(r.last_checked_at)}
                      </td>
                      <td className="py-2.5 px-4 text-right whitespace-nowrap space-x-1">
                        <Button
                          variant="outline"
                          size="sm"
                          disabled={busyRoomId === r.id || checkingRoomId === r.id}
                          onClick={() => triggerCheck(r)}
                          aria-label={t("立即检测开播状态", "Check live status")}
                          title={t("立即检测", "Check now")}
                        >
                          <Radio className={`h-3.5 w-3.5 ${checkingRoomId === r.id ? "animate-pulse" : ""}`} aria-hidden="true" />
                          {checkingRoomId === r.id ? t("检测中", "Checking") : ""}
                        </Button>
                        {activeRecMap[r.id] ? (
                          activeRecMap[r.id].stage === "finalizing" || activeRecMap[r.id].stage === "stopping" ? (
                            <Button variant="outline" size="sm" disabled>
                              {activeRecMap[r.id].stage === "finalizing" ? t("合并中", "Merging") : t("停止中", "Stopping")}
                            </Button>
                          ) : (
                            <Button variant="danger" size="sm" disabled={busyRoomId === r.id} onClick={() => stopRec(r, activeRecMap[r.id].id)}>
                              <Square className="h-3.5 w-3.5" aria-hidden="true" /> {t("停止", "Stop")}
                            </Button>
                          )
                        ) : (
                          <Button variant="outline" size="sm" disabled={busyRoomId === r.id} onClick={() => startRec(r.id)}>
                            <Video className="h-3.5 w-3.5" aria-hidden="true" /> {t("录制", "Record")}
                          </Button>
                        )}
                        <Button
                          variant="outline"
                          size="sm"
                          disabled={busyRoomId === r.id}
                          onClick={() => setDeleteTarget(r)}
                          aria-label={t("删除直播间", "Delete room")}
                          title={t("删除", "Delete")}
                        >
                          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                        </Button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </CardContent>
        </Card>
      )}

      {editIntervalTarget && (
        <div
          className="fixed inset-0 z-50 flex items-end sm:items-center justify-center p-4"
          role="dialog"
          aria-modal="true"
          aria-labelledby="edit-interval-dialog-title"
        >
          <div
            className="fixed inset-0 bg-black/45 backdrop-blur-[2px] transition-opacity duration-200"
            onClick={() => {
              if (!savingInterval) {
                setEditIntervalTarget(null);
                setEditIntervalError(null);
              }
            }}
          />
          <form
            onSubmit={saveEditInterval}
            className="relative z-10 w-full max-w-md rounded-xl border border-border-default bg-bg-elevated p-5 shadow-modal pb-safe animate-modal-enter space-y-4"
          >
            <div>
              <h2 id="edit-interval-dialog-title" className="text-base font-semibold text-fg-primary">
                {t("房间监控与录制规则", "Room Monitoring & Recording Rules")}
              </h2>
              <p className="mt-1 text-xs text-fg-muted truncate">
                {editIntervalTarget.streamer_name || editIntervalTarget.room_id} · {platformLabel(editIntervalTarget.platform_code)}
              </p>
            </div>

            <div className="space-y-3">
              <div className="space-y-2">
                <div className="text-xs font-medium text-fg-secondary">{t("开播检测间隔", "Check Interval")}</div>
                <div className="flex flex-wrap gap-1.5">
                  {INTERVAL_PRESETS.map((sec) => {
                    const selected = editIntervalValue.trim() === String(sec);
                    return (
                      <button
                        key={sec}
                        type="button"
                        onClick={() => {
                          setEditIntervalValue(String(sec));
                          setEditIntervalError(null);
                        }}
                        className={cn(
                          "rounded-lg border px-2.5 py-1 text-xs font-medium tabular-nums transition-colors",
                          selected
                            ? "border-action-primary bg-action-primary text-action-primary-fg"
                            : "border-border-default bg-bg-secondary text-fg-secondary hover:border-fg-muted/50 hover:text-fg-primary"
                        )}
                      >
                        {t(`${sec} 秒`, `${sec}s`)}
                      </button>
                    );
                  })}
                </div>

                <div className="relative">
                  <Input
                    aria-label={t("检测间隔（秒）", "Check interval in seconds")}
                    type="text"
                    inputMode="numeric"
                    className="pr-10 tabular-nums"
                    placeholder={t("输入秒数（15–86400）", "Enter seconds (15–86400)")}
                    value={editIntervalValue}
                    onChange={(e) => {
                      setEditIntervalValue(e.target.value.replace(/[^0-9]/g, ""));
                      setEditIntervalError(null);
                    }}
                    autoFocus
                  />
                  <span className="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 text-xs text-fg-muted">
                    {t("秒", "s")}
                  </span>
                </div>
              </div>

              <div className="border-t border-border-subtle pt-3 space-y-2">
                <div className="text-xs font-medium text-fg-secondary">
                  {t("定时监控窗口（可选，留空为全天 24 小时）", "Schedule Window (optional, empty = 24/7)")}
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <Input
                    aria-label={t("开始时间", "Start time")}
                    type="time"
                    value={editScheduleStart}
                    onChange={(e) => {
                      setEditScheduleStart(e.target.value);
                      setEditIntervalError(null);
                    }}
                  />
                  <Input
                    aria-label={t("结束时间", "End time")}
                    type="time"
                    value={editScheduleEnd}
                    onChange={(e) => {
                      setEditScheduleEnd(e.target.value);
                      setEditIntervalError(null);
                    }}
                  />
                </div>
                <p className="text-[11px] text-fg-muted">
                  {t("支持跨午夜时段（如 20:00 至 02:00），窗口外自动暂停轮询以降低风控。", "Supports overnight windows (e.g. 20:00–02:00); skips polling outside the window.")}
                </p>
              </div>

              <div className="border-t border-border-subtle pt-3 space-y-1.5">
                <div className="text-xs font-medium text-fg-secondary">
                  {t("独立归档目录（可选，覆盖全局目录模板）", "Custom Archive Directory (optional)")}
                </div>
                <Input
                  aria-label={t("独立归档目录", "Custom archive directory")}
                  placeholder={t("例如 /Live/主播名（留空使用全局归档模板）", "e.g. /Live/Streamer (blank = global template)")}
                  value={editTargetDir}
                  onChange={(e) => setEditTargetDir(e.target.value)}
                />
              </div>

              <div className="flex items-center justify-between gap-3 border-t border-border-subtle pt-3">
                <div>
                  <div className="text-xs font-medium text-fg-primary">
                    {t("该房间跳过 AI 挑图", "Skip AI Snapshot Curation")}
                  </div>
                  <div className="text-[11px] text-fg-muted">
                    {t("录播后直接使用本地画质算法抽帧，不调用视觉模型。", "Use local frame scoring only for this room's recordings.")}
                  </div>
                </div>
                <ToggleSwitch
                  checked={editSkipAI}
                  onChange={setEditSkipAI}
                  ariaLabel={t("该房间跳过 AI 挑图", "Skip AI snapshot curation for this room")}
                />
              </div>

              {editIntervalError ? (
                <p className="text-xs text-status-danger">{editIntervalError}</p>
              ) : (
                <p className="text-xs text-fg-muted">
                  {t(
                    "检测间隔支持 15–86400 秒；快手直播间建议 120 秒以上以降低风控概率。",
                    "Interval supports 15–86400s. For Kuaishou, 120s+ is recommended to reduce rate limits."
                  )}
                </p>
              )}
            </div>

            <div className="flex flex-col-reverse sm:flex-row sm:justify-end gap-2 pt-1">
              <Button
                type="button"
                variant="outline"
                disabled={savingInterval}
                onClick={() => {
                  setEditIntervalTarget(null);
                  setEditIntervalError(null);
                }}
              >
                {t("取消", "Cancel")}
              </Button>
              <Button type="submit" variant="primary" disabled={savingInterval || !editIntervalValue.trim()}>
                {savingInterval ? t("保存中…", "Saving…") : t("保存", "Save")}
              </Button>
            </div>
          </form>
        </div>
      )}

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        title={t("移除直播间", "Remove Live Room")}
        description={t(
          `确定从监控列表中移除「${deleteTarget?.streamer_name || deleteTarget?.room_id || ""}」吗？已保存的录制文件会继续保留在媒体库中。`,
          `Remove "${deleteTarget?.streamer_name || deleteTarget?.room_id || ""}" from monitored rooms? Saved recordings remain in Media Library.`
        )}
        confirmLabel={t("确认移除", "Remove")}
        variant="danger"
        loading={deleting}
        onConfirm={confirmDelete}
        onCancel={() => setDeleteTarget(null)}
      />
    </div>
  );
}
