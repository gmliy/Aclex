"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";
import { ArrowRight, ClipboardPaste, Eraser, RefreshCw, Search } from "lucide-react";
import { apiFetch, subscribeTaskEvents } from "@/lib/api";
import {
  Alert,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  EmptyState,
  PageHeader,
  Select,
  TableSkeleton,
  Textarea,
} from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { ParseTaskItem, ParseTaskList } from "@/components/parser/parse-result-list";

const SUPPORTED_PILLS = ["抖音", "快手", "Bilibili", "小红书", "X / Twitter", "YouTube", "Instagram", "TikTok", "Pixiv"];

export default function MediaParserPage() {
  const { t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("parser_recent", "list");
  const [urlsText, setUrlsText] = useState("");
  const [autoSaveTarget, setAutoSaveTarget] = useState("");
  const [tasks, setTasks] = useState<ParseTaskItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [notice, setNotice] = useState<{ type: "info" | "success" | "error"; text: string } | null>(null);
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

    if (!silent) setLoading(true);
    try {
      const res = await apiFetch<ParseTaskItem[]>("/api/v1/parser/tasks?page=1&page_size=12", {
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      setTasks(res.data || []);
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setNotice({
          type: "error",
          text: e instanceof Error ? e.message : tRef.current("加载解析结果失败", "Failed to load parse results"),
        });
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

  const parsedLines = useMemo(
    () => urlsText.split("\n").map((s) => s.trim()).filter(Boolean),
    [urlsText]
  );

  const duplicateNoticeCount = useMemo(() => {
    if (!parsedLines.length || !tasks.length) return 0;
    const completedUrls = new Set(
      tasks.filter((tk) => tk.status === "completed").map((tk) => tk.source_url.trim())
    );
    let hits = 0;
    for (const ln of parsedLines) {
      const m = ln.match(/https?:\/\/[^\s<>"']+/i);
      const u = (m ? m[0] : ln).replace(/[.,;!?，。；！？)]+$/, "");
      if (completedUrls.has(u)) hits++;
    }
    return hits;
  }, [parsedLines, tasks]);

  const submitUrls = async (urls: string[]) => {
    if (!urls.length || submitting) return;
    setSubmitting(true);
    setNotice(null);
    try {
      const payload: Record<string, unknown> =
        urls.length === 1
          ? { url: urls[0], media_kind: "auto" }
          : { urls: urls.slice(0, 50), media_kind: "auto" };
      if (autoSaveTarget) {
        payload.save_to = autoSaveTarget;
      }
      await apiFetch("/api/v1/parser/video", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      setUrlsText("");
      toast.success(
        autoSaveTarget
          ? t(
              `已提交 ${Math.min(urls.length, 50)} 条任务，解析完成后将自动保存到目标存储。`,
              `Queued ${Math.min(urls.length, 50)} task(s); will auto-save upon completion.`
            )
          : t(
              `已提交 ${Math.min(urls.length, 50)} 条解析任务，系统正在自动识别媒体类型。`,
              `Queued ${Math.min(urls.length, 50)} parse task${urls.length > 1 ? "s" : ""}.`
            )
      );
      void load(true);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("解析请求失败", "Parse request failed");
      setNotice({ type: "error", text: msg });
      toast.error(msg);
    } finally {
      setSubmitting(false);
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    await submitUrls(parsedLines);
  };

  const handlePasteClipboard = async () => {
    try {
      if (!navigator.clipboard?.readText) {
        toast.info(t("当前浏览器不支持一键读取剪贴板，请直接粘贴。", "Clipboard read is not supported here; paste manually."));
        return;
      }
      const clip = (await navigator.clipboard.readText()).trim();
      if (!clip) {
        toast.info(t("剪贴板为空。", "Clipboard is empty."));
        return;
      }
      setUrlsText((prev) => (prev.trim() ? `${prev.trim()}\n${clip}` : clip));
      toast.success(t("已从剪贴板粘贴内容。", "Pasted from clipboard."));
    } catch {
      toast.info(t("未获取剪贴板权限，请手动粘贴。", "Clipboard permission denied; paste manually."));
    }
  };

  const handleReparse = async (url: string) => {
    await submitUrls([url]);
  };

  return (
    <div className="space-y-6">
      <PageHeader
        title={t("媒体解析", "Media Parser")}
        description={t(
          "直接粘贴视频、图集或实况图链接（支持 App 分享口令），自动识别并支持无水印预览与下载。",
          "Paste video, gallery, or Live Photo links to auto-detect, preview, and download."
        )}
        actions={
          <>
            <Link
              href="/parser/history"
              className="inline-flex items-center justify-center gap-1.5 rounded-lg font-medium transition-colors bg-bg-elevated text-fg-primary hover:bg-bg-secondary border border-border-default min-h-[38px] sm:min-h-0 sm:h-8 px-3 sm:px-2.5 text-xs"
            >
              {t("全部记录", "History")}
              <ArrowRight className="h-3.5 w-3.5" aria-hidden="true" />
            </Link>
            <Button variant="outline" size="sm" onClick={() => load()} disabled={loading}>
              <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} aria-hidden="true" />
              {t("刷新", "Refresh")}
            </Button>
          </>
        }
      />

      <Card>
        <CardContent className="p-4 sm:p-5">
          <form onSubmit={handleSubmit} className="space-y-3">
            <div className="flex items-center justify-between gap-2">
              <label htmlFor="parser-urls" className="text-xs font-medium text-fg-secondary">
                {t("粘贴链接或分享文案（每行一条，单次最多 50 条）", "Paste URLs or share text (one per line, max 50)")}
              </label>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={handlePasteClipboard}
                  className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                >
                  <ClipboardPaste className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>{t("粘贴", "Paste")}</span>
                </button>
                {urlsText.trim() && (
                  <button
                    type="button"
                    onClick={() => setUrlsText("")}
                    className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-fg-muted hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                  >
                    <Eraser className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>{t("清空", "Clear")}</span>
                  </button>
                )}
              </div>
            </div>

            <Textarea
              id="parser-urls"
              rows={3}
              placeholder={t(
                "例如：https://v.douyin.com/... 或小红书 / B站 / X / YouTube 分享链接",
                "e.g. https://www.youtube.com/watch?v=... or X, Instagram, Pixiv, Douyin links"
              )}
              value={urlsText}
              onChange={(e) => setUrlsText(e.target.value)}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
                  e.preventDefault();
                  void submitUrls(parsedLines);
                }
              }}
            />

            {duplicateNoticeCount > 0 && (
              <div className="rounded-lg border border-status-warning-border bg-status-warning-bg/70 px-3 py-1.5 text-xs text-status-warning">
                {t(
                  `提示：检测到 ${duplicateNoticeCount} 条链接已在最近解析列表中，可直接下方预览/下载，或继续提交重新解析。`,
                  `Note: ${duplicateNoticeCount} URL(s) already exist in your recent results below; you can reuse them or re-parse.`
                )}
              </div>
            )}

            <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div className="flex flex-wrap items-center gap-1.5">
                {SUPPORTED_PILLS.map((name) => (
                  <span
                    key={name}
                    className="rounded-md bg-bg-secondary border border-border-subtle px-2 py-0.5 text-[11px] text-fg-muted"
                  >
                    {name}
                  </span>
                ))}
              </div>
              <div className="flex flex-col sm:flex-row items-stretch sm:items-center justify-end gap-2 shrink-0">
                {parsedLines.length > 0 && (
                  <span className="text-xs text-fg-muted tabular-nums self-end sm:self-center">
                    {t(`已识别 ${parsedLines.length} 条`, `${parsedLines.length} link${parsedLines.length > 1 ? "s" : ""}`)}
                  </span>
                )}
                <Select
                  aria-label={t("解析完成后自动保存目标", "Auto-save target after parse")}
                  className="w-full sm:w-auto text-xs"
                  value={autoSaveTarget}
                  onChange={(e) => setAutoSaveTarget(e.target.value)}
                >
                  <option value="">{t("解析后：仅预览/手动下载", "After parse: Preview only")}</option>
                  <option value="local">{t("解析后自动存：服务器本地", "Auto-save: Server Local")}</option>
                  <option value="openlist">{t("解析后自动存：OpenList 网盘", "Auto-save: OpenList")}</option>
                  <option value="r2">{t("解析后自动存：Cloudflare R2", "Auto-save: Cloudflare R2")}</option>
                  <option value="s3">{t("解析后自动存：S3 对象存储", "Auto-save: S3")}</option>
                  <option value="default">{t("解析后自动存：系统默认存储", "Auto-save: Default Storage")}</option>
                </Select>
                <Button type="submit" disabled={submitting || parsedLines.length === 0} className="w-full sm:w-auto shrink-0">
                  <Search className="h-4 w-4" aria-hidden="true" />
                  {submitting ? t("正在提交…", "Queuing…") : t("开始解析", "Parse Now")}
                </Button>
              </div>
            </div>
          </form>
          {notice && <Alert variant={notice.type} className="mt-4">{notice.text}</Alert>}
        </CardContent>
      </Card>

      <Card className="overflow-hidden">
        <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
          <div className="flex items-center gap-2 min-w-0">
            <CardTitle>{t("最近解析", "Recent Results")}</CardTitle>
            {hasPending && (
              <span className="inline-flex items-center gap-1 text-[11px] text-status-info font-medium">
                <RefreshCw className="h-3 w-3 animate-spin" aria-hidden="true" />
                {t("自动更新中", "Updating")}
              </span>
            )}
          </div>
          <div className="flex items-center gap-2.5 shrink-0">
            <ViewModeToggle value={viewMode} onChange={setViewMode} />
            <Link
              href="/parser/history"
              className="hidden sm:inline-flex items-center gap-1 text-xs text-fg-muted hover:text-fg-primary transition-colors"
            >
              {t("全部记录", "All History")}
              <ArrowRight className="h-3 w-3" aria-hidden="true" />
            </Link>
          </div>
        </CardHeader>
        <CardContent className="p-0">
          {loading && tasks.length === 0 ? (
            <TableSkeleton rows={3} cols={6} />
          ) : tasks.length === 0 ? (
            <EmptyState
              icon={Search}
              title={t("还没有解析记录", "No parse results yet")}
              description={t("在上方输入框粘贴任意支持的媒体链接即可开始解析。", "Paste a supported media link above to start parsing.")}
            />
          ) : (
            <ParseTaskList
              tasks={tasks}
              viewMode={viewMode}
              onError={(msg) => toast.error(msg)}
              onReparse={handleReparse}
              onSaved={() => void load(true)}
            />
          )}
        </CardContent>
      </Card>
    </div>
  );
}
