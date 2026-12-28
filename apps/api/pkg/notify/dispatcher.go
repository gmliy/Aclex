package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
)

// Dispatcher loads per-user Telegram settings, deduplicates alerts via Redis,
// and sends notifications asynchronously.
type Dispatcher struct {
	Cfg        *config.Config
	DB         *database.DB
	Queue      *queue.Client
	Logger     *slog.Logger
	HTTPClient *http.Client
}

func NewDispatcher(cfg *config.Config, db *database.DB, q *queue.Client, logger *slog.Logger) *Dispatcher {
	allowPrivate := cfg != nil && cfg.AllowPrivateNetworkURLs
	return &Dispatcher{
		Cfg:        cfg,
		DB:         db,
		Queue:      q,
		Logger:     logger,
		HTTPClient: NewTelegramHTTPClient(allowPrivate),
	}
}

func (d *Dispatcher) LoadUserConfigWithWebhook(ctx context.Context, userID string) (Config, string, error) {
	cfg := DefaultConfig()
	if d == nil || d.DB == nil || d.DB.Pool == nil || strings.TrimSpace(userID) == "" {
		return cfg, "", errors.New("dispatcher unavailable")
	}
	var prefsRaw json.RawMessage
	var webhookURL *string
	err := d.DB.Pool.QueryRow(ctx, `SELECT preferences, webhook_url FROM user_settings WHERE user_id = $1::uuid`, userID).Scan(&prefsRaw, &webhookURL)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return cfg, "", nil
		}
		return cfg, "", err
	}
	var prefs map[string]any
	if len(prefsRaw) > 0 {
		_ = json.Unmarshal(prefsRaw, &prefs)
	}
	encKey := ""
	if d.Cfg != nil {
		encKey = d.Cfg.CredentialEncryptionKey
	}
	wh := ""
	if webhookURL != nil {
		wh = strings.TrimSpace(*webhookURL)
	}
	return ParseConfig(prefs, encKey), wh, nil
}

func (d *Dispatcher) LoadUserConfig(ctx context.Context, userID string) (Config, error) {
	cfg, _, err := d.LoadUserConfigWithWebhook(ctx, userID)
	return cfg, err
}

func (d *Dispatcher) allowPrivate() bool {
	return d != nil && d.Cfg != nil && d.Cfg.AllowPrivateNetworkURLs
}

func (d *Dispatcher) acquireDedupe(ctx context.Context, key string, ttl time.Duration) bool {
	if key == "" || d == nil || d.Queue == nil || d.Queue.RDB == nil {
		return true
	}
	ok, err := d.Queue.RDB.SetNX(ctx, "aclex:notify:dedupe:"+key, "1", ttl).Result()
	if err != nil {
		return true
	}
	return ok
}

func (d *Dispatcher) ClearDedupe(ctx context.Context, key string) {
	if key == "" || d == nil || d.Queue == nil || d.Queue.RDB == nil {
		return
	}
	_ = d.Queue.RDB.Del(ctx, "aclex:notify:dedupe:"+key).Err()
}

type sendOptions struct {
	Urgent    bool
	CoverPath string
	Group     string
}

func (d *Dispatcher) deliverToChannels(ctx context.Context, userID string, cfg Config, webhookURL, htmlMsg string, opts sendOptions) error {
	quietNow := !opts.Urgent && cfg.InQuietHours(time.Now())
	effectiveSilent := cfg.Silent || quietNow

	var firstErr error
	delivered := 0

	if cfg.Active() {
		tgCfg := cfg
		tgCfg.Silent = effectiveSilent
		var err error
		if cfg.SendCoverPhoto && strings.TrimSpace(opts.CoverPath) != "" {
			err = SendTelegramPhoto(ctx, d.HTTPClient, tgCfg, d.allowPrivate(), opts.CoverPath, htmlMsg)
		} else {
			err = SendTelegramMessage(ctx, d.HTTPClient, tgCfg, d.allowPrivate(), htmlMsg)
		}
		if err != nil {
			firstErr = err
			if d.Logger != nil {
				d.Logger.Warn("telegram notification failed", "user_id", userID, "error", err.Error())
			}
		} else {
			delivered++
		}
	}

	title, plainBody := PlainTextFromHTML(htmlMsg)
	if cfg.BarkActive() {
		if err := SendBarkNotification(ctx, d.HTTPClient, cfg, d.allowPrivate(), title, plainBody, opts.Group, effectiveSilent); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if d.Logger != nil {
				d.Logger.Warn("bark notification failed", "user_id", userID, "error", err.Error())
			}
		} else {
			delivered++
		}
	}

	// Formatted chat webhooks (Discord / Feishu / WeCom / DingTalk / ntfy) receive
	// human-readable notifications for every enabled event. Generic JSON webhooks
	// are handled by dispatchUserWebhook for task lifecycle events.
	if webhookURL != "" && cfg.WebhookFormat != "" && cfg.WebhookFormat != "generic" {
		secret := ""
		ver := ""
		if d.Cfg != nil {
			secret = d.Cfg.WebhookSigningSecret
			ver = d.Cfg.AppVersion
		}
		if err := SendFormattedWebhook(ctx, d.HTTPClient, webhookURL, cfg.WebhookFormat, secret, ver, title, plainBody, nil, d.allowPrivate()); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if d.Logger != nil {
				d.Logger.Warn("formatted webhook notification failed", "user_id", userID, "format", cfg.WebhookFormat, "error", err.Error())
			}
		} else {
			delivered++
		}
	}

	if delivered > 0 {
		return nil
	}
	return firstErr
}

func (d *Dispatcher) sendAsync(userID, dedupeKey string, dedupeTTL time.Duration, check func(Config) bool, build func(Config) string) {
	d.sendAsyncWithOpts(userID, dedupeKey, dedupeTTL, sendOptions{}, check, build)
}

func (d *Dispatcher) sendAsyncWithOpts(userID, dedupeKey string, dedupeTTL time.Duration, opts sendOptions, check func(Config) bool, build func(Config) string) {
	if d == nil || d.DB == nil || strings.TrimSpace(userID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		cfg, webhookURL, err := d.LoadUserConfigWithWebhook(ctx, userID)
		if err != nil {
			return
		}
		hasFormattedWH := webhookURL != "" && cfg.WebhookFormat != "" && cfg.WebhookFormat != "generic"
		if !cfg.AnyChannelActive() && !hasFormattedWH {
			return
		}
		if check != nil && !check(cfg) {
			return
		}
		if dedupeKey != "" && !d.acquireDedupe(ctx, dedupeKey, dedupeTTL) {
			return
		}
		msg := build(cfg)
		if err := d.deliverToChannels(ctx, userID, cfg, webhookURL, msg, opts); err != nil {
			// Release dedupe lock on transient send error if TTL is long (e.g. daily summary)
			if dedupeKey != "" && dedupeTTL >= 12*time.Hour {
				d.ClearDedupe(ctx, dedupeKey)
			}
		}
	}()
}

func (d *Dispatcher) NotifyTaskFailed(userID string, ev TaskFailedEvent) {
	dedupeKey := ev.DedupeKey
	if dedupeKey != "" {
		dedupeKey = "fail:" + userID + ":" + dedupeKey
	}
	d.sendAsyncWithOpts(userID, dedupeKey, 5*time.Minute, sendOptions{Group: "Aclex 告警"}, func(c Config) bool {
		return c.NotifyTaskFailed
	}, func(c Config) string {
		return FormatTaskFailed(ev, c.Timezone)
	})
}

func (d *Dispatcher) NotifyUploadCompleted(userID string, ev UploadCompletedEvent) {
	d.sendAsyncWithOpts(userID, "", 0, sendOptions{CoverPath: ev.CoverPath, Group: "Aclex 转存"}, func(c Config) bool {
		return c.NotifyUploadCompleted
	}, func(c Config) string {
		return FormatUploadCompleted(ev, c.Timezone)
	})
}

func (d *Dispatcher) NotifyRecordingStarted(userID string, ev RecordingStartedEvent) {
	d.sendAsyncWithOpts(userID, "", 0, sendOptions{Group: "Aclex 录制"}, func(c Config) bool {
		return c.NotifyRecordingStarted
	}, func(c Config) string {
		return FormatRecordingStarted(ev, c.Timezone)
	})
}

func (d *Dispatcher) NotifyRecordingCompleted(userID string, ev RecordingCompletedEvent) {
	d.sendAsyncWithOpts(userID, "", 0, sendOptions{CoverPath: ev.CoverPath, Group: "Aclex 录制"}, func(c Config) bool {
		return c.NotifyRecordingComplete
	}, func(c Config) string {
		return FormatRecordingCompleted(ev, c.Timezone)
	})
}

func (d *Dispatcher) NotifyLiveOnline(userID string, ev LiveOnlineEvent) {
	d.sendAsyncWithOpts(userID, "", 0, sendOptions{Group: "Aclex 直播"}, func(c Config) bool {
		return c.NotifyLiveOnline
	}, func(c Config) string {
		return FormatLiveOnline(ev, c.Timezone)
	})
}

func (d *Dispatcher) NotifyCookieExpired(userID string, ev CookieExpiredEvent) {
	platform := strings.ToLower(strings.TrimSpace(ev.PlatformCode))
	// Platforms that do not require Cookies only alert when an active configured
	// cookie was explicitly detected as expired/invalid (ForceAlert == true).
	if !ev.ForceAlert && !IsPlatformCookieRequired(platform) {
		return
	}
	dedupeKey := fmt.Sprintf("cookie:%s:%s", userID, platform)
	d.sendAsyncWithOpts(userID, dedupeKey, 6*time.Hour, sendOptions{Group: "Aclex Cookie"}, func(c Config) bool {
		return c.NotifyCookieExpired
	}, func(c Config) string {
		return FormatCookieExpired(ev, c.Timezone)
	})
}

func (d *Dispatcher) NotifySecurityAlert(userID string, ev SecurityAlertEvent) {
	d.sendAsyncWithOpts(userID, "", 0, sendOptions{Urgent: true, Group: "Aclex 安全"}, func(c Config) bool {
		return c.NotifySecurityAlert
	}, func(c Config) string {
		return FormatSecurityAlert(ev, c.Timezone)
	})
}

func (d *Dispatcher) ClearCookieExpiredCooldown(ctx context.Context, userID, platformCode string) {
	platform := strings.ToLower(strings.TrimSpace(platformCode))
	d.ClearDedupe(ctx, fmt.Sprintf("cookie:%s:%s", userID, platform))
}

func (d *Dispatcher) NotifyParseSaved(userID string, ev ParseSavedEvent) {
	d.sendAsyncWithOpts(userID, "", 0, sendOptions{Group: "Aclex 解析"}, func(c Config) bool {
		return c.NotifyParseSaved
	}, func(c Config) string {
		return FormatParseSaved(ev, c.Timezone)
	})
}

// UserWithConfig pairs a user row with their parsed notification Config and Webhook URL.
type UserWithConfig struct {
	UserID     string
	Role       string
	Config     Config
	WebhookURL string
}

// ListTelegramEnabledUsers returns all users who have at least one active notification channel
// (Telegram, Bark, or formatted chat Webhook).
func (d *Dispatcher) ListTelegramEnabledUsers(ctx context.Context) ([]UserWithConfig, error) {
	if d == nil || d.DB == nil || d.DB.Pool == nil {
		return nil, nil
	}
	rows, err := d.DB.Pool.Query(ctx, `
		SELECT u.id::text, u.role, us.preferences, us.webhook_url
		FROM users u
		JOIN user_settings us ON us.user_id = u.id
		WHERE COALESCE((us.preferences->>'telegram_enabled')::boolean, false) = true
		   OR COALESCE((us.preferences->>'bark_enabled')::boolean, false) = true
		   OR (
		       us.webhook_url IS NOT NULL AND us.webhook_url <> ''
		       AND COALESCE(us.preferences->>'webhook_format', 'generic') NOT IN ('', 'generic')
		   )
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	encKey := ""
	if d.Cfg != nil {
		encKey = d.Cfg.CredentialEncryptionKey
	}
	var out []UserWithConfig
	for rows.Next() {
		var uid, role string
		var prefsRaw json.RawMessage
		var wh *string
		if err := rows.Scan(&uid, &role, &prefsRaw, &wh); err != nil {
			continue
		}
		var prefs map[string]any
		if len(prefsRaw) > 0 {
			_ = json.Unmarshal(prefsRaw, &prefs)
		}
		cfg := ParseConfig(prefs, encKey)
		whStr := ""
		if wh != nil {
			whStr = strings.TrimSpace(*wh)
		}
		hasFormattedWH := whStr != "" && cfg.WebhookFormat != "" && cfg.WebhookFormat != "generic"
		if cfg.AnyChannelActive() || hasFormattedWH {
			out = append(out, UserWithConfig{UserID: uid, Role: role, Config: cfg, WebhookURL: whStr})
		}
	}
	return out, rows.Err()
}

// NotifySystemAlertAdmins sends a system/node/disk alert to every admin user who enabled system alerts.
func (d *Dispatcher) NotifySystemAlertAdmins(ctx context.Context, dedupeKey string, cooldown time.Duration, build func(Config) string) {
	users, err := d.ListTelegramEnabledUsers(ctx)
	if err != nil || len(users) == 0 {
		return
	}
	for _, u := range users {
		if u.Role != "admin" || !u.Config.NotifySystemAlert {
			continue
		}
		key := ""
		if dedupeKey != "" {
			key = "sys:" + u.UserID + ":" + dedupeKey
		}
		if key != "" && !d.acquireDedupe(ctx, key, cooldown) {
			continue
		}
		msg := build(u.Config)
		_ = d.deliverToChannels(ctx, u.UserID, u.Config, u.WebhookURL, msg, sendOptions{Urgent: true, Group: "Aclex 系统"})
	}
}

// BuildDailySummary collects today's statistics (in the user's timezone) for daily summary notification.
func (d *Dispatcher) BuildDailySummary(ctx context.Context, userID, tz string, isAdmin bool, storageRoot string) (DailySummaryEvent, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	nowLocal := time.Now().In(loc)
	dayStart := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	dayEnd := dayStart.Add(24 * time.Hour)

	ev := DailySummaryEvent{
		DateLabel: nowLocal.Format("2006-01-02"),
	}

	// Recording stats for today
	_ = d.DB.Pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE status = 'completed'),
			COUNT(*) FILTER (WHERE status IN ('failed', 'interrupted')),
			COALESCE(SUM(duration_seconds) FILTER (WHERE status = 'completed'), 0),
			COALESCE(SUM(file_size_bytes) FILTER (WHERE status = 'completed'), 0)
		FROM recording_sessions
		WHERE user_id = $1::uuid
		  AND COALESCE(ended_at, updated_at, created_at) >= $2
		  AND COALESCE(ended_at, updated_at, created_at) < $3
	`, userID, dayStart.UTC(), dayEnd.UTC()).Scan(
		&ev.RecCompleted, &ev.RecFailed, &ev.RecTotalDurationSec, &ev.RecTotalSizeBytes,
	)

	// Currently active recordings (exclude finalizing chunks where ended_at IS NOT NULL)
	_ = d.DB.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM recording_sessions
		WHERE user_id = $1::uuid AND status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL
	`, userID).Scan(&ev.RecActive)

	// Uploads finished/failed today
	_ = d.DB.Pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE upload_status = 'synced'),
			COUNT(*) FILTER (WHERE upload_status = 'upload_failed' AND COALESCE((metadata->'upload'->>'canceled')::boolean, false) = false),
			COALESCE(SUM(file_size_bytes) FILTER (WHERE upload_status = 'synced'), 0)
		FROM media_files
		WHERE user_id = $1::uuid
		  AND upload_status IN ('synced', 'upload_failed')
		  AND updated_at >= $2 AND updated_at < $3
	`, userID, dayStart.UTC(), dayEnd.UTC()).Scan(
		&ev.UploadSucceeded, &ev.UploadFailed, &ev.UploadTotalSizeBytes,
	)

	// Parsed/downloaded media files created today
	_ = d.DB.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM media_files
		WHERE user_id = $1::uuid AND source_type = 'download'
		  AND created_at >= $2 AND created_at < $3
	`, userID, dayStart.UTC(), dayEnd.UTC()).Scan(&ev.ParseSavedCount)

	// Live rooms overview
	_ = d.DB.Pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE monitor_enabled = TRUE),
			COUNT(*) FILTER (WHERE monitor_enabled = TRUE AND live_status = 'live')
		FROM live_rooms
		WHERE user_id = $1::uuid
	`, userID).Scan(&ev.MonitoredRooms, &ev.LiveRoomsNow)

	// Degraded platforms with user credentials (cookie-required platforms or
	// optional platforms whose saved cookie explicitly reported a cookie error)
	rows, err := d.DB.Pool.Query(ctx, `
		SELECT DISTINCT p.code, COALESCE(p.last_error, '')
		FROM platforms p
		JOIN platform_credentials pc ON pc.platform_id = p.id
		WHERE pc.user_id = $1::uuid AND pc.is_active = TRUE
		  AND p.health_status = 'degraded'
		ORDER BY p.code ASC
	`, userID)
	if err == nil {
		for rows.Next() {
			var code, lastErr string
			if rows.Scan(&code, &lastErr) == nil && code != "" && (IsPlatformCookieRequired(code) || IsCookieErrorText(lastErr)) {
				ev.ExpiredCookiePlats = append(ev.ExpiredCookiePlats, code)
			}
		}
		rows.Close()
	}

	if isAdmin && strings.TrimSpace(storageRoot) != "" {
		if stats, sErr := CheckDiskSpace(storageRoot); sErr == nil {
			ev.Disk = &stats
		}
	}
	return ev, nil
}

// SendDailySummaryNow immediately generates and delivers today's summary for userID.
func (d *Dispatcher) SendDailySummaryNow(ctx context.Context, userID string, isAdmin bool, storageRoot string) (DailySummaryEvent, error) {
	cfg, err := d.LoadUserConfig(ctx, userID)
	if err != nil {
		return DailySummaryEvent{}, errors.New("读取 Telegram 设置失败")
	}
	if !cfg.Configured() {
		return DailySummaryEvent{}, errors.New("请先配置并保存 Telegram Bot Token 和 Chat ID")
	}
	ev, err := d.BuildDailySummary(ctx, userID, cfg.Timezone, isAdmin, storageRoot)
	if err != nil {
		return DailySummaryEvent{}, err
	}
	msg := FormatDailySummary(ev, cfg.Timezone)
	if err := SendTelegramMessage(ctx, d.HTTPClient, cfg, d.allowPrivate(), msg); err != nil {
		return ev, err
	}
	return ev, nil
}

// CheckAndSendScheduledDailySummaries sends daily summaries for all users whose
// configured local HH:MM has been reached today and hasn't been sent yet.
func (d *Dispatcher) CheckAndSendScheduledDailySummaries(ctx context.Context, storageRoot string) {
	users, err := d.ListTelegramEnabledUsers(ctx)
	if err != nil || len(users) == 0 {
		return
	}
	for _, u := range users {
		if !u.Config.NotifyDailySummary {
			continue
		}
		loc, lErr := time.LoadLocation(u.Config.Timezone)
		if lErr != nil || loc == nil {
			loc = time.FixedZone("CST", 8*3600)
		}
		nowLocal := time.Now().In(loc)
		targetTime := u.Config.DailySummaryTime
		if targetTime == "" {
			targetTime = DefaultDailyTime
		}
		parts := strings.Split(targetTime, ":")
		if len(parts) != 2 {
			continue
		}
		var targetH, targetM int
		_, _ = fmt.Sscanf(targetTime, "%d:%d", &targetH, &targetM)
		nowMins := nowLocal.Hour()*60 + nowLocal.Minute()
		targetMins := targetH*60 + targetM
		// Trigger within a 30-minute window starting at the scheduled time,
		// so enabling daily summary late at night won't unexpectedly fire immediately
		// unless we're near the scheduled window.
		if nowMins < targetMins || nowMins > targetMins+30 {
			continue
		}
		dateKey := nowLocal.Format("2006-01-02")
		dedupeKey := fmt.Sprintf("daily:%s:%s", u.UserID, dateKey)
		if !d.acquireDedupe(ctx, dedupeKey, 36*time.Hour) {
			continue
		}
		ev, bErr := d.BuildDailySummary(ctx, u.UserID, u.Config.Timezone, u.Role == "admin", storageRoot)
		if bErr != nil {
			d.ClearDedupe(ctx, dedupeKey)
			continue
		}
		msg := FormatDailySummary(ev, u.Config.Timezone)
		if sErr := d.deliverToChannels(ctx, u.UserID, u.Config, u.WebhookURL, msg, sendOptions{Group: "Aclex 每日汇总"}); sErr != nil {
			d.ClearDedupe(ctx, dedupeKey)
			if d.Logger != nil {
				d.Logger.Warn("scheduled daily summary failed", "user_id", u.UserID, "error", sErr.Error())
			}
		} else if d.Logger != nil {
			d.Logger.Info("sent scheduled daily summary", "user_id", u.UserID, "date", dateKey)
		}
	}
}
