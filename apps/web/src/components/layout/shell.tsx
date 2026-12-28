"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import {
  Activity,
  Blocks,
  Command,
  FileText,
  Film,
  FolderOpen,
  History,
  Languages,
  LayoutDashboard,
  ListTodo,
  LogOut,
  Menu,
  Monitor,
  Moon,
  Search,
  Settings,
  Sun,
  Tv,
  Video,
  X,
} from "lucide-react";
import {
  apiFetch,
  clearAuthToken,
  getAuthToken,
  isAuthTokenVerified,
  isTokenExpiredOrInvalid,
  markAuthTokenVerified,
  subscribeTaskEvents,
} from "@/lib/api";
import { AclexLogo } from "@/components/ui/logo";
import { cn } from "@/lib/utils";
import { useLocale } from "@/components/ui/locale-provider";
import { ThemePreference, useTheme } from "@/components/ui/theme-provider";
import { useToast } from "@/components/ui/toast-provider";
import pkg from "../../../package.json";

interface NavItem {
  href: string;
  labelZh: string;
  labelEn: string;
  shortZh?: string;
  shortEn?: string;
  icon: React.ComponentType<{ className?: string }>;
  badgeKey?: "recordings" | "tasks";
}

interface NavGroup {
  id: string;
  titleZh: string;
  titleEn: string;
  items: NavItem[];
}

const NAV_GROUPS: NavGroup[] = [
  {
    id: "overview",
    titleZh: "概览",
    titleEn: "Overview",
    items: [
      { href: "/", labelZh: "仪表盘", labelEn: "Dashboard", shortZh: "概览", shortEn: "Home", icon: LayoutDashboard },
    ],
  },
  {
    id: "parse",
    titleZh: "解析下载",
    titleEn: "Parsing",
    items: [
      { href: "/parser", labelZh: "媒体解析", labelEn: "Media Parser", shortZh: "解析", shortEn: "Parse", icon: Film },
      { href: "/parser/history", labelZh: "解析记录", labelEn: "Parse History", icon: History },
    ],
  },
  {
    id: "live",
    titleZh: "直播录制",
    titleEn: "Live",
    items: [
      { href: "/live/rooms", labelZh: "直播间管理", labelEn: "Live Rooms", icon: Tv },
      {
        href: "/live/monitor",
        labelZh: "开播监控",
        labelEn: "Live Monitor",
        shortZh: "监控",
        shortEn: "Live",
        icon: Activity,
        badgeKey: "recordings",
      },
      { href: "/live/recordings", labelZh: "录制记录", labelEn: "Recordings", icon: Video },
    ],
  },
  {
    id: "assets",
    titleZh: "资产与任务",
    titleEn: "Assets",
    items: [
      { href: "/media", labelZh: "媒体库", labelEn: "Media Library", shortZh: "媒体", shortEn: "Media", icon: FolderOpen },
      { href: "/tasks", labelZh: "任务中心", labelEn: "Task Center", icon: ListTodo, badgeKey: "tasks" },
    ],
  },
  {
    id: "system",
    titleZh: "系统",
    titleEn: "System",
    items: [
      { href: "/platforms", labelZh: "平台管理", labelEn: "Platforms", icon: Blocks },
      { href: "/settings", labelZh: "系统设置", labelEn: "Settings", icon: Settings },
      { href: "/logs", labelZh: "系统日志", labelEn: "System Logs", icon: FileText },
    ],
  },
];

const ALL_NAV_ITEMS: NavItem[] = NAV_GROUPS.flatMap((g) => g.items);

const MOBILE_TABS: NavItem[] = [
  ALL_NAV_ITEMS[0], // /
  ALL_NAV_ITEMS[1], // /parser
  ALL_NAV_ITEMS[4], // /live/monitor
  ALL_NAV_ITEMS[6], // /media
];

export function AppShell({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const router = useRouter();
  const toast = useToast();
  const [mobileOpen, setMobileOpen] = useState(false);
  const [cmdOpen, setCmdOpen] = useState(false);
  const [cmdQuery, setCmdQuery] = useState("");
  const [authState, setAuthState] = useState<"checking" | "authenticated" | "unauthenticated" | "error">("checking");
  const [authRetry, setAuthRetry] = useState(0);
  const [liveCounts, setLiveCounts] = useState<{ recordings: number; tasks: number }>({ recordings: 0, tasks: 0 });
  const [appVersion, setAppVersion] = useState<string>(pkg.version || "0.4.0");
  const { theme, resolvedTheme, setTheme } = useTheme();
  const { locale, toggleLocale, t } = useLocale();
  const cmdInputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (pathname === "/login") return;

    const token = getAuthToken();
    if (!token || isTokenExpiredOrInvalid(token)) {
      clearAuthToken();
      setAuthState("unauthenticated");
      router.replace("/login");
      return;
    }

    if (isAuthTokenVerified(token)) {
      setAuthState("authenticated");
      return;
    }

    let cancelled = false;
    setAuthState("checking");
    void apiFetch("/api/v1/auth/me")
      .then(() => {
        if (cancelled) return;
        markAuthTokenVerified(token);
        setAuthState("authenticated");
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        const status = (error as { status?: number } | null)?.status;
        const latest = getAuthToken();
        if (status === 401 || status === 403 || !latest || isTokenExpiredOrInvalid(latest)) {
          clearAuthToken();
          setAuthState("unauthenticated");
          router.replace("/login");
        } else {
          setAuthState("error");
        }
      });

    return () => {
      cancelled = true;
    };
  }, [pathname, router, authRetry]);

  useEffect(() => {
    if (pathname === "/login") return;
    const onStorage = (e: StorageEvent) => {
      if (e.key === "aclex_token" && !e.newValue) {
        clearAuthToken();
        setAuthState("unauthenticated");
        router.replace("/login");
      }
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [pathname, router]);

  const fetchLiveCounts = useCallback(async () => {
    try {
      const res = await apiFetch<{ active_recordings?: number; running_tasks?: number }>("/api/v1/system/overview");
      if (res.data) {
        setLiveCounts({
          recordings: res.data.active_recordings ?? 0,
          tasks: res.data.running_tasks ?? 0,
        });
      }
    } catch {
      // silent
    }
  }, []);

  useEffect(() => {
    let cancelled = false;
    void apiFetch<{ version?: string }>("/api/v1/system/health")
      .then((res) => {
        const v = res.data?.version?.trim();
        if (!cancelled && v) setAppVersion(v.replace(/^v/i, ""));
      })
      .catch(() => {
        // keep package.json fallback version
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    if (pathname === "/login" || authState !== "authenticated") return;
    void fetchLiveCounts();
    const unsub = subscribeTaskEvents(() => {
      void fetchLiveCounts();
    }, 2000);
    const onVisible = () => {
      if (document.visibilityState === "visible") void fetchLiveCounts();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      unsub();
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [pathname, authState, fetchLiveCounts]);

  useEffect(() => {
    if (!mobileOpen && !cmdOpen) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setMobileOpen(false);
        setCmdOpen(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [mobileOpen, cmdOpen]);

  // Global Cmd/Ctrl+K command palette shortcut
  useEffect(() => {
    if (pathname === "/login" || authState !== "authenticated") return;
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setCmdQuery("");
        setCmdOpen((v) => !v);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [pathname, authState]);

  useEffect(() => {
    if (cmdOpen) {
      window.setTimeout(() => cmdInputRef.current?.focus(), 20);
    }
  }, [cmdOpen]);

  const cmdItems = useMemo(() => {
    const q = cmdQuery.trim().toLowerCase();
    const pages = ALL_NAV_ITEMS.filter((item) => {
      if (!q) return true;
      return (
        item.labelZh.toLowerCase().includes(q) ||
        item.labelEn.toLowerCase().includes(q) ||
        item.href.toLowerCase().includes(q)
      );
    });
    const actions: { id: string; label: string; hint: string; icon: React.ComponentType<{ className?: string }>; run: () => void }[] = [
      {
        id: "theme-light",
        label: t("切换到浅色模式", "Switch to Light Theme"),
        hint: theme === "light" ? t("当前", "Active") : "",
        icon: Sun,
        run: () => setTheme("light"),
      },
      {
        id: "theme-dark",
        label: t("切换到深色模式", "Switch to Dark Theme"),
        hint: theme === "dark" ? t("当前", "Active") : "",
        icon: Moon,
        run: () => setTheme("dark"),
      },
      {
        id: "theme-system",
        label: t("外观跟随系统", "Use System Theme"),
        hint: theme === "system" ? t("当前", "Active") : "",
        icon: Monitor,
        run: () => setTheme("system"),
      },
      {
        id: "toggle-locale",
        label: locale === "zh" ? "Switch Language to English" : "切换界面为简体中文",
        hint: locale === "zh" ? "EN" : "中文",
        icon: Languages,
        run: () => toggleLocale(),
      },
    ].filter((a) => !q || a.label.toLowerCase().includes(q));
    return { pages, actions };
  }, [cmdQuery, locale, setTheme, t, theme, toggleLocale]);

  if (pathname === "/login") {
    return <>{children}</>;
  }

  if (authState === "error") {
    return (
      <div className="min-h-dvh bg-bg-primary text-fg-primary flex items-center justify-center px-4">
        <div className="w-full max-w-sm rounded-xl border border-border-default bg-bg-elevated p-6 text-center space-y-4">
          <div className="mx-auto flex h-10 w-10 items-center justify-center rounded-xl border border-border-default bg-white dark:bg-[#141414] overflow-hidden">
            <AclexLogo className="h-full w-full" />
          </div>
          <div className="space-y-1.5">
            <p className="text-sm font-semibold">{t("无法验证当前登录状态", "Could not verify your session")}</p>
            <p className="text-xs text-fg-muted leading-relaxed">
              {t(
                "暂时无法连接到后端服务。为保障安全，验证通过前不会展示后台页面。",
                "Unable to reach the server. For safety, the workspace remains hidden until verification succeeds."
              )}
            </p>
          </div>
          <div className="flex gap-2 justify-center pt-1">
            <button
              type="button"
              className="min-h-[38px] rounded-lg bg-action-primary text-action-primary-fg px-4 text-xs font-medium hover:bg-action-primary-hover transition-colors"
              onClick={() => {
                setAuthState("checking");
                setAuthRetry((n) => n + 1);
              }}
            >
              {t("重新连接", "Retry")}
            </button>
            <button
              type="button"
              className="min-h-[38px] rounded-lg border border-border-default px-4 text-xs font-medium text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
              onClick={() => {
                clearAuthToken();
                setAuthState("unauthenticated");
                router.replace("/login");
              }}
            >
              {t("返回登录", "Sign in again")}
            </button>
          </div>
        </div>
      </div>
    );
  }

  if (authState !== "authenticated") {
    return <div className="min-h-dvh bg-bg-primary" aria-busy="true" />;
  }

  const handleLogout = () => {
    clearAuthToken();
    setAuthState("unauthenticated");
    setMobileOpen(false);
    router.replace("/login");
  };

  const handleCycleThemeWithToast = () => {
    const next: ThemePreference = theme === "light" ? "dark" : theme === "dark" ? "system" : "light";
    setTheme(next);
    const label =
      next === "light"
        ? t("已切换至浅色模式", "Light theme enabled")
        : next === "dark"
        ? t("已切换至深色模式", "Dark theme enabled")
        : t("已切换至跟随系统", "Following system theme");
    toast.info(label, 1800);
  };

  const activeNav = ALL_NAV_ITEMS.find((item) => item.href === pathname);
  const currentPageLabel = activeNav ? t(activeNav.labelZh, activeNav.labelEn) : "Aclex";
  const ThemeIcon = theme === "dark" ? Moon : theme === "light" ? Sun : Monitor;

  const isDrawerNavActive = !MOBILE_TABS.some((tab) => tab.href === pathname);

  const renderThemeControl = () => (
    <div
      className="grid grid-cols-3 gap-0.5 rounded-lg border border-border-default bg-bg-primary p-0.5"
      role="group"
      aria-label={t("主题外观", "Theme appearance")}
    >
      {(
        [
          { id: "light", labelZh: "浅色", labelEn: "Light", icon: Sun },
          { id: "dark", labelZh: "深色", labelEn: "Dark", icon: Moon },
          { id: "system", labelZh: "自动", labelEn: "Auto", icon: Monitor },
        ] as const
      ).map((opt) => {
        const Icon = opt.icon;
        const selected = theme === opt.id;
        return (
          <button
            key={opt.id}
            type="button"
            onClick={() => setTheme(opt.id)}
            aria-pressed={selected}
            title={
              opt.id === "system"
                ? t(
                    `跟随系统（当前为${resolvedTheme === "dark" ? "深色" : "浅色"}）`,
                    `Follow system (currently ${resolvedTheme})`
                  )
                : t(opt.labelZh, opt.labelEn)
            }
            className={cn(
              "flex min-h-[32px] sm:min-h-[28px] items-center justify-center gap-1 rounded-md px-1.5 text-[11px] font-medium transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
              selected
                ? "bg-bg-subtle text-fg-primary"
                : "text-fg-muted hover:text-fg-primary"
            )}
          >
            <Icon className="h-3 w-3 shrink-0" aria-hidden="true" />
            <span>{t(opt.labelZh, opt.labelEn)}</span>
          </button>
        );
      })}
    </div>
  );

  const renderNavContent = (isDrawer: boolean) => (
    <div className="flex h-full flex-col">
      {/* Brand header */}
      <div className="flex h-14 items-center justify-between gap-2 border-b border-border-subtle px-4 shrink-0">
        <Link
          href="/"
          onClick={() => setMobileOpen(false)}
          className="flex items-center gap-2.5 min-w-0 group focus-visible:outline-none"
        >
          <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-white dark:bg-[#141414] border border-border-default shrink-0 overflow-hidden">
            <AclexLogo className="h-full w-full" />
          </div>
          <div className="flex flex-col min-w-0">
            <span className="text-sm font-semibold tracking-tight text-fg-primary truncate leading-tight">
              Aclex
            </span>
            <span className="text-[11px] text-fg-muted leading-none mt-0.5 tabular-nums">
              v{appVersion}
            </span>
          </div>
        </Link>
        {isDrawer ? (
          <button
            type="button"
            className="flex h-9 w-9 items-center justify-center rounded-lg text-fg-muted hover:bg-bg-subtle hover:text-fg-primary shrink-0"
            onClick={() => setMobileOpen(false)}
            aria-label={t("关闭菜单", "Close menu")}
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        ) : (
          <button
            type="button"
            onClick={() => {
              setCmdQuery("");
              setCmdOpen(true);
            }}
            title={t("快速跳转 (⌘K)", "Quick jump (⌘K)")}
            aria-label={t("快速跳转", "Quick jump")}
            className="inline-flex h-7 items-center gap-1 rounded-md border border-border-default bg-bg-primary px-1.5 text-[11px] font-medium text-fg-muted hover:text-fg-primary hover:border-fg-muted/50 transition-colors"
          >
            <Command className="h-3 w-3" aria-hidden="true" />
            <span>K</span>
          </button>
        )}
      </div>

      {/* Grouped Navigation */}
      <nav className="flex-1 overflow-y-auto px-3 py-3 space-y-4" aria-label={t("主导航", "Main navigation")}>
        {NAV_GROUPS.map((group) => (
          <div key={group.id} className="space-y-0.5">
            <div className="px-2.5 pb-1 text-[11px] font-medium text-fg-muted/85 select-none">
              {t(group.titleZh, group.titleEn)}
            </div>
            {group.items.map((item) => {
              const Icon = item.icon;
              const active = pathname === item.href;
              const badgeCount =
                item.badgeKey === "recordings"
                  ? liveCounts.recordings
                  : item.badgeKey === "tasks"
                  ? liveCounts.tasks
                  : 0;
              return (
                <Link
                  key={item.href}
                  href={item.href}
                  onClick={() => setMobileOpen(false)}
                  aria-current={active ? "page" : undefined}
                  className={cn(
                    "group flex min-h-[40px] lg:min-h-[34px] items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-[13px] transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
                    active
                      ? "bg-bg-elevated text-fg-primary font-medium shadow-subtle ring-1 ring-border-default/80"
                      : "text-fg-secondary hover:bg-bg-subtle/80 hover:text-fg-primary"
                  )}
                >
                  <span className="flex items-center gap-2.5 min-w-0">
                    <Icon
                      className={cn(
                        "h-4 w-4 shrink-0 transition-colors",
                        active ? "text-fg-primary" : "text-fg-muted group-hover:text-fg-secondary"
                      )}
                      aria-hidden="true"
                    />
                    <span className="truncate">{t(item.labelZh, item.labelEn)}</span>
                  </span>
                  {badgeCount > 0 && (
                    <span
                      className={cn(
                        "inline-flex items-center gap-1 rounded-full px-1.5 py-0.5 text-[10px] font-semibold tabular-nums leading-none",
                        item.badgeKey === "recordings"
                          ? "bg-status-danger-bg text-status-danger border border-status-danger-border"
                          : "bg-bg-subtle text-fg-secondary"
                      )}
                    >
                      {item.badgeKey === "recordings" && (
                        <span className="h-1.5 w-1.5 rounded-full bg-status-danger animate-pulse" aria-hidden="true" />
                      )}
                      {badgeCount}
                    </span>
                  )}
                </Link>
              );
            })}
          </div>
        ))}
      </nav>

      {/* Footer Controls */}
      <div className="border-t border-border-subtle p-3 space-y-2 pb-safe shrink-0">
        {renderThemeControl()}

        <div className="flex items-center gap-1.5">
          <button
            type="button"
            onClick={toggleLocale}
            className="flex h-8 flex-1 items-center justify-center gap-1.5 rounded-lg border border-border-default bg-bg-primary px-2 text-xs font-medium text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
            title={t("切换界面语言", "Switch language")}
          >
            <Languages className="h-3.5 w-3.5 text-fg-muted" aria-hidden="true" />
            <span>{locale === "zh" ? "中文" : "English"}</span>
          </button>
          <button
            type="button"
            onClick={handleLogout}
            className="flex h-8 flex-1 items-center justify-center gap-1.5 rounded-lg border border-border-default bg-bg-primary px-2 text-xs font-medium text-fg-secondary hover:bg-status-danger-bg hover:text-status-danger hover:border-status-danger-border transition-colors"
          >
            <LogOut className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{t("退出", "Sign Out")}</span>
          </button>
        </div>
      </div>
    </div>
  );

  return (
    <div className="min-h-dvh bg-bg-primary text-fg-primary flex">
      {/* Desktop Sidebar */}
      <aside className="hidden lg:block w-60 shrink-0 border-r border-border-default bg-bg-secondary">
        <div className="sticky top-0 h-dvh">{renderNavContent(false)}</div>
      </aside>

      {/* Mobile & Tablet Drawer */}
      <div
        className={cn(
          "fixed inset-0 z-50 lg:hidden flex transition-[opacity,visibility] duration-200",
          mobileOpen ? "visible opacity-100 pointer-events-auto" : "invisible opacity-0 pointer-events-none"
        )}
        role="dialog"
        aria-modal="true"
        aria-label={t("全部导航菜单", "Full navigation menu")}
        aria-hidden={!mobileOpen}
      >
        <div
          className="fixed inset-0 bg-black/45 backdrop-blur-[2px] transition-opacity duration-200"
          onClick={() => setMobileOpen(false)}
        />
        <aside
          className={cn(
            "relative z-10 w-72 max-w-[84vw] bg-bg-secondary border-r border-border-default h-dvh shadow-modal transition-transform duration-200 ease-out pt-safe",
            mobileOpen ? "translate-x-0" : "-translate-x-full"
          )}
        >
          {renderNavContent(true)}
        </aside>
      </div>

      {/* Main Column */}
      <div className="flex-1 flex flex-col min-w-0">
        {/* Mobile Top Bar */}
        <header className="lg:hidden sticky top-0 z-30 border-b border-border-default bg-bg-primary/90 backdrop-blur-md pt-safe">
          <div className="flex h-13 min-h-[52px] items-center justify-between px-3 gap-2">
            <div className="flex items-center gap-2.5 min-w-0">
              <Link
                href="/"
                className="flex h-7 w-7 items-center justify-center rounded-lg bg-white dark:bg-[#141414] border border-border-default shrink-0 overflow-hidden"
                aria-label="Aclex"
              >
                <AclexLogo className="h-full w-full" />
              </Link>
              <span className="text-sm font-semibold tracking-tight text-fg-primary truncate">
                {currentPageLabel}
              </span>
            </div>
            <div className="flex items-center gap-1 shrink-0">
              <button
                type="button"
                onClick={handleCycleThemeWithToast}
                className="flex h-9 w-9 items-center justify-center rounded-lg text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                aria-label={t(`切换外观主题（当前：${theme}）`, `Switch theme (current: ${theme})`)}
              >
                <ThemeIcon className="h-4 w-4" aria-hidden="true" />
              </button>
              <button
                type="button"
                onClick={() => {
                  setCmdQuery("");
                  setCmdOpen(true);
                }}
                className="flex h-9 w-9 items-center justify-center rounded-lg text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                aria-label={t("快速跳转", "Quick jump")}
              >
                <Search className="h-4 w-4" aria-hidden="true" />
              </button>
            </div>
          </div>
        </header>

        {/* Page Content */}
        <main className="flex-1 mx-auto w-full max-w-6xl px-4 sm:px-6 lg:px-8 py-5 sm:py-7 pb-24 lg:pb-10">
          {children}
        </main>

        {/* Mobile Bottom Navigation Bar */}
        <nav
          aria-label={t("快捷导航", "Bottom navigation")}
          className="lg:hidden fixed inset-x-0 bottom-0 z-30 border-t border-border-default bg-bg-primary/95 backdrop-blur-md pb-safe"
        >
          <div className="grid grid-cols-5 h-14 px-1">
            {MOBILE_TABS.map((item) => {
              const Icon = item.icon;
              const active = pathname === item.href;
              const hasRec = item.badgeKey === "recordings" && liveCounts.recordings > 0;
              return (
                <Link
                  key={item.href}
                  href={item.href}
                  aria-current={active ? "page" : undefined}
                  className={cn(
                    "relative flex flex-col items-center justify-center gap-0.5 rounded-lg text-[10px] font-medium transition-colors",
                    active ? "text-fg-primary" : "text-fg-muted hover:text-fg-secondary"
                  )}
                >
                  <span className="relative flex h-6 w-6 items-center justify-center">
                    <Icon className={cn("h-[18px] w-[18px]", active && "stroke-[2.2]")} aria-hidden="true" />
                    {hasRec && (
                      <span
                        className="absolute -right-0.5 -top-0.5 h-2 w-2 rounded-full bg-status-danger ring-2 ring-bg-primary animate-pulse"
                        aria-hidden="true"
                      />
                    )}
                  </span>
                  <span className="truncate">{t(item.shortZh || item.labelZh, item.shortEn || item.labelEn)}</span>
                </Link>
              );
            })}
            <button
              type="button"
              onClick={() => setMobileOpen(true)}
              aria-expanded={mobileOpen}
              className={cn(
                "relative flex flex-col items-center justify-center gap-0.5 rounded-lg text-[10px] font-medium transition-colors",
                mobileOpen || isDrawerNavActive ? "text-fg-primary" : "text-fg-muted hover:text-fg-secondary"
              )}
            >
              <span className="relative flex h-6 w-6 items-center justify-center">
                <Menu className="h-[18px] w-[18px]" aria-hidden="true" />
                {liveCounts.tasks > 0 && (
                  <span
                    className="absolute -right-0.5 -top-0.5 h-2 w-2 rounded-full bg-status-info ring-2 ring-bg-primary"
                    aria-hidden="true"
                  />
                )}
              </span>
              <span>{t("更多", "More")}</span>
            </button>
          </div>
        </nav>
      </div>

      {/* Quick Command Palette (Cmd+K) */}
      {cmdOpen && (
        <div
          className="fixed inset-0 z-50 flex items-start justify-center pt-[12vh] px-4"
          role="dialog"
          aria-modal="true"
          aria-label={t("快速跳转面板", "Quick command palette")}
        >
          <div
            className="fixed inset-0 bg-black/45 backdrop-blur-[2px]"
            onClick={() => setCmdOpen(false)}
          />
          <div className="relative z-10 w-full max-w-md overflow-hidden rounded-xl border border-border-default bg-bg-elevated shadow-modal animate-modal-enter">
            <div className="flex items-center gap-2.5 border-b border-border-subtle px-3.5 h-12">
              <Search className="h-4 w-4 text-fg-muted shrink-0" aria-hidden="true" />
              <input
                ref={cmdInputRef}
                type="text"
                value={cmdQuery}
                onChange={(e) => setCmdQuery(e.target.value)}
                placeholder={t("跳转页面或切换外观主题…", "Jump to page or switch theme…")}
                className="flex-1 bg-transparent text-sm text-fg-primary placeholder:text-fg-muted/80"
              />
              <button
                type="button"
                onClick={() => setCmdOpen(false)}
                className="rounded border border-border-default px-1.5 py-0.5 text-[10px] font-medium text-fg-muted hover:text-fg-primary"
              >
                ESC
              </button>
            </div>
            <div className="max-h-[60vh] overflow-y-auto p-2 space-y-2">
              {cmdItems.pages.length > 0 && (
                <div>
                  <div className="px-2.5 py-1 text-[11px] font-medium text-fg-muted">
                    {t("页面导航", "Pages")}
                  </div>
                  <div className="space-y-0.5">
                    {cmdItems.pages.map((item) => {
                      const Icon = item.icon;
                      const isCurrent = pathname === item.href;
                      return (
                        <button
                          key={item.href}
                          type="button"
                          onClick={() => {
                            setCmdOpen(false);
                            router.push(item.href);
                          }}
                          className={cn(
                            "flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-sm transition-colors hover:bg-bg-subtle",
                            isCurrent ? "text-fg-primary font-medium" : "text-fg-secondary"
                          )}
                        >
                          <span className="flex items-center gap-2.5 min-w-0">
                            <Icon className="h-4 w-4 text-fg-muted shrink-0" aria-hidden="true" />
                            <span className="truncate">{t(item.labelZh, item.labelEn)}</span>
                          </span>
                          {isCurrent && (
                            <span className="text-[11px] text-fg-muted">{t("当前页", "Current")}</span>
                          )}
                        </button>
                      );
                    })}
                  </div>
                </div>
              )}
              {cmdItems.actions.length > 0 && (
                <div>
                  <div className="px-2.5 py-1 text-[11px] font-medium text-fg-muted">
                    {t("外观与偏好", "Preferences")}
                  </div>
                  <div className="space-y-0.5">
                    {cmdItems.actions.map((act) => {
                      const Icon = act.icon;
                      return (
                        <button
                          key={act.id}
                          type="button"
                          onClick={() => {
                            act.run();
                            setCmdOpen(false);
                          }}
                          className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-sm text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                        >
                          <span className="flex items-center gap-2.5 min-w-0">
                            <Icon className="h-4 w-4 text-fg-muted shrink-0" aria-hidden="true" />
                            <span className="truncate">{act.label}</span>
                          </span>
                          {act.hint && <span className="text-[11px] text-fg-muted">{act.hint}</span>}
                        </button>
                      );
                    })}
                  </div>
                </div>
              )}
              {cmdItems.pages.length === 0 && cmdItems.actions.length === 0 && (
                <div className="py-8 text-center text-xs text-fg-muted">
                  {t("没有找到匹配的页面或操作", "No matching pages or actions")}
                </div>
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
