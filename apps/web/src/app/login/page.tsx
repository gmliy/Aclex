"use client";

import React, { useState } from "react";
import { useRouter } from "next/navigation";
import { Eye, EyeOff, Languages, Monitor, Moon, Sun } from "lucide-react";
import { AclexLogo } from "@/components/ui/logo";
import { apiFetch, setAuthToken } from "@/lib/api";
import { Alert, Button, Input } from "@/components/ui/primitives";
import { cn } from "@/lib/utils";
import { useLocale } from "@/components/ui/locale-provider";
import { useTheme } from "@/components/ui/theme-provider";

interface LoginResponse {
  access_token: string;
  token_type: string;
}

export default function LoginPage() {
  const router = useRouter();
  const { theme, setTheme } = useTheme();
  const { locale, toggleLocale, t } = useLocale();
  const [email, setEmail] = useState("admin");
  const [password, setPassword] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const onSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (loading) return;
    setError(null);
    setLoading(true);
    try {
      const res = await apiFetch<LoginResponse>("/api/v1/auth/login", {
        method: "POST",
        body: JSON.stringify({ email: email.trim(), password }),
      });
      if (res.data?.access_token) {
        setAuthToken(res.data.access_token);
        router.replace("/");
      } else {
        setError(t("登录失败，请稍后重试。", "Sign-in failed. Please try again."));
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : t("用户名或密码不正确，请检查后重试。", "Incorrect username or password."));
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="relative min-h-dvh bg-bg-primary flex flex-col justify-between px-4 py-6 pb-safe">
      {/* Minimal top utility bar */}
      <div className="mx-auto w-full max-w-5xl flex items-center justify-end gap-2 pt-safe">
        <div
          className="inline-flex items-center gap-0.5 rounded-lg border border-border-default bg-bg-secondary p-0.5"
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
                className={cn(
                  "inline-flex h-8 items-center justify-center gap-1 rounded-md px-2.5 text-xs font-medium transition-colors",
                  selected
                    ? "bg-bg-elevated text-fg-primary shadow-subtle"
                    : "text-fg-muted hover:text-fg-primary"
                )}
              >
                <Icon className="h-3.5 w-3.5" aria-hidden="true" />
                <span className="hidden sm:inline">{t(opt.labelZh, opt.labelEn)}</span>
              </button>
            );
          })}
        </div>

        <button
          type="button"
          onClick={toggleLocale}
          aria-label={t("切换为英文", "Switch to Chinese")}
          className="inline-flex h-9 items-center justify-center gap-1.5 rounded-lg border border-border-default bg-bg-elevated px-3 text-xs font-medium text-fg-secondary hover:bg-bg-secondary hover:text-fg-primary transition-colors"
        >
          <Languages className="h-3.5 w-3.5 text-fg-muted" aria-hidden="true" />
          <span>{locale === "zh" ? "EN" : "中文"}</span>
        </button>
      </div>

      {/* Centered Login Form */}
      <div className="mx-auto w-full max-w-[360px] py-8">
        <div className="flex flex-col items-center text-center mb-8">
          <div className="flex h-12 w-12 items-center justify-center rounded-2xl bg-white dark:bg-[#141414] border border-border-default overflow-hidden mb-4">
            <AclexLogo className="h-full w-full" />
          </div>
          <h1 className="text-xl font-semibold tracking-tight text-fg-primary">Aclex</h1>
          <p className="mt-1.5 text-xs sm:text-sm text-fg-muted">
            {t("登录以管理媒体解析、直播录制与存储", "Sign in to manage parsing, live recordings & storage")}
          </p>
        </div>

        <div className="rounded-xl border border-border-default bg-bg-elevated p-5 sm:p-6">
          <form onSubmit={onSubmit} className="space-y-4">
            <div className="space-y-1.5">
              <label className="block text-xs font-medium text-fg-secondary" htmlFor="email">
                {t("管理员账号", "Username")}
              </label>
              <Input
                id="email"
                type="text"
                autoComplete="username"
                required
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder={t("输入用户名", "Enter username")}
              />
            </div>

            <div className="space-y-1.5">
              <label className="block text-xs font-medium text-fg-secondary" htmlFor="password">
                {t("登录密码", "Password")}
              </label>
              <div className="relative">
                <Input
                  id="password"
                  type={showPassword ? "text" : "password"}
                  autoComplete="current-password"
                  required
                  className="pr-10"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder={t("输入密码", "Enter password")}
                />
                <button
                  type="button"
                  onClick={() => setShowPassword((v) => !v)}
                  aria-label={showPassword ? t("隐藏密码", "Hide password") : t("显示密码", "Show password")}
                  className="absolute right-2.5 top-1/2 -translate-y-1/2 flex h-7 w-7 items-center justify-center rounded-md text-fg-muted hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                >
                  {showPassword ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                </button>
              </div>
            </div>

            {error && <Alert variant="error">{error}</Alert>}

            <Button type="submit" className="w-full" disabled={loading}>
              {loading ? t("正在验证…", "Signing in…") : t("登录", "Sign In")}
            </Button>
          </form>
        </div>
      </div>

      {/* Minimal footer */}
      <footer className="text-center text-[11px] text-fg-muted">
        {t("Aclex · 自托管媒体解析与直播录制", "Aclex · Self-hosted media parsing & live recording")}
      </footer>
    </div>
  );
}
