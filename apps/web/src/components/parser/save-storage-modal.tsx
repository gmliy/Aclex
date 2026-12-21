"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ArrowLeft,
  CheckCircle2,
  ChevronRight,
  Cloud,
  Database,
  Folder,
  FolderSync,
  HardDrive,
  RefreshCw,
  X,
} from "lucide-react";
import { apiFetch } from "@/lib/api";
import { cn } from "@/lib/utils";
import { Alert, Button, Input, Select } from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";

export type StorageTargetKind = "local" | "openlist" | "r2" | "s3";

interface StorageConfig {
  storage_backend: string;
  storage_delete_local: boolean;
  openlist_configured: boolean;
  openlist_default_dir: string;
  r2_configured: boolean;
  r2_bucket: string;
  r2_prefix: string;
  s3_configured: boolean;
  s3_bucket: string;
  s3_prefix: string;
}

interface OpenListDir {
  name: string;
  path: string;
}

export function SaveStorageModal({
  taskId,
  title,
  hasLivePhotos = false,
  itemIndex,
  onClose,
  onSubmitted,
}: {
  taskId: string;
  title: string;
  hasLivePhotos?: boolean;
  itemIndex?: number;
  onClose: () => void;
  onSubmitted: (target: StorageTargetKind) => void;
}) {
  const { t } = useLocale();
  const [cfg, setCfg] = useState<StorageConfig>({
    storage_backend: "local",
    storage_delete_local: false,
    openlist_configured: false,
    openlist_default_dir: "/",
    r2_configured: false,
    r2_bucket: "",
    r2_prefix: "",
    s3_configured: false,
    s3_bucket: "",
    s3_prefix: "",
  });
  const [loadingCfg, setLoadingCfg] = useState(true);
  const [target, setTarget] = useState<StorageTargetKind>("local");
  const [deleteLocal, setDeleteLocal] = useState(false);
  const [prefix, setPrefix] = useState("");
  const [livePhotoMode, setLivePhotoMode] = useState("auto");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // OpenList directory browser state
  const [olPath, setOlPath] = useState("/");
  const [olDirs, setOlDirs] = useState<OpenListDir[]>([]);
  const [olLoading, setOlLoading] = useState(false);
  const [olError, setOlError] = useState<string | null>(null);

  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const submittingRef = useRef(false);

  useEffect(() => {
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !submittingRef.current) onCloseRef.current();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  useEffect(() => {
    let active = true;
    apiFetch<Partial<StorageConfig>>("/api/v1/auth/settings")
      .then((res) => {
        if (!active || !res.data) return;
        const d = res.data;
        const next: StorageConfig = {
          storage_backend: d.storage_backend || "local",
          storage_delete_local: Boolean(d.storage_delete_local),
          openlist_configured: Boolean(d.openlist_configured),
          openlist_default_dir: d.openlist_default_dir || "/",
          r2_configured: Boolean(d.r2_configured),
          r2_bucket: d.r2_bucket || "",
          r2_prefix: d.r2_prefix || "",
          s3_configured: Boolean(d.s3_configured),
          s3_bucket: d.s3_bucket || "",
          s3_prefix: d.s3_prefix || "",
        };
        setCfg(next);
        setDeleteLocal(next.storage_delete_local);
        setOlPath(next.openlist_default_dir || "/");
        if (next.storage_backend === "openlist" && next.openlist_configured) {
          setTarget("openlist");
        } else if (next.storage_backend === "r2" && next.r2_configured) {
          setTarget("r2");
          setPrefix(next.r2_prefix);
        } else if (next.storage_backend === "s3" && next.s3_configured) {
          setTarget("s3");
          setPrefix(next.s3_prefix);
        } else {
          setTarget("local");
        }
      })
      .catch(() => {})
      .finally(() => {
        if (active) setLoadingCfg(false);
      });
    return () => {
      active = false;
    };
  }, []);

  const loadOlDirs = useCallback(async (dirPath: string) => {
    setOlLoading(true);
    setOlError(null);
    try {
      const res = await apiFetch<{ path: string; dirs: OpenListDir[] }>(
        `/api/v1/openlist/dirs?path=${encodeURIComponent(dirPath)}`
      );
      setOlPath(res.data?.path || dirPath);
      setOlDirs(res.data?.dirs || []);
    } catch (e) {
      setOlDirs([]);
      setOlError(e instanceof Error ? e.message : t("加载网盘目录失败", "Failed to load directories"));
    } finally {
      setOlLoading(false);
    }
  }, [t]);

  useEffect(() => {
    if (target === "openlist" && cfg.openlist_configured) {
      void loadOlDirs(olPath || "/");
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target, cfg.openlist_configured]);

  const handleSelectTarget = (next: StorageTargetKind) => {
    setError(null);
    setTarget(next);
    if (next === "r2") setPrefix(cfg.r2_prefix || "");
    if (next === "s3") setPrefix(cfg.s3_prefix || "");
  };

  const parentPath =
    olPath === "/"
      ? null
      : olPath.replace(/\/+$/, "").split("/").slice(0, -1).join("/") || "/";

  const handleSubmit = async () => {
    if (submitting) return;
    setSubmitting(true);
    submittingRef.current = true;
    setError(null);
    try {
      const body: Record<string, unknown> = {
        storage_target: target,
      };
      if (target === "openlist") {
        body.target_dir = olPath || "/";
        body.delete_local = deleteLocal;
      } else if (target === "r2" || target === "s3") {
        body.prefix = prefix.trim();
        body.delete_local = deleteLocal;
      }
      if (typeof itemIndex === "number" && itemIndex >= 0) {
        body.index = itemIndex;
      }
      if (hasLivePhotos) {
        body.live_photo_mode = livePhotoMode;
      }
      await apiFetch(`/api/v1/parser/tasks/${encodeURIComponent(taskId)}/save`, {
        method: "POST",
        body: JSON.stringify(body),
      });
      onSubmitted(target);
    } catch (e) {
      setError(e instanceof Error ? e.message : t("提交保存失败", "Failed to start saving"));
      setSubmitting(false);
      submittingRef.current = false;
    }
  };

  const options: {
    id: StorageTargetKind;
    title: string;
    desc: string;
    icon: React.ComponentType<{ className?: string }>;
    ready: boolean;
  }[] = [
    {
      id: "local",
      title: t("服务器本地", "Server Local"),
      desc: t("直接下载到服务器媒体库", "Save to Media Library disk"),
      icon: HardDrive,
      ready: true,
    },
    {
      id: "openlist",
      title: t("OpenList 网盘", "OpenList Drive"),
      desc: cfg.openlist_configured
        ? t("下载并上传到指定网盘目录", "Save & upload to OpenList")
        : t("需先在系统设置中配置", "Configure in Settings first"),
      icon: FolderSync,
      ready: cfg.openlist_configured,
    },
    {
      id: "r2",
      title: "Cloudflare R2",
      desc: cfg.r2_configured
        ? cfg.r2_bucket
          ? t(`存储桶：${cfg.r2_bucket}`, `Bucket: ${cfg.r2_bucket}`)
          : t("下载并上传到 R2", "Save & upload to R2")
        : t("需先在系统设置中配置", "Configure in Settings first"),
      icon: Cloud,
      ready: cfg.r2_configured,
    },
    {
      id: "s3",
      title: t("S3 对象存储", "S3 Storage"),
      desc: cfg.s3_configured
        ? cfg.s3_bucket
          ? t(`存储桶：${cfg.s3_bucket}`, `Bucket: ${cfg.s3_bucket}`)
          : t("下载并上传到 S3", "Save & upload to S3")
        : t("需先在系统设置中配置", "Configure in Settings first"),
      icon: Database,
      ready: cfg.s3_configured,
    },
  ];

  const selectedOpt = options.find((o) => o.id === target);

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center p-4"
      role="dialog"
      aria-modal="true"
      aria-label={t("保存到存储", "Save to Storage")}
    >
      <div
        className="fixed inset-0 bg-black/45 backdrop-blur-[2px]"
        onClick={() => !submitting && onClose()}
      />
      <div className="relative z-10 flex max-h-[88dvh] w-full max-w-lg flex-col rounded-xl border border-border-default bg-bg-elevated p-5 shadow-modal pb-safe animate-modal-enter">
        <div className="flex items-start justify-between gap-3 pb-3 border-b border-border-subtle">
          <div className="min-w-0">
            <h2 className="text-base font-semibold text-fg-primary">
              {t("下载并保存到存储", "Save Parsed Media to Storage")}
            </h2>
            <p className="text-xs text-fg-muted truncate mt-0.5" title={title}>
              {title}
            </p>
          </div>
          <button
            type="button"
            onClick={() => !submitting && onClose()}
            className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
            aria-label={t("关闭", "Close")}
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="mt-4 space-y-4 overflow-y-auto pr-0.5">
          {loadingCfg ? (
            <div className="py-8 text-center text-xs text-fg-muted">{t("正在读取存储配置…", "Loading storage targets…")}</div>
          ) : (
            <>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                {options.map((opt) => {
                  const Icon = opt.icon;
                  const selected = target === opt.id;
                  return (
                    <button
                      key={opt.id}
                      type="button"
                      disabled={!opt.ready || submitting}
                      onClick={() => handleSelectTarget(opt.id)}
                      className={cn(
                        "flex items-start gap-2.5 rounded-xl border p-3 text-left transition-colors",
                        selected
                          ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                          : "border-border-default bg-bg-elevated hover:border-fg-muted/50",
                        !opt.ready && "opacity-50 cursor-not-allowed hover:border-border-default"
                      )}
                    >
                      <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-border-subtle bg-bg-primary text-fg-secondary">
                        <Icon className="h-4 w-4" aria-hidden="true" />
                      </div>
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center justify-between gap-1">
                          <span className="text-xs sm:text-sm font-medium text-fg-primary truncate">{opt.title}</span>
                          {opt.ready && opt.id !== "local" && (
                            <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-status-success" aria-hidden="true" />
                          )}
                        </div>
                        <p className="text-[11px] text-fg-muted truncate mt-0.5">{opt.desc}</p>
                      </div>
                    </button>
                  );
                })}
              </div>

              {target === "openlist" && cfg.openlist_configured && (
                <div className="space-y-2 rounded-xl border border-border-subtle bg-bg-secondary/40 p-3">
                  <div className="flex items-center justify-between text-xs font-medium text-fg-secondary">
                    <span>{t("选择 OpenList 目录", "OpenList Directory")}</span>
                    <button
                      type="button"
                      onClick={() => loadOlDirs(olPath || "/")}
                      disabled={olLoading}
                      className="text-[11px] text-fg-muted hover:text-fg-primary"
                    >
                      {t("刷新目录", "Refresh")}
                    </button>
                  </div>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      disabled={!parentPath || olLoading || submitting}
                      onClick={() => parentPath && loadOlDirs(parentPath)}
                      aria-label={t("返回上级目录", "Parent directory")}
                      className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-default bg-bg-elevated text-fg-primary hover:bg-bg-subtle disabled:opacity-40"
                    >
                      <ArrowLeft className="h-3.5 w-3.5" />
                    </button>
                    <div className="min-w-0 flex-1 truncate rounded-md border border-border-subtle bg-bg-elevated px-2.5 py-1.5 font-mono text-xs text-fg-primary">
                      {olPath}
                    </div>
                  </div>
                  <div className="max-h-36 overflow-y-auto rounded-lg border border-border-subtle bg-bg-elevated">
                    {olLoading ? (
                      <div className="flex items-center justify-center gap-2 py-5 text-xs text-fg-muted">
                        <RefreshCw className="h-3.5 w-3.5 animate-spin" />
                        {t("加载目录中…", "Loading…")}
                      </div>
                    ) : olError ? (
                      <div className="p-2.5 text-xs text-status-danger">{olError}</div>
                    ) : olDirs.length === 0 ? (
                      <div className="py-4 text-center text-xs text-fg-muted">
                        {t("无子目录，将保存到当前目录。", "No subfolders; will save here.")}
                      </div>
                    ) : (
                      <div className="divide-y divide-border-subtle">
                        {olDirs.map((d) => (
                          <button
                            key={d.path}
                            type="button"
                            onClick={() => loadOlDirs(d.path)}
                            className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs text-fg-primary hover:bg-bg-secondary"
                          >
                            <Folder className="h-3.5 w-3.5 shrink-0 text-fg-muted" />
                            <span className="truncate flex-1">{d.name}</span>
                            <ChevronRight className="h-3.5 w-3.5 shrink-0 text-fg-muted" />
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
              )}

              {(target === "r2" || target === "s3") && selectedOpt?.ready && (
                <div>
                  <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="parse-save-prefix">
                    {t("目录前缀（可选，留空保存到存储桶根目录）", "Folder Prefix (optional)")}
                  </label>
                  <Input
                    id="parse-save-prefix"
                    placeholder="parsed"
                    value={prefix}
                    disabled={submitting}
                    onChange={(e) => setPrefix(e.target.value)}
                  />
                </div>
              )}

              {hasLivePhotos && (
                <div>
                  <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="parse-save-lp">
                    {t("实况图保存格式", "Live Photo Format")}
                  </label>
                  <Select
                    id="parse-save-lp"
                    className="w-full"
                    value={livePhotoMode}
                    disabled={submitting}
                    onChange={(e) => setLivePhotoMode(e.target.value)}
                  >
                    <option value="auto">{t("原图 + 实况视频（推荐）", "Still + Live Video (Recommended)")}</option>
                    <option value="motion">{t("安卓动态照片 (MVIMG_*.jpg)", "Android Motion Photo (.jpg)")}</option>
                    <option value="video">{t("仅实况视频 (.mp4)", "Live Video Only (.mp4)")}</option>
                    <option value="image">{t("仅静态原图", "Still Image Only")}</option>
                    <option value="livp">{t("苹果实况包 (.livp)", "Apple Bundle (.livp)")}</option>
                  </Select>
                </div>
              )}

              {target !== "local" && selectedOpt?.ready && (
                <label className="flex cursor-pointer items-center gap-2 text-xs sm:text-sm text-fg-secondary">
                  <input
                    type="checkbox"
                    className="h-4 w-4 accent-action-primary"
                    checked={deleteLocal}
                    disabled={submitting}
                    onChange={(e) => setDeleteLocal(e.target.checked)}
                  />
                  <span>{t("上传成功后删除服务器本地副本（节省磁盘空间）", "Delete local copy after upload completes")}</span>
                </label>
              )}

              {error && <Alert variant="error">{error}</Alert>}
            </>
          )}
        </div>

        <div className="mt-5 flex flex-col-reverse sm:flex-row sm:justify-end gap-2 pt-3 border-t border-border-subtle">
          <Button type="button" variant="outline" onClick={onClose} disabled={submitting}>
            {t("取消", "Cancel")}
          </Button>
          <Button
            type="button"
            variant="primary"
            onClick={handleSubmit}
            disabled={loadingCfg || submitting || !selectedOpt?.ready}
          >
            {submitting
              ? t("正在提交…", "Starting…")
              : target === "local"
              ? t("下载到服务器", "Save to Server")
              : t(`保存到 ${selectedOpt?.title || target}`, `Save to ${selectedOpt?.title || target}`)}
          </Button>
        </div>
      </div>
    </div>
  );
}
