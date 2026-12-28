import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

export function formatBytes(bytes: number | null | undefined): string {
  if (typeof bytes !== "number" || !Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  const idx = Math.max(0, Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1));
  return `${(bytes / Math.pow(1024, idx)).toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
}

export function formatSpeed(bytesPerSec: number | null | undefined): string {
  if (typeof bytesPerSec !== "number" || !Number.isFinite(bytesPerSec) || bytesPerSec <= 0) return "";
  const units = ["B/s", "KB/s", "MB/s", "GB/s"];
  const idx = Math.max(0, Math.min(Math.floor(Math.log(bytesPerSec) / Math.log(1024)), units.length - 1));
  const value = bytesPerSec / Math.pow(1024, idx);
  return `${value.toFixed(idx >= 2 ? 2 : idx === 1 ? 1 : 0)} ${units[idx]}`;
}

export function formatDuration(seconds: number | null | undefined): string {
  if (typeof seconds !== "number" || !Number.isFinite(seconds) || seconds <= 0) return "0s";
  const s = Math.floor(seconds);
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const rem = s % 60;
  if (h > 0) return `${h}h ${m}m ${rem}s`;
  if (m > 0) return `${m}m ${rem}s`;
  return `${rem}s`;
}

export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return "—";
  try {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString();
  } catch {
    return iso;
  }
}

function extractHostname(raw: string): string | null {
  const match = raw.match(/https?:\/\/[^\s]+/i);
  const candidate = (match ? match[0] : raw.trim()).replace(/[)\]}'",.;!?]+$/, "");
  if (!candidate) return null;
  const withScheme = /^https?:\/\//i.test(candidate) ? candidate : `https://${candidate}`;
  try {
    const parsed = new URL(withScheme);
    return parsed.hostname.toLowerCase().replace(/\.$/, "");
  } catch {
    return null;
  }
}

function hostMatchesDomain(host: string, domain: string): boolean {
  return host === domain || host.endsWith(`.${domain}`);
}

const LIVE_PLATFORM_DOMAINS: Array<[string, string[]]> = [
  ["douyin", ["douyin.com", "iesdouyin.com"]],
  ["kuaishou", ["kuaishou.com", "chenzhongtech.com"]],
  ["bilibili", ["bilibili.com", "b23.tv"]],
  ["twitch", ["twitch.tv"]],
  ["youtube", ["youtube.com", "youtu.be"]],
  ["yy", ["yy.com"]],
  ["douyu", ["douyu.com"]],
  ["huya", ["huya.com"]],
  ["netease_cc", ["cc.163.com"]],
  ["longzhu", ["longzhu.com"]],
  ["soop", ["sooplive.co.kr", "sooplive.com", "afreecatv.com"]],
  ["pandatv", ["pandalive.co.kr"]],
  ["inke", ["inke.cn"]],
  ["huajiao", ["huajiao.com"]],
  ["v6cn", ["6.cn"]],
  ["jiuxiu", ["9xiu.com"]],
];

export function detectLivePlatformFromUrl(input: string): string | null {
  const s = input.trim();
  if (!s) return null;
  if (/^uid[:：]\d+$/i.test(s)) return "bilibili";
  const host = extractHostname(s);
  if (!host) return null;
  for (const [platform, domains] of LIVE_PLATFORM_DOMAINS) {
    if (domains.some((d) => hostMatchesDomain(host, d))) {
      return platform;
    }
  }
  return null;
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (!text) return false;
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // Fallback below for non-HTTPS contexts
  }
  try {
    if (typeof document === "undefined") return false;
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.style.position = "fixed";
    ta.style.left = "-9999px";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.focus();
    ta.select();
    const ok = document.execCommand("copy");
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}
