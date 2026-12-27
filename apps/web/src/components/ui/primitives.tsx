"use client";

import React, { useEffect, useId, useRef } from "react";
import { AlertCircle, AlertTriangle, CheckCircle2, Info } from "lucide-react";
import { cn } from "@/lib/utils";
import { translateStatus, useLocale } from "@/components/ui/locale-provider";

export function Card({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      className={cn(
        "rounded-xl border border-border-default bg-bg-elevated transition-[border-color,background-color] duration-150",
        className
      )}
      {...props}
    />
  );
}

export function CardHeader({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      className={cn("flex flex-col space-y-1 px-4 py-3.5 sm:px-5 border-b border-border-subtle", className)}
      {...props}
    />
  );
}

export function CardTitle({ className, ...props }: React.HTMLAttributes<HTMLHeadingElement>) {
  return <h3 className={cn("text-sm font-semibold tracking-tight text-fg-primary", className)} {...props} />;
}

export function CardContent({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return <div className={cn("p-4 sm:p-5", className)} {...props} />;
}

export interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: "primary" | "secondary" | "outline" | "ghost" | "danger";
  size?: "sm" | "md";
}

export function Button({ className, variant = "primary", size = "md", ...props }: ButtonProps) {
  const variants = {
    primary:
      "bg-action-primary text-action-primary-fg hover:bg-action-primary-hover border border-action-primary",
    secondary:
      "bg-action-secondary text-action-secondary-fg hover:bg-action-secondary-hover border border-transparent",
    outline:
      "bg-bg-elevated text-fg-primary hover:bg-bg-secondary border border-border-default",
    ghost:
      "bg-transparent text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary border border-transparent",
    danger:
      "bg-bg-elevated text-status-danger hover:bg-status-danger-bg border border-border-default hover:border-status-danger-border",
  };
  const sizes = {
    sm: "min-h-[38px] sm:min-h-0 sm:h-8 px-3 sm:px-2.5 text-xs",
    md: "min-h-[42px] sm:min-h-0 sm:h-9 px-4 sm:px-3.5 text-sm",
  };
  return (
    <button
      className={cn(
        "inline-flex items-center justify-center gap-1.5 rounded-lg font-medium transition-colors duration-150 active:scale-[0.985] focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40 focus-visible:ring-offset-2 focus-visible:ring-offset-bg-primary disabled:opacity-45 disabled:pointer-events-none select-none",
        variants[variant],
        sizes[size],
        className
      )}
      {...props}
    />
  );
}

export function Input({ className, ...props }: React.InputHTMLAttributes<HTMLInputElement>) {
  return (
    <input
      className={cn(
        "flex h-10 sm:h-9 w-full rounded-lg border border-border-default bg-bg-elevated px-3 py-1 text-base sm:text-sm text-fg-primary placeholder:text-fg-muted/75 transition-[border-color,box-shadow] duration-150 hover:border-fg-muted/45 focus:outline-none focus:border-fg-primary/60 focus:ring-2 focus:ring-focus-ring/10 disabled:opacity-50 disabled:cursor-not-allowed",
        className
      )}
      {...props}
    />
  );
}

export function Textarea({ className, ...props }: React.TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return (
    <textarea
      className={cn(
        "flex w-full rounded-lg border border-border-default bg-bg-elevated px-3 py-2 text-base sm:text-sm text-fg-primary placeholder:text-fg-muted/75 transition-[border-color,box-shadow] duration-150 hover:border-fg-muted/45 focus:outline-none focus:border-fg-primary/60 focus:ring-2 focus:ring-focus-ring/10 disabled:opacity-50 disabled:cursor-not-allowed",
        className
      )}
      {...props}
    />
  );
}

export function Select({ className, ...props }: React.SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <select
      className={cn(
        "flex h-10 sm:h-9 rounded-lg border border-border-default bg-bg-elevated px-3 py-1 text-base sm:text-sm text-fg-primary transition-[border-color,box-shadow] duration-150 hover:border-fg-muted/45 focus:outline-none focus:border-fg-primary/60 focus:ring-2 focus:ring-focus-ring/10 disabled:opacity-50 disabled:cursor-not-allowed",
        className
      )}
      {...props}
    />
  );
}

export function ToggleSwitch({
  checked,
  onChange,
  disabled = false,
  ariaLabel,
  size = "md",
}: {
  checked: boolean;
  onChange: (next: boolean) => void;
  disabled?: boolean;
  ariaLabel: string;
  size?: "sm" | "md";
}) {
  const track = size === "sm" ? "h-5 w-9" : "h-6 w-11";
  const thumb = size === "sm" ? "h-4 w-4" : "h-5 w-5";
  const shift =
    size === "sm"
      ? checked
        ? "translate-x-4"
        : "translate-x-0"
      : checked
      ? "translate-x-5"
      : "translate-x-0";
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      disabled={disabled}
      onClick={() => onChange(!checked)}
      className={cn(
        "relative inline-flex shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/50 focus-visible:ring-offset-2 focus-visible:ring-offset-bg-primary disabled:opacity-50 disabled:cursor-not-allowed",
        track,
        checked ? "bg-emerald-600 dark:bg-emerald-500" : "bg-zinc-300 dark:bg-zinc-700"
      )}
    >
      <span
        className={cn(
          "pointer-events-none inline-block transform rounded-full bg-white shadow-sm ring-1 ring-black/5 transition duration-200",
          thumb,
          shift
        )}
      />
    </button>
  );
}

export function StatusBadge({ status, label }: { status: string; label?: string }) {
  const { locale } = useLocale();
  const s = (status || "unknown").toLowerCase();
  const styles: Record<string, { badge: string; dot: string; pulse?: boolean }> = {
    completed: { badge: "bg-status-success-bg text-status-success border-status-success-border", dot: "bg-status-success" },
    verified: { badge: "bg-status-success-bg text-status-success border-status-success-border", dot: "bg-status-success" },
    online: { badge: "bg-status-success-bg text-status-success border-status-success-border", dot: "bg-status-success" },
    healthy: { badge: "bg-status-success-bg text-status-success border-status-success-border", dot: "bg-status-success" },
    live: { badge: "bg-status-success-bg text-status-success border-status-success-border", dot: "bg-status-success", pulse: true },
    recording: { badge: "bg-status-danger-bg text-status-danger border-status-danger-border", dot: "bg-status-danger", pulse: true },
    stopping: { badge: "bg-status-warning-bg text-status-warning border-status-warning-border", dot: "bg-status-warning", pulse: true },
    finalizing: { badge: "bg-status-info-bg text-status-info border-status-info-border", dot: "bg-status-info", pulse: true },
    running: { badge: "bg-status-info-bg text-status-info border-status-info-border", dot: "bg-status-info", pulse: true },
    info: { badge: "bg-status-info-bg text-status-info border-status-info-border", dot: "bg-status-info" },
    queued: { badge: "bg-bg-secondary text-fg-secondary border-border-default", dot: "bg-fg-muted" },
    pending: { badge: "bg-bg-secondary text-fg-secondary border-border-default", dot: "bg-fg-muted" },
    paused: { badge: "bg-status-warning-bg text-status-warning border-status-warning-border", dot: "bg-status-warning" },
    retrying: { badge: "bg-status-warning-bg text-status-warning border-status-warning-border", dot: "bg-status-warning", pulse: true },
    warn: { badge: "bg-status-warning-bg text-status-warning border-status-warning-border", dot: "bg-status-warning" },
    degraded: { badge: "bg-status-warning-bg text-status-warning border-status-warning-border", dot: "bg-status-warning" },
    interrupted: { badge: "bg-status-warning-bg text-status-warning border-status-warning-border", dot: "bg-status-warning" },
    offline: { badge: "bg-bg-secondary text-fg-muted border-border-default", dot: "bg-fg-muted/70" },
    cancelled: { badge: "bg-bg-secondary text-fg-muted border-border-default", dot: "bg-fg-muted/70" },
    failed: { badge: "bg-status-danger-bg text-status-danger border-status-danger-border", dot: "bg-status-danger" },
    error: { badge: "bg-status-danger-bg text-status-danger border-status-danger-border", dot: "bg-status-danger" },
    check_failed: { badge: "bg-status-danger-bg text-status-danger border-status-danger-border", dot: "bg-status-danger" },
  };
  const cfg = styles[s] || { badge: "bg-bg-secondary text-fg-secondary border-border-default", dot: "bg-fg-muted" };
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap leading-tight",
        cfg.badge
      )}
    >
      <span
        className={cn("h-1.5 w-1.5 rounded-full shrink-0", cfg.dot, cfg.pulse && "animate-pulse")}
        aria-hidden="true"
      />
      {label || translateStatus(status, locale)}
    </span>
  );
}

export function SegmentedTabs<T extends string>({
  items,
  value,
  onChange,
  className,
}: {
  items: { id: T; label: string; count?: number; dot?: string }[];
  value: T;
  onChange: (next: T) => void;
  className?: string;
}) {
  return (
    <div
      role="tablist"
      className={cn(
        "inline-flex flex-wrap items-center gap-1 rounded-lg bg-bg-secondary p-1 border border-border-subtle",
        className
      )}
    >
      {items.map((item) => {
        const active = value === item.id;
        return (
          <button
            key={item.id}
            type="button"
            role="tab"
            aria-selected={active}
            onClick={() => onChange(item.id)}
            className={cn(
              "inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-xs font-medium transition-colors duration-150 focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
              active
                ? "bg-bg-elevated text-fg-primary shadow-subtle ring-1 ring-border-default/80"
                : "text-fg-muted hover:text-fg-primary"
            )}
          >
            {item.dot && <span className={cn("h-1.5 w-1.5 rounded-full shrink-0", item.dot)} aria-hidden="true" />}
            <span>{item.label}</span>
            {typeof item.count === "number" && (
              <span
                className={cn(
                  "text-[11px] tabular-nums",
                  active ? "text-fg-secondary" : "text-fg-muted/80"
                )}
              >
                {item.count}
              </span>
            )}
          </button>
        );
      })}
    </div>
  );
}

export function Alert({
  variant = "info",
  children,
  className,
}: {
  variant?: "error" | "success" | "info" | "warning";
  children: React.ReactNode;
  className?: string;
}) {
  const styles = {
    error: "border-status-danger-border bg-status-danger-bg text-status-danger",
    success: "border-status-success-border bg-status-success-bg text-status-success",
    warning: "border-status-warning-border bg-status-warning-bg text-status-warning",
    info: "border-border-default bg-bg-secondary text-fg-secondary",
  };
  const Icon =
    variant === "error"
      ? AlertCircle
      : variant === "success"
      ? CheckCircle2
      : variant === "warning"
      ? AlertTriangle
      : Info;
  return (
    <div
      role={variant === "error" ? "alert" : "status"}
      className={cn(
        "flex items-start gap-2.5 rounded-lg border px-3.5 py-2.5 text-xs sm:text-sm leading-relaxed",
        styles[variant],
        className
      )}
    >
      <Icon className="h-4 w-4 shrink-0 mt-0.5" aria-hidden="true" />
      <div className="min-w-0 flex-1 break-words">{children}</div>
    </div>
  );
}

export function EmptyState({
  title,
  description,
  icon: Icon,
  action,
  className,
}: {
  title: string;
  description?: string;
  icon?: React.ComponentType<{ className?: string }>;
  action?: React.ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("py-14 px-4 text-center flex flex-col items-center justify-center", className)}>
      {Icon && (
        <div className="mb-3 flex h-10 w-10 items-center justify-center rounded-xl border border-border-default bg-bg-secondary text-fg-muted">
          <Icon className="h-4 w-4" aria-hidden="true" />
        </div>
      )}
      <p className="text-sm font-medium text-fg-primary">{title}</p>
      {description && <p className="mt-1 text-xs text-fg-muted max-w-sm mx-auto leading-relaxed">{description}</p>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}

export function TableSkeleton({ rows = 4, cols = 5 }: { rows?: number; cols?: number }) {
  const { t } = useLocale();
  return (
    <div className="p-4 sm:p-5 space-y-3" aria-busy="true" aria-label={t("加载中", "Loading")}>
      {Array.from({ length: rows }).map((_, r) => (
        <div key={r} className="grid gap-3" style={{ gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))` }}>
          {Array.from({ length: cols }).map((__, c) => (
            <div key={c} className="h-4 rounded bg-bg-subtle animate-pulse" />
          ))}
        </div>
      ))}
    </div>
  );
}

export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel,
  cancelLabel,
  variant = "danger",
  loading = false,
  onConfirm,
  onCancel,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel?: string;
  cancelLabel?: string;
  variant?: "danger" | "primary";
  loading?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { t } = useLocale();
  const titleId = useId();
  const resolvedConfirm = confirmLabel ?? t("确认", "Confirm");
  const resolvedCancel = cancelLabel ?? t("取消", "Cancel");
  const onCancelRef = useRef(onCancel);
  onCancelRef.current = onCancel;
  const loadingRef = useRef(loading);
  loadingRef.current = loading;

  useEffect(() => {
    if (!open) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !loadingRef.current) onCancelRef.current();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  if (!open) return null;

  return (
    <div
      className="fixed inset-0 z-[60] flex items-end sm:items-center justify-center p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
    >
      <div
        className="fixed inset-0 bg-black/45 backdrop-blur-[2px] transition-opacity duration-200"
        onClick={() => !loading && onCancel()}
      />
      <div className="relative z-10 w-full max-w-md rounded-xl border border-border-default bg-bg-elevated p-5 shadow-modal pb-safe animate-modal-enter">
        <h2 id={titleId} className="text-base font-semibold text-fg-primary">
          {title}
        </h2>
        <p className="mt-2 text-sm text-fg-secondary leading-relaxed">{description}</p>
        <div className="mt-5 flex flex-col-reverse sm:flex-row sm:justify-end gap-2">
          <Button type="button" variant="outline" onClick={onCancel} disabled={loading}>
            {resolvedCancel}
          </Button>
          <Button type="button" variant={variant} onClick={onConfirm} disabled={loading}>
            {loading ? t("处理中...", "Processing...") : resolvedConfirm}
          </Button>
        </div>
      </div>
    </div>
  );
}

export function PageHeader({
  title,
  description,
  badge,
  actions,
}: {
  title: string;
  description?: string;
  badge?: React.ReactNode;
  actions?: React.ReactNode;
}) {
  return (
    <div className="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between pb-4 border-b border-border-subtle mb-5 sm:mb-6">
      <div className="min-w-0">
        <div className="flex items-center gap-2.5 min-w-0">
          <h1 className="text-xl sm:text-[22px] font-semibold tracking-tight text-fg-primary truncate">
            {title}
          </h1>
          {badge}
        </div>
        {description && <p className="text-xs sm:text-sm text-fg-muted mt-1 leading-relaxed">{description}</p>}
      </div>
      {actions && <div className="flex flex-wrap items-center gap-2 shrink-0">{actions}</div>}
    </div>
  );
}

export function Pagination({
  page,
  totalPages,
  total,
  onPageChange,
}: {
  page: number;
  totalPages: number;
  total: number;
  onPageChange: (nextPage: number) => void;
}) {
  const { t } = useLocale();
  if (totalPages <= 1) return null;
  return (
    <div className="flex items-center justify-between sm:justify-center gap-4 border-t border-border-subtle px-4 py-3">
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="px-3.5"
        disabled={page <= 1}
        onClick={() => onPageChange(page - 1)}
      >
        {t("上一页", "Previous")}
      </Button>
      <span className="text-xs text-fg-muted tabular-nums">
        {t(`${page} / ${totalPages} 页 · 共 ${total} 条`, `Page ${page} / ${totalPages} · ${total} total`)}
      </span>
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="px-3.5"
        disabled={page >= totalPages}
        onClick={() => onPageChange(page + 1)}
      >
        {t("下一页", "Next")}
      </Button>
    </div>
  );
}
