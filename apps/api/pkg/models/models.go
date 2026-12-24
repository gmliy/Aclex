package models

import (
	"encoding/json"
	"time"
)

type User struct {
	ID                 string     `json:"id"`
	Email              string     `json:"email"`
	Username           string     `json:"username"`
	PasswordHash       string     `json:"-"`
	Role               string     `json:"role"`
	MembershipTier     string     `json:"membership_tier"`
	IsActive           bool       `json:"is_active"`
	DailyParseQuota    int        `json:"daily_parse_quota"`
	DailyDownloadQuota int        `json:"daily_download_quota"`
	StorageQuotaBytes  int64      `json:"storage_quota_bytes"`
	UsedStorageBytes   int64      `json:"used_storage_bytes"`
	LastLoginAt        *time.Time `json:"last_login_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

type APIKey struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	KeyPrefix       string     `json:"key_prefix"`
	Scopes          []string   `json:"scopes"`
	SaveTo          string     `json:"save_to"`
	SaveDir         string     `json:"save_dir"`
	RateLimitPerMin int        `json:"rate_limit_per_min"`
	IsActive        bool       `json:"is_active"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

type Platform struct {
	ID                string          `json:"id"`
	Code              string          `json:"code"`
	Name              string          `json:"name"`
	Category          string          `json:"category"`
	Engine            string          `json:"engine"`
	Enabled           bool            `json:"enabled"`
	Capabilities      json.RawMessage `json:"capabilities"`
	Version           string          `json:"version"`
	HealthStatus      string          `json:"health_status"`
	LastHealthCheckAt *time.Time      `json:"last_health_check_at,omitempty"`
	LastError         *string         `json:"last_error,omitempty"`
	Domains           []string        `json:"domains"`
	HasCredentials    bool            `json:"has_credentials"`
	CookieRequired    bool            `json:"cookie_required"`
	CookieAccount     *string         `json:"cookie_account,omitempty"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type ParseTask struct {
	ID            string          `json:"id"`
	BatchID       *string         `json:"batch_id,omitempty"`
	SourceURL     string          `json:"source_url"`
	MediaKind     string          `json:"media_kind"`
	PlatformCode  *string         `json:"platform_code,omitempty"`
	Engine        *string         `json:"engine,omitempty"`
	Status        string          `json:"status"`
	Progress      int             `json:"progress"`
	RetryCount    int             `json:"retry_count"`
	ErrorCode     *string         `json:"error_code,omitempty"`
	ErrorMessage  *string         `json:"error_message,omitempty"`
	ResultSummary json.RawMessage `json:"result_summary,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

type LiveRoom struct {
	ID                   string          `json:"id"`
	PlatformCode         string          `json:"platform_code"`
	RoomID               string          `json:"room_id"`
	RoomURL              string          `json:"room_url"`
	StreamerName         *string         `json:"streamer_name,omitempty"`
	RoomTitle            *string         `json:"room_title,omitempty"`
	CoverURL             *string         `json:"cover_url,omitempty"`
	AvatarURL            *string         `json:"avatar_url,omitempty"`
	MonitorEnabled       bool            `json:"monitor_enabled"`
	AutoRecord           bool            `json:"auto_record"`
	CheckIntervalSeconds int             `json:"check_interval_seconds"`
	RecordRules          json.RawMessage `json:"record_rules"`
	LiveStatus           string          `json:"live_status"`
	LastCheckedAt        *time.Time      `json:"last_checked_at,omitempty"`
	NextCheckAt          *time.Time      `json:"next_check_at,omitempty"`
	LastLiveAt           *time.Time      `json:"last_live_at,omitempty"`
	LastError            *string         `json:"last_error,omitempty"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

type RecordingSession struct {
	ID                string     `json:"id"`
	LiveRoomID        string     `json:"live_room_id"`
	PlatformCode      string     `json:"platform_code,omitempty"`
	RoomID            string     `json:"room_id,omitempty"`
	RoomURL           string     `json:"room_url,omitempty"`
	StreamerName      *string    `json:"streamer_name,omitempty"`
	AvatarURL         *string    `json:"avatar_url,omitempty"`
	TriggerMode       string     `json:"trigger_mode"`
	Status            string     `json:"status"`
	Stage             string     `json:"stage,omitempty"`
	StreamTitle       *string    `json:"stream_title,omitempty"`
	StreamQuality     string     `json:"stream_quality"`
	OutputFormat      string     `json:"output_format"`
	SegmentSeconds    int        `json:"segment_seconds"`
	DurationSeconds   int        `json:"duration_seconds"`
	FileSizeBytes     int64      `json:"file_size_bytes"`
	ReconnectCount    int        `json:"reconnect_count"`
	RetryCount        int        `json:"retry_count"`
	WorkerID          *string    `json:"worker_id,omitempty"`
	FinalMediaFileID  *string    `json:"final_media_file_id,omitempty"`
	IntegrityVerified bool       `json:"integrity_verified"`
	ErrorMessage      *string    `json:"error_message,omitempty"`
	StartedAt         *time.Time `json:"started_at,omitempty"`
	EndedAt           *time.Time `json:"ended_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

type MediaFile struct {
	ID              string          `json:"id"`
	MediaType       string          `json:"media_type"`
	SourceType      string          `json:"source_type"`
	PlatformCode    *string         `json:"platform_code,omitempty"`
	SourceURL       *string         `json:"source_url,omitempty"`
	Title           string          `json:"title"`
	FileName        string          `json:"file_name"`
	StorageBackend  string          `json:"storage_backend"`
	StoragePath     string          `json:"storage_path"`
	CoverPath       *string         `json:"cover_path,omitempty"`
	MimeType        *string         `json:"mime_type,omitempty"`
	FileExt         *string         `json:"file_ext,omitempty"`
	FileSizeBytes   int64           `json:"file_size_bytes"`
	SHA256Hash      *string         `json:"sha256_hash,omitempty"`
	Width           *int            `json:"width,omitempty"`
	Height          *int            `json:"height,omitempty"`
	DurationSeconds *float64        `json:"duration_seconds,omitempty"`
	IntegrityStatus string          `json:"integrity_status"`
	UploadStatus    string          `json:"upload_status"`
	Metadata        json.RawMessage `json:"metadata"`
	CreatedAt       time.Time       `json:"created_at"`
}

type Worker struct {
	ID              string          `json:"id"`
	WorkerType      string          `json:"worker_type"`
	Hostname        string          `json:"hostname"`
	Version         string          `json:"version"`
	Status          string          `json:"status"`
	ActiveTasks     int             `json:"active_tasks"`
	MaxConcurrency  int             `json:"max_concurrency"`
	CPUPercent      float64         `json:"cpu_percent"`
	MemoryPercent   float64         `json:"memory_percent"`
	Capabilities    json.RawMessage `json:"capabilities"`
	LastHeartbeatAt time.Time       `json:"last_heartbeat_at"`
}

type SystemLog struct {
	ID           int64           `json:"id"`
	Service      string          `json:"service"`
	Level        string          `json:"level"`
	TaskID       *string         `json:"task_id,omitempty"`
	PlatformCode *string         `json:"platform_code,omitempty"`
	Message      string          `json:"message"`
	Context      json.RawMessage `json:"context"`
	CreatedAt    time.Time       `json:"created_at"`
}
