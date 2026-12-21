export type TaskStatus =
  | "pending"
  | "queued"
  | "running"
  | "retrying"
  | "completed"
  | "failed"
  | "cancelled"
  | "interrupted";

export type LiveRoomStatus = "unknown" | "offline" | "live" | "check_failed";

export interface PlatformDescriptor {
  code: string;
  name: string;
  category: "video" | "image" | "live" | "multi";
  engine: "yt-dlp" | "gallery-dl" | "custom";
  domains: string[];
  capabilities: Record<string, boolean>;
}
