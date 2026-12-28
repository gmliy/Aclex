package config

import (
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	defaultJWTSecret               = "dev_only_replace_in_production_secret_key"
	defaultCredentialEncryptionKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	defaultInternalServiceToken    = "dev_internal_token_replace_me"
)

type Config struct {
	AppEnv                  string
	AppVersion              string
	LogLevel                string
	APIHost                 string
	APIPort                 string
	DatabaseURL             string
	RedisURL                string
	JWTSecret               string
	CredentialEncryptionKey string
	InternalServiceToken    string
	// WEBHOOK_SIGNING_SECRET keys the X-Aclex-Signature-256 HMAC header
	// on user webhooks. Empty disables signing entirely (header omitted);
	// it is deliberately NOT derived from JWT_SECRET so a leaked webhook
	// signature never compromises JWTs and vice versa.
	WebhookSigningSecret string
	// QUOTA_TIMEZONE is the IANA zone used for the daily parse quota window
	// (date_trunc('day', ...)). Defaults to Asia/Shanghai.
	QuotaTimezone             string
	CORSAllowedOrigins        []string
	TrustedProxyCIDRs         []string
	TrustCloudflareHeaders    bool
	AllowUnauthenticatedAdmin bool
	ParserServiceURL          string
	APIInternalURL            string
	WebStaticDir              string
	StorageBackend            string
	StorageRoot               string
	// Disk watermark for refusing new download/recording tasks.
	// Zero (or negative) disables that check; files are never deleted
	// automatically to get back under the watermark.
	DiskMinFreeGB           float64
	DiskMaxUsedPercent      float64
	MaxDownloadSizeMB       int64
	TaskTimeoutSeconds      int
	AdminEmail              string
	AdminUsername           string
	AdminPassword           string
	AllowPrivateNetworkURLs bool
	SchedulerTickSeconds    int
	StuckTaskTimeoutMinutes int
	RecorderConcurrency     int
	S3Endpoint              string
	S3Region                string
	S3Bucket                string
	S3AccessKeyID           string
	S3SecretAccessKey       string
}

func Load() *Config {
	origins := strings.Split(getEnv("CORS_ALLOWED_ORIGINS", "http://localhost:8080"), ",")
	for i := range origins {
		origins[i] = strings.TrimSpace(origins[i])
	}
	var trustedProxyCIDRs []string
	if rawCIDRs := strings.TrimSpace(getEnv("TRUSTED_PROXY_CIDRS", "")); rawCIDRs != "" {
		for _, part := range strings.Split(rawCIDRs, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				trustedProxyCIDRs = append(trustedProxyCIDRs, trimmed)
			}
		}
	}
	return &Config{
		AppEnv:                    getEnv("APP_ENV", "development"),
		AppVersion:                getEnv("APP_VERSION", "0.4.0"),
		LogLevel:                  getEnv("LOG_LEVEL", "info"),
		APIHost:                   strings.TrimSpace(getEnv("API_HOST", "0.0.0.0")),
		APIPort:                   strings.TrimSpace(getEnv("API_PORT", "8080")),
		DatabaseURL:               getEnv("DATABASE_URL", "postgres://aclex:aclex@localhost:5432/aclex?sslmode=disable"),
		RedisURL:                  getEnv("REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:                 getEnv("JWT_SECRET", defaultJWTSecret),
		CredentialEncryptionKey:   getEnv("CREDENTIAL_ENCRYPTION_KEY", defaultCredentialEncryptionKey),
		InternalServiceToken:      getEnv("INTERNAL_SERVICE_TOKEN", defaultInternalServiceToken),
		WebhookSigningSecret:      strings.TrimSpace(getEnv("WEBHOOK_SIGNING_SECRET", "")),
		QuotaTimezone:             strings.TrimSpace(getEnv("QUOTA_TIMEZONE", "Asia/Shanghai")),
		CORSAllowedOrigins:        origins,
		TrustedProxyCIDRs:         trustedProxyCIDRs,
		TrustCloudflareHeaders:    getEnvBool("TRUST_CLOUDFLARE_HEADERS", false),
		AllowUnauthenticatedAdmin: getEnvBool("ALLOW_UNAUTHENTICATED_ADMIN", false),
		ParserServiceURL:          strings.TrimRight(getEnv("PARSER_SERVICE_URL", "http://localhost:8090"), "/"),
		APIInternalURL:            strings.TrimRight(getEnv("API_INTERNAL_URL", "http://api:8080"), "/"),
		WebStaticDir:              strings.TrimSpace(getEnv("WEB_STATIC_DIR", "")),
		StorageBackend:            getEnv("STORAGE_BACKEND", "local"),
		StorageRoot:               getEnv("STORAGE_ROOT", "./storage"),
		DiskMinFreeGB:             getEnvFloat("DISK_MIN_FREE_GB", 5),
		DiskMaxUsedPercent:        getEnvFloat("DISK_MAX_USED_PERCENT", 90),
		MaxDownloadSizeMB:         getEnvInt64("MAX_DOWNLOAD_SIZE_MB", 10240),
		TaskTimeoutSeconds:        getEnvPositiveInt("TASK_TIMEOUT_SECONDS", 3600),
		AdminEmail:                getEnv("ADMIN_EMAIL", "admin@aclex.local"),
		AdminUsername:             getEnv("ADMIN_USERNAME", "admin"),
		AdminPassword:             getEnv("ADMIN_PASSWORD", "admin123456"),
		AllowPrivateNetworkURLs:   getEnvBool("ALLOW_PRIVATE_NETWORK_URLS", false),
		SchedulerTickSeconds:      getEnvPositiveInt("SCHEDULER_TICK_SECONDS", 15),
		StuckTaskTimeoutMinutes:   getEnvPositiveInt("STUCK_TASK_TIMEOUT_MINUTES", 30),
		RecorderConcurrency:       getEnvPositiveInt("RECORDER_CONCURRENCY", 3),
		S3Endpoint:                getEnv("S3_ENDPOINT", ""),
		S3Region:                  getEnv("S3_REGION", "auto"),
		S3Bucket:                  getEnv("S3_BUCKET", ""),
		S3AccessKeyID:             getEnv("S3_ACCESS_KEY_ID", ""),
		S3SecretAccessKey:         getEnv("S3_SECRET_ACCESS_KEY", ""),
	}
}

// ValidateProduction refuses startup in production if default/placeholder secrets or unsafe flags are still active.
func (c *Config) ValidateProduction() error {
	return c.validateProduction("all")
}

// ValidateForService refuses startup in production when the variables a
// service role actually needs are missing or still default/placeholder.
// Splitting the shared check by role keeps recorder from inheriting api-only
// requirements: it neither signs JWTs, decrypts credentials, nor bootstraps
// the admin account, so JWT_SECRET / CREDENTIAL_ENCRYPTION_KEY /
// ADMIN_PASSWORD no longer have to be injected into it.
//
// role "api"      — full check (jwt secret, encryption key, admin password, ...)
// role "recorder" — only what the recorder process reads (database, redis,
//
//	internal service token)
//
// role "scheduler" — same surface as "recorder" (background worker only)
// role "all"      — ValidateProduction(), kept for compatibility
func (c *Config) ValidateForService(role string) error {
	return c.validateProduction(strings.ToLower(strings.TrimSpace(role)))
}

func (c *Config) validateProduction(role string) error {
	if !strings.EqualFold(c.AppEnv, "production") {
		return nil
	}
	roleOnly := role != "" && role != "all"
	var weak []string
	if !roleOnly {
		trimmedJWT := strings.TrimSpace(c.JWTSecret)
		if trimmedJWT == defaultJWTSecret || strings.HasPrefix(trimmedJWT, "change_me_") || len(trimmedJWT) < 24 {
			weak = append(weak, "JWT_SECRET")
		}
		trimmedEncKey := strings.TrimSpace(c.CredentialEncryptionKey)
		if trimmedEncKey == defaultCredentialEncryptionKey || len(trimmedEncKey) != 64 {
			weak = append(weak, "CREDENTIAL_ENCRYPTION_KEY")
		} else if _, err := hex.DecodeString(trimmedEncKey); err != nil {
			weak = append(weak, "CREDENTIAL_ENCRYPTION_KEY(invalid hex)")
		}
		trimmedAdminPwd := strings.TrimSpace(c.AdminPassword)
		if trimmedAdminPwd == "admin123456" || strings.HasPrefix(trimmedAdminPwd, "change_me_") || len(trimmedAdminPwd) < 12 {
			weak = append(weak, "ADMIN_PASSWORD")
		}
		if c.AllowUnauthenticatedAdmin {
			weak = append(weak, "ALLOW_UNAUTHENTICATED_ADMIN=true")
		}
	}
	trimmedInternalTok := strings.TrimSpace(c.InternalServiceToken)
	if trimmedInternalTok == defaultInternalServiceToken || strings.HasPrefix(trimmedInternalTok, "change_me_") || len(trimmedInternalTok) < 16 {
		weak = append(weak, "INTERNAL_SERVICE_TOKEN")
	}
	if weakURLPassword(c.DatabaseURL) {
		weak = append(weak, "DATABASE_URL password")
	}
	if weakURLPassword(c.RedisURL) {
		weak = append(weak, "REDIS_URL password")
	}
	if len(weak) > 0 {
		return fmt.Errorf("refusing to start in APP_ENV=production with default/weak or unsafe configuration: %s", strings.Join(weak, ", "))
	}
	return nil
}

// weakURLPassword reports whether a service URL carries a missing,
// default, or placeholder password (the .env.example values and the
// built-in development defaults). Unparseable URLs are also weak:
// production must not start on a connection string nobody checked.
func weakURLPassword(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return true
	}
	pw := ""
	if u.User != nil {
		pw, _ = u.User.Password()
	}
	pw = strings.TrimSpace(pw)
	if pw == "" || len(pw) < 12 {
		return true
	}
	lower := strings.ToLower(pw)
	for _, marker := range []string{"change_me", "aclex", "replace_me", "dev_only", "admin123456"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// ParseLogLevel parses LOG_LEVEL values (debug, info, warn, error) into slog.Level.
func ParseLogLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvPositiveInt(key string, fallback int) int {
	if n := getEnvInt(key, fallback); n > 0 {
		return n
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvFloat(key string, fallback float64) float64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}
