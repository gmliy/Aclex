"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";
import { Plus, RefreshCw, Search, Trash2 } from "lucide-react";
import { apiFetch, subscribeTaskEvents } from "@/lib/api";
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
  TableSkeleton,
} from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { ParseTaskItem, ParseTaskList } from "@/components/parser/parse-result-list";

type StatusFilter = "all" | "completed" | "failed";

export default function ParseHistoryPage() {
  const { t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("parse_history", "list");
  const [tasks, setTasks] = useState<ParseTaskItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [page, setPage] = useState(1);
  const [totalPages, setTotalPages] = useState(1);
  const [total, setTotal] = useState(0);
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all");
  const [searchText, setSearchText] = useState("");
  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);
  const [error, setError] = useState<string | null>(null);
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
      const res = await apiFetch<ParseTaskItem[]>(`/api/v1/parser/tasks?page=${page}`, {
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      setTasks(res.data || []);
      setTotalPages(res.meta?.total_pages || 1);
      setTotal(res.meta?.total || 0);
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载解析记录失败", "Failed to load parse history"));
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
      if (ev.task_type === "parse") loadRef.current(true);
    });
  }, []);

  const hasPending = tasks.some(
    (item) =>
      item.status === "queued" ||
      item.status === "running" ||
      item.status === "pending" ||
      item.result_summary?.saved_storage?.status === "saving"
  );
  useEffect(() => {
    if (!hasPending) return;
    const timer = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      loadRef.current(true);
    }, 2000);
    return () => window.clearInterval(timer);
  }, [hasPending]);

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
    try {
      const res = await apiFetch<{ deleted: number }>("/api/v1/parser/tasks", { method: "DELETE" });
      setConfirmClear(false);
      toast.success(t(`已清除 ${res.data?.deleted ?? 0} 条解析记录。`, `Cleared ${res.data?.deleted ?? 0} parse records.`));
      if (page !== 1) {
        setPage(1);
      } else {
        await load();
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("清除解析记录失败", "Failed to clear parse history"));
    } finally {
      setClearing(false);
    }
  };

  const handleReparse = async (url: string) => {
    try {
      await apiFetch("/api/v1/parser/video", {
        method: "POST",
        body: JSON.stringify({ url, media_kind: "auto" }),
      });
      toast.success(t("已重新提交解析任务。", "Re-parse queued."));
      await load(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("重新解析失败", "Re-parse failed"));
    }
  };

  const filteredTasks = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return tasks.filter((item) => {
      if (statusFilter === "completed" && item.status !== "completed") return false;
      if (statusFilter === "failed" && item.status !== "failed") return false;
      if (!q) return true;
      return [item.result_summary?.title, item.source_url, item.platform_code]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q));
    });
  }, [tasks, statusFilter, searchText]);

  const completedCount = tasks.filter((item) => item.status === "completed").length;
  const failedCount = tasks.filter((item) => item.status === "failed").length;

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("解析记录", "Parse History")}
        description={t(
          "查看历史解析链接，支持快速筛选、重新解析、在线预览与下载。",
          "Browse past parsed links with filtering, re-parsing, preview, and download."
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

      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <SegmentedTabs
          value={statusFilter}
          onChange={setStatusFilter}
          items={[
            { id: "all", label: t("本页全部", "All"), count: tasks.length },
            { id: "completed", label: t("已完成", "Completed"), count: completedCount },
            { id: "failed", label: t("失败", "Failed"), count: failedCount },
          ]}
        />
        <div className="relative sm:w-64">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
          <Input
            aria-label={t("搜索解析记录", "Search parse history")}
            className="pl-9"
            placeholder={t("搜索标题、链接或平台…", "Search title, URL, platform…")}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
          />
        </div>
      </div>

      <Card className="overflow-hidden">
        <CardHeader className="flex-row items-center justify-between space-y-0">
          <CardTitle>{t(`共 ${total} 条解析记录`, `${total} Parse Records`)}</CardTitle>
        </CardHeader>
        <CardContent className="p-0">
          {loading && tasks.length === 0 ? (
            <TableSkeleton rows={5} cols={6} />
          ) : filteredTasks.length === 0 ? (
            <EmptyState
              title={tasks.length === 0 ? t("暂无解析记录", "No parse records") : t("没有符合条件的记录", "No matching records")}
              description={t("解析后的链接会保存在这里，方便随时再次下载。", "Parsed links are saved here for quick access.")}
              action={
                tasks.length === 0 ? (
                  <Link
                    href="/parser"
                    className="inline-flex items-center gap-1.5 rounded-lg bg-action-primary text-action-primary-fg px-3.5 py-2 text-xs font-medium hover:bg-action-primary-hover transition-colors"
                  >
                    <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                    {t("去解析链接", "Parse a Link")}
                  </Link>
                ) : undefined
              }
            />
          ) : (
            <ParseTaskList
              tasks={filteredTasks}
              viewMode={viewMode}
              onError={(msg) => toast.error(msg)}
              onReparse={handleReparse}
              onSaved={() => void load(true)}
            />
          )}
          <Pagination page={page} totalPages={totalPages} total={total} onPageChange={setPage} />
        </CardContent>
      </Card>

      <ConfirmDialog
        open={confirmClear}
        title={t("清空解析记录", "Clear Parse History")}
        description={t(
          "将清除所有已结束的解析记录。此操作不会影响直播录制和媒体库中已保存的文件。",
          "This clears all finished parse records without affecting recordings or media library files."
        )}
        confirmLabel={t("确认清空", "Clear History")}
        cancelLabel={t("取消", "Cancel")}
        variant="danger"
        loading={clearing}
        onConfirm={handleClear}
        onCancel={() => setConfirmClear(false)}
      />
    </div>
  );
}
