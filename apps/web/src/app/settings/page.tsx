"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Bell,
  BookOpen,
  Check,
  CheckCircle2,
  Cloud,
  Copy,
  Database,
  ExternalLink,
  Eye,
  EyeOff,
  FolderSync,
  Gauge,
  HardDrive,
  KeyRound,
  Languages,
  Monitor,
  Moon,
  Palette,
  Plug,
  Save,
  Send,
  Shield,
  SlidersHorizontal,
  Smartphone,
  Sparkles,
  Sun,
  Trash2,
  Video,
} from "lucide-react";
import { apiFetch, clearAuthToken } from "@/lib/api";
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
  Select,
  Textarea,
  ToggleSwitch,
} from "@/components/ui/primitives";
import { useLocale } from "@/components/ui/locale-provider";
import { useTheme } from "@/components/ui/theme-provider";
import { useToast } from "@/components/ui/toast-provider";

interface UserSettings {
  default_video_quality: string;
  default_video_format: string;
  default_audio_format: string;
  max_concurrent_downloads: number;
  max_concurrent_recordings: number;
  auto_download_cover: boolean;
  storage_backend: string;
  storage_delete_local?: boolean;
  storage_path_template?: string;
  auto_clean_synced_days?: number;
  webhook_url?: string | null;
  webhook_format?: string;
  recording_segment_minutes?: number;
  recording_split_minutes?: number;
  max_recording_minutes?: number;
  recording_snapshot_count?: number;
  ai_snapshot_enabled?: boolean;
  ai_snapshot_api_base?: string;
  ai_snapshot_model?: string;
  ai_snapshot_prompt?: string;
  ai_snapshot_api_key?: string;
  ai_snapshot_has_api_key?: boolean;
  ai_snapshot_configured?: boolean;
  ai_snapshot_fallback_api_base?: string;
  ai_snapshot_fallback_model?: string;
  ai_snapshot_fallback_api_key?: string;
  ai_snapshot_fallback_has_api_key?: boolean;
  parser_concurrency?: number;
  media_worker_concurrency?: number;
  s3_endpoint?: string;
  s3_region?: string;
  s3_bucket?: string;
  s3_access_key?: string;
  s3_secret_key?: string;
  s3_has_secret?: boolean;
  s3_public_url?: string;
  s3_prefix?: string;
  s3_configured?: boolean;
  r2_endpoint?: string;
  r2_region?: string;
  r2_bucket?: string;
  r2_access_key?: string;
  r2_secret_key?: string;
  r2_has_secret?: boolean;
  r2_public_url?: string;
  r2_prefix?: string;
  r2_configured?: boolean;
  openlist_url?: string;
  openlist_username?: string;
  openlist_password?: string;
  openlist_has_password?: boolean;
  openlist_default_dir?: string;
  openlist_configured?: boolean;
  shortcut_save_to?: string;
  shortcut_delete_local?: boolean;
  telegram_enabled?: boolean;
  telegram_bot_token?: string;
  telegram_has_bot_token?: boolean;
  telegram_configured?: boolean;
  telegram_chat_id?: string;
  telegram_thread_id?: string;
  telegram_api_base?: string;
  telegram_silent?: boolean;
  tg_send_cover_photo?: boolean;
  tg_bot_interactive_enabled?: boolean;
  notify_quiet_enabled?: boolean;
  notify_quiet_start?: string;
  notify_quiet_end?: string;
  bark_enabled?: boolean;
  bark_server_url?: string;
  bark_device_key?: string;
  bark_has_device_key?: boolean;
  bark_configured?: boolean;
  tg_notify_task_failed?: boolean;
  tg_notify_upload_completed?: boolean;
  tg_notify_recording_started?: boolean;
  tg_notify_recording_completed?: boolean;
  tg_notify_live_online?: boolean;
  tg_notify_cookie_expired?: boolean;
  tg_notify_system_alert?: boolean;
  tg_notify_daily_summary?: boolean;
  tg_notify_security_alert?: boolean;
  tg_notify_parse_saved?: boolean;
  tg_daily_summary_time?: string;
  tg_timezone?: string;
  tg_disk_alert_threshold_gb?: number;
  tg_disk_alert_threshold_pct?: number;
  tg_cookie_check_interval_hours?: number;
}

interface APIKeyItem {
  id: string;
  name: string;
  key_prefix: string;
  scopes?: string[];
  save_to?: string;
  save_dir?: string;
  rate_limit_per_min: number;
  created_at: string;
}

type SettingsTab = "storage" | "media" | "notifications" | "appearance" | "api_keys" | "security";

export default function SettingsPage() {
  const { locale, setLocale, t } = useLocale();
  const { theme, resolvedTheme, setTheme } = useTheme();
  const toast = useToast();
  const tRef = useRef(t);
  tRef.current = t;

  const [activeTab, setActiveTab] = useState<SettingsTab>("storage");
  const [settings, setSettings] = useState<UserSettings>({
    default_video_quality: "best",
    default_video_format: "mp4",
    default_audio_format: "mp3",
    max_concurrent_downloads: 3,
    max_concurrent_recordings: 3,
    auto_download_cover: true,
    storage_backend: "local",
    storage_delete_local: false,
    storage_path_template: "",
    auto_clean_synced_days: 0,
    webhook_url: "",
    webhook_format: "generic",
    ai_snapshot_enabled: false,
    ai_snapshot_api_base: "https://integrate.api.nvidia.com/v1",
    ai_snapshot_model: "nvidia/nemotron-3.5-super-vl-120b-a12b",
    ai_snapshot_prompt: "",
    ai_snapshot_api_key: "",
    ai_snapshot_has_api_key: false,
    ai_snapshot_configured: false,
    ai_snapshot_fallback_api_base: "",
    ai_snapshot_fallback_model: "",
    ai_snapshot_fallback_api_key: "",
    ai_snapshot_fallback_has_api_key: false,
    s3_endpoint: "",
    s3_region: "",
    s3_bucket: "",
    s3_access_key: "",
    s3_secret_key: "",
    s3_has_secret: false,
    s3_public_url: "",
    s3_prefix: "",
    s3_configured: false,
    r2_endpoint: "",
    r2_region: "auto",
    r2_bucket: "",
    r2_access_key: "",
    r2_secret_key: "",
    r2_has_secret: false,
    r2_public_url: "",
    r2_prefix: "",
    r2_configured: false,
    openlist_url: "",
    openlist_username: "",
    openlist_password: "",
    openlist_has_password: false,
    openlist_default_dir: "",
    openlist_configured: false,
    shortcut_save_to: "none",
    shortcut_delete_local: false,
    telegram_enabled: false,
    telegram_bot_token: "",
    telegram_has_bot_token: false,
    telegram_configured: false,
    telegram_chat_id: "",
    telegram_thread_id: "",
    telegram_api_base: "",
    telegram_silent: false,
    tg_send_cover_photo: true,
    tg_bot_interactive_enabled: false,
    notify_quiet_enabled: false,
    notify_quiet_start: "23:00",
    notify_quiet_end: "08:00",
    bark_enabled: false,
    bark_server_url: "https://api.day.app",
    bark_device_key: "",
    bark_has_device_key: false,
    bark_configured: false,
    tg_notify_task_failed: true,
    tg_notify_upload_completed: true,
    tg_notify_recording_started: false,
    tg_notify_recording_completed: false,
    tg_notify_live_online: false,
    tg_notify_cookie_expired: true,
    tg_notify_system_alert: true,
    tg_notify_daily_summary: true,
    tg_notify_security_alert: true,
    tg_notify_parse_saved: false,
    tg_daily_summary_time: "22:00",
    tg_timezone: "Asia/Shanghai",
    tg_disk_alert_threshold_gb: 5,
    tg_disk_alert_threshold_pct: 90,
    tg_cookie_check_interval_hours: 8,
  });
  const [testingStorage, setTestingStorage] = useState(false);
  const [testResult, setTestResult] = useState<{ provider: string; ok: boolean; text: string } | null>(null);
  const [testingTelegram, setTestingTelegram] = useState(false);
  const [sendingSummary, setSendingSummary] = useState(false);
  const [tgActionResult, setTgActionResult] = useState<{ ok: boolean; text: string } | null>(null);
  const [testingBark, setTestingBark] = useState(false);
  const [barkTestResult, setBarkTestResult] = useState<{ ok: boolean; text: string } | null>(null);
  const [testingWebhook, setTestingWebhook] = useState(false);
  const [webhookTestResult, setWebhookTestResult] = useState<{ ok: boolean; text: string } | null>(null);
  const [autoCleanDaysInput, setAutoCleanDaysInput] = useState("0");
  const [showTgToken, setShowTgToken] = useState(false);
  const [testingAISnapshot, setTestingAISnapshot] = useState(false);
  const [aiSnapshotTestResult, setAISnapshotTestResult] = useState<{ ok: boolean; text: string } | null>(null);
  const [showAISnapshotKey, setShowAISnapshotKey] = useState(false);
  const [diskGbInput, setDiskGbInput] = useState("5");
  const [diskPctInput, setDiskPctInput] = useState("90");
  const [cookieHoursInput, setCookieHoursInput] = useState("8");
  const [maxRecordingsInput, setMaxRecordingsInput] = useState("3");
  const [parserConcInput, setParserConcInput] = useState("0");
  const [mediaWorkerConcInput, setMediaWorkerConcInput] = useState("2");
  const [recSegmentMinInput, setRecSegmentMinInput] = useState("30");
  const [recSplitMinInput, setRecSplitMinInput] = useState("0");
  const [maxRecMinInput, setMaxRecMinInput] = useState("0");
  const [recSnapshotCountInput, setRecSnapshotCountInput] = useState("6");
  const [keys, setKeys] = useState<APIKeyItem[]>([]);
  const [newKeyName, setNewKeyName] = useState("");
  const [newKeyType, setNewKeyType] = useState<"parse" | "read_write" | "read">("parse");
  const [newKeySaveTo, setNewKeySaveTo] = useState("");
  const [newKeySaveDir, setNewKeySaveDir] = useState("");
  const [newKeyRateLimit, setNewKeyRateLimit] = useState(0);
  const [createdKey, setCreatedKey] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);
  const [copiedField, setCopiedField] = useState<string | null>(null);
  const [siteOrigin, setSiteOrigin] = useState("https://你的域名");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [savingSettings, setSavingSettings] = useState(false);
  const [creatingKey, setCreatingKey] = useState(false);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [showPasswords, setShowPasswords] = useState(false);
  const [changingPassword, setChangingPassword] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<APIKeyItem | null>(null);
  const [deleting, setDeleting] = useState(false);
  const abortRef = useRef<AbortController | null>(null);

  const applySettings = (data: UserSettings) => {
    setSettings({
      ...data,
      storage_delete_local: Boolean(data.storage_delete_local),
      storage_path_template: data.storage_path_template ?? "",
      auto_clean_synced_days: data.auto_clean_synced_days ?? 0,
      webhook_url: data.webhook_url ?? "",
      webhook_format: data.webhook_format || "generic",
      ai_snapshot_enabled: Boolean(data.ai_snapshot_enabled),
      ai_snapshot_api_base: data.ai_snapshot_api_base || "https://integrate.api.nvidia.com/v1",
      ai_snapshot_model: data.ai_snapshot_model || "nvidia/nemotron-3.5-super-vl-120b-a12b",
      ai_snapshot_prompt: data.ai_snapshot_prompt ?? "",
      ai_snapshot_api_key: "",
      ai_snapshot_has_api_key: Boolean(data.ai_snapshot_has_api_key),
      ai_snapshot_configured: Boolean(data.ai_snapshot_configured),
      ai_snapshot_fallback_api_base: data.ai_snapshot_fallback_api_base ?? "",
      ai_snapshot_fallback_model: data.ai_snapshot_fallback_model ?? "",
      ai_snapshot_fallback_api_key: "",
      ai_snapshot_fallback_has_api_key: Boolean(data.ai_snapshot_fallback_has_api_key),
      s3_endpoint: data.s3_endpoint ?? "",
      s3_region: data.s3_region ?? "",
      s3_bucket: data.s3_bucket ?? "",
      s3_access_key: data.s3_access_key ?? "",
      s3_secret_key: "",
      s3_has_secret: Boolean(data.s3_has_secret),
      s3_public_url: data.s3_public_url ?? "",
      s3_prefix: data.s3_prefix ?? "",
      s3_configured: Boolean(data.s3_configured),
      r2_endpoint: data.r2_endpoint ?? "",
      r2_region: data.r2_region ?? "auto",
      r2_bucket: data.r2_bucket ?? "",
      r2_access_key: data.r2_access_key ?? "",
      r2_secret_key: "",
      r2_has_secret: Boolean(data.r2_has_secret),
      r2_public_url: data.r2_public_url ?? "",
      r2_prefix: data.r2_prefix ?? "",
      r2_configured: Boolean(data.r2_configured),
      openlist_url: data.openlist_url ?? "",
      openlist_username: data.openlist_username ?? "",
      openlist_password: "",
      openlist_has_password: Boolean(data.openlist_has_password),
      openlist_default_dir: data.openlist_default_dir ?? "",
      openlist_configured: Boolean(data.openlist_configured),
      shortcut_save_to: data.shortcut_save_to || "none",
      shortcut_delete_local: Boolean(data.shortcut_delete_local),
      telegram_enabled: Boolean(data.telegram_enabled),
      telegram_bot_token: "",
      telegram_has_bot_token: Boolean(data.telegram_has_bot_token),
      telegram_configured: Boolean(data.telegram_configured),
      telegram_chat_id: data.telegram_chat_id ?? "",
      telegram_thread_id: data.telegram_thread_id ?? "",
      telegram_api_base: data.telegram_api_base ?? "",
      telegram_silent: Boolean(data.telegram_silent),
      tg_send_cover_photo: data.tg_send_cover_photo ?? true,
      tg_bot_interactive_enabled: Boolean(data.tg_bot_interactive_enabled),
      notify_quiet_enabled: Boolean(data.notify_quiet_enabled),
      notify_quiet_start: data.notify_quiet_start || "23:00",
      notify_quiet_end: data.notify_quiet_end || "08:00",
      bark_enabled: Boolean(data.bark_enabled),
      bark_server_url: data.bark_server_url || "https://api.day.app",
      bark_device_key: "",
      bark_has_device_key: Boolean(data.bark_has_device_key),
      bark_configured: Boolean(data.bark_configured),
      tg_notify_task_failed: data.tg_notify_task_failed ?? true,
      tg_notify_upload_completed: data.tg_notify_upload_completed ?? true,
      tg_notify_recording_started: data.tg_notify_recording_started ?? false,
      tg_notify_recording_completed: data.tg_notify_recording_completed ?? false,
      tg_notify_live_online: data.tg_notify_live_online ?? false,
      tg_notify_cookie_expired: data.tg_notify_cookie_expired ?? true,
      tg_notify_system_alert: data.tg_notify_system_alert ?? true,
      tg_notify_daily_summary: data.tg_notify_daily_summary ?? true,
      tg_notify_security_alert: data.tg_notify_security_alert ?? true,
      tg_notify_parse_saved: data.tg_notify_parse_saved ?? false,
      tg_daily_summary_time: data.tg_daily_summary_time || "22:00",
      tg_timezone: data.tg_timezone || "Asia/Shanghai",
      tg_disk_alert_threshold_gb: data.tg_disk_alert_threshold_gb ?? 5,
      tg_disk_alert_threshold_pct: data.tg_disk_alert_threshold_pct ?? 90,
      tg_cookie_check_interval_hours: data.tg_cookie_check_interval_hours ?? 8,
    });
    setMaxRecordingsInput(String(data.max_concurrent_recordings ?? 3));
    setParserConcInput(String(data.parser_concurrency ?? 0));
    setMediaWorkerConcInput(String(data.media_worker_concurrency ?? 2));
    setRecSegmentMinInput(String(data.recording_segment_minutes ?? 30));
    setRecSplitMinInput(String(data.recording_split_minutes ?? 0));
    setMaxRecMinInput(String(data.max_recording_minutes ?? 0));
    setRecSnapshotCountInput(String(data.recording_snapshot_count ?? 6));
    setDiskGbInput(String(data.tg_disk_alert_threshold_gb ?? 5));
    setDiskPctInput(String(data.tg_disk_alert_threshold_pct ?? 90));
    setCookieHoursInput(String(data.tg_cookie_check_interval_hours ?? 8));
    setAutoCleanDaysInput(String(data.auto_clean_synced_days ?? 0));
  };

  const load = useCallback(async () => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    setLoadError(null);

    try {
      const [s, k] = await Promise.all([
        apiFetch<UserSettings>("/api/v1/auth/settings", { signal: controller.signal }),
        apiFetch<APIKeyItem[]>("/api/v1/auth/api-keys", { signal: controller.signal }),
      ]);
      if (controller.signal.aborted) return;
      if (s.data) applySettings(s.data);
      setKeys(k.data || []);
    } catch (err) {
      if (err instanceof Error && err.name === "AbortError") return;
      setLoadError(err instanceof Error ? err.message : tRef.current("加载系统设置失败", "Failed to load settings"));
    }
  }, []);

  useEffect(() => {
    if (typeof window !== "undefined" && window.location?.origin) {
      setSiteOrigin(window.location.origin);
    }
    load();
    return () => {
      abortRef.current?.abort();
    };
  }, [load]);

  const saveSettings = async (e?: React.FormEvent) => {
    e?.preventDefault();
    if (savingSettings) return;
    setSavingSettings(true);
    const parsedRecordings = Math.min(50, Math.max(0, parseInt(maxRecordingsInput, 10) || 0));
    const parsedParserConc = Math.min(100, Math.max(0, parseInt(parserConcInput, 10) || 0));
    const parsedMediaWorkerConc = Math.min(32, Math.max(0, parseInt(mediaWorkerConcInput, 10) || 0));
    const parsedSegMin = Math.min(1440, Math.max(1, parseInt(recSegmentMinInput, 10) || 30));
    const parsedSplitMin = Math.min(1440, Math.max(0, parseInt(recSplitMinInput, 10) || 0));
    const parsedMaxRecMin = Math.min(1440, Math.max(0, parseInt(maxRecMinInput, 10) || 0));
    const parsedSnapshotRaw = parseInt(recSnapshotCountInput, 10);
    const parsedSnapshotCount = Number.isNaN(parsedSnapshotRaw) ? 6 : Math.max(0, parsedSnapshotRaw);
    const parsedDiskGb = Math.min(10000, Math.max(0, parseInt(diskGbInput, 10) || 0));
    const parsedDiskPct = Math.min(99, Math.max(0, parseInt(diskPctInput, 10) || 0));
    const parsedCookieHours = Math.min(168, Math.max(0, parseInt(cookieHoursInput, 10) || 0));
    const parsedAutoCleanDays = Math.min(3650, Math.max(0, parseInt(autoCleanDaysInput, 10) || 0));
    const webhookTrimmed = (settings.webhook_url || "").trim();
    const payload = {
      ...settings,
      auto_download_subtitles: false,
      storage_delete_local: Boolean(settings.storage_delete_local),
      storage_path_template: (settings.storage_path_template || "").trim(),
      auto_clean_synced_days: parsedAutoCleanDays,
      max_concurrent_downloads: settings.max_concurrent_downloads || 3,
      max_concurrent_recordings: parsedRecordings,
      parser_concurrency: parsedParserConc,
      media_worker_concurrency: parsedMediaWorkerConc,
      recording_segment_minutes: parsedSegMin,
      recording_split_minutes: parsedSplitMin,
      max_recording_minutes: parsedMaxRecMin,
      recording_snapshot_count: parsedSnapshotCount,
      ai_snapshot_enabled: Boolean(settings.ai_snapshot_enabled),
      ai_snapshot_api_base: (settings.ai_snapshot_api_base || "").trim(),
      ai_snapshot_model: (settings.ai_snapshot_model || "").trim(),
      ai_snapshot_prompt: (settings.ai_snapshot_prompt || "").trim(),
      ai_snapshot_api_key: (settings.ai_snapshot_api_key || "").trim(),
      ai_snapshot_fallback_api_base: (settings.ai_snapshot_fallback_api_base || "").trim(),
      ai_snapshot_fallback_model: (settings.ai_snapshot_fallback_model || "").trim(),
      ai_snapshot_fallback_api_key: (settings.ai_snapshot_fallback_api_key || "").trim(),
      webhook_url: webhookTrimmed ? webhookTrimmed : null,
      webhook_format: (settings.webhook_format || "generic").trim(),
      s3_endpoint: (settings.s3_endpoint || "").trim(),
      s3_region: (settings.s3_region || "").trim(),
      s3_bucket: (settings.s3_bucket || "").trim(),
      s3_access_key: (settings.s3_access_key || "").trim(),
      s3_secret_key: settings.s3_secret_key || "",
      s3_public_url: (settings.s3_public_url || "").trim(),
      s3_prefix: (settings.s3_prefix || "").trim(),
      r2_endpoint: (settings.r2_endpoint || "").trim(),
      r2_region: (settings.r2_region || "").trim(),
      r2_bucket: (settings.r2_bucket || "").trim(),
      r2_access_key: (settings.r2_access_key || "").trim(),
      r2_secret_key: settings.r2_secret_key || "",
      r2_public_url: (settings.r2_public_url || "").trim(),
      r2_prefix: (settings.r2_prefix || "").trim(),
      openlist_url: (settings.openlist_url || "").trim(),
      openlist_username: (settings.openlist_username || "").trim(),
      openlist_password: settings.openlist_password || "",
      openlist_default_dir: (settings.openlist_default_dir || "").trim(),
      shortcut_save_to: settings.shortcut_save_to || "none",
      shortcut_delete_local: Boolean(settings.shortcut_delete_local),
      telegram_enabled: Boolean(settings.telegram_enabled),
      telegram_bot_token: (settings.telegram_bot_token || "").trim(),
      telegram_chat_id: (settings.telegram_chat_id || "").trim(),
      telegram_thread_id: (settings.telegram_thread_id || "").trim(),
      telegram_api_base: (settings.telegram_api_base || "").trim(),
      telegram_silent: Boolean(settings.telegram_silent),
      tg_send_cover_photo: settings.tg_send_cover_photo ?? true,
      tg_bot_interactive_enabled: Boolean(settings.tg_bot_interactive_enabled),
      notify_quiet_enabled: Boolean(settings.notify_quiet_enabled),
      notify_quiet_start: (settings.notify_quiet_start || "23:00").trim(),
      notify_quiet_end: (settings.notify_quiet_end || "08:00").trim(),
      bark_enabled: Boolean(settings.bark_enabled),
      bark_server_url: (settings.bark_server_url || "").trim(),
      bark_device_key: (settings.bark_device_key || "").trim(),
      tg_notify_task_failed: Boolean(settings.tg_notify_task_failed),
      tg_notify_upload_completed: Boolean(settings.tg_notify_upload_completed),
      tg_notify_recording_started: Boolean(settings.tg_notify_recording_started),
      tg_notify_recording_completed: Boolean(settings.tg_notify_recording_completed),
      tg_notify_live_online: Boolean(settings.tg_notify_live_online),
      tg_notify_cookie_expired: Boolean(settings.tg_notify_cookie_expired),
      tg_notify_system_alert: Boolean(settings.tg_notify_system_alert),
      tg_notify_daily_summary: Boolean(settings.tg_notify_daily_summary),
      tg_notify_security_alert: Boolean(settings.tg_notify_security_alert),
      tg_notify_parse_saved: Boolean(settings.tg_notify_parse_saved),
      tg_daily_summary_time: (settings.tg_daily_summary_time || "22:00").trim(),
      tg_timezone: (settings.tg_timezone || "Asia/Shanghai").trim(),
      tg_disk_alert_threshold_gb: parsedDiskGb,
      tg_disk_alert_threshold_pct: parsedDiskPct,
      tg_cookie_check_interval_hours: parsedCookieHours,
    };
    try {
      const res = await apiFetch<UserSettings>("/api/v1/auth/settings", {
        method: "PUT",
        body: JSON.stringify(payload),
      });
      if (res.data) applySettings(res.data);
      toast.success(t("系统设置已保存并生效。", "Settings saved and applied."));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("保存设置失败", "Failed to save settings"));
    } finally {
      setSavingSettings(false);
    }
  };

  const testStorageConnection = async (provider: "r2" | "s3" | "openlist") => {
    if (testingStorage) return;
    setTestingStorage(true);
    setTestResult(null);
    try {
      const body =
        provider === "r2"
          ? {
              provider: "r2",
              endpoint: (settings.r2_endpoint || "").trim(),
              region: (settings.r2_region || "").trim(),
              bucket: (settings.r2_bucket || "").trim(),
              access_key: (settings.r2_access_key || "").trim(),
              secret_key: settings.r2_secret_key || "",
              public_url: (settings.r2_public_url || "").trim(),
            }
          : provider === "s3"
          ? {
              provider: "s3",
              endpoint: (settings.s3_endpoint || "").trim(),
              region: (settings.s3_region || "").trim(),
              bucket: (settings.s3_bucket || "").trim(),
              access_key: (settings.s3_access_key || "").trim(),
              secret_key: settings.s3_secret_key || "",
              public_url: (settings.s3_public_url || "").trim(),
            }
          : {
              provider: "openlist",
              openlist_url: (settings.openlist_url || "").trim(),
              openlist_username: (settings.openlist_username || "").trim(),
              openlist_password: settings.openlist_password || "",
            };
      const res = await apiFetch<{ message?: string }>("/api/v1/storage/test", {
        method: "POST",
        body: JSON.stringify(body),
      });
      const msg = res.data?.message || t("连接测试成功。", "Connection test succeeded.");
      setTestResult({ provider, ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("连接测试失败", "Connection test failed");
      setTestResult({ provider, ok: false, text: msg });
      toast.error(msg);
    } finally {
      setTestingStorage(false);
    }
  };

  const testAISnapshot = async () => {
    if (testingAISnapshot) return;
    setTestingAISnapshot(true);
    setAISnapshotTestResult(null);
    try {
      const res = await apiFetch<{ message?: string }>("/api/v1/settings/ai-snapshot/test", {
        method: "POST",
        body: JSON.stringify({
          api_base: (settings.ai_snapshot_api_base || "").trim(),
          model: (settings.ai_snapshot_model || "").trim(),
          api_key: (settings.ai_snapshot_api_key || "").trim(),
        }),
      });
      const msg = res.data?.message || t("视觉模型连接成功。", "Vision model connection succeeded.");
      setAISnapshotTestResult({ ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("视觉模型连接测试失败", "Vision model test failed");
      setAISnapshotTestResult({ ok: false, text: msg });
      toast.error(msg);
    } finally {
      setTestingAISnapshot(false);
    }
  };

  const testTelegram = async () => {
    if (testingTelegram) return;
    setTestingTelegram(true);
    setTgActionResult(null);
    try {
      const res = await apiFetch<{ message?: string }>("/api/v1/notifications/telegram/test", {
        method: "POST",
        body: JSON.stringify({
          bot_token: (settings.telegram_bot_token || "").trim(),
          chat_id: (settings.telegram_chat_id || "").trim(),
          thread_id: (settings.telegram_thread_id || "").trim(),
          silent: Boolean(settings.telegram_silent),
        }),
      });
      const msg = res.data?.message || t("Telegram 测试消息已发送，请查收。", "Telegram test message sent.");
      setTgActionResult({ ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("发送测试消息失败", "Failed to send test message");
      setTgActionResult({ ok: false, text: msg });
      toast.error(msg);
    } finally {
      setTestingTelegram(false);
    }
  };

  const sendDailySummaryNow = async () => {
    if (sendingSummary) return;
    setSendingSummary(true);
    setTgActionResult(null);
    try {
      const res = await apiFetch<{ message?: string }>("/api/v1/notifications/telegram/daily-summary", {
        method: "POST",
        body: JSON.stringify({}),
      });
      const msg = res.data?.message || t("今日汇总已发送到 Telegram。", "Daily summary sent to Telegram.");
      setTgActionResult({ ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("发送今日汇总失败", "Failed to send daily summary");
      setTgActionResult({ ok: false, text: msg });
      toast.error(msg);
    } finally {
      setSendingSummary(false);
    }
  };

  const testBark = async () => {
    if (testingBark) return;
    setTestingBark(true);
    setBarkTestResult(null);
    try {
      const res = await apiFetch<{ message?: string }>("/api/v1/notifications/bark/test", {
        method: "POST",
        body: JSON.stringify({
          bark_server_url: (settings.bark_server_url || "").trim(),
          bark_device_key: (settings.bark_device_key || "").trim(),
        }),
      });
      const msg = res.data?.message || t("Bark 测试推送已发送，请查收。", "Bark test sent.");
      setBarkTestResult({ ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("Bark 测试推送失败", "Bark test failed");
      setBarkTestResult({ ok: false, text: msg });
      toast.error(msg);
    } finally {
      setTestingBark(false);
    }
  };

  const testWebhook = async () => {
    if (testingWebhook) return;
    setTestingWebhook(true);
    setWebhookTestResult(null);
    try {
      const res = await apiFetch<{ message?: string }>("/api/v1/notifications/webhook/test", {
        method: "POST",
        body: JSON.stringify({
          webhook_url: (settings.webhook_url || "").trim(),
          webhook_format: (settings.webhook_format || "generic").trim(),
        }),
      });
      const msg = res.data?.message || t("Webhook 测试消息已发送。", "Webhook test sent.");
      setWebhookTestResult({ ok: true, text: msg });
      toast.success(msg);
    } catch (err) {
      const msg = err instanceof Error ? err.message : t("Webhook 测试失败", "Webhook test failed");
      setWebhookTestResult({ ok: false, text: msg });
      toast.error(msg);
    } finally {
      setTestingWebhook(false);
    }
  };

  const changePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    if (changingPassword) return;
    if (newPassword.length < 12) {
      toast.error(t("新密码至少 12 位。", "New password must be at least 12 characters."));
      return;
    }
    if (newPassword !== confirmPassword) {
      toast.error(t("两次输入的新密码不一致。", "New passwords do not match."));
      return;
    }
    setChangingPassword(true);
    try {
      await apiFetch("/api/v1/auth/change-password", {
        method: "POST",
        body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
      });
      setCurrentPassword("");
      setNewPassword("");
      setConfirmPassword("");
      toast.success(t("密码已修改，正在跳转至登录页…", "Password changed. Redirecting to sign in…"));
      window.setTimeout(() => {
        clearAuthToken();
        window.location.href = "/login";
      }, 1200);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("修改密码失败", "Failed to change password"));
      setChangingPassword(false);
    }
  };

  const createKey = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newKeyName.trim() || creatingKey) return;
    setCreatingKey(true);
    setCopied(false);
    try {
      const scopes =
        newKeyType === "parse" ? ["parse"] : newKeyType === "read" ? ["read"] : ["read", "write"];
      const res = await apiFetch<{ api_key: string }>("/api/v1/auth/api-keys", {
        method: "POST",
        body: JSON.stringify({
          name: newKeyName.trim(),
          scopes,
          save_to: newKeySaveTo,
          save_dir: ["openlist", "r2", "s3", "default"].includes(newKeySaveTo) ? newKeySaveDir.trim() : "",
          rate_limit_per_min: newKeyRateLimit,
        }),
      });
      setCreatedKey(res.data.api_key);
      setNewKeyName("");
      setNewKeySaveDir("");
      toast.success(t("API 密钥已创建，请立即复制保存。", "API key created. Copy it now."));
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("创建 API Key 失败", "Failed to create API key"));
    } finally {
      setCreatingKey(false);
    }
  };

  const copyKey = async () => {
    if (!createdKey) return;
    const ok = await copyTextToClipboard(createdKey);
    if (ok) {
      setCopied(true);
      toast.success(t("API 密钥已复制到剪贴板。", "API key copied to clipboard."));
    } else {
      toast.error(t("复制失败，请手动选中复制。", "Copy failed. Please copy manually."));
    }
  };

  const confirmDeleteKey = async () => {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    try {
      await apiFetch(`/api/v1/auth/api-keys/${deleteTarget.id}`, { method: "DELETE" });
      setDeleteTarget(null);
      toast.success(t("API Key 已吊销。", "API key revoked."));
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("删除 API Key 失败", "Failed to delete API key"));
    } finally {
      setDeleting(false);
    }
  };

  const navItems: {
    id: SettingsTab;
    label: string;
    desc: string;
    icon: React.ComponentType<{ className?: string }>;
  }[] = [
    {
      id: "storage",
      label: t("存储与转存", "Storage & Sync"),
      desc: t("本机 / R2 / S3 / OpenList", "Local / R2 / S3 / OpenList"),
      icon: HardDrive,
    },
    {
      id: "media",
      label: t("录制与并发", "Media & Limits"),
      desc: t("画质、分段与并发控制", "Quality, segments & limits"),
      icon: SlidersHorizontal,
    },
    {
      id: "notifications",
      label: t("通知推送", "Notifications"),
      desc: t("Telegram Bot 与 Webhook", "Telegram Bot & Webhook"),
      icon: Bell,
    },
    {
      id: "appearance",
      label: t("外观与语言", "Appearance"),
      desc: t("浅色、深色与跟随系统", "Light, dark & system theme"),
      icon: Palette,
    },
    {
      id: "api_keys",
      label: t("API 密钥", "API Keys"),
      desc: t(`快捷指令与外部集成（${keys.length}）`, `Integrations (${keys.length})`),
      icon: KeyRound,
    },
    {
      id: "security",
      label: t("账号安全", "Security"),
      desc: t("修改管理员登录密码", "Update account password"),
      icon: Shield,
    },
  ];

  const storageOptions = [
    {
      id: "local",
      title: t("仅本机存储", "This Server"),
      desc: t("直接保存在服务器磁盘目录中", "Store files directly on server disk"),
      icon: HardDrive,
      configured: true,
    },
    {
      id: "r2",
      title: "Cloudflare R2",
      desc: t("S3 兼容对象存储，免出口流量费", "Zero-egress S3-compatible object storage"),
      icon: Cloud,
      configured: Boolean(settings.r2_configured),
    },
    {
      id: "s3",
      title: t("S3 对象存储", "S3 Object Storage"),
      desc: t("AWS S3 / MinIO / 阿里云 OSS 等", "AWS S3, MinIO, OSS & compatible"),
      icon: Database,
      configured: Boolean(settings.s3_configured),
    },
    {
      id: "openlist",
      title: t("OpenList 网盘", "OpenList Drive"),
      desc: t("自动上传到挂载的 115 / 夸克等网盘", "Upload to mounted cloud drives"),
      icon: FolderSync,
      configured: Boolean(settings.openlist_configured),
    },
  ] as const;

  const passwordLenOk = newPassword.length >= 12;
  const passwordMatch = confirmPassword.length > 0 && newPassword === confirmPassword;

  return (
    <div>
      <PageHeader
        title={t("系统设置", "Settings")}
        description={t(
          "集中管理远程存储、录制与并发策略、API 密钥和账号安全。",
          "Configure storage backends, recording limits, API keys, and account security."
        )}
      />

      {loadError && <Alert variant="error" className="mb-5">{loadError}</Alert>}

      <div className="flex flex-col lg:flex-row gap-6 items-start">
        {/* Settings Navigation Rail */}
        <nav
          aria-label={t("设置分类", "Settings categories")}
          className="w-full lg:w-56 shrink-0 lg:sticky lg:top-6"
        >
          <div className="flex lg:flex-col gap-1 overflow-x-auto no-scrollbar pb-1 lg:pb-0">
            {navItems.map((item) => {
              const Icon = item.icon;
              const active = activeTab === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setActiveTab(item.id)}
                  className={cn(
                    "flex items-center gap-2.5 rounded-lg border px-3 py-2 text-left transition-colors duration-150 shrink-0 lg:w-full",
                    active
                      ? "border-border-default bg-bg-secondary text-fg-primary font-medium"
                      : "border-transparent bg-transparent text-fg-secondary hover:bg-bg-secondary/60 hover:text-fg-primary"
                  )}
                >
                  <Icon className={cn("h-4 w-4 shrink-0", active ? "text-fg-primary" : "text-fg-muted")} aria-hidden="true" />
                  <div className="min-w-0">
                    <div className="text-xs sm:text-[13px] leading-tight whitespace-nowrap lg:truncate">
                      {item.label}
                    </div>
                    <div className="hidden lg:block text-[11px] text-fg-muted truncate mt-0.5 font-normal">
                      {item.desc}
                    </div>
                  </div>
                </button>
              );
            })}
          </div>
        </nav>

        {/* Main Content Panel */}
        <div className="flex-1 min-w-0 w-full space-y-6">
          {activeTab === "storage" && (
            <form onSubmit={saveSettings} className="space-y-5">
              <Card>
                <CardHeader>
                  <CardTitle>{t("默认保存位置", "Default Storage Backend")}</CardTitle>
                  <p className="text-xs text-fg-muted">
                    {t(
                      "选择录制与下载完成后的默认保存目标。可同时配置多个远程存储，并在媒体库中随时手动上传。",
                      "Choose where finished recordings and downloads are saved. Multiple targets can be configured independently."
                    )}
                  </p>
                </CardHeader>
                <CardContent className="space-y-5">
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    {storageOptions.map((opt) => {
                      const Icon = opt.icon;
                      const selected = settings.storage_backend === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          onClick={() => {
                            setSettings({ ...settings, storage_backend: opt.id });
                            setTestResult(null);
                          }}
                          className={cn(
                            "relative flex items-start gap-3 rounded-xl border p-3.5 text-left transition-colors duration-150",
                            selected
                              ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                              : "border-border-default bg-bg-elevated hover:border-fg-muted/50 hover:bg-bg-secondary/50"
                          )}
                        >
                          <div
                            className={cn(
                              "flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border",
                              selected
                                ? "border-border-default bg-bg-elevated text-fg-primary"
                                : "border-border-subtle bg-bg-secondary text-fg-muted"
                            )}
                          >
                            <Icon className="h-4 w-4" aria-hidden="true" />
                          </div>
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center justify-between gap-2">
                              <span className="text-sm font-semibold text-fg-primary truncate">{opt.title}</span>
                              {opt.id !== "local" && opt.configured && (
                                <span className="inline-flex shrink-0 items-center gap-1 rounded-full bg-emerald-500/10 px-2 py-0.5 text-[10px] font-medium text-emerald-600 dark:text-emerald-400">
                                  <CheckCircle2 className="h-3 w-3" aria-hidden="true" />
                                  {t("已配置", "Ready")}
                                </span>
                              )}
                            </div>
                            <p className="text-xs text-fg-muted mt-1 leading-relaxed">{opt.desc}</p>
                          </div>
                        </button>
                      );
                    })}
                  </div>

                  {settings.storage_backend !== "local" && (
                    <div className="space-y-2.5 pt-2 border-t border-border-subtle">
                      <label className="block text-xs font-semibold text-fg-primary">
                        {t("上传成功后的本地文件策略", "Local File Policy After Upload")}
                      </label>
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <button
                          type="button"
                          onClick={() => setSettings({ ...settings, storage_delete_local: false })}
                          className={cn(
                            "rounded-xl border p-3 text-left transition-colors",
                            !settings.storage_delete_local
                              ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                              : "border-border-default hover:border-fg-muted/50"
                          )}
                        >
                          <div className="text-xs sm:text-sm font-medium text-fg-primary">
                            {t("保留本地副本（本机 + 云端）", "Keep Local Copy (Local + Cloud)")}
                          </div>
                          <p className="text-[11px] text-fg-muted mt-1">
                            {t("双重备份，本地播放和下载速度最快。", "Dual copy for fastest local playback.")}
                          </p>
                        </button>
                        <button
                          type="button"
                          onClick={() => setSettings({ ...settings, storage_delete_local: true })}
                          className={cn(
                            "rounded-xl border p-3 text-left transition-colors",
                            settings.storage_delete_local
                              ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                              : "border-border-default hover:border-fg-muted/50"
                          )}
                        >
                          <div className="text-xs sm:text-sm font-medium text-fg-primary">
                            {t("上传后删除本地（节省磁盘）", "Delete Local Copy (Save Disk)")}
                          </div>
                          <p className="text-[11px] text-fg-muted mt-1">
                            {t("上传校验成功后自动清理本地，R2/S3 仍支持在线播放。", "Frees server space; R2/S3 stays streamable.")}
                          </p>
                        </button>
                      </div>

                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-2">
                        <div>
                          <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="storage-path-template">
                            {t("云端归档子目录规则", "Remote Archive Subfolder Rule")}
                          </label>
                          <Select
                            id="storage-path-template"
                            value={settings.storage_path_template || ""}
                            onChange={(e) => setSettings({ ...settings, storage_path_template: e.target.value })}
                          >
                            <option value="">{t("不分子目录（直接放入默认目录）", "Flat (default folder)")}</option>
                            <option value="{platform}/{streamer}">{t("按 平台 / 主播名 自动分类", "By {platform}/{streamer}")}</option>
                            <option value="{streamer}">{t("按 主播名 自动分类", "By {streamer}")}</option>
                            <option value="{platform}">{t("按 平台 自动分类", "By {platform}")}</option>
                          </Select>
                          <p className="text-[11px] text-fg-muted mt-1">
                            {t("自动上传到 OpenList / R2 / S3 时自动创建对应子目录。", "Auto-creates subfolders when uploading to OpenList / R2 / S3.")}
                          </p>
                        </div>
                        <div>
                          <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="auto-clean-synced-days">
                            {t("已同步本地副本保留天数（0 = 不自动清理）", "Auto-clean Synced Local Copies After (days, 0 = off)")}
                          </label>
                          <Input
                            id="auto-clean-synced-days"
                            type="number"
                            min={0}
                            max={3650}
                            value={autoCleanDaysInput}
                            onChange={(e) => setAutoCleanDaysInput(e.target.value)}
                          />
                          <p className="text-[11px] text-fg-muted mt-1">
                            {t("保留本地副本时可设如 7 天，满期后自动释放本机空间。", "Useful when keeping local copies temporarily (e.g. 7 days).")}
                          </p>
                        </div>
                      </div>
                    </div>
                  )}
                </CardContent>
              </Card>

              {settings.storage_backend === "r2" && (
                <Card>
                  <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
                    <div>
                      <CardTitle>{t("Cloudflare R2 参数配置", "Cloudflare R2 Configuration")}</CardTitle>
                      <p className="text-xs text-fg-muted mt-0.5">
                        {t("填写 R2 S3 API 凭证，可先测试连接再保存。", "Enter R2 S3 API credentials and verify connection.")}
                      </p>
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingStorage}
                      onClick={() => testStorageConnection("r2")}
                    >
                      <Plug className={`h-3.5 w-3.5 ${testingStorage ? "animate-pulse" : ""}`} aria-hidden="true" />
                      {testingStorage ? t("测试中…", "Testing…") : t("测试连接", "Test")}
                    </Button>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    {testResult?.provider === "r2" && (
                      <Alert variant={testResult.ok ? "success" : "error"}>{testResult.text}</Alert>
                    )}
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                      <div className="sm:col-span-2">
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-endpoint">
                          {t("服务地址 (Endpoint)", "Endpoint")}
                        </label>
                        <Input
                          id="r2-endpoint"
                          type="url"
                          placeholder="https://<account_id>.r2.cloudflarestorage.com"
                          value={settings.r2_endpoint || ""}
                          onChange={(e) => setSettings({ ...settings, r2_endpoint: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-bucket">
                          {t("存储桶 (Bucket)", "Bucket")}
                        </label>
                        <Input
                          id="r2-bucket"
                          placeholder="aclex"
                          value={settings.r2_bucket || ""}
                          onChange={(e) => setSettings({ ...settings, r2_bucket: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-region">
                          {t("区域 (Region)", "Region")}
                        </label>
                        <Input
                          id="r2-region"
                          placeholder="auto"
                          value={settings.r2_region || ""}
                          onChange={(e) => setSettings({ ...settings, r2_region: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-access-key">
                          Access Key ID
                        </label>
                        <Input
                          id="r2-access-key"
                          autoComplete="off"
                          placeholder="R2 Access Key ID"
                          value={settings.r2_access_key || ""}
                          onChange={(e) => setSettings({ ...settings, r2_access_key: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-secret-key">
                          Secret Access Key
                        </label>
                        <Input
                          id="r2-secret-key"
                          type="password"
                          autoComplete="new-password"
                          placeholder={
                            settings.r2_has_secret
                              ? t("已保存，不修改请留空", "Saved — leave blank to keep")
                              : t("输入 Secret Access Key", "Enter Secret Access Key")
                          }
                          value={settings.r2_secret_key || ""}
                          onChange={(e) => setSettings({ ...settings, r2_secret_key: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-prefix">
                          {t("默认目录前缀（可选）", "Default Folder Prefix (Optional)")}
                        </label>
                        <Input
                          id="r2-prefix"
                          placeholder="recordings"
                          value={settings.r2_prefix || ""}
                          onChange={(e) => setSettings({ ...settings, r2_prefix: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="r2-public-url">
                          {t("公开访问域名（可选）", "Public Domain (Optional)")}
                        </label>
                        <Input
                          id="r2-public-url"
                          type="url"
                          placeholder="https://cdn.example.com"
                          value={settings.r2_public_url || ""}
                          onChange={(e) => setSettings({ ...settings, r2_public_url: e.target.value })}
                        />
                      </div>
                    </div>
                  </CardContent>
                </Card>
              )}

              {settings.storage_backend === "s3" && (
                <Card>
                  <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
                    <div>
                      <CardTitle>{t("S3 对象存储参数配置", "S3 Object Storage Configuration")}</CardTitle>
                      <p className="text-xs text-fg-muted mt-0.5">
                        {t("支持 AWS S3、MinIO 及所有 S3 SigV4 兼容服务。", "Supports AWS S3, MinIO, and S3 SigV4 services.")}
                      </p>
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingStorage}
                      onClick={() => testStorageConnection("s3")}
                    >
                      <Plug className={`h-3.5 w-3.5 ${testingStorage ? "animate-pulse" : ""}`} aria-hidden="true" />
                      {testingStorage ? t("测试中…", "Testing…") : t("测试连接", "Test")}
                    </Button>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    {testResult?.provider === "s3" && (
                      <Alert variant={testResult.ok ? "success" : "error"}>{testResult.text}</Alert>
                    )}
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                      <div className="sm:col-span-2">
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-endpoint">
                          {t("服务地址 (Endpoint)", "Endpoint")}
                        </label>
                        <Input
                          id="s3-endpoint"
                          type="url"
                          placeholder="https://s3.amazonaws.com"
                          value={settings.s3_endpoint || ""}
                          onChange={(e) => setSettings({ ...settings, s3_endpoint: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-bucket">
                          {t("存储桶 (Bucket)", "Bucket")}
                        </label>
                        <Input
                          id="s3-bucket"
                          placeholder="aclex"
                          value={settings.s3_bucket || ""}
                          onChange={(e) => setSettings({ ...settings, s3_bucket: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-region">
                          {t("区域 (Region)", "Region")}
                        </label>
                        <Input
                          id="s3-region"
                          placeholder="us-east-1"
                          value={settings.s3_region || ""}
                          onChange={(e) => setSettings({ ...settings, s3_region: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-access-key">
                          Access Key ID
                        </label>
                        <Input
                          id="s3-access-key"
                          autoComplete="off"
                          placeholder="AKIA..."
                          value={settings.s3_access_key || ""}
                          onChange={(e) => setSettings({ ...settings, s3_access_key: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-secret-key">
                          Secret Access Key
                        </label>
                        <Input
                          id="s3-secret-key"
                          type="password"
                          autoComplete="new-password"
                          placeholder={
                            settings.s3_has_secret
                              ? t("已保存，不修改请留空", "Saved — leave blank to keep")
                              : t("输入 Secret Access Key", "Enter Secret Access Key")
                          }
                          value={settings.s3_secret_key || ""}
                          onChange={(e) => setSettings({ ...settings, s3_secret_key: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-prefix">
                          {t("默认目录前缀（可选）", "Default Folder Prefix (Optional)")}
                        </label>
                        <Input
                          id="s3-prefix"
                          placeholder="recordings"
                          value={settings.s3_prefix || ""}
                          onChange={(e) => setSettings({ ...settings, s3_prefix: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="s3-public-url">
                          {t("公开访问域名（可选）", "Public Domain (Optional)")}
                        </label>
                        <Input
                          id="s3-public-url"
                          type="url"
                          placeholder="https://cdn.example.com"
                          value={settings.s3_public_url || ""}
                          onChange={(e) => setSettings({ ...settings, s3_public_url: e.target.value })}
                        />
                      </div>
                    </div>
                  </CardContent>
                </Card>
              )}

              {settings.storage_backend === "openlist" && (
                <Card>
                  <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
                    <div>
                      <CardTitle>{t("OpenList 网盘配置", "OpenList Configuration")}</CardTitle>
                      <p className="text-xs text-fg-muted mt-0.5">
                        {t("同服务器 Docker 部署时默认地址为 http://openlist:5244", "Same-host Docker default: http://openlist:5244")}
                      </p>
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingStorage}
                      onClick={() => testStorageConnection("openlist")}
                    >
                      <Plug className={`h-3.5 w-3.5 ${testingStorage ? "animate-pulse" : ""}`} aria-hidden="true" />
                      {testingStorage ? t("测试中…", "Testing…") : t("测试连接", "Test")}
                    </Button>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    {testResult?.provider === "openlist" && (
                      <Alert variant={testResult.ok ? "success" : "error"}>{testResult.text}</Alert>
                    )}
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                      <div className="sm:col-span-2">
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="openlist-url">
                          {t("OpenList 地址", "OpenList URL")}
                        </label>
                        <Input
                          id="openlist-url"
                          type="url"
                          placeholder="http://openlist:5244"
                          value={settings.openlist_url || ""}
                          onChange={(e) => setSettings({ ...settings, openlist_url: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="openlist-username">
                          {t("用户名", "Username")}
                        </label>
                        <Input
                          id="openlist-username"
                          autoComplete="off"
                          placeholder={t("请输入用户名", "Enter username")}
                          value={settings.openlist_username || ""}
                          onChange={(e) => setSettings({ ...settings, openlist_username: e.target.value })}
                        />
                      </div>
                      <div>
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="openlist-password">
                          {t("密码", "Password")}
                        </label>
                        <Input
                          id="openlist-password"
                          type="password"
                          autoComplete="new-password"
                          placeholder={
                            settings.openlist_has_password
                              ? t("已保存，不修改请留空", "Saved — leave blank to keep")
                              : t("请输入密码", "Enter password")
                          }
                          value={settings.openlist_password || ""}
                          onChange={(e) => setSettings({ ...settings, openlist_password: e.target.value })}
                        />
                      </div>
                      <div className="sm:col-span-2">
                        <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="openlist-default-dir">
                          {t("默认上传目录", "Default Upload Folder")}
                        </label>
                        <Input
                          id="openlist-default-dir"
                          placeholder="/115/录制"
                          value={settings.openlist_default_dir || ""}
                          onChange={(e) => setSettings({ ...settings, openlist_default_dir: e.target.value })}
                        />
                        <p className="text-[11px] text-fg-muted mt-1">
                          {t("自动上传及手动上传时的默认目录，手动上传时可随时切换。", "Default destination directory; editable per upload.")}
                        </p>
                      </div>
                    </div>
                  </CardContent>
                </Card>
              )}

              <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3 rounded-xl border border-border-default bg-bg-elevated px-4 py-3 shadow-card">
                <span className="text-xs text-fg-muted">
                  {t("修改存储配置后请点击保存以立即应用到后续录制和转存任务。", "Save changes to apply to future recordings and transfers.")}
                </span>
                <Button type="submit" className="w-full sm:w-auto shrink-0" disabled={savingSettings}>
                  <Save className="h-4 w-4" aria-hidden="true" />
                  {savingSettings ? t("保存中…", "Saving…") : t("保存存储设置", "Save Storage Settings")}
                </Button>
              </div>
            </form>
          )}

          {activeTab === "media" && (
            <form onSubmit={saveSettings} className="space-y-5">
              <Card>
                <CardHeader>
                  <div className="flex items-center gap-2">
                    <Video className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    <CardTitle>{t("默认媒体格式与录制策略", "Media Formats & Recording")}</CardTitle>
                  </div>
                </CardHeader>
                <CardContent className="space-y-5">
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="default-video-quality">
                        {t("默认画质", "Default Quality")}
                      </label>
                      <Select
                        id="default-video-quality"
                        className="w-full"
                        value={settings.default_video_quality}
                        onChange={(e) => setSettings({ ...settings, default_video_quality: e.target.value })}
                      >
                        <option value="best">{t("最佳画质", "Best")}</option>
                        <option value="bestvideo[height<=1080]+bestaudio/best">1080p</option>
                        <option value="bestvideo[height<=720]+bestaudio/best">720p</option>
                      </Select>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="default-video-format">
                        {t("默认视频格式", "Default Video Format")}
                      </label>
                      <Select
                        id="default-video-format"
                        className="w-full"
                        value={settings.default_video_format}
                        onChange={(e) => setSettings({ ...settings, default_video_format: e.target.value })}
                      >
                        <option value="mp4">MP4</option>
                        <option value="mkv">MKV</option>
                        <option value="webm">WEBM</option>
                      </Select>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="default-audio-format">
                        {t("默认音频格式", "Default Audio Format")}
                      </label>
                      <Select
                        id="default-audio-format"
                        className="w-full"
                        value={settings.default_audio_format}
                        onChange={(e) => setSettings({ ...settings, default_audio_format: e.target.value })}
                      >
                        <option value="mp3">MP3</option>
                        <option value="m4a">M4A</option>
                        <option value="flac">FLAC</option>
                        <option value="opus">OPUS</option>
                      </Select>
                    </div>
                  </div>

                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 pt-3 border-t border-border-subtle">
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="rec-split-minutes">
                        {t("无缝分段保存（分钟）", "Seamless Split Output (min)")}
                      </label>
                      <Input
                        id="rec-split-minutes"
                        type="number"
                        min={0}
                        max={1440}
                        value={recSplitMinInput}
                        onChange={(e) => setRecSplitMinInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t(
                          "0 表示整场录完合并为一个视频；填 120 表示每 120 分钟由 FFmpeg 原生无缝切分保存一个完整成片并不断流继续录（不重连、不重复检测开播）。",
                          "0 saves one file when offline; 120 seamlessly saves a complete video every 120 min via FFmpeg without disconnecting or re-checking live status."
                        )}
                      </p>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="max-rec-minutes">
                        {t("单次总录制上限（分钟）", "Max Total Recording Length (min)")}
                      </label>
                      <Input
                        id="max-rec-minutes"
                        type="number"
                        min={0}
                        max={1440}
                        value={maxRecMinInput}
                        onChange={(e) => setMaxRecMinInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t(
                          "0 表示一直录到主播下播；填 480 表示连续录满 480 分钟后自动停止（按时长拆文件请填左侧「无缝分段保存」）。",
                          "0 records until offline; 480 stops after 480 total minutes (use Seamless Split on the left to split files without stopping)."
                        )}
                      </p>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="rec-segment-minutes">
                        {t("内部容灾切片（分钟）", "Internal TS Crash-Safe Slice (min)")}
                      </label>
                      <Input
                        id="rec-segment-minutes"
                        type="number"
                        min={1}
                        max={1440}
                        value={recSegmentMinInput}
                        onChange={(e) => setRecSegmentMinInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("底层临时 TS 切片粒度，用于防意外中断丢数据，默认 30 分钟。", "Underlying temporary TS slice interval for crash safety (default 30 min).")}
                      </p>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="rec-snapshot-count">
                        {t("录播自动高清截图（张）", "Auto Recording Snapshots")}
                      </label>
                      <Input
                        id="rec-snapshot-count"
                        type="number"
                        min={0}
                        value={recSnapshotCountInput}
                        onChange={(e) => setRecSnapshotCountInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("每次录完自动精选高清图并归类到「媒体库 → 图片」，默认 6 张（0 为关闭，不设上限）。", "Auto-captures HD snapshots into Media → Images after recording (default 6; 0 disables, no upper limit).")}
                      </p>
                    </div>
                  </div>

                  <div className="flex items-center justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/50 px-4 py-3">
                    <div>
                      <div className="text-sm font-medium text-fg-primary">{t("默认保存媒体封面", "Auto-download Media Cover")}</div>
                      <p className="text-xs text-fg-muted mt-0.5">
                        {t("录制或下载时自动保存封面图，便于媒体库网格预览。", "Saves cover thumbnails for richer gallery previews.")}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={settings.auto_download_cover}
                      onChange={(next) => setSettings({ ...settings, auto_download_cover: next })}
                      ariaLabel={t("默认保存封面", "Auto-download cover")}
                    />
                  </div>
                </CardContent>
              </Card>

              <Card>
                <CardHeader className="flex-row items-start justify-between gap-4 space-y-0">
                  <div className="space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Sparkles className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                      <CardTitle>{t("AI 视觉智能挑图（可选）", "AI Vision Snapshot Curation (Optional)")}</CardTitle>
                      {settings.ai_snapshot_configured ? (
                        <span className="inline-flex items-center gap-1 rounded-full border border-status-success-border bg-status-success-bg px-2 py-0.5 text-[11px] font-medium text-status-success">
                          <CheckCircle2 className="h-3 w-3" aria-hidden="true" />
                          {settings.ai_snapshot_enabled ? t("已启用", "Active") : t("已配置（未开启）", "Configured (Off)")}
                        </span>
                      ) : (
                        <span className="inline-flex items-center rounded-full border border-border-default bg-bg-secondary px-2 py-0.5 text-[11px] font-medium text-fg-muted">
                          {t("未配置", "Not Configured")}
                        </span>
                      )}
                    </div>
                    <p className="text-xs text-fg-muted">
                      {t(
                        "录播完成后将候选帧拼成 1 张编号网格图交给云端视觉模型挑选最清晰、正脸最好看且不重复的画面（并将第 1 名设为视频封面）。支持英伟达 NIM 等 OpenAI 兼容接口；限流、超时或拒答时自动降级回本地挑图。",
                        "Sends a numbered candidate contact sheet to an OpenAI-compatible vision model to pick the sharpest, most appealing, diverse frames (using #1 as cover). Falls back automatically on errors or rate limits."
                      )}
                    </p>
                  </div>
                  <div className="shrink-0 pt-0.5">
                    <ToggleSwitch
                      checked={Boolean(settings.ai_snapshot_enabled)}
                      onChange={(checked) => setSettings({ ...settings, ai_snapshot_enabled: checked })}
                      ariaLabel={t("开启 AI 视觉挑图", "Enable AI vision snapshot curation")}
                    />
                  </div>
                </CardHeader>
                <CardContent className="space-y-4">
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="ai-snap-api-base">
                        {t("API 地址（OpenAI 兼容）", "API Base URL (OpenAI-Compatible)")}
                      </label>
                      <Input
                        id="ai-snap-api-base"
                        type="url"
                        className="font-mono text-xs"
                        placeholder="https://integrate.api.nvidia.com/v1"
                        value={settings.ai_snapshot_api_base || ""}
                        onChange={(e) => setSettings({ ...settings, ai_snapshot_api_base: e.target.value })}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("默认英伟达开发者接口，也可填 OpenAI / Gemini 兼容 / 硅基流动等地址。", "Defaults to NVIDIA NIM; works with any OpenAI-compatible vision endpoint.")}
                      </p>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="ai-snap-api-key">
                        {t("API Key", "API Key")}
                      </label>
                      <div className="relative">
                        <Input
                          id="ai-snap-api-key"
                          type={showAISnapshotKey ? "text" : "password"}
                          autoComplete="off"
                          className="pr-9 font-mono text-xs"
                          placeholder={
                            settings.ai_snapshot_has_api_key
                              ? t("已加密保存（留空保持不变）", "Saved securely (leave blank to keep)")
                              : "nvapi-xxxxxxxxxxxxxxxxxxxxxxxx"
                          }
                          value={settings.ai_snapshot_api_key || ""}
                          onChange={(e) => setSettings({ ...settings, ai_snapshot_api_key: e.target.value })}
                        />
                        <button
                          type="button"
                          onClick={() => setShowAISnapshotKey((v) => !v)}
                          aria-label={showAISnapshotKey ? t("隐藏 API Key", "Hide API key") : t("显示 API Key", "Show API key")}
                          className="absolute right-2.5 top-1/2 -translate-y-1/2 text-fg-muted hover:text-fg-primary"
                        >
                          {showAISnapshotKey ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
                        </button>
                      </div>
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("使用 AES-256-GCM 加密保存，绝不会明文返回给浏览器。", "Encrypted with AES-256-GCM; never returned in plaintext.")}
                      </p>
                    </div>
                  </div>

                  <div>
                    <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="ai-snap-model">
                      {t("视觉模型名称", "Vision Model ID")}
                    </label>
                    <Input
                      id="ai-snap-model"
                      className="font-mono text-xs"
                      placeholder="nvidia/nemotron-3.5-super-vl-120b-a12b"
                      value={settings.ai_snapshot_model || ""}
                      onChange={(e) => setSettings({ ...settings, ai_snapshot_model: e.target.value })}
                    />
                    <div className="mt-2 flex flex-wrap items-center gap-1.5">
                      <span className="text-[11px] text-fg-muted">{t("快捷选择：", "Presets:")}</span>
                      {[
                        {
                          label: t("MiniCPM-V 4.7 35B（AMD Radeon）", "MiniCPM-V 4.7 35B (AMD)"),
                          apiBase: "https://developer.amd.com.cn/radeon/api/v1",
                          model: "MiniCPM-V-4.7-35B-A3B",
                        },
                        {
                          label: t("Nemotron 3.5 Super VL（英伟达）", "Nemotron 3.5 Super VL (NVIDIA)"),
                          apiBase: "https://integrate.api.nvidia.com/v1",
                          model: "nvidia/nemotron-3.5-super-vl-120b-a12b",
                        },
                        {
                          label: t("Qwen4 35B-A3B（英伟达快）", "Qwen4 35B-A3B (NVIDIA)"),
                          apiBase: "https://integrate.api.nvidia.com/v1",
                          model: "qwen/qwen4-35b-a3b",
                        },
                        {
                          label: t("GLM-5.3 Flash（英伟达中文强）", "GLM-5.3 Flash (NVIDIA)"),
                          apiBase: "https://integrate.api.nvidia.com/v1",
                          model: "z-ai/glm-5.3-flash",
                        },
                        {
                          label: t("Nemotron 3 Nano Omni 30B（英伟达）", "Nemotron 3 Nano Omni 30B (NVIDIA)"),
                          apiBase: "https://integrate.api.nvidia.com/v1",
                          model: "nvidia/nemotron-3-nano-omni-30b-a3b-reasoning",
                        },
                        {
                          label: t("Gemini 3.5 Flash（Google）", "Gemini 3.5 Flash (Google)"),
                          apiBase: "https://generativelanguage.googleapis.com/v1beta/openai",
                          model: "gemini-3.5-flash",
                        },
                        {
                          label: t("Gemini 3.5 Flash Lite（Google）", "Gemini 3.5 Flash Lite (Google)"),
                          apiBase: "https://generativelanguage.googleapis.com/v1beta/openai",
                          model: "gemini-3.5-flash-lite",
                        },
                      ].map((preset) => (
                        <button
                          key={preset.model}
                          type="button"
                          onClick={() =>
                            setSettings({
                              ...settings,
                              ai_snapshot_api_base: preset.apiBase,
                              ai_snapshot_model: preset.model,
                            })
                          }
                          className={cn(
                            "rounded-full border px-2.5 py-0.5 text-[11px] transition-colors",
                            settings.ai_snapshot_model === preset.model
                              ? "border-fg-primary bg-bg-secondary font-medium text-fg-primary"
                              : "border-border-default text-fg-secondary hover:bg-bg-secondary"
                          )}
                        >
                          {preset.label}
                        </button>
                      ))}
                    </div>
                  </div>

                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/30 p-3.5 space-y-3">
                    <div>
                      <div className="text-xs font-semibold text-fg-primary">
                        {t("备用视觉模型（可选，主模型超时或拒答时自动回退）", "Fallback Vision Model (Optional)")}
                      </div>
                      <p className="text-[11px] text-fg-muted mt-0.5">
                        {t("留空则不启用备用模型；填写后当主模型限流、超时或拒答时自动无缝切换。", "Automatically used if the primary vision model fails, times out, or refuses.")}
                      </p>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                      <Input
                        className="font-mono text-xs"
                        placeholder={t("备用 API Base（如 https://integrate.api.nvidia.com/v1）", "Fallback API Base URL")}
                        value={settings.ai_snapshot_fallback_api_base || ""}
                        onChange={(e) => setSettings({ ...settings, ai_snapshot_fallback_api_base: e.target.value })}
                      />
                      <Input
                        className="font-mono text-xs"
                        placeholder={t("备用模型名（如 qwen/qwen4-35b-a3b）", "Fallback Model Name")}
                        value={settings.ai_snapshot_fallback_model || ""}
                        onChange={(e) => setSettings({ ...settings, ai_snapshot_fallback_model: e.target.value })}
                      />
                      <Input
                        type="password"
                        className="font-mono text-xs"
                        placeholder={
                          settings.ai_snapshot_fallback_has_api_key
                            ? t("已保存备用 Key（留空保持不变）", "Saved (leave blank to keep)")
                            : t("备用 API Key", "Fallback API Key")
                        }
                        value={settings.ai_snapshot_fallback_api_key || ""}
                        onChange={(e) => setSettings({ ...settings, ai_snapshot_fallback_api_key: e.target.value })}
                      />
                    </div>
                  </div>

                  <div>
                    <div className="flex items-center justify-between gap-2 mb-1.5">
                      <label className="block text-xs font-medium text-fg-secondary" htmlFor="ai-snap-prompt">
                        {t("自定义挑图偏好 / 提示词（可选）", "Custom Curation Prompt (Optional)")}
                      </label>
                      <span className="text-[11px] text-fg-muted tabular-nums">
                        {(settings.ai_snapshot_prompt || "").length}/1000
                      </span>
                    </div>
                    <Textarea
                      id="ai-snap-prompt"
                      rows={3}
                      maxLength={1000}
                      className="text-xs leading-relaxed"
                      placeholder={t(
                        "默认已内置：正脸清晰、可爱甜美、俏皮活泼、性感迷人、吐舌头、飞吻/亲吻、眨眼微笑、动作精彩且不重样。可在此填写额外重点偏好…",
                        "Built-in default already favors sharp faces, cute/playful/lively/alluring expressions, tongue-out, blowing kisses, winks, smiles, and variety. Add extra preferences here…"
                      )}
                      value={settings.ai_snapshot_prompt || ""}
                      onChange={(e) => setSettings({ ...settings, ai_snapshot_prompt: e.target.value })}
                    />
                    <div className="mt-2 flex flex-wrap items-center gap-1.5">
                      <span className="text-[11px] text-fg-muted">{t("快捷偏好：", "Quick styles:")}</span>
                      {[
                        {
                          label: t("可爱俏皮 · 吐舌飞吻", "Cute & Playful · Tongue/Kiss"),
                          text: "优先挑选可爱甜美、俏皮活泼、吐舌头、飞吻亲吻、眨眼微笑、比心等生动表情和互动动作的画面。",
                        },
                        {
                          label: t("性感迷人 · 穿搭身材", "Alluring · Outfit & Pose"),
                          text: "优先挑选性感迷人、眼神撩人、姿态舒展、穿搭和身材线条构图出众的高光画面。",
                        },
                        {
                          label: t("综合高光（可爱+性感+俏皮）", "All-Round Highlights"),
                          text: "优先挑选可爱甜美、性感迷人、俏皮活泼的精彩瞬间，重点捕捉吐舌头、飞吻/亲吻、眨眼、微笑、撩发等生动表情与互动姿势，避免重复动作。",
                        },
                      ].map((chip) => (
                        <button
                          key={chip.label}
                          type="button"
                          onClick={() =>
                            setSettings({
                              ...settings,
                              ai_snapshot_prompt: chip.text,
                            })
                          }
                          className={cn(
                            "rounded-full border px-2.5 py-0.5 text-[11px] transition-colors",
                            settings.ai_snapshot_prompt === chip.text
                              ? "border-fg-primary bg-bg-secondary font-medium text-fg-primary"
                              : "border-border-default text-fg-secondary hover:bg-bg-secondary"
                          )}
                        >
                          {chip.label}
                        </button>
                      ))}
                      {(settings.ai_snapshot_prompt || "").trim().length > 0 && (
                        <button
                          type="button"
                          onClick={() => setSettings({ ...settings, ai_snapshot_prompt: "" })}
                          className="rounded-full border border-border-default px-2.5 py-0.5 text-[11px] text-fg-muted hover:bg-bg-secondary hover:text-fg-primary transition-colors"
                        >
                          {t("清空（用内置默认）", "Clear (Use Default)")}
                        </button>
                      )}
                    </div>
                    <p className="text-[11px] text-fg-muted mt-1.5">
                      {t(
                        "留空即使用内置精选提示词；填写后会作为最高优先级的审美/动作偏好发给视觉模型，保存后立即对新录播生效。",
                        "Leave blank for the built-in default; any custom text is sent as top priority preferences to the vision model on new recordings."
                      )}
                    </p>
                  </div>

                  <div className="flex flex-wrap items-center gap-2.5 pt-1">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingAISnapshot}
                      onClick={testAISnapshot}
                    >
                      <Sparkles className="h-3.5 w-3.5" aria-hidden="true" />
                      {testingAISnapshot ? t("测试连接中…", "Testing…") : t("测试视觉模型连接", "Test Vision Model")}
                    </Button>
                    <span className="text-[11px] text-fg-muted">
                      {t("会发送一张极小测试图验证 Key 与图片识别能力，测试通过后别忘了点击下方保存。", "Sends a tiny test image to verify key & vision support. Remember to Save below.")}
                    </span>
                  </div>

                  {aiSnapshotTestResult && (
                    <Alert variant={aiSnapshotTestResult.ok ? "success" : "error"}>{aiSnapshotTestResult.text}</Alert>
                  )}
                </CardContent>
              </Card>

              <Card>
                <CardHeader>
                  <div className="flex items-center gap-2">
                    <Gauge className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    <CardTitle>{t("并发处理上限", "Concurrency Limits")}</CardTitle>
                  </div>
                  <p className="text-xs text-fg-muted">
                    {t("填 0 表示不设上限，保存后立即动态生效，无需重启容器。", "0 means unlimited. Applies immediately without restarting.")}
                  </p>
                </CardHeader>
                <CardContent>
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
                    <div className="rounded-xl border border-border-subtle bg-bg-secondary/40 p-3.5">
                      <label className="block text-xs font-semibold text-fg-primary mb-2" htmlFor="parser-concurrency">
                        {t("同时解析任务", "Concurrent Parses")}
                      </label>
                      <Input
                        id="parser-concurrency"
                        type="number"
                        min={0}
                        max={100}
                        value={parserConcInput}
                        onChange={(e) => setParserConcInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1.5">{t("默认 0（不限制）", "Default 0 (unlimited)")}</p>
                    </div>
                    <div className="rounded-xl border border-border-subtle bg-bg-secondary/40 p-3.5">
                      <label className="block text-xs font-semibold text-fg-primary mb-2" htmlFor="max-recordings">
                        {t("同时录制直播间", "Concurrent Recordings")}
                      </label>
                      <Input
                        id="max-recordings"
                        type="number"
                        min={0}
                        max={50}
                        value={maxRecordingsInput}
                        onChange={(e) => setMaxRecordingsInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1.5">{t("默认 3（0 为不限）", "Default 3 (0 = unlimited)")}</p>
                    </div>
                    <div className="rounded-xl border border-border-subtle bg-bg-secondary/40 p-3.5">
                      <label className="block text-xs font-semibold text-fg-primary mb-2" htmlFor="media-worker-concurrency">
                        {t("同时转存/合并", "Concurrent Transfers")}
                      </label>
                      <Input
                        id="media-worker-concurrency"
                        type="number"
                        min={0}
                        max={32}
                        value={mediaWorkerConcInput}
                        onChange={(e) => setMediaWorkerConcInput(e.target.value)}
                      />
                      <p className="text-[11px] text-fg-muted mt-1.5">{t("默认 2（0 为不限）", "Default 2 (0 = unlimited)")}</p>
                    </div>
                  </div>
                </CardContent>
              </Card>

              <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3 rounded-xl border border-border-default bg-bg-elevated px-4 py-3 shadow-card">
                <span className="text-xs text-fg-muted">
                  {t("更改保存后立即同步到所有工作节点。", "Changes sync immediately to all active workers.")}
                </span>
                <Button type="submit" className="w-full sm:w-auto shrink-0" disabled={savingSettings}>
                  <Save className="h-4 w-4" aria-hidden="true" />
                  {savingSettings ? t("保存中…", "Saving…") : t("保存常规设置", "Save Preferences")}
                </Button>
              </div>
            </form>
          )}

          {activeTab === "notifications" && (
            <form onSubmit={saveSettings} className="space-y-5">
              <Card>
                <CardHeader className="flex-row items-start justify-between gap-4 space-y-0">
                  <div className="space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Send className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                      <CardTitle>{t("Telegram Bot 通知", "Telegram Bot Notifications")}</CardTitle>
                      {settings.telegram_configured ? (
                        <span className="inline-flex items-center gap-1 rounded-full border border-status-success-border bg-status-success-bg px-2 py-0.5 text-[11px] font-medium text-status-success">
                          <CheckCircle2 className="h-3 w-3" aria-hidden="true" />
                          {settings.telegram_enabled ? t("已启用", "Active") : t("已配置（未开启）", "Configured (Off)")}
                        </span>
                      ) : (
                        <span className="inline-flex items-center rounded-full border border-border-default bg-bg-secondary px-2 py-0.5 text-[11px] font-medium text-fg-muted">
                          {t("未配置", "Not Configured")}
                        </span>
                      )}
                    </div>
                    <p className="text-xs text-fg-muted">
                      {t(
                        "通过 @BotFather 创建机器人并获取 Token，搭配个人/群组 Chat ID 接收实时告警与每日汇总。",
                        "Create a bot via @BotFather, enter its token and target Chat ID to receive alerts and daily summaries."
                      )}
                    </p>
                  </div>
                  <div className="shrink-0 pt-0.5">
                    <ToggleSwitch
                      checked={Boolean(settings.telegram_enabled)}
                      onChange={(checked) => setSettings({ ...settings, telegram_enabled: checked })}
                      ariaLabel={t("开启 Telegram 通知", "Enable Telegram notifications")}
                    />
                  </div>
                </CardHeader>
                <CardContent className="space-y-4">
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="tg-bot-token">
                        {t("Bot Token", "Bot Token")}
                      </label>
                      <div className="relative">
                        <Input
                          id="tg-bot-token"
                          type={showTgToken ? "text" : "password"}
                          autoComplete="off"
                          className="pr-9 font-mono text-xs"
                          placeholder={
                            settings.telegram_has_bot_token
                              ? t("已加密保存（留空保持不变）", "Saved securely (leave blank to keep)")
                              : "123456789:AAHxxxxxxxxxxxxxxxxxxxxxxxx"
                          }
                          value={settings.telegram_bot_token || ""}
                          onChange={(e) => setSettings({ ...settings, telegram_bot_token: e.target.value })}
                        />
                        <button
                          type="button"
                          onClick={() => setShowTgToken((v) => !v)}
                          aria-label={showTgToken ? t("隐藏 Token", "Hide token") : t("显示 Token", "Show token")}
                          className="absolute right-2.5 top-1/2 -translate-y-1/2 text-fg-muted hover:text-fg-primary"
                        >
                          {showTgToken ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
                        </button>
                      </div>
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("使用 AES-256-GCM 加密保存，绝不会明文返回给浏览器。", "Encrypted with AES-256-GCM; never returned in plaintext.")}
                      </p>
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="tg-chat-id">
                        {t("Chat ID（个人 / 群组 / 频道）", "Chat ID (User / Group / Channel)")}
                      </label>
                      <Input
                        id="tg-chat-id"
                        className="font-mono text-xs"
                        placeholder="123456789 / -1001234567890 / @channel"
                        value={settings.telegram_chat_id || ""}
                        onChange={(e) => setSettings({ ...settings, telegram_chat_id: e.target.value })}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("可向 @userinfobot 发消息获取个人 ID；群组 ID 通常以 -100 开头。", "Message @userinfobot for your ID; supergroups start with -100.")}
                      </p>
                    </div>
                  </div>

                  <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="tg-thread-id">
                        {t("群组话题 Thread ID（可选）", "Forum Topic Thread ID (Optional)")}
                      </label>
                      <Input
                        id="tg-thread-id"
                        className="font-mono text-xs"
                        placeholder={t("留空发送到默认会话", "Leave blank for main chat")}
                        value={settings.telegram_thread_id || ""}
                        onChange={(e) => setSettings({ ...settings, telegram_thread_id: e.target.value })}
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="tg-api-base">
                        {t("自定义 Bot API 反代地址（可选）", "Custom Bot API Base URL (Optional)")}
                      </label>
                      <Input
                        id="tg-api-base"
                        type="url"
                        className="font-mono text-xs"
                        placeholder="https://api.telegram.org"
                        value={settings.telegram_api_base || ""}
                        onChange={(e) => setSettings({ ...settings, telegram_api_base: e.target.value })}
                      />
                      <p className="text-[11px] text-fg-muted mt-1">
                        {t("如需使用反代地址，请先点击下方保存后再点击测试消息。", "Save settings before testing a custom proxy URL.")}
                      </p>
                    </div>
                  </div>

                  <div className="flex items-center justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/40 px-3.5 py-2.5">
                    <div className="min-w-0">
                      <div className="text-xs font-medium text-fg-primary">{t("静音推送（无提示音）", "Silent Notifications")}</div>
                      <p className="text-[11px] text-fg-muted mt-0.5">
                        {t("开启后 Telegram 收到消息时不会响铃或震动。", "Deliver messages silently without sound or vibration.")}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.telegram_silent)}
                      onChange={(checked) => setSettings({ ...settings, telegram_silent: checked })}
                      ariaLabel={t("静音推送", "Silent notifications")}
                    />
                  </div>

                  <div className="flex items-center justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/40 px-3.5 py-2.5">
                    <div className="min-w-0">
                      <div className="text-xs font-medium text-fg-primary">{t("推送附带封面预览图", "Attach Cover Image to Notifications")}</div>
                      <p className="text-[11px] text-fg-muted mt-0.5">
                        {t("录制完成或转存完成时自动附带精选封面图（若封面不存在则自动回退纯文字）。", "Attaches the curated cover photo on recording/upload completion.")}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={settings.tg_send_cover_photo ?? true}
                      onChange={(checked) => setSettings({ ...settings, tg_send_cover_photo: checked })}
                      ariaLabel={t("附带封面图", "Attach cover photo")}
                    />
                  </div>

                  <div className="flex items-center justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/40 px-3.5 py-2.5">
                    <div className="min-w-0">
                      <div className="text-xs font-medium text-fg-primary">{t("启用 Telegram 双向交互机器人", "Enable Two-Way Telegram Bot Commands")}</div>
                      <p className="text-[11px] text-fg-muted mt-0.5">
                        {t(
                          "仅响应上方已绑定的 Chat ID：支持 /status /live /daily /rec /stop /addroom，直接发视频/图集链接即可自动解析并保存。",
                          "Responds only to your configured Chat ID: /status, /live, /daily, /rec, /stop, /addroom, or paste any media link to parse & save."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_bot_interactive_enabled)}
                      onChange={(checked) => setSettings({ ...settings, tg_bot_interactive_enabled: checked })}
                      ariaLabel={t("启用 Telegram 交互机器人", "Enable interactive Telegram bot")}
                    />
                  </div>

                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/40 px-3.5 py-3 space-y-2.5">
                    <div className="flex items-center justify-between gap-4">
                      <div className="min-w-0">
                        <div className="text-xs font-medium text-fg-primary">{t("夜间免打扰时段（静音推送）", "Quiet Hours (Silent Delivery)")}</div>
                        <p className="text-[11px] text-fg-muted mt-0.5">
                          {t("时段内常规通知自动静音（安全告警与系统宕机告警仍正常提醒）。", "Mutes non-urgent alerts during the configured window (security/system alerts still ring).")}
                        </p>
                      </div>
                      <ToggleSwitch
                        checked={Boolean(settings.notify_quiet_enabled)}
                        onChange={(checked) => setSettings({ ...settings, notify_quiet_enabled: checked })}
                        ariaLabel={t("夜间免打扰", "Quiet hours")}
                      />
                    </div>
                    {settings.notify_quiet_enabled && (
                      <div className="grid grid-cols-2 gap-3 pt-1">
                        <div>
                          <label className="block text-[11px] text-fg-muted mb-1" htmlFor="quiet-start">{t("开始时间", "Start")}</label>
                          <Input
                            id="quiet-start"
                            type="time"
                            value={settings.notify_quiet_start || "23:00"}
                            onChange={(e) => setSettings({ ...settings, notify_quiet_start: e.target.value })}
                          />
                        </div>
                        <div>
                          <label className="block text-[11px] text-fg-muted mb-1" htmlFor="quiet-end">{t("结束时间", "End")}</label>
                          <Input
                            id="quiet-end"
                            type="time"
                            value={settings.notify_quiet_end || "08:00"}
                            onChange={(e) => setSettings({ ...settings, notify_quiet_end: e.target.value })}
                          />
                        </div>
                      </div>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-2.5 pt-1">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingTelegram}
                      onClick={testTelegram}
                    >
                      <Send className="h-3.5 w-3.5" aria-hidden="true" />
                      {testingTelegram ? t("发送中…", "Sending…") : t("发送测试消息", "Send Test Message")}
                    </Button>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={sendingSummary || !settings.telegram_configured}
                      onClick={sendDailySummaryNow}
                    >
                      <Sparkles className="h-3.5 w-3.5" aria-hidden="true" />
                      {sendingSummary ? t("汇总发送中…", "Sending…") : t("立即发送今日汇总", "Send Daily Summary Now")}
                    </Button>
                  </div>

                  {tgActionResult && (
                    <Alert variant={tgActionResult.ok ? "success" : "error"}>{tgActionResult.text}</Alert>
                  )}
                </CardContent>
              </Card>

              <Card>
                <CardHeader>
                  <div className="flex items-center gap-2">
                    <Bell className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    <CardTitle>{t("通知事件开关", "Notification Event Toggles")}</CardTitle>
                  </div>
                  <p className="text-xs text-fg-muted">
                    {t(
                      "所有通知均可独立开关。多房间挂机推荐保持默认精简配置（仅开启失败告警、转存完成、Cookie 失效、系统异常与每日汇总）。",
                      "Toggle each notification type independently. Recommended defaults avoid spam when monitoring many rooms."
                    )}
                  </p>
                </CardHeader>
                <CardContent className="space-y-2.5">
                  {/* 1. Task Failed */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/35 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("任务失败告警", "Task Failure Alerts")}</span>
                        <span className="rounded-full bg-status-danger-bg px-2 py-0.5 text-[10px] font-medium text-status-danger">
                          {t("强烈推荐", "Recommended")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "录制报错中断、转码/合并失败或转存/上传失败时立刻推送，包含主播名、平台、失败阶段与简要原因。",
                          "Instant alert on recording interruption, merge/transcode failure, or upload failure with streamer, stage, and reason."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_task_failed)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_task_failed: checked })}
                      ariaLabel={t("任务失败告警", "Task failure alerts")}
                    />
                  </div>

                  {/* 2. Upload Completed */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/35 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("转存 / 上传完成", "Transfer / Upload Completed")}</span>
                        <span className="rounded-full bg-status-success-bg px-2 py-0.5 text-[10px] font-medium text-status-success">
                          {t("推荐开启", "Recommended")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "整个流程（录制 → 合并 → 上传）或手动上传彻底跑完后推送一条，附带主播名、时长、文件大小与网盘路径。",
                          "One clean message after record → merge → upload (or manual upload) finishes, with streamer, duration, and file size."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_upload_completed)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_upload_completed: checked })}
                      ariaLabel={t("转存上传完成", "Upload completed notifications")}
                    />
                  </div>

                  {/* 3. Cookie Expired */}
                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/35 p-3.5 space-y-3">
                    <div className="flex items-start justify-between gap-4">
                      <div className="min-w-0 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium text-fg-primary">{t("Cookie / 平台凭证失效告警", "Cookie Expiration Alerts")}</span>
                          <span className="rounded-full bg-status-warning-bg px-2 py-0.5 text-[10px] font-medium text-status-warning">
                            {t("推荐开启", "Recommended")}
                          </span>
                        </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "仅针对需要 Cookie 的平台（如抖音、B站、快手、Instagram、X）巡检或运行时发现失效立刻推送，无需 Cookie 的平台不会误报。",
                          "Only monitors Cookie-required platforms (Douyin, Bilibili, Kuaishou, Instagram, X); public no-cookie platforms are excluded."
                        )}
                      </p>
                      </div>
                      <ToggleSwitch
                        checked={Boolean(settings.tg_notify_cookie_expired)}
                        onChange={(checked) => setSettings({ ...settings, tg_notify_cookie_expired: checked })}
                        ariaLabel={t("Cookie失效告警", "Cookie expiration alerts")}
                      />
                    </div>
                    {settings.tg_notify_cookie_expired && (
                      <div className="flex flex-wrap items-center gap-3 border-t border-border-subtle pt-2.5 text-xs">
                        <label className="text-fg-secondary" htmlFor="tg-cookie-interval">
                          {t("后台自动巡检间隔（小时，0 为仅手动/运行时告警）：", "Auto check interval (hours, 0 = manual/runtime only):")}
                        </label>
                        <Input
                          id="tg-cookie-interval"
                          type="number"
                          min={0}
                          max={168}
                          className="w-24 h-8 text-xs"
                          value={cookieHoursInput}
                          onChange={(e) => setCookieHoursInput(e.target.value)}
                        />
                      </div>
                    )}
                  </div>

                  {/* 4. Recorder / Node & Disk Alert */}
                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/35 p-3.5 space-y-3">
                    <div className="flex items-start justify-between gap-4">
                      <div className="min-w-0 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium text-fg-primary">{t("录制器 / 节点异常 & 磁盘空间不足", "Node Health & Low Disk Alerts")}</span>
                          <span className="rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-secondary">
                            {t("进阶运维", "Ops")}
                          </span>
                        </div>
                        <p className="text-xs text-fg-muted">
                          {t(
                            "录制进程 / 解析器 / 媒体处理节点心跳超时失联或恢复时提醒，以及存储磁盘空间低于阈值时告警。",
                            "Alerts when recorder/parser/media-worker heartbeat drops (or recovers), or when local storage runs low."
                          )}
                        </p>
                      </div>
                      <ToggleSwitch
                        checked={Boolean(settings.tg_notify_system_alert)}
                        onChange={(checked) => setSettings({ ...settings, tg_notify_system_alert: checked })}
                        ariaLabel={t("节点异常与磁盘告警", "System and disk alerts")}
                      />
                    </div>
                    {settings.tg_notify_system_alert && (
                      <div className="flex flex-wrap items-center gap-4 border-t border-border-subtle pt-2.5 text-xs">
                        <div className="flex items-center gap-2">
                          <label className="text-fg-secondary" htmlFor="tg-disk-gb">
                            {t("剩余空间低于 (GB)：", "Free space below (GB):")}
                          </label>
                          <Input
                            id="tg-disk-gb"
                            type="number"
                            min={0}
                            max={10000}
                            className="w-24 h-8 text-xs"
                            value={diskGbInput}
                            onChange={(e) => setDiskGbInput(e.target.value)}
                          />
                        </div>
                        <div className="flex items-center gap-2">
                          <label className="text-fg-secondary" htmlFor="tg-disk-pct">
                            {t("或使用率达到 (%)：", "Or usage ≥ (%):")}
                          </label>
                          <Input
                            id="tg-disk-pct"
                            type="number"
                            min={0}
                            max={99}
                            className="w-20 h-8 text-xs"
                            value={diskPctInput}
                            onChange={(e) => setDiskPctInput(e.target.value)}
                          />
                        </div>
                      </div>
                    )}
                  </div>

                  {/* 5. Daily Summary */}
                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/35 p-3.5 space-y-3">
                    <div className="flex items-start justify-between gap-4">
                      <div className="min-w-0 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium text-fg-primary">{t("每日汇总", "Daily Summary")}</span>
                          <span className="rounded-full bg-status-success-bg px-2 py-0.5 text-[10px] font-medium text-status-success">
                            {t("推荐开启", "Recommended")}
                          </span>
                        </div>
                        <p className="text-xs text-fg-muted">
                          {t(
                            "每天固定时间发一条小结（如：今日完成 5 场、失败 1 场、共 12.4 GB、云端转存数、磁盘剩余与异常平台）。",
                            "Daily digest at your chosen time with completed/failed recordings, total size, uploads, disk space, and cookie alerts."
                          )}
                        </p>
                      </div>
                      <ToggleSwitch
                        checked={Boolean(settings.tg_notify_daily_summary)}
                        onChange={(checked) => setSettings({ ...settings, tg_notify_daily_summary: checked })}
                        ariaLabel={t("每日汇总", "Daily summary")}
                      />
                    </div>
                    {settings.tg_notify_daily_summary && (
                      <div className="flex flex-wrap items-center gap-3 border-t border-border-subtle pt-2.5 text-xs">
                        <label className="text-fg-secondary" htmlFor="tg-daily-time">
                          {t("每日推送时间（北京时间）：", "Daily send time (UTC+8):")}
                        </label>
                        <Input
                          id="tg-daily-time"
                          type="time"
                          className="w-32 h-8 text-xs font-mono"
                          value={settings.tg_daily_summary_time || "22:00"}
                          onChange={(e) => setSettings({ ...settings, tg_daily_summary_time: e.target.value })}
                        />
                      </div>
                    )}
                  </div>

                  {/* 5.5 Security & Login Alert */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/35 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("安全与登录提醒", "Security & Login Alerts")}</span>
                        <span className="rounded-full bg-status-success-bg px-2 py-0.5 text-[10px] font-medium text-status-success">
                          {t("推荐开启", "Recommended")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "后台账号登录、修改密码或创建 API 密钥时立刻推送（含来源 IP 与设备信息），及时发现异常访问。",
                          "Instant alert on admin login, password change, or API key creation with source IP and user agent."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_security_alert)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_security_alert: checked })}
                      ariaLabel={t("安全与登录提醒", "Security and login alerts")}
                    />
                  </div>

                  {/* 6. Recording Started */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/20 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("开始录制", "Recording Started")}</span>
                        <span className="rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-muted">
                          {t("多房间建议关", "Optional")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "只盯几个重点主播时开启很直观；同时监控很多房间时建议关闭，避免频繁刷屏。",
                          "Great when following a few favorite streamers; keep off for large room lists to avoid noise."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_recording_started)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_recording_started: checked })}
                      ariaLabel={t("开始录制通知", "Recording started notifications")}
                    />
                  </div>

                  {/* 7. Recording Completed Only */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/20 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("仅录制完成（本地落盘）", "Recording Completed (Local)")}</span>
                        <span className="rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-muted">
                          {t("纯本地建议开", "Optional")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "录制并合并完成后推送一条。若已启用网盘/对象存储自动转存，关闭此项只留「转存完成」最清爽。",
                          "Notifies as soon as local recording & merge complete. Leave off if you prefer a single 'Upload Completed' message."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_recording_completed)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_recording_completed: checked })}
                      ariaLabel={t("仅录制完成通知", "Recording completed notifications")}
                    />
                  </div>

                  {/* 8. Live Online */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/20 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("主播开播提醒", "Streamer Gone Live")}</span>
                        <span className="rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-muted">
                          {t("可选", "Optional")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "监控到直播间从离线变为开播时立刻推送，即使该房间未开启自动录制也能第一时间知道开播。",
                          "Notifies when a monitored room transitions from offline to live, even if auto-record is off."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_live_online)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_live_online: checked })}
                      ariaLabel={t("主播开播提醒", "Live online notifications")}
                    />
                  </div>

                  {/* 9. Parse Saved */}
                  <div className="flex items-start justify-between gap-4 rounded-xl border border-border-subtle bg-bg-secondary/20 p-3.5">
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-fg-primary">{t("解析保存完成", "Parsed Media Saved")}</span>
                        <span className="rounded-full bg-bg-subtle px-2 py-0.5 text-[10px] font-medium text-fg-muted">
                          {t("可选", "Optional")}
                        </span>
                      </div>
                      <p className="text-xs text-fg-muted">
                        {t(
                          "视频/图文解析并保存完成后推送，适合配合 iOS 快捷指令或外部 API 自动化使用。",
                          "Notifies when parsed videos or image galleries finish saving (great for Shortcuts / API workflows)."
                        )}
                      </p>
                    </div>
                    <ToggleSwitch
                      checked={Boolean(settings.tg_notify_parse_saved)}
                      onChange={(checked) => setSettings({ ...settings, tg_notify_parse_saved: checked })}
                      ariaLabel={t("解析保存完成通知", "Parsed media saved notifications")}
                    />
                  </div>
                </CardContent>
              </Card>

              <Card>
                <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
                  <div className="flex items-center gap-2">
                    <Smartphone className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    <CardTitle>{t("Bark 推送（iOS / macOS 苹果原生通知）", "Bark Push (iOS / macOS)")}</CardTitle>
                  </div>
                  <ToggleSwitch
                    checked={Boolean(settings.bark_enabled)}
                    onChange={(checked) => setSettings({ ...settings, bark_enabled: checked })}
                    ariaLabel={t("启用 Bark 推送", "Enable Bark push")}
                  />
                </CardHeader>
                <CardContent className="space-y-3">
                  <p className="text-xs text-fg-muted">
                    {t("国内直连免翻墙，复用上方同一套事件开关与免打扰时段。", "Direct Apple APNs push via Bark; shares the event toggles and quiet hours above.")}
                  </p>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="bark-server">
                        {t("Bark 服务地址", "Bark Server URL")}
                      </label>
                      <Input
                        id="bark-server"
                        className="font-mono text-xs"
                        placeholder="https://api.day.app"
                        value={settings.bark_server_url || ""}
                        onChange={(e) => setSettings({ ...settings, bark_server_url: e.target.value })}
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="bark-key">
                        {t("Bark Device Key", "Bark Device Key")}
                      </label>
                      <Input
                        id="bark-key"
                        type="password"
                        className="font-mono text-xs"
                        placeholder={
                          settings.bark_has_device_key
                            ? t("已保存（留空保持不变）", "Saved (leave blank to keep)")
                            : t("在 Bark App 首页复制 Device Key", "Paste your Bark Device Key")
                        }
                        value={settings.bark_device_key || ""}
                        onChange={(e) => setSettings({ ...settings, bark_device_key: e.target.value })}
                      />
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Button type="button" variant="outline" size="sm" disabled={testingBark} onClick={testBark}>
                      <Send className="h-3.5 w-3.5" aria-hidden="true" />
                      {testingBark ? t("推送中…", "Sending…") : t("发送 Bark 测试", "Send Bark Test")}
                    </Button>
                  </div>
                  {barkTestResult && <Alert variant={barkTestResult.ok ? "success" : "error"}>{barkTestResult.text}</Alert>}
                </CardContent>
              </Card>

              <Card>
                <CardHeader>
                  <div className="flex items-center gap-2">
                    <Plug className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    <CardTitle>{t("Webhook / 群机器人回调", "Webhook & Chat Bot Integration")}</CardTitle>
                  </div>
                </CardHeader>
                <CardContent className="space-y-3">
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                    <div className="sm:col-span-2">
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="webhook-url">
                        {t("Webhook 回调地址（可选）", "Webhook URL (Optional)")}
                      </label>
                      <Input
                        id="webhook-url"
                        type="url"
                        placeholder="https://example.com/webhook"
                        value={settings.webhook_url || ""}
                        onChange={(e) => setSettings({ ...settings, webhook_url: e.target.value })}
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="webhook-format">
                        {t("消息格式模板", "Payload Format")}
                      </label>
                      <Select
                        id="webhook-format"
                        value={settings.webhook_format || "generic"}
                        onChange={(e) => setSettings({ ...settings, webhook_format: e.target.value })}
                      >
                        <option value="generic">{t("通用 JSON（带 HMAC 签名）", "Generic JSON (HMAC)")}</option>
                        <option value="feishu">{t("飞书群机器人", "Feishu / Lark Bot")}</option>
                        <option value="wecom">{t("企业微信机器人", "WeCom Bot")}</option>
                        <option value="dingtalk">{t("钉钉群机器人", "DingTalk Bot")}</option>
                        <option value="discord">{t("Discord Webhook", "Discord Webhook")}</option>
                        <option value="ntfy">{t("ntfy 推送", "ntfy")}</option>
                      </Select>
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Button type="button" variant="outline" size="sm" disabled={testingWebhook || !(settings.webhook_url || "").trim()} onClick={testWebhook}>
                      <Send className="h-3.5 w-3.5" aria-hidden="true" />
                      {testingWebhook ? t("发送中…", "Sending…") : t("发送 Webhook 测试", "Test Webhook")}
                    </Button>
                    <span className="text-[11px] text-fg-muted">
                      {t("选择飞书/企微/钉钉/Discord/ntfy 后将自动以可读中文排版推送全部已开启事件。", "Chat formats deliver readable alerts for all enabled notification events.")}
                    </span>
                  </div>
                  {webhookTestResult && <Alert variant={webhookTestResult.ok ? "success" : "error"}>{webhookTestResult.text}</Alert>}
                </CardContent>
              </Card>

              <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3 rounded-xl border border-border-default bg-bg-elevated px-4 py-3 shadow-card">
                <span className="text-xs text-fg-muted">
                  {t("保存后即时生效，无需重启服务。", "Takes effect immediately without restarting services.")}
                </span>
                <Button type="submit" className="w-full sm:w-auto shrink-0" disabled={savingSettings}>
                  <Save className="h-4 w-4" aria-hidden="true" />
                  {savingSettings ? t("保存中…", "Saving…") : t("保存通知设置", "Save Notification Settings")}
                </Button>
              </div>
            </form>
          )}

          {activeTab === "appearance" && (
            <div className="space-y-5">
              <Card>
                <CardHeader>
                  <CardTitle>{t("主题外观", "Theme Appearance")}</CardTitle>
                  <p className="text-xs text-fg-muted">
                    {t(
                      "选择浅色、深色，或设为自动以随操作系统深浅色实时切换。",
                      "Choose Light, Dark, or Auto to follow your operating system appearance automatically."
                    )}
                  </p>
                </CardHeader>
                <CardContent className="space-y-4">
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                    {(
                      [
                        {
                          id: "light",
                          title: t("浅色模式", "Light"),
                          desc: t("纯白简约界面，日间清晰通透", "Clean white minimalist surface"),
                          icon: Sun,
                          previewBg: "bg-white border-zinc-200",
                          previewBar: "bg-zinc-100 border-zinc-200",
                          previewLines: "bg-zinc-300",
                        },
                        {
                          id: "dark",
                          title: t("深色模式", "Dark"),
                          desc: t("低对比度深灰界面，夜间护眼", "Low-glare charcoal dark surface"),
                          icon: Moon,
                          previewBg: "bg-[#111114] border-zinc-800",
                          previewBar: "bg-[#19191e] border-zinc-800",
                          previewLines: "bg-zinc-700",
                        },
                        {
                          id: "system",
                          title: t("跟随系统", "Auto (System)"),
                          desc: t(
                            `当前系统为${resolvedTheme === "dark" ? "深色" : "浅色"}模式`,
                            `Currently ${resolvedTheme} on this device`
                          ),
                          icon: Monitor,
                          previewBg: "bg-gradient-to-r from-white from-50% to-[#111114] to-50% border-zinc-300 dark:border-zinc-700",
                          previewBar: "bg-zinc-200/70 dark:bg-zinc-800/70 border-zinc-300 dark:border-zinc-700",
                          previewLines: "bg-zinc-400/70",
                        },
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
                            "flex flex-col rounded-xl border p-3 text-left transition-colors",
                            selected
                              ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                              : "border-border-default bg-bg-elevated hover:border-fg-muted/50"
                          )}
                        >
                          <div className={cn("h-16 w-full rounded-lg border overflow-hidden flex mb-3", opt.previewBg)}>
                            <div className={cn("w-7 h-full border-r p-1.5 space-y-1", opt.previewBar)}>
                              <div className={cn("h-1.5 w-full rounded-full", opt.previewLines)} />
                              <div className={cn("h-1 w-3/4 rounded-full opacity-60", opt.previewLines)} />
                              <div className={cn("h-1 w-3/4 rounded-full opacity-60", opt.previewLines)} />
                            </div>
                            <div className="flex-1 p-2 space-y-1.5">
                              <div className={cn("h-1.5 w-1/2 rounded-full", opt.previewLines)} />
                              <div className={cn("h-1 w-full rounded-full opacity-50", opt.previewLines)} />
                              <div className={cn("h-1 w-2/3 rounded-full opacity-50", opt.previewLines)} />
                            </div>
                          </div>
                          <div className="flex items-center justify-between gap-2">
                            <span className="inline-flex items-center gap-1.5 text-sm font-medium text-fg-primary">
                              <Icon className="h-3.5 w-3.5 text-fg-muted" aria-hidden="true" />
                              {opt.title}
                            </span>
                            {selected && <Check className="h-4 w-4 text-fg-primary shrink-0" aria-hidden="true" />}
                          </div>
                          <p className="text-[11px] text-fg-muted mt-1">{opt.desc}</p>
                        </button>
                      );
                    })}
                  </div>
                </CardContent>
              </Card>

              <Card>
                <CardHeader>
                  <CardTitle>{t("界面语言", "Display Language")}</CardTitle>
                  <p className="text-xs text-fg-muted">
                    {t("切换控制台的显示语言，立即生效并保存在当前浏览器。", "Switch interface language immediately in this browser.")}
                  </p>
                </CardHeader>
                <CardContent>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 max-w-md">
                    {(
                      [
                        { id: "zh", label: "简体中文", sub: "Chinese (Simplified)" },
                        { id: "en", label: "English", sub: "English (US)" },
                      ] as const
                    ).map((opt) => {
                      const selected = locale === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          onClick={() => setLocale(opt.id)}
                          aria-pressed={selected}
                          className={cn(
                            "flex items-center justify-between rounded-xl border px-3.5 py-3 text-left transition-colors",
                            selected
                              ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                              : "border-border-default bg-bg-elevated hover:border-fg-muted/50"
                          )}
                        >
                          <div>
                            <div className="text-sm font-medium text-fg-primary flex items-center gap-1.5">
                              <Languages className="h-3.5 w-3.5 text-fg-muted" aria-hidden="true" />
                              {opt.label}
                            </div>
                            <div className="text-[11px] text-fg-muted mt-0.5">{opt.sub}</div>
                          </div>
                          {selected && <Check className="h-4 w-4 text-fg-primary shrink-0" aria-hidden="true" />}
                        </button>
                      );
                    })}
                  </div>
                </CardContent>
              </Card>
            </div>
          )}

          {activeTab === "api_keys" && (
            <div className="space-y-5">
            <Card>
              <CardHeader>
                <CardTitle>{t("API 密钥管理", "API Key Management")}</CardTitle>
                <p className="text-xs text-fg-muted">
                  {t("用于 Apple 快捷指令、浏览器脚本或第三方服务调用 Aclex API。", "Used by Apple Shortcuts, scripts, and external integrations.")}
                </p>
              </CardHeader>
              <CardContent className="space-y-5">
                <form onSubmit={createKey} className="space-y-2.5">
                  <div className="flex flex-col sm:flex-row gap-2.5">
                    <Input
                      aria-label={t("新 API Key 名称", "New API key label")}
                      placeholder={t("给密钥起个名字（如：iPhone 快捷指令）", "Name this key (e.g. iPhone Shortcuts)")}
                      value={newKeyName}
                      onChange={(e) => setNewKeyName(e.target.value)}
                    />
                    <Button type="submit" className="w-full sm:w-auto shrink-0" disabled={creatingKey || !newKeyName.trim()}>
                      <KeyRound className="h-4 w-4" aria-hidden="true" />
                      {creatingKey ? t("创建中…", "Creating…") : t("创建密钥", "Create Key")}
                    </Button>
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
                    <label className="space-y-1">
                      <span className="text-xs text-fg-muted">{t("密钥类型", "Key type")}</span>
                      <Select
                        className="w-full"
                        value={newKeyType}
                        onChange={(e) => setNewKeyType(e.target.value as "parse" | "read_write" | "read")}
                      >
                        <option value="parse">{t("仅解析（快捷指令，推荐）", "Parse only (Shortcuts, recommended)")}</option>
                        <option value="read_write">{t("读写（tgbox 等程序）", "Read + write (tgbox etc.)")}</option>
                        <option value="read">{t("只读", "Read only")}</option>
                      </Select>
                    </label>
                    <label className="space-y-1">
                      <span className="text-xs text-fg-muted">{t("解析后保存到", "Save parsed media to")}</span>
                      <Select
                        className="w-full"
                        value={newKeySaveTo}
                        onChange={(e) => setNewKeySaveTo(e.target.value)}
                      >
                        <option value="">{t("跟随下方自动保存位置", "Follow auto-save setting below")}</option>
                        <option value="none">{t("仅传回手机（不存服务器）", "Phone only (no server save)")}</option>
                        <option value="local">{t("服务器本地媒体库", "Server local library")}</option>
                        <option value="openlist">{t("OpenList 网盘", "OpenList drive")}</option>
                        <option value="r2">Cloudflare R2</option>
                        <option value="s3">{t("S3 对象存储", "S3 object storage")}</option>
                        <option value="default">{t("跟随系统默认存储", "Follow system default storage")}</option>
                      </Select>
                    </label>
                    <label className="space-y-1">
                      <span className="text-xs text-fg-muted">{t("每分钟最多请求", "Max requests per minute")}</span>
                      <Select
                        className="w-full"
                        value={newKeyRateLimit}
                        onChange={(e) => setNewKeyRateLimit(Number(e.target.value))}
                      >
                        <option value={0}>{t("不限（多人共用选这个）", "Unlimited (for shared keys)")}</option>
                        <option value={60}>60/min</option>
                        <option value={120}>120/min</option>
                        <option value={300}>300/min</option>
                        <option value={600}>600/min</option>
                      </Select>
                    </label>
                  </div>
                  {["openlist", "r2", "s3", "default"].includes(newKeySaveTo) && (
                    <Input
                      aria-label={t("保存目录", "Save directory")}
                      placeholder={
                        newKeySaveTo === "openlist"
                          ? t("保存目录（如 /115/视频，留空用默认目录）", "Directory (e.g. /115/videos, empty = default)")
                          : t("保存目录/前缀（留空用默认）", "Directory/prefix (empty = default)")
                      }
                      value={newKeySaveDir}
                      onChange={(e) => setNewKeySaveDir(e.target.value)}
                    />
                  )}
                  <p className="text-xs text-fg-muted leading-relaxed">
                    {t(
                      "仅解析密钥只能解析和下载这次结果，看不到媒体库、删不了东西，适合填进苹果快捷指令。保存位置在创建时绑定，之后改不了，要换位置就吊销重建。",
                      "A parse-only key can only parse and download that result — no library access, no deletes — ideal for Apple Shortcuts. The save destination is bound at creation; revoke and recreate to change it."
                    )}
                  </p>
                </form>

                {createdKey && (
                  <div className="rounded-xl border border-status-success-border bg-status-success-bg/80 p-4 space-y-2.5">
                    <div className="text-xs font-semibold text-status-success">
                      {t("新密钥已生成（仅完整显示这一次，请立即复制保存）：", "New key created (shown once — copy and save it now):")}
                    </div>
                    <div className="flex flex-col sm:flex-row sm:items-center gap-2">
                      <code className="flex-1 rounded-lg bg-bg-elevated/90 border border-border-default px-3 py-2 text-xs font-mono text-fg-primary break-all select-all">
                        {createdKey}
                      </code>
                      <Button type="button" variant="outline" size="sm" onClick={copyKey} className="shrink-0">
                        {copied ? <Check className="h-3.5 w-3.5 text-emerald-500" aria-hidden="true" /> : <Copy className="h-3.5 w-3.5" aria-hidden="true" />}
                        {copied ? t("已复制", "Copied") : t("复制密钥", "Copy")}
                      </Button>
                    </div>
                  </div>
                )}

                <div className="divide-y divide-border-subtle rounded-xl border border-border-subtle overflow-hidden">
                  {keys.length === 0 ? (
                    <EmptyState
                      title={t("暂未创建 API Key", "No API keys created yet")}
                      description={t("在上方输入名称即可创建一个新的访问密钥。", "Enter a name above to generate your first API key.")}
                      className="py-8"
                    />
                  ) : (
                    keys.map((k) => (
                      <div
                        key={k.id}
                        className="flex items-center justify-between gap-3 px-4 py-3.5 bg-bg-elevated hover:bg-bg-subtle/40 transition-colors"
                      >
                        <div className="min-w-0">
                          <div className="flex items-center gap-2">
                            <span className="font-medium text-sm text-fg-primary truncate">{k.name}</span>
                            <span className="rounded-md border border-border-subtle bg-bg-secondary px-1.5 py-0.5 text-[11px] font-mono text-fg-secondary">
                              {k.key_prefix}…
                            </span>
                          </div>
                          <div className="text-xs text-fg-muted mt-1">
                            {t("创建于 ", "Created ")}
                            {formatDateTime(k.created_at)}
                            {k.rate_limit_per_min > 0 ? ` · ${k.rate_limit_per_min}/min` : ` · ${t("不限次", "unlimited")}`}
                            {" · "}
                            {(k.scopes || []).includes("parse") &&
                            !(k.scopes || []).includes("read") &&
                            !(k.scopes || []).includes("write")
                              ? t("仅解析", "Parse only")
                              : (k.scopes || []).includes("write")
                                ? t("读写", "Read + write")
                                : t("只读", "Read only")}
                            {" · "}
                            {t("保存到：", "Saves to: ")}
                            {!k.save_to
                              ? t("跟随自动保存位置", "auto-save setting")
                              : k.save_to === "none"
                                ? t("仅手机", "phone only")
                                : k.save_to === "local"
                                  ? t("服务器本地", "server local")
                                  : k.save_to === "openlist"
                                    ? "OpenList"
                                    : k.save_to === "r2"
                                      ? "R2"
                                      : k.save_to === "s3"
                                        ? "S3"
                                        : t("系统默认存储", "system default")}
                            {k.save_dir ? ` ${k.save_dir}` : ""}
                          </div>
                        </div>
                        <Button
                          variant="danger"
                          size="sm"
                          onClick={() => setDeleteTarget(k)}
                          aria-label={t(`吊销 API Key ${k.name}`, `Revoke API key ${k.name}`)}
                          title={t("吊销密钥", "Revoke key")}
                        >
                          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                          <span className="hidden sm:inline">{t("吊销", "Revoke")}</span>
                        </Button>
                      </div>
                    ))
                  )}
                </div>
              </CardContent>
            </Card>

            <form onSubmit={saveSettings} className="space-y-5">
              <Card>
                <CardHeader>
                  <CardTitle className="flex items-center gap-2">
                    <Smartphone className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    {t("快捷指令自动保存位置", "Shortcuts Auto-Save Destination")}
                  </CardTitle>
                  <p className="text-xs text-fg-muted leading-relaxed">
                    {t(
                      "在这里选好保存位置并点「保存」后，你手机上原有的苹果快捷指令无需做任何修改。每次解析完，手机照常直接下载到相册，同时服务器后台会自动备份到这里选的地方（文件名自动命名为 平台_用户名_年月日_时分）。",
                      "Pick a destination and click Save. Existing Apple Shortcuts require zero edits: your phone still saves to Photos while the server automatically archives a copy here."
                    )}
                  </p>
                </CardHeader>
                <CardContent className="space-y-4">
                  <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
                    {(
                      [
                        {
                          id: "none",
                          title: t("仅传回手机（不存服务器）", "Phone Only (No Server Save)"),
                          desc: t("零落盘模式，只在手机端保存，不占服务器空间", "Zero-disk mode, save only on your phone"),
                          configured: true,
                        },
                        {
                          id: "local",
                          title: t("服务器本地媒体库", "Server Local Library"),
                          desc: t("自动下载到本机媒体库，可在网页随时回放", "Save to server Media Library"),
                          configured: true,
                        },
                        {
                          id: "openlist",
                          title: t("OpenList 网盘", "OpenList Drive"),
                          desc: t("自动上传到已绑定的 115 / 夸克等网盘目录", "Upload to mounted OpenList drive"),
                          configured: Boolean(settings.openlist_configured),
                        },
                        {
                          id: "r2",
                          title: "Cloudflare R2",
                          desc: t("自动上传到 Cloudflare R2 对象存储", "Upload to Cloudflare R2 bucket"),
                          configured: Boolean(settings.r2_configured),
                        },
                        {
                          id: "s3",
                          title: t("S3 对象存储", "S3 Object Storage"),
                          desc: t("自动上传到 AWS S3 / OSS / COS / MinIO", "Upload to S3-compatible bucket"),
                          configured: Boolean(settings.s3_configured),
                        },
                        {
                          id: "default",
                          title: t("跟随系统默认存储", "Follow System Default"),
                          desc: t("自动跟随「存储与网盘」中设置的默认保存位置", "Uses your Default Storage setting"),
                          configured: true,
                        },
                      ] as const
                    ).map((opt) => {
                      const active = (settings.shortcut_save_to || "none") === opt.id;
                      const needsConfig = !opt.configured;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          onClick={() => setSettings({ ...settings, shortcut_save_to: opt.id })}
                          className={cn(
                            "flex flex-col items-start rounded-xl border p-3 text-left transition-colors duration-150",
                            active
                              ? "border-fg-primary bg-bg-secondary ring-1 ring-fg-primary/15"
                              : "border-border-default bg-bg-elevated hover:border-fg-muted/50 hover:bg-bg-secondary/50"
                          )}
                        >
                          <div className="flex w-full items-center justify-between gap-2">
                            <span className="text-xs sm:text-sm font-semibold text-fg-primary">{opt.title}</span>
                            {needsConfig ? (
                              <span className="shrink-0 rounded-full border border-border-default bg-bg-secondary px-1.5 py-0.5 text-[10px] text-fg-muted">
                                {t("未配置", "Not set")}
                              </span>
                            ) : active ? (
                              <Check className="h-3.5 w-3.5 shrink-0 text-fg-primary" aria-hidden="true" />
                            ) : null}
                          </div>
                          <p className="mt-1 text-[11px] text-fg-muted leading-relaxed">{opt.desc}</p>
                        </button>
                      );
                    })}
                  </div>

                  {["openlist", "r2", "s3", "default"].includes(settings.shortcut_save_to || "none") && (
                    <div className="flex items-center justify-between gap-3 rounded-xl border border-border-subtle bg-bg-secondary/50 px-3.5 py-3">
                      <div className="min-w-0">
                        <div className="text-xs sm:text-sm font-medium text-fg-primary">
                          {t("上传网盘/对象存储后删除服务器本地文件", "Delete local copy after cloud upload")}
                        </div>
                        <p className="text-[11px] text-fg-muted mt-0.5">
                          {t("开启后上传校验成功会自动释放服务器硬盘空间（R2 / S3 仍可直接在线播放）。", "Frees server disk space once verified in cloud storage.")}
                        </p>
                      </div>
                      <ToggleSwitch
                        checked={Boolean(settings.shortcut_delete_local)}
                        onChange={(v) => setSettings({ ...settings, shortcut_delete_local: v })}
                        ariaLabel={t("上传成功后删除服务器本地文件", "Delete local copy after cloud upload")}
                      />
                    </div>
                  )}

                  <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2 pt-1">
                    <span className="text-xs text-fg-muted">
                      {t("保存后立即对所有快捷指令生效，无需重新创建密钥。", "Applies immediately to all API keys without editing your Shortcut.")}
                    </span>
                    <Button type="submit" size="sm" className="w-full sm:w-auto shrink-0" disabled={savingSettings}>
                      <Save className="h-3.5 w-3.5" aria-hidden="true" />
                      {savingSettings ? t("保存中…", "Saving…") : t("保存快捷指令设置", "Save Shortcuts Setting")}
                    </Button>
                  </div>
                </CardContent>
              </Card>
            </form>

            <Card>
              <CardHeader className="flex-row items-start justify-between gap-3 space-y-0">
                <div>
                  <CardTitle className="flex items-center gap-2">
                    <BookOpen className="h-4 w-4 text-fg-muted" aria-hidden="true" />
                    {t("苹果快捷指令 5 步配置教程（零代码）", "Apple Shortcuts Setup (No Code)")}
                  </CardTitle>
                  <p className="text-xs text-fg-muted mt-1 leading-relaxed">
                    {t(
                      "不会写代码也能 1 分钟配好：在 iPhone 打开系统自带的「快捷指令」App，点右上角「+」新建，按下面 5 步依次添加动作即可。",
                      "Set up in 1 minute in the iPhone Shortcuts app: tap + to create a new shortcut and add these 5 actions."
                    )}
                  </p>
                </div>
                <a
                  href="https://github.com/gmliy/Aclex/wiki/%E8%8B%B9%E6%9E%9C%E5%BF%AB%E6%8D%B7%E6%8C%87%E4%BB%A4%E4%B8%8EAPI%E6%8C%87%E5%8D%97"
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-border-default bg-bg-elevated px-2.5 py-1.5 text-xs font-medium text-fg-secondary hover:bg-bg-subtle hover:text-fg-primary transition-colors"
                >
                  {t("完整 Wiki 图文教程", "Full Wiki Guide")}
                  <ExternalLink className="h-3 w-3" aria-hidden="true" />
                </a>
              </CardHeader>
              <CardContent className="space-y-4">
                <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/60 p-3 space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[11px] font-medium text-fg-muted">
                        {t("第 1 步要填的接口地址（URL）", "Step 1: Endpoint URL")}
                      </span>
                      <button
                        type="button"
                        onClick={async () => {
                          const ok = await copyTextToClipboard(`${siteOrigin}/api/v1/parser/auto`);
                          if (ok) {
                            setCopiedField("url");
                            toast.success(t("已复制接口地址", "Endpoint URL copied"));
                            window.setTimeout(() => setCopiedField((c) => (c === "url" ? null : c)), 1600);
                          }
                        }}
                        className="inline-flex items-center gap-1 rounded-md border border-border-default bg-bg-elevated px-2 py-0.5 text-[11px] font-medium text-fg-primary hover:bg-bg-subtle"
                      >
                        {copiedField === "url" ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                        {copiedField === "url" ? t("已复制", "Copied") : t("复制地址", "Copy")}
                      </button>
                    </div>
                    <code className="block text-xs font-mono text-fg-primary break-all select-all">
                      {siteOrigin}/api/v1/parser/auto
                    </code>
                  </div>

                  <div className="rounded-xl border border-border-subtle bg-bg-secondary/60 p-3 space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[11px] font-medium text-fg-muted">
                        {t("第 1 步标头键名（Header）", "Step 1: Header Key")}
                      </span>
                      <button
                        type="button"
                        onClick={async () => {
                          const ok = await copyTextToClipboard("X-API-Key");
                          if (ok) {
                            setCopiedField("hdr");
                            toast.success(t("已复制 X-API-Key", "Copied X-API-Key"));
                            window.setTimeout(() => setCopiedField((c) => (c === "hdr" ? null : c)), 1600);
                          }
                        }}
                        className="inline-flex items-center gap-1 rounded-md border border-border-default bg-bg-elevated px-2 py-0.5 text-[11px] font-medium text-fg-primary hover:bg-bg-subtle"
                      >
                        {copiedField === "hdr" ? <Check className="h-3 w-3 text-emerald-500" /> : <Copy className="h-3 w-3" />}
                        {copiedField === "hdr" ? t("已复制", "Copied") : t("复制键名", "Copy")}
                      </button>
                    </div>
                    <div className="flex items-center justify-between gap-2 text-xs">
                      <code className="font-mono text-fg-primary">X-API-Key</code>
                      <span className="text-[11px] text-fg-muted truncate">
                        {createdKey
                          ? t("值 = 上方刚生成的密钥", "Value = newly created key above")
                          : t("值 = 上方创建的 aclex_live_ 密钥", "Value = your aclex_live_ key")}
                      </span>
                    </div>
                  </div>
                </div>

                <ol className="space-y-2 text-xs text-fg-secondary leading-relaxed">
                  <li className="flex gap-2.5 rounded-lg border border-border-subtle bg-bg-elevated px-3 py-2.5">
                    <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-fg-primary text-[11px] font-semibold text-bg-primary">1</span>
                    <div>
                      <span className="font-semibold text-fg-primary">{t("开启共享入口：", "Enable Share Sheet: ")}</span>
                      {t("点快捷指令底部 ⓘ 图标 → 打开「在共享表单中显示」→ 接受类型只勾「URL」和「文本」，无输入时选「获取剪贴板」。", "Tap ⓘ → enable Show in Share Sheet → select URLs & Text, and set fallback to Get Clipboard.")}
                    </div>
                  </li>
                  <li className="flex gap-2.5 rounded-lg border border-border-subtle bg-bg-elevated px-3 py-2.5">
                    <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-fg-primary text-[11px] font-semibold text-bg-primary">2</span>
                    <div>
                      <span className="font-semibold text-fg-primary">{t("添加动作「获取 URL 内容」：", "Add 'Get Contents of URL': ")}</span>
                      {t("粘贴上面的接口地址 → 展开箭头 → 方法选 POST → 标头点「添加新字段」，键填 X-API-Key，值填你在上方创建的密钥 → 请求体保持 JSON，添加 2 个文本字段：键 url 选「快捷指令输入」，键 media_kind 填 auto。", "Paste the endpoint URL → expand → Method: POST → Headers: X-API-Key = your key → JSON body: url = Shortcut Input, media_kind = auto.")}
                    </div>
                  </li>
                  <li className="flex gap-2.5 rounded-lg border border-border-subtle bg-bg-elevated px-3 py-2.5">
                    <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-fg-primary text-[11px] font-semibold text-bg-primary">3</span>
                    <div>
                      <span className="font-semibold text-fg-primary">{t("添加动作「获取词典值」：", "Add 'Get Dictionary Value': ")}</span>
                      {t(
                        "键建议填 data.preferred_download_urls（抖音/快手/皮皮虾等优先直连 CDN 更快，不直连的平台自动走服务器代理；也可填 data.download_urls 全部走代理），词典自动连接上一步的「URL 的内容」。",
                        "Set Key to data.preferred_download_urls (direct CDN when safe, proxy fallback otherwise; or data.download_urls for proxy-only)."
                      )}
                    </div>
                  </li>
                  <li className="flex gap-2.5 rounded-lg border border-border-subtle bg-bg-elevated px-3 py-2.5">
                    <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-fg-primary text-[11px] font-semibold text-bg-primary">4</span>
                    <div>
                      <span className="font-semibold text-fg-primary">{t("添加动作「重复每一项」：", "Add 'Repeat with Each': ")}</span>
                      {t("对象自动连接上一步的「词典值」。", "Automatically connects to Dictionary Value.")}
                    </div>
                  </li>
                  <li className="flex gap-2.5 rounded-lg border border-border-subtle bg-bg-elevated px-3 py-2.5">
                    <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-fg-primary text-[11px] font-semibold text-bg-primary">5</span>
                    <div>
                      <span className="font-semibold text-fg-primary">{t("循环内添加「获取 URL 内容」+「存储到相簿」：", "Inside loop, add 'Get Contents of URL' + 'Save to Photo Album': ")}</span>
                      {t("把这两个动作拖进「重复每一项」和「结束重复」之间，URL 选「重复项目」（默认 GET，无需标头），相簿选「最近项目」即完成！", "Drag both actions inside the loop: URL = Repeat Item (GET, no header), save to Recents.")}
                    </div>
                  </li>
                </ol>
                <div className="rounded-lg border border-border-subtle bg-bg-secondary/50 px-3 py-2.5 text-[11px] text-fg-secondary space-y-1">
                  <div className="font-semibold text-fg-primary">{t("进阶快捷指令玩法：", "Advanced Shortcuts Tips:")}</div>
                  <div>• {t("仅静默存网盘不存手机相册：JSON 增加 \"save_only\": true，随后用「显示通知」展示 data.summary_text。", "Cloud-only silent save: add \"save_only\": true and show data.summary_text as a notification.")}</div>
                  <div>• {t("一键提取视频音频：将 media_kind 设为 \"audio\"（可选 audio_format: \"m4a\" 或 \"mp3\"）。", "Audio extraction: set media_kind to \"audio\" (optional audio_format: \"m4a\" or \"mp3\").")}</div>
                  <div>• {t("分享直播间一键加监控（需读写权限 Key）：POST /api/v1/shortcuts/add-room，JSON 填 {\"url\": 快捷指令输入}。", "Quick-add live room (read/write key): POST /api/v1/shortcuts/add-room with {\"url\": Shortcut Input}.")}</div>
                </div>
              </CardContent>
            </Card>
            </div>
          )}

          {activeTab === "security" && (
            <Card>
              <CardHeader className="flex-row items-center justify-between gap-2 space-y-0">
                <div>
                  <CardTitle>{t("修改登录密码", "Change Password")}</CardTitle>
                  <p className="text-xs text-fg-muted mt-0.5">
                    {t("建议使用 12 位以上包含字母与数字的强密码。", "Use at least 12 characters with a mix of letters and numbers.")}
                  </p>
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => setShowPasswords((v) => !v)}
                >
                  {showPasswords ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
                  {showPasswords ? t("隐藏", "Hide") : t("显示", "Show")}
                </Button>
              </CardHeader>
              <CardContent>
                <form onSubmit={changePassword} className="space-y-4 max-w-md text-sm">
                  <div>
                    <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="current-password">
                      {t("当前密码", "Current Password")}
                    </label>
                    <Input
                      id="current-password"
                      type={showPasswords ? "text" : "password"}
                      autoComplete="current-password"
                      value={currentPassword}
                      onChange={(e) => setCurrentPassword(e.target.value)}
                      placeholder={t("输入当前登录密码", "Enter current password")}
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="new-password">
                      {t("新密码（至少 12 位）", "New Password (at least 12 characters)")}
                    </label>
                    <Input
                      id="new-password"
                      type={showPasswords ? "text" : "password"}
                      autoComplete="new-password"
                      value={newPassword}
                      onChange={(e) => setNewPassword(e.target.value)}
                      placeholder={t("输入至少 12 位新密码", "Enter new password (12+ chars)")}
                    />
                    {newPassword.length > 0 && (
                      <div className="mt-1.5 flex items-center gap-2 text-[11px]">
                        <span className={cn("h-1.5 flex-1 rounded-full bg-bg-subtle overflow-hidden")}>
                          <span
                            className={cn(
                              "block h-full rounded-full transition-all",
                              passwordLenOk ? "w-full bg-emerald-500" : "w-1/2 bg-amber-500"
                            )}
                          />
                        </span>
                        <span className={passwordLenOk ? "text-emerald-600 dark:text-emerald-400" : "text-amber-600 dark:text-amber-400"}>
                          {passwordLenOk ? t("长度达标", "Strong length") : t(`还差 ${12 - newPassword.length} 位`, `${12 - newPassword.length} more chars`)}
                        </span>
                      </div>
                    )}
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-fg-secondary mb-1.5" htmlFor="confirm-password">
                      {t("确认新密码", "Confirm New Password")}
                    </label>
                    <Input
                      id="confirm-password"
                      type={showPasswords ? "text" : "password"}
                      autoComplete="new-password"
                      value={confirmPassword}
                      onChange={(e) => setConfirmPassword(e.target.value)}
                      placeholder={t("再次输入新密码", "Re-enter new password")}
                    />
                    {confirmPassword.length > 0 && !passwordMatch && (
                      <p className="text-[11px] text-status-danger mt-1">
                        {t("两次输入的密码不一致。", "Passwords do not match.")}
                      </p>
                    )}
                  </div>
                  <p className="text-xs text-fg-muted">
                    {t("密码修改成功后会自动退出当前会话，请使用新密码重新登录。", "You will be signed out after changing your password.")}
                  </p>
                  <Button
                    type="submit"
                    className="w-full sm:w-auto"
                    disabled={changingPassword || !currentPassword || !newPassword || !confirmPassword}
                  >
                    <KeyRound className="h-4 w-4" aria-hidden="true" />
                    {changingPassword ? t("修改中…", "Changing…") : t("确认修改密码", "Update Password")}
                  </Button>
                </form>
              </CardContent>
            </Card>
          )}
        </div>
      </div>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        title={t("吊销 API Key", "Revoke API Key")}
        description={t(
          `确定吊销 API Key「${deleteTarget?.name || ""}」（${deleteTarget?.key_prefix || ""}...）吗？使用该密钥的外部调用将立即失效。`,
          `Revoke API key "${deleteTarget?.name || ""}" (${deleteTarget?.key_prefix || ""}...)? Any integrations using this key will immediately stop working.`
        )}
        confirmLabel={t("确认吊销", "Revoke Key")}
        variant="danger"
        loading={deleting}
        onConfirm={confirmDeleteKey}
        onCancel={() => setDeleteTarget(null)}
      />
    </div>
  );
}
