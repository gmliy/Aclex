const RAW_API_URL =
  typeof process !== "undefined" ? process.env.NEXT_PUBLIC_API_URL : undefined;
const CONFIGURED_API_URL =
  RAW_API_URL !== undefined ? RAW_API_URL : "http://localhost:8080";

export function getApiBase(): string {
  if (CONFIGURED_API_URL === "") {
    return "";
  }
  const configured = CONFIGURED_API_URL.replace(/\/+$/, "");
  if (typeof window !== "undefined") {
    const isDefaultLocal =
      configured === "http://localhost:8080" || configured === "http://127.0.0.1:8080";
    const host = window.location.hostname;
    const isLoopback = host === "localhost" || host === "127.0.0.1" || host === "::1" || host === "[::1]";
    if (isDefaultLocal && host && !isLoopback) {
      const port = window.location.port;
      if (window.location.protocol === "https:" || port === "" || port === "80" || port === "443") {
        return "";
      }
      const formattedHost = host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
      return `${window.location.protocol}//${formattedHost}:8080`;
    }
  }
  return configured;
}

const TOKEN_STORAGE_KEY = "aclex_token";
let isRedirectingToLogin = false;
let verifiedAuthToken: string | null = null;

export interface APIEnvelope<T> {
  code: string;
  message: string;
  data: T;
  meta?: {
    page: number;
    page_size: number;
    total: number;
    total_pages: number;
  };
}

export interface StreamTokenResponse {
  token: string;
  expires_in?: number;
  purpose?: string;
}

export function getAuthToken(): string | null {
  if (typeof window === "undefined") return null;
  try {
    return localStorage.getItem(TOKEN_STORAGE_KEY);
  } catch {
    return null;
  }
}

export function setAuthToken(token: string): void {
  if (typeof window === "undefined") return;
  isRedirectingToLogin = false;
  verifiedAuthToken = token;
  try {
    localStorage.setItem(TOKEN_STORAGE_KEY, token);
  } catch {
    // ignore storage errors in restricted browser contexts
  }
}

export function clearAuthToken(): void {
  if (typeof window === "undefined") return;
  verifiedAuthToken = null;
  try {
    localStorage.removeItem(TOKEN_STORAGE_KEY);
  } catch {
    // ignore storage errors in restricted browser contexts
  }
}

export function markAuthTokenVerified(token: string): void {
  verifiedAuthToken = token;
}

export function isAuthTokenVerified(token: string | null): boolean {
  return Boolean(token && verifiedAuthToken === token);
}

export function isTokenExpiredOrInvalid(token: string | null): boolean {
  if (!token) return true;
  const parts = token.split(".");
  if (parts.length !== 3) return true;
  try {
    const base64 = parts[1].replace(/-/g, "+").replace(/_/g, "/");
    const padded = base64.padEnd(base64.length + ((4 - (base64.length % 4)) % 4), "=");
    const payload = JSON.parse(atob(padded)) as { exp?: number };
    // Fail closed: a token without a numeric exp is not trusted locally.
    if (typeof payload.exp !== "number" || payload.exp * 1000 <= Date.now()) {
      return true;
    }
    return false;
  } catch {
    return true;
  }
}

export async function apiFetch<T>(path: string, init?: RequestInit): Promise<APIEnvelope<T>> {
  const token = getAuthToken();
  const headers = new Headers(init?.headers);
  if (init?.body !== undefined && !(init.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  if (token && !headers.has("Authorization")) {
    headers.set("Authorization", `Bearer ${token}`);
  }
  const res = await fetch(`${getApiBase()}${path}`, {
    ...init,
    headers,
    cache: "no-store",
  });

  // change-password returns 401 for a wrong current password; that must not
  // be treated as an expired session.
  if (res.status === 401 && typeof window !== "undefined" && !path.startsWith("/api/v1/auth/login") && !path.startsWith("/api/v1/auth/change-password")) {
    clearAuthToken();
    if (window.location.pathname !== "/login") {
      if (!isRedirectingToLogin) {
        isRedirectingToLogin = true;
        window.location.href = "/login";
      }
      return new Promise<APIEnvelope<T>>(() => {});
    }
  }

  let json: APIEnvelope<T> | null = null;
  try {
    json = (await res.json()) as APIEnvelope<T>;
  } catch {
    json = null;
  }

  if (!res.ok) {
    const error = new Error(
      json?.message || `Request failed (${res.status} ${res.statusText || "Error"})`
    ) as Error & { status?: number };
    error.status = res.status;
    throw error;
  }
  if (!json) {
    throw new Error("Server returned an empty or non-JSON response.");
  }
  return json;
}

export async function requestStreamToken(
  purpose: "media" | "sse",
  resourceId?: string
): Promise<string> {
  const payload: { purpose: "media" | "sse"; resource_id?: string } = { purpose };
  if (resourceId) {
    payload.resource_id = resourceId;
  }
  const res = await apiFetch<StreamTokenResponse>("/api/v1/auth/stream-token", {
    method: "POST",
    body: JSON.stringify(payload),
  });
  if (!res.data?.token) {
    throw new Error("Server did not return a stream token.");
  }
  return res.data.token;
}

export async function buildSignedMediaUrl(
  mediaId: string,
  action: "stream" | "download" | "cover",
  opts?: { download?: boolean }
): Promise<string> {
  const ticket = await requestStreamToken("media", mediaId);
  const params = new URLSearchParams({ token: ticket });
  if (opts?.download) {
    params.set("download", "1");
  }
  return `${getApiBase()}/api/v1/media/${encodeURIComponent(mediaId)}/${action}?${params.toString()}`;
}

export async function triggerMediaCoverDownload(
  mediaId: string,
  filename?: string
): Promise<void> {
  if (typeof document === "undefined") return;
  const url = await buildSignedMediaUrl(mediaId, "cover", { download: true });
  const link = document.createElement("a");
  link.href = url;
  if (filename) link.download = filename;
  link.rel = "noopener";
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
}

export type ParseMediaPart = "image" | "video" | "mov" | "livp" | "motion" | "audio";

export function buildParseMediaUrlWithToken(
  taskId: string,
  ticket: string,
  opts?: {
    index?: number;
    download?: boolean;
    all?: boolean;
    kind?: "thumb";
    part?: ParseMediaPart;
    audioFormat?: "m4a" | "mp3";
    liveMode?: "motion" | "livp";
  }
): string {
  const params = new URLSearchParams({ token: ticket });
  if (opts?.kind) params.set("kind", opts.kind);
  if (opts?.part) params.set("part", opts.part);
  if (opts?.audioFormat) params.set("audio_format", opts.audioFormat);
  if (opts?.liveMode) params.set("live_mode", opts.liveMode);
  if (opts?.all) params.set("all", "1");
  if (typeof opts?.index === "number" && opts.index > 0) params.set("index", String(opts.index));
  if (opts?.download) params.set("download", "1");
  return `${getApiBase()}/api/v1/parser/tasks/${encodeURIComponent(taskId)}/media?${params.toString()}`;
}

export async function buildSignedParseMediaUrl(
  taskId: string,
  opts?: {
    index?: number;
    download?: boolean;
    all?: boolean;
    kind?: "thumb";
    part?: ParseMediaPart;
    audioFormat?: "m4a" | "mp3";
    liveMode?: "motion" | "livp";
  }
): Promise<string> {
  const ticket = await requestStreamToken("media", taskId);
  return buildParseMediaUrlWithToken(taskId, ticket, opts);
}

export async function triggerMediaDownload(
  mediaId: string,
  filename?: string
): Promise<void> {
  if (typeof document === "undefined") return;
  const url = await buildSignedMediaUrl(mediaId, "download");
  const link = document.createElement("a");
  link.href = url;
  if (filename) {
    link.download = filename;
  }
  link.rel = "noopener noreferrer";
  link.style.display = "none";
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
}

export function subscribeTaskEvents(
  onEvent: (data: Record<string, unknown>) => void,
  throttleMs = 1500
): () => void {
  if (typeof window === "undefined") return () => {};

  let closed = false;
  let es: EventSource | null = null;
  let lastFire = 0;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let retryDelayMs = 1000;
  const maxRetryDelayMs = 30000;
  const pendingByType: Record<string, Record<string, unknown>> = {};

  const flush = () => {
    timer = null;
    if (closed) return;
    lastFire = Date.now();
    const events = Object.values(pendingByType);
    for (const k of Object.keys(pendingByType)) {
      delete pendingByType[k];
    }
    for (const ev of events) {
      onEvent(ev);
    }
  };

  const scheduleReconnect = () => {
    if (closed || reconnectTimer) return;
    const delay = retryDelayMs;
    retryDelayMs = Math.min(maxRetryDelayMs, retryDelayMs * 2);
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      connect();
    }, delay);
  };

  const connect = () => {
    if (closed || window.location.pathname === "/login") return;
    if (es) {
      es.close();
      es = null;
    }
    void requestStreamToken("sse")
      .then((ticket) => {
        if (closed) return;
        const url = `${getApiBase()}/api/v1/tasks/stream?token=${encodeURIComponent(ticket)}`;
        const source = new EventSource(url);
        es = source;

        source.onopen = () => {
          retryDelayMs = 1000;
        };

        source.addEventListener("task_event", (evt) => {
          if (closed) return;
          retryDelayMs = 1000;
          try {
            const parsed = JSON.parse((evt as MessageEvent).data) as Record<string, unknown>;
            const now = Date.now();
            if (throttleMs <= 0 || now - lastFire >= throttleMs) {
              lastFire = now;
              onEvent(parsed);
              return;
            }
            const key = String(parsed.task_type || "default");
            pendingByType[key] = parsed;
            if (!timer) {
              timer = setTimeout(flush, throttleMs - (now - lastFire));
            }
          } catch {
            // ignore malformed event
          }
        });

        source.onerror = () => {
          // Close immediately and reconnect with a freshly minted short-lived stream ticket.
          source.close();
          if (es === source) {
            es = null;
          }
          if (timer) {
            clearTimeout(timer);
            timer = null;
          }
          for (const k of Object.keys(pendingByType)) {
            delete pendingByType[k];
          }
          scheduleReconnect();
        };
      })
      .catch(() => {
        if (closed) return;
        // Stop retrying if redirected to /login; otherwise back off and retry.
        if (window.location.pathname === "/login") return;
        scheduleReconnect();
      });
  };

  connect();

  return () => {
    closed = true;
    if (timer) {
      clearTimeout(timer);
      timer = null;
    }
    for (const k of Object.keys(pendingByType)) {
      delete pendingByType[k];
    }
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
    if (es) {
      es.close();
      es = null;
    }
  };
}
