"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Check, Copy, FileText, RefreshCw, Search, Trash2 } from "lucide-react";
import { apiFetch } from "@/lib/api";
import { cn, copyTextToClipboard, formatDateTime } from "@/lib/utils";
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
  ToggleSwitch,
} from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";

interface SystemLog {
  id: number;
  service: string;
  level: string;
  platform_code?: string;
  message: string;
  created_at: string;
}

export default function SystemLogsPage() {
  const { t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [logs, setLogs] = useState<SystemLog[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);
  const [service, setService] = useState("");
  const [level, setLevel] = useState("");
  const [searchText, setSearchText] = useState("");
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [copiedId, setCopiedId] = useState<number | null>(null);
  const [page, setPage] = useState(1);
  const [totalPages, setTotalPages] = useState(1);
  const [total, setTotal] = useState(0);
  const abortRef = useRef<AbortController | null>(null);

  const load = useCallback(async (silent = false) => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;

    if (!silent) {
      setLoading(true);
      setError(null);
    }
    const params = new URLSearchParams();
    if (service) params.set("service", service);
    if (level) params.set("level", level);
    params.set("page", String(page));
    try {
      const res = await apiFetch<SystemLog[]>(`/api/v1/system/logs?${params.toString()}`, {
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      setLogs(res.data || []);
      setTotalPages(res.meta?.total_pages || 1);
      setTotal(res.meta?.total || 0);
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载系统日志失败", "Failed to load system logs"));
      }
    } finally {
      if (!controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, [service, level, page]);

  const loadRef = useRef(load);
  loadRef.current = load;

  useEffect(() => {
    load();
    return () => {
      abortRef.current?.abort();
    };
  }, [load]);

  useEffect(() => {
    if (!autoRefresh) return;
    const timer = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      loadRef.current(true);
    }, 5000);
    return () => window.clearInterval(timer);
  }, [autoRefresh]);

  const handleClearLogs = async () => {
    if (clearing) return;
    setClearing(true);
    setError(null);
    try {
      const res = await apiFetch<{ deleted: number }>("/api/v1/system/logs", { method: "DELETE" });
      setConfirmClear(false);
      toast.success(t(`已清空 ${res.data?.deleted ?? 0} 条系统日志。`, `Cleared ${res.data?.deleted ?? 0} log entries.`));
      if (page !== 1) {
        setPage(1);
      } else {
        await load();
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("清空系统日志失败", "Failed to clear system logs"));
    } finally {
      setClearing(false);
    }
  };

  const handleCopyLog = async (l: SystemLog) => {
    const line = `[${l.created_at}] [${l.service}] [${l.level.toUpperCase()}] ${l.message}`;
    const ok = await copyTextToClipboard(line);
    if (ok) {
      setCopiedId(l.id);
      toast.success(t("已复制日志内容", "Log line copied"));
      window.setTimeout(() => setCopiedId((cur) => (cur === l.id ? null : cur)), 1500);
    }
  };

  const filteredLogs = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    if (!q) return logs;
    return logs.filter(
      (l) =>
        l.message.toLowerCase().includes(q) ||
        l.service.toLowerCase().includes(q) ||
        (l.platform_code || "").toLowerCase().includes(q)
    );
  }, [logs, searchText]);

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("系统日志", "System Logs")}
        description={t(
          "按服务与级别检索系统运行日志，支持开启自动刷新和单条复制排查。",
          "Inspect runtime logs by service and severity, with optional live refresh and copy."
        )}
        actions={
          <>
            <div className="inline-flex items-center gap-2 rounded-lg border border-border-default bg-bg-elevated px-2.5 min-h-[38px] sm:min-h-0 sm:h-8 text-xs text-fg-secondary">
              <span>{t("自动刷新", "Live 5s")}</span>
              <ToggleSwitch
                checked={autoRefresh}
                onChange={setAutoRefresh}
                ariaLabel={t("开启 5 秒自动刷新日志", "Toggle 5s auto-refresh")}
                size="sm"
              />
            </div>
            <Button
              variant="outline"
              size="sm"
              onClick={() => setConfirmClear(true)}
              disabled={loading || clearing || logs.length === 0}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              {t("清空日志", "Clear")}
            </Button>
            <Button variant="outline" size="sm" onClick={() => load()} disabled={loading}>
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
              {t("刷新", "Refresh")}
            </Button>
          </>
        }
      />

      {error && <Alert variant="error">{error}</Alert>}

      <div className="flex flex-col lg:flex-row lg:items-center justify-between gap-3">
        <SegmentedTabs
          value={level}
          onChange={(next) => {
            setLevel(next);
            setPage(1);
          }}
          items={[
            { id: "", label: t("全部级别", "All Levels") },
            { id: "info", label: t("信息", "Info") },
            { id: "warn", label: t("警告", "Warn"), dot: "bg-status-warning" },
            { id: "error", label: t("错误", "Error"), dot: "bg-status-danger" },
          ]}
        />

        <div className="flex flex-col sm:flex-row gap-2.5">
          <div className="relative flex-1 sm:w-56">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
            <Input
              aria-label={t("筛选本页日志关键词", "Filter current page logs")}
              className="pl-9"
              placeholder={t("过滤本页关键词…", "Filter logs on page…")}
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
            />
          </div>
          <Select
            aria-label={t("按服务筛选", "Filter by service")}
            className="w-full sm:w-40 shrink-0"
            value={service}
            onChange={(e) => {
              setService(e.target.value);
              setPage(1);
            }}
          >
            <option value="">{t("全部服务", "All Services")}</option>
            <option value="api">api</option>
            <option value="scheduler">scheduler</option>
            <option value="parser">parser</option>
            <option value="downloader">downloader</option>
            <option value="recorder">recorder</option>
            <option value="media-worker">media-worker</option>
          </Select>
        </div>
      </div>

      <Card className="overflow-hidden">
        <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
          <CardTitle>{t(`日志流（共 ${total} 条）`, `Log Stream (${total})`)}</CardTitle>
          {autoRefresh && (
            <span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-status-success">
              <span className="h-1.5 w-1.5 rounded-full bg-status-success animate-pulse" aria-hidden="true" />
              {t("每 5 秒同步", "Syncing 5s")}
            </span>
          )}
        </CardHeader>
        <CardContent className="p-0">
          {loading && logs.length === 0 ? (
            <TableSkeleton rows={6} cols={4} />
          ) : filteredLogs.length === 0 ? (
            <EmptyState
              icon={FileText}
              title={logs.length === 0 ? t("暂无日志记录", "No logs recorded") : t("本页没有匹配的日志", "No matching logs on this page")}
              description={t("系统运行事件与异常记录会自动汇总在这里。", "Runtime events and error traces will appear here.")}
            />
          ) : (
            <>
              <div className="md:hidden divide-y divide-border-subtle">
                {filteredLogs.map((l) => {
                  const lvl = (l.level || "").toLowerCase();
                  return (
                    <div
                      key={l.id}
                      className={cn(
                        "p-4 space-y-1.5 border-l-2",
                        lvl === "error"
                          ? "border-l-status-danger"
                          : lvl === "warn"
                          ? "border-l-status-warning"
                          : "border-l-transparent"
                      )}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono text-xs font-medium text-fg-secondary">{l.service}</span>
                        <div className="flex items-center gap-1.5">
                          <StatusBadge status={l.level} />
                          <button
                            type="button"
                            onClick={() => handleCopyLog(l)}
                            aria-label={t("复制日志", "Copy log")}
                            className="inline-flex h-6 w-6 items-center justify-center rounded text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                          >
                            {copiedId === l.id ? <Check className="h-3 w-3 text-status-success" /> : <Copy className="h-3 w-3" />}
                          </button>
                        </div>
                      </div>
                      <div className="text-xs font-mono text-fg-primary break-words leading-relaxed">{l.message}</div>
                      <div className="text-[11px] text-fg-muted tabular-nums">{formatDateTime(l.created_at)}</div>
                    </div>
                  );
                })}
              </div>
              <div className="hidden md:block overflow-x-auto">
                <table className="w-full text-sm">
                  <thead>
                    <tr className="border-b border-border-subtle bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                      <th className="py-2.5 px-4 font-medium">{t("时间", "Time")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("服务", "Service")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("级别", "Level")}</th>
                      <th className="py-2.5 px-4 font-medium">{t("日志内容", "Message")}</th>
                      <th className="py-2.5 px-3 font-medium text-right w-10" />
                    </tr>
                  </thead>
                  <tbody>
                    {filteredLogs.map((l) => {
                      const lvl = (l.level || "").toLowerCase();
                      return (
                        <tr
                          key={l.id}
                          className={cn(
                            "group border-b border-border-subtle last:border-0 hover:bg-bg-secondary/60 transition-colors",
                            lvl === "error" && "bg-status-danger-bg/25"
                          )}
                        >
                          <td className="py-2 px-4 text-xs text-fg-muted whitespace-nowrap tabular-nums">
                            {formatDateTime(l.created_at)}
                          </td>
                          <td className="py-2 px-4 font-mono text-xs text-fg-secondary whitespace-nowrap">{l.service}</td>
                          <td className="py-2 px-4">
                            <StatusBadge status={l.level} />
                          </td>
                          <td className="py-2 px-4 text-xs font-mono text-fg-primary break-words leading-relaxed">{l.message}</td>
                          <td className="py-2 px-3 text-right">
                            <button
                              type="button"
                              onClick={() => handleCopyLog(l)}
                              title={t("复制日志", "Copy log")}
                              aria-label={t("复制日志", "Copy log")}
                              className="inline-flex h-7 w-7 items-center justify-center rounded-md text-fg-muted opacity-0 group-hover:opacity-100 focus:opacity-100 hover:bg-bg-subtle hover:text-fg-primary transition-all"
                            >
                              {copiedId === l.id ? <Check className="h-3.5 w-3.5 text-status-success" /> : <Copy className="h-3.5 w-3.5" />}
                            </button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </>
          )}
          <Pagination page={page} totalPages={totalPages} total={total} onPageChange={setPage} />
        </CardContent>
      </Card>

      <ConfirmDialog
        open={confirmClear}
        title={t("清空系统日志", "Clear System Logs")}
        description={t(
          "将永久清空服务器中的所有历史日志记录，清除后无法恢复。",
          "This permanently deletes all stored system log entries."
        )}
        confirmLabel={t("确认清空", "Clear Logs")}
        cancelLabel={t("取消", "Cancel")}
        variant="danger"
        loading={clearing}
        onConfirm={handleClearLogs}
        onCancel={() => setConfirmClear(false)}
      />
    </div>
  );
}
