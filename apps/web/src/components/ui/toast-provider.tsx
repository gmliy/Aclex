"use client";

import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { AlertCircle, AlertTriangle, CheckCircle2, Info, X } from "lucide-react";
import { cn } from "@/lib/utils";

export type ToastVariant = "success" | "error" | "info" | "warning";

export interface ToastItem {
  id: number;
  variant: ToastVariant;
  message: string;
  durationMs: number;
}

interface ToastContextValue {
  show: (variant: ToastVariant, message: string, durationMs?: number) => void;
  success: (message: string, durationMs?: number) => void;
  error: (message: string, durationMs?: number) => void;
  info: (message: string, durationMs?: number) => void;
  warning: (message: string, durationMs?: number) => void;
  dismiss: (id: number) => void;
}

const ToastContext = createContext<ToastContextValue>({
  show: () => {},
  success: () => {},
  error: () => {},
  info: () => {},
  warning: () => {},
  dismiss: () => {},
});

const MAX_VISIBLE = 4;

export function ToastProvider({ children }: { children: React.ReactNode }) {
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const nextIdRef = useRef(1);
  const timersRef = useRef<Map<number, ReturnType<typeof setTimeout>>>(new Map());

  const dismiss = useCallback((id: number) => {
    const timer = timersRef.current.get(id);
    if (timer) {
      clearTimeout(timer);
      timersRef.current.delete(id);
    }
    setToasts((prev) => prev.filter((item) => item.id !== id));
  }, []);

  const scheduleDismiss = useCallback((id: number, durationMs: number) => {
    const existing = timersRef.current.get(id);
    if (existing) clearTimeout(existing);
    if (durationMs <= 0) return;
    const timer = setTimeout(() => {
      timersRef.current.delete(id);
      setToasts((prev) => prev.filter((item) => item.id !== id));
    }, durationMs);
    timersRef.current.set(id, timer);
  }, []);

  const show = useCallback(
    (variant: ToastVariant, message: string, durationMs?: number) => {
      const trimmed = message.trim();
      if (!trimmed) return;
      const resolvedDuration = durationMs ?? (variant === "error" ? 5500 : 3200);
      const id = nextIdRef.current++;

      setToasts((prev) => {
        const filtered = prev.filter((t) => !(t.variant === variant && t.message === trimmed));
        const next = [...filtered, { id, variant, message: trimmed, durationMs: resolvedDuration }];
        return next.slice(-MAX_VISIBLE);
      });
      scheduleDismiss(id, resolvedDuration);
    },
    [scheduleDismiss]
  );

  useEffect(() => {
    const timers = timersRef.current;
    return () => {
      timers.forEach((timer) => clearTimeout(timer));
      timers.clear();
    };
  }, []);

  const value = useMemo<ToastContextValue>(
    () => ({
      show,
      success: (msg, ms) => show("success", msg, ms),
      error: (msg, ms) => show("error", msg, ms),
      info: (msg, ms) => show("info", msg, ms),
      warning: (msg, ms) => show("warning", msg, ms),
      dismiss,
    }),
    [show, dismiss]
  );

  const variantMeta: Record<
    ToastVariant,
    { icon: React.ComponentType<{ className?: string }>; iconColor: string; border: string }
  > = {
    success: {
      icon: CheckCircle2,
      iconColor: "text-status-success",
      border: "border-border-default",
    },
    error: {
      icon: AlertCircle,
      iconColor: "text-status-danger",
      border: "border-status-danger-border",
    },
    warning: {
      icon: AlertTriangle,
      iconColor: "text-status-warning",
      border: "border-status-warning-border",
    },
    info: {
      icon: Info,
      iconColor: "text-fg-secondary",
      border: "border-border-default",
    },
  };

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div
        aria-live="polite"
        aria-atomic="false"
        className="pointer-events-none fixed z-[70] inset-x-3 top-[calc(3.75rem+env(safe-area-inset-top))] sm:inset-x-auto sm:top-5 sm:right-5 sm:w-full sm:max-w-sm flex flex-col gap-2"
      >
        {toasts.map((item) => {
          const meta = variantMeta[item.variant];
          const Icon = meta.icon;
          return (
            <div
              key={item.id}
              role={item.variant === "error" ? "alert" : "status"}
              onMouseEnter={() => {
                const t = timersRef.current.get(item.id);
                if (t) {
                  clearTimeout(t);
                  timersRef.current.delete(item.id);
                }
              }}
              onMouseLeave={() => scheduleDismiss(item.id, 2200)}
              className={cn(
                "pointer-events-auto flex items-start gap-2.5 rounded-xl border bg-bg-elevated/95 px-3.5 py-3 shadow-dropdown backdrop-blur-md animate-toast-enter",
                meta.border
              )}
            >
              <Icon className={cn("h-4 w-4 shrink-0 mt-0.5", meta.iconColor)} aria-hidden="true" />
              <p className="min-w-0 flex-1 text-xs sm:text-sm font-medium text-fg-primary leading-relaxed break-words">
                {item.message}
              </p>
              <button
                type="button"
                onClick={() => dismiss(item.id)}
                aria-label="Dismiss"
                className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-fg-muted hover:bg-bg-subtle hover:text-fg-primary transition-colors"
              >
                <X className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            </div>
          );
        })}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast() {
  return useContext(ToastContext);
}
