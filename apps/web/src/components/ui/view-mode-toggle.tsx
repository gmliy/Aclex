"use client";

import React, { useCallback, useEffect, useState } from "react";
import { LayoutGrid, List } from "lucide-react";
import { cn } from "@/lib/utils";
import { useLocale } from "@/components/ui/locale-provider";

export type ViewMode = "list" | "grid";

export function useViewMode(storageKey: string, defaultMode: ViewMode = "list"): [ViewMode, (next: ViewMode) => void] {
  const [mode, setModeState] = useState<ViewMode>(defaultMode);

  useEffect(() => {
    try {
      const saved = localStorage.getItem(`aclex_view_${storageKey}`);
      if (saved === "list" || saved === "grid") {
        setModeState(saved);
      }
    } catch {
      // ignore storage errors
    }
  }, [storageKey]);

  const setMode = useCallback(
    (next: ViewMode) => {
      setModeState(next);
      try {
        localStorage.setItem(`aclex_view_${storageKey}`, next);
      } catch {
        // ignore storage errors
      }
    },
    [storageKey]
  );

  return [mode, setMode];
}

export function ViewModeToggle({
  value,
  onChange,
  className,
}: {
  value: ViewMode;
  onChange: (next: ViewMode) => void;
  className?: string;
}) {
  const { t } = useLocale();
  return (
    <div
      role="group"
      aria-label={t("切换视图模式", "Switch view mode")}
      className={cn(
        "inline-flex items-center rounded-lg border border-border-default bg-bg-secondary p-0.5",
        className
      )}
    >
      <button
        type="button"
        onClick={() => onChange("list")}
        aria-pressed={value === "list"}
        title={t("列表视图", "List view")}
        className={cn(
          "inline-flex items-center justify-center gap-1 rounded-md min-h-[34px] sm:min-h-0 sm:h-7 px-2.5 text-xs font-medium transition-colors duration-150 focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
          value === "list"
            ? "bg-bg-elevated text-fg-primary shadow-subtle"
            : "text-fg-muted hover:text-fg-primary"
        )}
      >
        <List className="h-3.5 w-3.5" aria-hidden="true" />
        <span className="hidden sm:inline">{t("列表", "List")}</span>
      </button>
      <button
        type="button"
        onClick={() => onChange("grid")}
        aria-pressed={value === "grid"}
        title={t("网格视图", "Grid view")}
        className={cn(
          "inline-flex items-center justify-center gap-1 rounded-md min-h-[34px] sm:min-h-0 sm:h-7 px-2.5 text-xs font-medium transition-colors duration-150 focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring/40",
          value === "grid"
            ? "bg-bg-elevated text-fg-primary shadow-subtle"
            : "text-fg-muted hover:text-fg-primary"
        )}
      >
        <LayoutGrid className="h-3.5 w-3.5" aria-hidden="true" />
        <span className="hidden sm:inline">{t("网格", "Grid")}</span>
      </button>
    </div>
  );
}
