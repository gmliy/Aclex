"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Activity, Blocks, KeyRound, RefreshCw, Search, ShieldCheck, Upload, X } from "lucide-react";
import { apiFetch } from "@/lib/api";
import { cn } from "@/lib/utils";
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
  StatusBadge,
  TableSkeleton,
  Textarea,
  ToggleSwitch,
} from "@/components/ui/primitives";
import { translateCapability, useLocale } from "@/components/ui/locale-provider";
import { useToast } from "@/components/ui/toast-provider";
import { useViewMode, ViewModeToggle } from "@/components/ui/view-mode-toggle";

// Must stay in sync with maxPlatformCredentials in apps/api/internal/handler/platforms.go.
const MAX_COOKIE_POOL = 8;

interface KuaishouPoolAccount {
  label: string;
  has_live_auth: boolean;
  status: "active" | "captcha_cooldown" | "rate_limit_cooldown" | "no_live_auth";
  cooldown_remaining_seconds: number;
  captcha_remaining_seconds: number;
}

interface KuaishouPoolStatus {
  total: number;
  active: number;
  rate_limited: number;
  captcha_blocked: number;
  anon_blocked_remaining_seconds: number;
  accounts: KuaishouPoolAccount[];
}

interface PlatformCredential {
  label: string;
  credential_type: string;
  is_active: boolean;
  expires_at?: string;
  last_verified_at?: string;
  created_at?: string;
  updated_at?: string;
}

interface Platform {
  id: string;
  code: string;
  name: string;
  category: string;
  engine: string;
  enabled: boolean;
  version: string;
  health_status: string;
  last_error?: string;
  has_credentials: boolean;
  cookie_required?: boolean;
  cookie_account?: string;
  domains: string[];
  capabilities: Record<string, boolean>;
}

type PlatformFilter = "all" | "enabled" | "needs_cookie" | "issue";

export default function PlatformsPage() {
  const { locale, t } = useLocale();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [viewMode, setViewMode] = useViewMode("platforms", "grid");
  const [platforms, setPlatforms] = useState<Platform[]>([]);
  const [loading, setLoading] = useState(true);
  const [filter, setFilter] = useState<PlatformFilter>("all");
  const [searchText, setSearchText] = useState("");
  const [editingCode, setEditingCode] = useState<string | null>(null);
  const [editingName, setEditingName] = useState<string>("");
  const [cookieText, setCookieText] = useState("");
  const [uploadedFileName, setUploadedFileName] = useState<string | null>(null);
  const [savingCookie, setSavingCookie] = useState(false);
  const [busyCode, setBusyCode] = useState<string | null>(null);
  const [cookieCredentials, setCookieCredentials] = useState<PlatformCredential[]>([]);
  const [ksPoolStatus, setKsPoolStatus] = useState<KuaishouPoolStatus | null>(null);
  const [cookieLabel, setCookieLabel] = useState("default");
  const [deletingLabel, setDeletingLabel] = useState<string | null>(null);
  const [batchChecking, setBatchChecking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const load = useCallback(async (silent = false) => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;

    if (!silent) {
      setLoading(true);
      setError(null);
    }
    try {
      const res = await apiFetch<Platform[]>("/api/v1/platforms", { signal: controller.signal });
      if (controller.signal.aborted) return;
      // generic 是兜底解析器，不是真实平台，不在平台管理展示（后端兜底行为不变）
      setPlatforms((res.data || []).filter((p) => p.code !== "generic"));
    } catch (e) {
      if (e instanceof Error && e.name === "AbortError") return;
      if (!silent) {
        setError(e instanceof Error ? e.message : tRef.current("加载平台列表失败", "Failed to load platforms"));
      }
    } finally {
      if (!controller.signal.aborted) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    load();
    return () => {
      abortRef.current?.abort();
    };
  }, [load]);

  useEffect(() => {
    if (!editingCode) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !savingCookie) {
        setEditingCode(null);
        setCookieText("");
        setUploadedFileName(null);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [editingCode, savingCookie]);

  const toggle = async (p: Platform) => {
    if (busyCode || batchChecking) return;
    setBusyCode(p.code);
    try {
      await apiFetch(`/api/v1/platforms/${p.code}`, {
        method: "PATCH",
        body: JSON.stringify({ enabled: !p.enabled }),
      });
      toast.success(
        !p.enabled
          ? t(`已启用 ${p.name}`, `Enabled ${p.name}`)
          : t(`已禁用 ${p.name}`, `Disabled ${p.name}`)
      );
      await load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("切换平台状态失败", "Failed to toggle platform"));
    } finally {
      setBusyCode(null);
    }
  };

  const healthCheck = async (code: string, name?: string) => {
    if (busyCode || batchChecking) return;
    setBusyCode(code);
    try {
      const res = await apiFetch<{ health_status?: string; last_error?: string; message?: string }>(
        `/api/v1/platforms/${code}/health-check`,
        { method: "POST" }
      );
      const status = res.data?.health_status || "healthy";
      const label = name || code;
      if (status !== "healthy") {
        const detail = res.data?.last_error ? `：${res.data.last_error}` : "";
        toast.error(
          t(
            `${label} 检测异常（${status}）${detail}`,
            `${label} health check returned ${status}${res.data?.last_error ? `: ${res.data.last_error}` : ""}`
          )
        );
      } else {
        const extra = res.data?.message ? `（${res.data.message}）` : "";
        toast.success(t(`${label} 检测正常${extra}`, `${label} is healthy${extra}`));
      }
      await load(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("健康检查失败", "Health check failed"));
    } finally {
      setBusyCode(null);
    }
  };

  const batchHealthCheck = async () => {
    const targets = filteredPlatforms.filter((p) => p.enabled);
    if (targets.length === 0 || batchChecking) return;
    setBatchChecking(true);
    toast.info(t(`正在批量检测 ${targets.length} 个已启用平台…`, `Checking ${targets.length} enabled platforms…`));
    let passed = 0;
    let failed = 0;
    for (const p of targets) {
      try {
        const res = await apiFetch<{ health_status?: string }>(`/api/v1/platforms/${p.code}/health-check`, {
          method: "POST",
        });
        if ((res.data?.health_status || "healthy") === "healthy") passed++;
        else failed++;
      } catch {
        failed++;
      }
    }
    await load(true);
    setBatchChecking(false);
    if (failed === 0) {
      toast.success(t(`批量检测完成：全部 ${passed} 个平台正常。`, `Batch check complete: all ${passed} healthy.`));
    } else {
      toast.warning(
        t(`批量检测完成：${passed} 个正常，${failed} 个异常。`, `Batch check complete: ${passed} healthy, ${failed} issues.`)
      );
    }
  };

  const fetchCookieCredentials = async (code: string) => {
    try {
      const res = await apiFetch<PlatformCredential[]>(`/api/v1/platforms/${code}/credentials`);
      setCookieCredentials(res.data || []);
    } catch {
      setCookieCredentials([]);
    }
    if (code === "kuaishou") {
      try {
        const poolRes = await apiFetch<KuaishouPoolStatus>("/api/v1/platforms/kuaishou/cookie-pool");
        setKsPoolStatus(poolRes.data || null);
      } catch {
        setKsPoolStatus(null);
      }
    } else {
      setKsPoolStatus(null);
    }
  };

  const openCookieEditor = async (p: Platform) => {
    setCookieText("");
    setCookieLabel("default");
    setUploadedFileName(null);
    setEditingCode(p.code);
    setEditingName(p.name);
    await fetchCookieCredentials(p.code);
  };

  const closeCookieEditor = () => {
    if (savingCookie || deletingLabel) return;
    setEditingCode(null);
    setCookieText("");
    setCookieLabel("default");
    setUploadedFileName(null);
    setCookieCredentials([]);
    setKsPoolStatus(null);
    setDeletingLabel(null);
  };

  const handleCookieFileUpload = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = "";
    if (!file) return;
    if (file.size > 512 * 1024) {
      toast.error(t("Cookie 文件不能超过 512KB。", "Cookie file must be smaller than 512KB."));
      return;
    }
    try {
      const text = await file.text();
      if (!text.trim()) {
        toast.error(t("上传的文件内容为空。", "Uploaded file is empty."));
        return;
      }
      setCookieText(text.trim());
      setUploadedFileName(file.name);
      toast.info(t(`已导入「${file.name}」，点击保存即可生效。`, `Imported "${file.name}". Click Save to apply.`));
    } catch {
      toast.error(t("读取 Cookie 文件失败。", "Failed to read cookie file."));
    }
  };

  const saveCookie = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editingCode || !cookieText.trim() || savingCookie) return;
    setSavingCookie(true);
    try {
      await apiFetch(`/api/v1/platforms/${editingCode}/credentials`, {
        method: "POST",
        body: JSON.stringify({
          label: cookieLabel.trim() || "default",
          credential_type: "cookie",
          payload: cookieText.trim(),
        }),
      });
      setCookieText("");
      setCookieLabel("default");
      setUploadedFileName(null);
      await fetchCookieCredentials(editingCode);
      await load(true);
      toast.success(t("加密 Cookie 已保存。", "Encrypted cookie saved."));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("保存失败", "Could not save"));
    } finally {
      setSavingCookie(false);
    }
  };

  const deleteCookie = async (label: string) => {
    if (!editingCode || deletingLabel) return;
    if (!window.confirm(t(`确定删除 Cookie「${label}」？`, `Delete cookie "${label}"?`))) return;
    setDeletingLabel(label);
    try {
      await apiFetch(`/api/v1/platforms/${editingCode}/credentials/${label}`, { method: "DELETE" });
      await fetchCookieCredentials(editingCode);
      await load(true);
      toast.success(t("已删除 Cookie。", "Cookie deleted."));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("删除失败", "Could not delete cookie"));
    } finally {
      setDeletingLabel(null);
    }
  };

  const counts = useMemo(() => {
    let enabled = 0;
    let needsCookie = 0;
    let issue = 0;
    for (const p of platforms) {
      if (p.enabled) enabled++;
      if (p.cookie_required && !p.has_credentials) needsCookie++;
      if (p.health_status !== "healthy" || Boolean(p.last_error)) issue++;
    }
    return { all: platforms.length, enabled, needsCookie, issue };
  }, [platforms]);

  const filteredPlatforms = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return platforms.filter((p) => {
      if (filter === "enabled" && !p.enabled) return false;
      if (filter === "needs_cookie" && !(p.cookie_required && !p.has_credentials)) return false;
      if (filter === "issue" && p.health_status === "healthy" && !p.last_error) return false;
      if (!q) return true;
      return [p.name, p.code, p.engine, ...(p.domains || [])]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q));
    });
  }, [platforms, filter, searchText]);

  const isCookieRecommended = (p: Platform) =>
    !p.cookie_required &&
    (Boolean(p.capabilities?.cookie_recommended) || ["youtube", "xiaohongshu", "weibo"].includes(p.code));

  const renderCookiePolicyBadge = (p: Platform) => {
    if (p.cookie_required === true) {
      return !p.has_credentials ? (
        <span className="inline-flex shrink-0 items-center rounded-full border border-status-warning-border bg-status-warning-bg px-1.5 py-0.5 text-[10px] font-medium text-status-warning">
          {t("需 Cookie", "Cookie Req")}
        </span>
      ) : null;
    }
    if (isCookieRecommended(p)) {
      return (
        <span className="inline-flex shrink-0 items-center rounded-full border border-border-default bg-bg-secondary px-1.5 py-0.5 text-[10px] font-medium text-fg-secondary">
          {t("建议 Cookie", "Cookie Rec")}
        </span>
      );
    }
    return (
      <span className="inline-flex shrink-0 items-center rounded-full border border-status-success-border bg-status-success-bg px-1.5 py-0.5 text-[10px] font-medium text-status-success">
        {t("无需 Cookie", "No Cookie")}
      </span>
    );
  };

  const cookieSummary = (p: Platform) =>
    p.has_credentials
      ? p.cookie_account
        ? t(`已配置（${p.cookie_account}）`, `Configured (${p.cookie_account})`)
        : t("已保存（点检测验证）", "Saved (click Check)")
      : isCookieRecommended(p)
      ? t("免登可用（建议配置防风控）", "Optional (recommended)")
      : p.cookie_required === false
      ? t("免 Cookie", "Not required")
      : t("未配置", "Not configured");

  return (
    <div className="space-y-5">
      <PageHeader
        title={t("平台管理", "Platforms")}
        description={t(
          "管理各内容平台的启用状态、连接健康检测与加密 Cookie 凭证。",
          "Manage supported platforms, health checks, and encrypted login cookies."
        )}
        actions={
          <>
            <ViewModeToggle value={viewMode} onChange={setViewMode} />
            <Button
              variant="outline"
              size="sm"
              onClick={batchHealthCheck}
              disabled={loading || batchChecking || counts.enabled === 0}
            >
              <ShieldCheck className={`h-3.5 w-3.5 ${batchChecking ? "animate-pulse" : ""}`} aria-hidden="true" />
              {batchChecking ? t("检测中…", "Checking…") : t("批量检测", "Check All")}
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
            { id: "all", label: t("全部", "All"), count: counts.all },
            { id: "enabled", label: t("已启用", "Enabled"), count: counts.enabled },
            { id: "needs_cookie", label: t("需配 Cookie", "Needs Cookie"), count: counts.needsCookie },
            {
              id: "issue",
              label: t("异常", "Issues"),
              count: counts.issue,
              dot: counts.issue > 0 ? "bg-status-warning" : undefined,
            },
          ]}
        />
        <div className="relative sm:w-64">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-muted" aria-hidden="true" />
          <Input
            aria-label={t("搜索平台", "Search platforms")}
            className="pl-9"
            placeholder={t("搜索平台名、代码或域名…", "Search name, code, domain…")}
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
          />
        </div>
      </div>

      {loading && platforms.length === 0 ? (
        <Card>
          <TableSkeleton rows={4} cols={4} />
        </Card>
      ) : filteredPlatforms.length === 0 ? (
        <Card>
          <EmptyState
            icon={Blocks}
            title={platforms.length === 0 ? t("暂无平台", "No platforms found") : t("没有符合条件的平台", "No matching platforms")}
          />
        </Card>
      ) : viewMode === "grid" ? (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
          {filteredPlatforms.map((p) => (
            <Card key={p.code} className="flex flex-col justify-between hover:border-fg-muted/50">
              <CardHeader className="flex-row items-center justify-between gap-2 space-y-0 py-3">
                <div className="min-w-0">
                  <div className="flex items-center gap-1.5 min-w-0">
                    <CardTitle className="truncate">{p.name}</CardTitle>
                    {renderCookiePolicyBadge(p)}
                  </div>
                  <p className="text-xs text-fg-muted font-mono truncate mt-0.5">
                    {p.engine}
                  </p>
                </div>
                <StatusBadge status={p.cookie_required && !p.has_credentials ? "unconfigured" : p.health_status} />
              </CardHeader>
              <CardContent className="flex-1 flex flex-col justify-between space-y-3 pt-3.5">
                <div className="space-y-2.5">
                  <div className="flex flex-wrap gap-1.5">
                    {Object.entries(p.capabilities || {})
                      .filter(([k, v]) => Boolean(v) && k !== "cookie_recommended")
                      .map(([k]) => (
                        <span
                          key={k}
                          className="rounded-md border border-border-subtle bg-bg-secondary px-2 py-0.5 text-[11px] text-fg-secondary"
                        >
                          {translateCapability(k, locale)}
                        </span>
                      ))}
                  </div>
                  <div className="text-xs text-fg-muted">
                    {t("登录凭证：", "Cookie: ")}
                    <span className="text-fg-secondary">{cookieSummary(p)}</span>
                  </div>
                  {p.last_error && (
                    <div className="rounded-lg border border-status-danger-border bg-status-danger-bg px-2.5 py-1.5 text-xs text-status-danger break-words">
                      {p.last_error}
                    </div>
                  )}
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2 pt-2.5 border-t border-border-subtle">
                  <div className="inline-flex items-center gap-2">
                    <ToggleSwitch
                      checked={p.enabled}
                      onChange={() => toggle(p)}
                      disabled={busyCode === p.code || batchChecking}
                      ariaLabel={t(`切换 ${p.name} 启用状态`, `Toggle ${p.name}`)}
                      size="sm"
                    />
                    <span className={cn("text-xs", p.enabled ? "font-medium text-fg-primary" : "text-fg-muted")}>
                      {p.enabled ? t("已启用", "Enabled") : t("已禁用", "Disabled")}
                    </span>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <Button variant="outline" size="sm" onClick={() => openCookieEditor(p)}>
                      <KeyRound className="h-3.5 w-3.5" aria-hidden="true" /> Cookie
                    </Button>
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => healthCheck(p.code, p.name)}
                      disabled={busyCode === p.code || batchChecking}
                    >
                      <Activity className={`h-3.5 w-3.5 ${busyCode === p.code ? "animate-pulse" : ""}`} aria-hidden="true" />
                      {t("检测", "Check")}
                    </Button>
                  </div>
                </div>
              </CardContent>
            </Card>
          ))}
        </div>
      ) : (
        <Card className="overflow-hidden">
          <CardContent className="p-0">
            <div className="md:hidden divide-y divide-border-subtle">
              {filteredPlatforms.map((p) => (
                <div key={p.code} className="p-4 space-y-2.5">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        <span className="text-sm font-semibold text-fg-primary truncate">{p.name}</span>
                        {renderCookiePolicyBadge(p)}
                      </div>
                      <div className="text-xs text-fg-muted mt-0.5">
                        {p.engine} · Cookie: {cookieSummary(p)}
                      </div>
                    </div>
                    <StatusBadge status={p.cookie_required && !p.has_credentials ? "unconfigured" : p.health_status} />
                  </div>
                  {p.last_error && <div className="text-xs text-status-danger break-words">{p.last_error}</div>}
                  <div className="flex items-center justify-between gap-2 pt-1">
                    <div className="inline-flex items-center gap-2">
                      <ToggleSwitch
                        checked={p.enabled}
                        onChange={() => toggle(p)}
                        disabled={busyCode === p.code || batchChecking}
                        ariaLabel={t(`切换 ${p.name} 启用状态`, `Toggle ${p.name}`)}
                        size="sm"
                      />
                      <span className="text-xs text-fg-secondary">{p.enabled ? t("已启用", "Enabled") : t("已禁用", "Disabled")}</span>
                    </div>
                    <div className="flex items-center gap-1.5">
                      <Button variant="outline" size="sm" onClick={() => openCookieEditor(p)}>
                        <KeyRound className="h-3.5 w-3.5" aria-hidden="true" /> Cookie
                      </Button>
                      <Button
                        variant="outline"
                        size="sm"
                        onClick={() => healthCheck(p.code, p.name)}
                        disabled={busyCode === p.code || batchChecking}
                      >
                        <Activity className="h-3.5 w-3.5" aria-hidden="true" /> {t("检测", "Check")}
                      </Button>
                    </div>
                  </div>
                </div>
              ))}
            </div>
            <div className="hidden md:block overflow-x-auto">
              <table className="w-full text-sm">
                <thead>
                  <tr className="border-b border-border-subtle bg-bg-secondary text-left text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                    <th className="py-2.5 px-4 font-medium">{t("平台", "Platform")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("支持能力", "Capabilities")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("Cookie 状态", "Cookie")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("健康状态", "Health")}</th>
                    <th className="py-2.5 px-4 font-medium">{t("启用", "Enabled")}</th>
                    <th className="py-2.5 px-4 font-medium text-right">{t("操作", "Actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredPlatforms.map((p) => (
                    <tr key={p.code} className="border-b border-border-subtle last:border-0 hover:bg-bg-secondary/60 transition-colors">
                      <td className="py-2.5 px-4">
                        <div className="font-medium text-fg-primary">{p.name}</div>
                        <div className="text-xs font-mono text-fg-muted">
                          {p.engine}
                        </div>
                        {p.last_error && (
                          <div className="text-[11px] text-status-danger mt-0.5 max-w-xs break-words">{p.last_error}</div>
                        )}
                      </td>
                      <td className="py-2.5 px-4">
                        <div className="flex flex-wrap gap-1 max-w-xs">
                          {Object.entries(p.capabilities || {})
                            .filter(([k, v]) => Boolean(v) && k !== "cookie_recommended")
                            .map(([k]) => (
                              <span
                                key={k}
                                className="rounded border border-border-subtle bg-bg-secondary px-1.5 py-0.5 text-[11px] text-fg-secondary"
                              >
                                {translateCapability(k, locale)}
                              </span>
                            ))}
                        </div>
                      </td>
                      <td className="py-2.5 px-4 text-xs text-fg-secondary">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {renderCookiePolicyBadge(p)}
                          <span>{cookieSummary(p)}</span>
                        </div>
                      </td>
                      <td className="py-2.5 px-4">
                        <StatusBadge status={p.cookie_required && !p.has_credentials ? "unconfigured" : p.health_status} />
                      </td>
                      <td className="py-2.5 px-4">
                        <ToggleSwitch
                          checked={p.enabled}
                          onChange={() => toggle(p)}
                          disabled={busyCode === p.code || batchChecking}
                          ariaLabel={t(`切换 ${p.name} 启用状态`, `Toggle ${p.name}`)}
                          size="sm"
                        />
                      </td>
                      <td className="py-2.5 px-4 text-right whitespace-nowrap space-x-1.5">
                        <Button variant="outline" size="sm" onClick={() => openCookieEditor(p)}>
                          <KeyRound className="h-3.5 w-3.5" aria-hidden="true" /> Cookie
                        </Button>
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() => healthCheck(p.code, p.name)}
                          disabled={busyCode === p.code || batchChecking}
                        >
                          <Activity className={`h-3.5 w-3.5 ${busyCode === p.code ? "animate-pulse" : ""}`} aria-hidden="true" />
                          {t("检测", "Check")}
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

      {/* Cookie Configuration Modal */}
      {editingCode && (
        <div
          className="fixed inset-0 z-50 flex items-end sm:items-center justify-center p-4"
          role="dialog"
          aria-modal="true"
          aria-label={t(`配置 ${editingName || editingCode} Cookie`, `Configure Cookie for ${editingName || editingCode}`)}
        >
          <div className="fixed inset-0 bg-black/45 backdrop-blur-[2px]" onClick={closeCookieEditor} />
          <div className="relative z-10 w-full max-w-lg rounded-xl border border-border-default bg-bg-elevated p-5 shadow-modal pb-safe animate-modal-enter">
            <div className="flex items-start justify-between gap-3 pb-3 border-b border-border-subtle">
              <div>
                <h2 className="text-base font-semibold text-fg-primary">
                  {t(`配置 ${editingName || editingCode} Cookie`, `Configure ${editingName || editingCode} Cookie`)}
                </h2>
                <p className="text-xs text-fg-muted mt-0.5">
                  {t("支持 Netscape cookies.txt 格式或浏览器请求头 Cookie，保存后加密存储。", "Supports Netscape cookies.txt or raw Cookie header; stored encrypted.")}
                </p>
              </div>
              <button
                type="button"
                onClick={closeCookieEditor}
                className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-fg-muted hover:bg-bg-subtle hover:text-fg-primary"
                aria-label={t("关闭", "Close")}
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <form onSubmit={saveCookie} className="mt-4 space-y-3">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-fg-secondary">
                  {uploadedFileName
                    ? t(`已导入文件：${uploadedFileName}`, `Imported: ${uploadedFileName}`)
                    : t("粘贴内容或上传 .txt 文件", "Paste content or upload .txt")}
                </span>
                <div>
                  <input
                    ref={fileInputRef}
                    type="file"
                    accept=".txt,text/plain"
                    className="hidden"
                    onChange={handleCookieFileUpload}
                  />
                  <Button type="button" variant="outline" size="sm" onClick={() => fileInputRef.current?.click()}>
                    <Upload className="h-3.5 w-3.5" aria-hidden="true" />
                    {t("导入 .txt", "Import .txt")}
                  </Button>
                </div>
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center gap-2">
                  <label className="text-xs font-medium text-fg-secondary shrink-0">
                    {t("凭据名称", "Credential label")}
                  </label>
                  <Input
                    value={cookieLabel}
                    onChange={(e) => setCookieLabel(e.target.value)}
                    placeholder="default"
                    className="flex-1 min-w-0"
                    disabled={savingCookie}
                  />
                </div>
                <p className="text-xs text-fg-muted">
                  {t("同名将覆盖；建议为每个账号起不同名，如 大号、小号1", "Reused labels overwrite; use distinct names per account.")}
                </p>
              </div>

              <Textarea
                rows={5}
                aria-label={t(`${editingCode} Cookie 内容`, `Cookie payload for ${editingCode}`)}
                placeholder={t("粘贴 Netscape Cookie 内容或请求头字符串…", "Paste Netscape cookie file content or Cookie header…")}
                value={cookieText}
                onChange={(e) => setCookieText(e.target.value)}
              />

              <div className="flex flex-col-reverse sm:flex-row gap-2 sm:justify-end pt-2">
                <Button type="button" variant="outline" onClick={closeCookieEditor} disabled={savingCookie}>
                  {t("取消", "Cancel")}
                </Button>
                <Button type="submit" disabled={savingCookie || !cookieText.trim()}>
                  {savingCookie ? t("保存中…", "Saving…") : t("加密保存", "Save Encrypted")}
                </Button>
              </div>

              {cookieCredentials.length > 0 && (
                <div className="mt-4 space-y-1 pt-3 border-t border-border-subtle">
                  <div className="flex items-center justify-between mb-1.5">
                    <span className="text-xs font-semibold text-fg-secondary uppercase tracking-wider">
                      {t("已保存的 Cookie 账号", "Saved cookie accounts")}
                    </span>
                    <div className="flex items-center gap-2">
                      {editingCode === "kuaishou" && ksPoolStatus && (
                        <span className="text-[11px] text-fg-muted tabular-nums">
                          {t(
                            `可用 ${ksPoolStatus.active} · 限流 ${ksPoolStatus.rate_limited} · 滑块 ${ksPoolStatus.captcha_blocked}`,
                            `Active ${ksPoolStatus.active} · Limited ${ksPoolStatus.rate_limited} · Captcha ${ksPoolStatus.captcha_blocked}`
                          )}
                        </span>
                      )}
                      {cookieCredentials.length >= MAX_COOKIE_POOL && (
                        <span className="text-xs text-fg-muted">{t("已达上限", "Limit reached")}</span>
                      )}
                    </div>
                  </div>
                  {cookieCredentials.map((c) => {
                    const ksAcc = editingCode === "kuaishou"
                      ? ksPoolStatus?.accounts?.find((a) => a.label === c.label)
                      : undefined;
                    return (
                      <div
                        key={c.label}
                        className="flex items-center gap-2 px-2 py-1.5 rounded-lg border border-border-subtle bg-bg-secondary text-xs"
                      >
                        <span className="flex-1 truncate font-mono">{c.label}</span>
                        {ksAcc && (
                          <span
                            className={cn(
                              "inline-flex items-center rounded-full px-1.5 py-0.5 text-[10px] font-medium tabular-nums",
                              ksAcc.status === "active"
                                ? "bg-status-success-bg text-status-success"
                                : ksAcc.status === "captcha_cooldown"
                                ? "bg-status-danger-bg text-status-danger"
                                : "bg-status-warning-bg text-status-warning"
                            )}
                          >
                            {ksAcc.status === "active"
                              ? t("池内可用", "Ready")
                              : ksAcc.status === "captcha_cooldown"
                              ? t(`滑块冷却 ${ksAcc.captcha_remaining_seconds}s`, `Captcha ${ksAcc.captcha_remaining_seconds}s`)
                              : ksAcc.status === "rate_limit_cooldown"
                              ? t(`限流冷却 ${ksAcc.cooldown_remaining_seconds}s`, `Cooldown ${ksAcc.cooldown_remaining_seconds}s`)
                              : t("缺少直播登录态", "No live auth")}
                          </span>
                        )}
                        <span className="text-[10px] text-fg-muted">{c.credential_type}</span>
                        <span className="text-[10px]">
                          {c.is_active ? t("启用", "Active") : t("禁用", "Inactive")}
                        </span>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          onClick={() => deleteCookie(c.label)}
                          disabled={deletingLabel === c.label || savingCookie}
                        >
                          {deletingLabel === c.label ? t("删除中…", "Deleting…") : t("删除", "Delete")}
                        </Button>
                      </div>
                    );
                  })}
                </div>
              )}
            </form>
          </div>
        </div>
      )}
    </div>
  );
}
