package notify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gmliy/aclex/apps/api/pkg/security"
)

const (
	DefaultTelegramAPIBase = "https://api.telegram.org"
	DefaultBarkServerURL   = "https://api.day.app"
	DefaultDailyTime       = "22:00"
	DefaultQuietStart      = "23:00"
	DefaultQuietEnd        = "08:00"
	DefaultTimezone        = "Asia/Shanghai"
	DefaultDiskAlertGB     = 5
	DefaultDiskAlertPct    = 90
	DefaultCookieCheckHrs  = 8
)

// Config holds a user's notification configuration (Telegram, Bark, Webhook format) and granular switches.
type Config struct {
	Enabled                 bool
	BotToken                string // decrypted, memory only; never logged or returned
	HasBotToken             bool
	ChatID                  string
	ThreadID                string // optional message_thread_id for forum supergroups
	APIBase                 string // defaults to https://api.telegram.org
	Silent                  bool   // disable_notification
	SendCoverPhoto          bool   // default true: attach local cover JPEG on recording/upload completion
	BotInteractive          bool   // default false: enable two-way Telegram Bot command polling
	QuietEnabled            bool   // default false: mute non-urgent notifications during quiet hours
	QuietStart              string // HH:MM in Timezone, default 23:00
	QuietEnd                string // HH:MM in Timezone, default 08:00
	BarkEnabled             bool   // default false: push notifications via Bark
	BarkServerURL           string // defaults to https://api.day.app
	BarkDeviceKey           string // decrypted, memory only; never logged or returned
	HasBarkDeviceKey        bool
	WebhookFormat           string // generic | discord | feishu | wecom | dingtalk | ntfy
	NotifyTaskFailed        bool   // default true: recording error, merge/transcode failure, upload failure
	NotifyUploadCompleted   bool   // default true: full pipeline (record -> merge -> upload) or manual upload done
	NotifyRecordingStarted  bool   // default false: stream recording actually started
	NotifyRecordingComplete bool   // default false: local recording + merge finished
	NotifyLiveOnline        bool   // default false: monitored room transitioned to live
	NotifyCookieExpired     bool   // default true: cookie expired/invalid detected
	NotifySystemAlert       bool   // default true: recorder/worker down & low disk space
	NotifyDailySummary      bool   // default true: scheduled daily summary
	NotifySecurityAlert     bool   // default true: admin login, password change, API key creation
	NotifyParseSaved        bool   // default false: parsed video/image saved
	DailySummaryTime        string // HH:MM in Timezone, default 22:00
	Timezone                string // IANA tz, default Asia/Shanghai
	DiskAlertThresholdGB    int    // alert when free space < N GB (0 = disabled), default 5
	DiskAlertThresholdPct   int    // alert when used % >= N% (0 = disabled), default 90
	CookieCheckIntervalHrs  int    // periodic background cookie check hours (0 = disabled), default 8
}

func DefaultConfig() Config {
	return Config{
		Enabled:                 false,
		APIBase:                 DefaultTelegramAPIBase,
		SendCoverPhoto:          true,
		BotInteractive:          false,
		QuietEnabled:            false,
		QuietStart:              DefaultQuietStart,
		QuietEnd:                DefaultQuietEnd,
		BarkEnabled:             false,
		BarkServerURL:           DefaultBarkServerURL,
		WebhookFormat:           "generic",
		NotifyTaskFailed:        true,
		NotifyUploadCompleted:   true,
		NotifyRecordingStarted:  false,
		NotifyRecordingComplete: false,
		NotifyLiveOnline:        false,
		NotifyCookieExpired:     true,
		NotifySystemAlert:       true,
		NotifyDailySummary:      true,
		NotifySecurityAlert:     true,
		NotifyParseSaved:        false,
		DailySummaryTime:        DefaultDailyTime,
		Timezone:                DefaultTimezone,
		DiskAlertThresholdGB:    DefaultDiskAlertGB,
		DiskAlertThresholdPct:   DefaultDiskAlertPct,
		CookieCheckIntervalHrs:  DefaultCookieCheckHrs,
	}
}

func (c Config) Configured() bool {
	return strings.TrimSpace(c.BotToken) != "" && strings.TrimSpace(c.ChatID) != ""
}

func (c Config) Active() bool {
	return c.Enabled && c.Configured()
}

func (c Config) BarkConfigured() bool {
	return strings.TrimSpace(c.BarkDeviceKey) != ""
}

func (c Config) BarkActive() bool {
	return c.BarkEnabled && c.BarkConfigured()
}

func (c Config) AnyChannelActive() bool {
	return c.Active() || c.BarkActive()
}

// InQuietHours reports whether now (evaluated in c.Timezone) falls inside
// the configured quiet-hours window [QuietStart, QuietEnd).
func (c Config) InQuietHours(now time.Time) bool {
	if !c.QuietEnabled {
		return false
	}
	sh, sm, ok1 := parseHHMM(c.QuietStart)
	eh, em, ok2 := parseHHMM(c.QuietEnd)
	if !ok1 || !ok2 {
		return false
	}
	startMins := sh*60 + sm
	endMins := eh*60 + em
	if startMins == endMins {
		return false
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil || loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	localNow := now.In(loc)
	curMins := localNow.Hour()*60 + localNow.Minute()
	if startMins < endMins {
		return curMins >= startMins && curMins < endMins
	}
	// Overnight window (e.g. 23:00 -> 08:00)
	return curMins >= startMins || curMins < endMins
}

func parseHHMM(raw string) (int, int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

// EncryptSecret encrypts a secret string as base64(nonce || ciphertext) with AES-256-GCM.
func EncryptSecret(hexKey, plain string) (string, error) {
	ct, nonce, err := security.EncryptAESGCM(hexKey, []byte(plain))
	if err != nil {
		return "", err
	}
	blob := make([]byte, 0, len(nonce)+len(ct))
	blob = append(blob, nonce...)
	blob = append(blob, ct...)
	return base64.StdEncoding.EncodeToString(blob), nil
}

// DecryptSecret decrypts a base64(nonce || ciphertext) string produced by EncryptSecret.
func DecryptSecret(hexKey, encoded string) (string, error) {
	blob, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return "", err
	}
	const nonceSize = 12
	if len(blob) <= nonceSize {
		return "", errors.New("stored telegram token blob too short")
	}
	plain, err := security.DecryptAESGCM(hexKey, blob[nonceSize:], blob[:nonceSize])
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func readBoolDefault(prefs map[string]any, key string, def bool) bool {
	if prefs == nil {
		return def
	}
	raw, exists := prefs[key]
	if !exists || raw == nil {
		return def
	}
	if b, ok := raw.(bool); ok {
		return b
	}
	return def
}

func readStr(prefs map[string]any, key string) string {
	if prefs == nil {
		return ""
	}
	if v, ok := prefs[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func readIntDefault(prefs map[string]any, key string, def, minVal, maxVal int) int {
	if prefs == nil {
		return def
	}
	raw, exists := prefs[key]
	if !exists || raw == nil {
		return def
	}
	var v int
	switch n := raw.(type) {
	case float64:
		v = int(n)
	case int:
		v = n
	case int64:
		v = int(n)
	default:
		return def
	}
	if v < minVal {
		v = minVal
	}
	if v > maxVal {
		v = maxVal
	}
	return v
}

// ParseConfig parses Telegram settings from user_settings.preferences.
func ParseConfig(prefs map[string]any, encKey string) Config {
	cfg := DefaultConfig()
	if prefs == nil {
		return cfg
	}
	cfg.Enabled = readBoolDefault(prefs, "telegram_enabled", false)
	cfg.ChatID = readStr(prefs, "telegram_chat_id")
	cfg.ThreadID = readStr(prefs, "telegram_thread_id")
	if apiBase := readStr(prefs, "telegram_api_base"); apiBase != "" {
		cfg.APIBase = strings.TrimRight(apiBase, "/")
	}
	cfg.Silent = readBoolDefault(prefs, "telegram_silent", false)
	cfg.SendCoverPhoto = readBoolDefault(prefs, "tg_send_cover_photo", true)
	cfg.BotInteractive = readBoolDefault(prefs, "tg_bot_interactive_enabled", false)
	cfg.QuietEnabled = readBoolDefault(prefs, "notify_quiet_enabled", false)
	if qs := readStr(prefs, "notify_quiet_start"); qs != "" {
		if cleaned, err := ValidateDailyTime(qs); err == nil {
			cfg.QuietStart = cleaned
		}
	}
	if qe := readStr(prefs, "notify_quiet_end"); qe != "" {
		if cleaned, err := ValidateDailyTime(qe); err == nil {
			cfg.QuietEnd = cleaned
		}
	}
	cfg.BarkEnabled = readBoolDefault(prefs, "bark_enabled", false)
	if bs := readStr(prefs, "bark_server_url"); bs != "" {
		cfg.BarkServerURL = strings.TrimRight(bs, "/")
	}
	if enc := readStr(prefs, "bark_device_key_enc"); enc != "" {
		cfg.HasBarkDeviceKey = true
		if encKey != "" {
			if dec, err := DecryptSecret(encKey, enc); err == nil {
				cfg.BarkDeviceKey = strings.TrimSpace(dec)
			}
		}
	}
	if wf := strings.ToLower(readStr(prefs, "webhook_format")); wf != "" {
		if norm, err := ValidateWebhookFormat(wf); err == nil {
			cfg.WebhookFormat = norm
		}
	}
	if enc := readStr(prefs, "telegram_bot_token_enc"); enc != "" {
		cfg.HasBotToken = true
		if encKey != "" {
			if dec, err := DecryptSecret(encKey, enc); err == nil {
				cfg.BotToken = strings.TrimSpace(dec)
			}
		}
	}

	cfg.NotifyTaskFailed = readBoolDefault(prefs, "tg_notify_task_failed", true)
	cfg.NotifyUploadCompleted = readBoolDefault(prefs, "tg_notify_upload_completed", true)
	cfg.NotifyRecordingStarted = readBoolDefault(prefs, "tg_notify_recording_started", false)
	cfg.NotifyRecordingComplete = readBoolDefault(prefs, "tg_notify_recording_completed", false)
	cfg.NotifyLiveOnline = readBoolDefault(prefs, "tg_notify_live_online", false)
	cfg.NotifyCookieExpired = readBoolDefault(prefs, "tg_notify_cookie_expired", true)
	cfg.NotifySystemAlert = readBoolDefault(prefs, "tg_notify_system_alert", true)
	cfg.NotifyDailySummary = readBoolDefault(prefs, "tg_notify_daily_summary", true)
	cfg.NotifySecurityAlert = readBoolDefault(prefs, "tg_notify_security_alert", true)
	cfg.NotifyParseSaved = readBoolDefault(prefs, "tg_notify_parse_saved", false)

	if dt := readStr(prefs, "tg_daily_summary_time"); dt != "" {
		if cleaned, err := ValidateDailyTime(dt); err == nil {
			cfg.DailySummaryTime = cleaned
		}
	}
	if tz := readStr(prefs, "tg_timezone"); tz != "" {
		if _, err := time.LoadLocation(tz); err == nil {
			cfg.Timezone = tz
		}
	}
	cfg.DiskAlertThresholdGB = readIntDefault(prefs, "tg_disk_alert_threshold_gb", DefaultDiskAlertGB, 0, 10000)
	cfg.DiskAlertThresholdPct = readIntDefault(prefs, "tg_disk_alert_threshold_pct", DefaultDiskAlertPct, 0, 99)
	cfg.CookieCheckIntervalHrs = readIntDefault(prefs, "tg_cookie_check_interval_hours", DefaultCookieCheckHrs, 0, 168)
	return cfg
}

var botTokenRe = regexp.MustCompile(`^[0-9]{4,16}:[A-Za-z0-9_-]{8,128}$`)

func ValidateBotToken(token string) error {
	t := strings.TrimSpace(token)
	if t == "" {
		return errors.New("Telegram Bot Token 不能为空")
	}
	if !botTokenRe.MatchString(t) {
		return errors.New("Telegram Bot Token 格式无效（应形如 123456789:AAH...）")
	}
	return nil
}

func ValidateChatID(chatID string) error {
	c := strings.TrimSpace(chatID)
	if c == "" {
		return errors.New("Telegram Chat ID 不能为空")
	}
	if len(c) > 128 || strings.ContainsAny(c, " \t\r\n") {
		return errors.New("Telegram Chat ID 格式无效")
	}
	if strings.HasPrefix(c, "@") {
		if len(c) < 2 {
			return errors.New("Telegram 频道用户名无效")
		}
		return nil
	}
	if _, err := strconv.ParseInt(c, 10, 64); err != nil {
		return errors.New("Telegram Chat ID 须为数字 ID（如 123456789 或 -1001234567890）或 @频道名")
	}
	return nil
}

func ValidateThreadID(threadID string) (string, error) {
	t := strings.TrimSpace(threadID)
	if t == "" {
		return "", nil
	}
	n, err := strconv.Atoi(t)
	if err != nil || n <= 0 {
		return "", errors.New("Telegram Topic Thread ID 须为正整数")
	}
	return strconv.Itoa(n), nil
}

func ValidateDailyTime(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultDailyTime, nil
	}
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return "", errors.New("每日汇总时间格式无效，需为 HH:MM（如 22:00）")
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return "", errors.New("每日汇总时间超出范围，需为 00:00 ~ 23:59")
	}
	return fmt.Sprintf("%02d:%02d", h, m), nil
}

func ValidateAPIBase(ctx context.Context, raw string, allowPrivate bool) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return DefaultTelegramAPIBase, nil
	}
	if utf8.RuneCountInString(s) > 512 {
		return "", errors.New("Telegram API 地址过长")
	}
	parsed, err := url.Parse(s)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("Telegram API 地址无效，需为 http:// 或 https:// 开头的地址")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("Telegram API 地址不能包含认证信息或查询参数")
	}
	if !strings.EqualFold(s, DefaultTelegramAPIBase) {
		if _, err := security.ValidateExternalURL(ctx, s, allowPrivate); err != nil {
			return "", errors.New("Telegram API 地址未通过安全校验：" + err.Error())
		}
	}
	return s, nil
}

func sanitizeTokenErr(err error, token string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[REDACTED]")
	}
	return security.RedactText(msg)
}

// NewTelegramHTTPClient returns an HTTP client that disables redirects and
// validates resolved IPs before dialing when allowPrivate is false and no
// outbound proxy is configured.
func NewTelegramHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	useProxy := strings.TrimSpace(os.Getenv("HTTPS_PROXY")) != "" ||
		strings.TrimSpace(os.Getenv("https_proxy")) != "" ||
		strings.TrimSpace(os.Getenv("HTTP_PROXY")) != "" ||
		strings.TrimSpace(os.Getenv("http_proxy")) != "" ||
		strings.TrimSpace(os.Getenv("ALL_PROXY")) != "" ||
		strings.TrimSpace(os.Getenv("all_proxy")) != ""
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if allowPrivate || useProxy {
			return dialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if strings.Contains(host, "%") {
			return nil, security.ErrSSRFBlocked
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, security.ErrSSRFBlocked
		}
		for _, ipAddr := range ips {
			if security.IsBlockedIP(ipAddr.IP) {
				return nil, security.ErrSSRFBlocked
			}
		}
		var lastErr error
		for _, ipAddr := range ips {
			conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, security.ErrSSRFBlocked
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// SendTelegramMessage delivers an HTML-formatted message to Telegram Bot API.
func SendTelegramMessage(ctx context.Context, client *http.Client, cfg Config, allowPrivate bool, htmlText string) error {
	if err := ValidateBotToken(cfg.BotToken); err != nil {
		return err
	}
	if err := ValidateChatID(cfg.ChatID); err != nil {
		return err
	}
	apiBase, err := ValidateAPIBase(ctx, cfg.APIBase, allowPrivate)
	if err != nil {
		return err
	}
	if client == nil {
		client = NewTelegramHTTPClient(allowPrivate)
	}

	// Telegram limits sendMessage text to 4096 UTF-8 characters.
	if utf8.RuneCountInString(htmlText) > 3900 {
		runes := []rune(htmlText)
		htmlText = string(runes[:3900]) + "\n…"
	}

	payload := map[string]any{
		"chat_id":                  strings.TrimSpace(cfg.ChatID),
		"text":                     htmlText,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
		"disable_notification":     cfg.Silent,
	}
	if tid := strings.TrimSpace(cfg.ThreadID); tid != "" {
		if n, convErr := strconv.Atoi(tid); convErr == nil && n > 0 {
			payload["message_thread_id"] = n
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	cleanToken := strings.TrimSpace(cfg.BotToken)
	parsedBase, err := url.Parse(apiBase)
	if err != nil {
		return errors.New("Telegram API 地址无效")
	}
	reqURL := &url.URL{
		Scheme: parsedBase.Scheme,
		Host:   parsedBase.Host,
		Path:   strings.TrimRight(parsedBase.Path, "/") + "/bot" + url.PathEscape(cleanToken) + "/sendMessage",
	}

	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL.String(), bytes.NewReader(body))
		if err != nil {
			return errors.New(sanitizeTokenErr(err, cleanToken))
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Aclex-Telegram-Notifier")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = errors.New("Telegram 请求失败：" + sanitizeTokenErr(err, cleanToken))
			if attempt < maxAttempts && ctx.Err() == nil {
				backoff := time.Duration(1<<uint(attempt-1)) * time.Second
				select {
				case <-ctx.Done():
					return lastErr
				case <-time.After(backoff):
					continue
				}
			}
			return lastErr
		}
		respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()

		var tgResp struct {
			OK          bool   `json:"ok"`
			ErrorCode   int    `json:"error_code"`
			Description string `json:"description"`
			Parameters  struct {
				RetryAfter int `json:"retry_after"`
			} `json:"parameters"`
		}
		_ = json.Unmarshal(respBytes, &tgResp)
		if resp.StatusCode < 400 && tgResp.OK {
			return nil
		}
		desc := strings.TrimSpace(tgResp.Description)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		lastErr = fmt.Errorf("Telegram 推送失败：%s", sanitizeTokenErr(errors.New(desc), cfg.BotToken))
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if retryable && attempt < maxAttempts && ctx.Err() == nil {
			wait := time.Duration(1<<uint(attempt-1)) * time.Second
			if resp.StatusCode == http.StatusTooManyRequests && tgResp.Parameters.RetryAfter > 0 {
				ra := tgResp.Parameters.RetryAfter
				if ra > 10 {
					ra = 10
				}
				wait = time.Duration(ra) * time.Second
			}
			select {
			case <-ctx.Done():
				return lastErr
			case <-time.After(wait):
				continue
			}
		}
		return lastErr
	}
	return lastErr
}

// SendTelegramPhoto uploads a local cover image with an HTML caption via sendPhoto,
// falling back automatically to SendTelegramMessage if the photo is missing,
// oversized (>10MB), or rejected by Telegram.
func SendTelegramPhoto(ctx context.Context, client *http.Client, cfg Config, allowPrivate bool, photoPath, htmlCaption string) error {
	photoPath = strings.TrimSpace(photoPath)
	if photoPath == "" {
		return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
	}
	info, err := os.Stat(photoPath)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 10<<20 {
		return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
	}
	photoData, err := os.ReadFile(photoPath)
	if err != nil || len(photoData) == 0 {
		return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
	}
	if err := ValidateBotToken(cfg.BotToken); err != nil {
		return err
	}
	if err := ValidateChatID(cfg.ChatID); err != nil {
		return err
	}
	apiBase, err := ValidateAPIBase(ctx, cfg.APIBase, allowPrivate)
	if err != nil {
		return err
	}
	if client == nil {
		client = NewTelegramHTTPClient(allowPrivate)
	}

	// Telegram sendPhoto caption limit is 1024 characters; fall back to text message if longer.
	caption := htmlCaption
	if utf8.RuneCountInString(caption) > 1000 {
		return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("chat_id", strings.TrimSpace(cfg.ChatID))
	_ = mw.WriteField("caption", caption)
	_ = mw.WriteField("parse_mode", "HTML")
	if cfg.Silent {
		_ = mw.WriteField("disable_notification", "true")
	}
	if tid := strings.TrimSpace(cfg.ThreadID); tid != "" {
		if n, convErr := strconv.Atoi(tid); convErr == nil && n > 0 {
			_ = mw.WriteField("message_thread_id", strconv.Itoa(n))
		}
	}
	fname := filepath.Base(photoPath)
	if fname == "" || fname == "." || fname == "/" {
		fname = "cover.jpg"
	}
	part, err := mw.CreateFormFile("photo", fname)
	if err != nil {
		return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
	}
	if _, err := part.Write(photoData); err != nil {
		return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
	}
	_ = mw.Close()

	cleanToken := strings.TrimSpace(cfg.BotToken)
	parsedBase, err := url.Parse(apiBase)
	if err != nil {
		return errors.New("Telegram API 地址无效")
	}
	reqURL := &url.URL{
		Scheme: parsedBase.Scheme,
		Host:   parsedBase.Host,
		Path:   strings.TrimRight(parsedBase.Path, "/") + "/bot" + url.PathEscape(cleanToken) + "/sendPhoto",
	}

	bodyBytes := buf.Bytes()
	ct := mw.FormDataContentType()
	for attempt := 1; attempt <= 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL.String(), bytes.NewReader(bodyBytes))
		if err != nil {
			break
		}
		req.Header.Set("Content-Type", ct)
		req.Header.Set("User-Agent", "Aclex-Telegram-Notifier")
		resp, err := client.Do(req)
		if err != nil {
			if attempt < 2 && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					break
				case <-time.After(time.Second):
					continue
				}
			}
			break
		}
		respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
		var tgResp struct {
			OK bool `json:"ok"`
		}
		_ = json.Unmarshal(respBytes, &tgResp)
		if resp.StatusCode < 400 && tgResp.OK {
			return nil
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < 2 && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				break
			case <-time.After(time.Second):
				continue
			}
		}
		break
	}
	// Graceful fallback: deliver the full text notification so no alert is lost.
	return SendTelegramMessage(ctx, client, cfg, allowPrivate, htmlCaption)
}

// --- Formatting helpers ---

func esc(s string) string {
	return html.EscapeString(strings.TrimSpace(s))
}

func truncate(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func PlatformDisplayName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "douyin":
		return "抖音"
	case "kuaishou":
		return "快手"
	case "bilibili":
		return "Bilibili"
	case "huya":
		return "虎牙"
	case "douyu":
		return "斗鱼"
	case "huya":
		return "虎牙"
	case "yy":
		return "YY直播"
	case "netease_cc":
		return "网易CC"
	case "longzhu":
		return "龙珠"
	case "soop":
		return "SOOP"
	case "pandatv":
		return "PandaTV"
	case "inke":
		return "映客"
	case "huajiao":
		return "花椒"
	case "v6cn":
		return "六间房"
	case "jiuxiu":
		return "九秀"
	case "weibo":
		return "微博"
	case "xiaohongshu":
		return "小红书"
	case "pipixia":
		return "皮皮虾"
	case "youtube":
		return "YouTube"
	case "tiktok":
		return "TikTok"
	case "twitch":
		return "Twitch"
	case "twitter":
		return "X / Twitter"
	case "instagram":
		return "Instagram"
	case "pinterest":
		return "Pinterest"
	case "pixiv":
		return "Pixiv"
	default:
		if strings.TrimSpace(code) == "" {
			return "未知平台"
		}
		return strings.TrimSpace(code)
	}
}

func ProviderDisplayName(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "r2":
		return "Cloudflare R2"
	case "s3":
		return "S3 对象存储"
	case "openlist":
		return "OpenList 网盘"
	default:
		if strings.TrimSpace(provider) == "" {
			return "远程存储"
		}
		return strings.TrimSpace(provider)
	}
}

func FormatBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	return fmt.Sprintf("%.2f %s", float64(b)/float64(div), units[exp])
}

func FormatDuration(sec int64) string {
	if sec <= 0 {
		return "0秒"
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d小时%d分%d秒", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%d分%d秒", m, s)
	}
	return fmt.Sprintf("%d秒", s)
}

func nowStr(tz string) string {
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return time.Now().In(loc).Format("2006-01-02 15:04:05")
}

// IsPlatformCookieRequired reports whether the platform requires a valid
// user Cookie to function normally. Platforms that work without Cookies
// should never trigger Cookie expiration alerts or appear in daily Cookie
// anomaly summaries.
func IsPlatformCookieRequired(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "bilibili", "douyin", "kuaishou", "instagram", "twitter":
		return true
	default:
		return false
	}
}

// --- Event payloads & formatters ---

type TaskFailedEvent struct {
	StreamerName string
	PlatformCode string
	Stage        string // e.g. "直播录制", "转码/合并", "转存/上传 (OpenList)"
	Reason       string
	FileName     string
	DedupeKey    string
}

func FormatTaskFailed(ev TaskFailedEvent, tz string) string {
	name := strings.TrimSpace(ev.StreamerName)
	if name == "" {
		name = "未命名任务"
	}
	stage := strings.TrimSpace(ev.Stage)
	if stage == "" {
		stage = "任务执行"
	}
	reason := truncate(security.RedactText(ev.Reason), 300)
	if reason == "" {
		reason = "未知原因，请查看系统日志"
	}
	targetLine := esc(name)
	if ev.PlatformCode != "" {
		targetLine += "  ·  <b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>"
	}
	var b strings.Builder
	b.WriteString("🚨 <b>任务失败告警</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("👤 <b>目标</b>　" + targetLine + "\n")
	b.WriteString("📍 <b>阶段</b>　" + esc(stage) + "\n")
	if ev.FileName != "" {
		b.WriteString("📄 <b>文件</b>　<code>" + esc(truncate(ev.FileName, 120)) + "</code>\n")
	}
	b.WriteString("💬 <b>原因</b>　" + esc(reason))
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type UploadCompletedEvent struct {
	StreamerName    string
	PlatformCode    string
	SourceType      string // "recording" | "download"
	DurationSeconds int64
	FileSizeBytes   int64
	Provider        string
	RemotePath      string
	DeleteLocal     bool
	FileName        string
	CoverPath       string
}

func FormatUploadCompleted(ev UploadCompletedEvent, tz string) string {
	name := strings.TrimSpace(ev.StreamerName)
	if name == "" {
		name = strings.TrimSpace(ev.FileName)
	}
	if name == "" {
		name = "媒体文件"
	}
	heading := "✅ <b>转存/上传完成</b>"
	if ev.SourceType == "recording" {
		heading = "✅ <b>录播转存完成</b>\n<i>录制 → 合并 → 上传</i>"
	}
	targetLine := esc(name)
	if ev.PlatformCode != "" {
		targetLine += "  ·  <b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>"
	}
	storageLine := esc(ProviderDisplayName(ev.Provider))
	if ev.DeleteLocal {
		storageLine += "  ·  已清理本地"
	}
	var b strings.Builder
	b.WriteString(heading + "\n")
	b.WriteString("<blockquote>")
	b.WriteString("👤 <b>主播</b>　" + targetLine + "\n")
	if ev.DurationSeconds > 0 {
		b.WriteString("⏱ <b>时长</b>　" + esc(FormatDuration(ev.DurationSeconds)) + "　·　📦 <b>" + esc(FormatBytes(ev.FileSizeBytes)) + "</b>\n")
	} else {
		b.WriteString("📦 <b>大小</b>　<b>" + esc(FormatBytes(ev.FileSizeBytes)) + "</b>\n")
	}
	b.WriteString("☁️ <b>存储</b>　" + storageLine)
	if ev.RemotePath != "" {
		b.WriteString("\n📂 <code>" + esc(truncate(ev.RemotePath, 160)) + "</code>")
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type RecordingStartedEvent struct {
	StreamerName string
	PlatformCode string
	StreamTitle  string
	TriggerMode  string // auto / manual
}

func FormatRecordingStarted(ev RecordingStartedEvent, tz string) string {
	name := strings.TrimSpace(ev.StreamerName)
	if name == "" {
		name = "未知主播"
	}
	mode := "自动监控"
	if ev.TriggerMode == "manual" {
		mode = "手动触发"
	}
	targetLine := esc(name)
	if ev.PlatformCode != "" {
		targetLine += "  ·  <b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>"
	}
	var b strings.Builder
	b.WriteString("🔴 <b>开始录制</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("👤 <b>主播</b>　" + targetLine + "\n")
	if ev.StreamTitle != "" && ev.StreamTitle != name {
		b.WriteString("🏷 <b>标题</b>　" + esc(truncate(ev.StreamTitle, 120)) + "\n")
	}
	b.WriteString("⚡ <b>方式</b>　" + mode)
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type RecordingCompletedEvent struct {
	StreamerName    string
	PlatformCode    string
	DurationSeconds int64
	FileSizeBytes   int64
	FileName        string
	AutoUploading   bool
	CoverPath       string
}

func FormatRecordingCompleted(ev RecordingCompletedEvent, tz string) string {
	name := strings.TrimSpace(ev.StreamerName)
	if name == "" {
		name = "未知主播"
	}
	targetLine := esc(name)
	if ev.PlatformCode != "" {
		targetLine += "  ·  <b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>"
	}
	var b strings.Builder
	b.WriteString("🎬 <b>录制完成</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("👤 <b>主播</b>　" + targetLine + "\n")
	if ev.DurationSeconds > 0 {
		b.WriteString("⏱ <b>时长</b>　" + esc(FormatDuration(ev.DurationSeconds)) + "　·　📦 <b>" + esc(FormatBytes(ev.FileSizeBytes)) + "</b>")
	} else {
		b.WriteString("📦 <b>大小</b>　<b>" + esc(FormatBytes(ev.FileSizeBytes)) + "</b>")
	}
	if ev.FileName != "" {
		b.WriteString("\n📄 <code>" + esc(truncate(ev.FileName, 140)) + "</code>")
	}
	if ev.AutoUploading {
		b.WriteString("\n☁️ 正在自动转存到远程存储…")
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type LiveOnlineEvent struct {
	StreamerName string
	PlatformCode string
	StreamTitle  string
	AutoRecord   bool
}

func FormatLiveOnline(ev LiveOnlineEvent, tz string) string {
	name := strings.TrimSpace(ev.StreamerName)
	if name == "" {
		name = "未知主播"
	}
	targetLine := esc(name)
	if ev.PlatformCode != "" {
		targetLine += "  ·  <b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>"
	}
	var b strings.Builder
	b.WriteString("📡 <b>主播开播提醒</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("👤 <b>主播</b>　" + targetLine)
	if ev.StreamTitle != "" && ev.StreamTitle != name {
		b.WriteString("\n🏷 <b>标题</b>　" + esc(truncate(ev.StreamTitle, 120)))
	}
	if ev.AutoRecord {
		b.WriteString("\n🔴 已自动触发录制")
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type CookieExpiredEvent struct {
	PlatformCode string
	Account      string
	Reason       string
	Source       string // "定时巡检" / "健康检查" / "任务运行"
	ForceAlert   bool   // true when an active configured cookie on an optional platform explicitly expired
}

func FormatCookieExpired(ev CookieExpiredEvent, tz string) string {
	reason := truncate(security.RedactText(ev.Reason), 260)
	if reason == "" {
		reason = "登录态已过期或被平台风控，请重新导入 Cookie"
	}
	var b strings.Builder
	b.WriteString("🍪 <b>平台 Cookie 失效告警</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("🌐 <b>平台</b>　" + esc(PlatformDisplayName(ev.PlatformCode)) + " (<code>" + esc(ev.PlatformCode) + "</code>)\n")
	if ev.Account != "" {
		b.WriteString("👤 <b>账号</b>　" + esc(ev.Account) + "\n")
	}
	if ev.Source != "" {
		b.WriteString("🔍 <b>来源</b>　" + esc(ev.Source) + "\n")
	}
	b.WriteString("💬 <b>原因</b>　" + esc(reason) + "\n")
	b.WriteString("💡 请前往 Aclex → 平台管理 重新粘贴有效 Cookie")
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type WorkerAlertEvent struct {
	WorkerID   string
	WorkerType string
	Hostname   string
	Recovered  bool
	LastSeen   time.Time
}

func FormatWorkerAlert(ev WorkerAlertEvent, tz string) string {
	var b strings.Builder
	if ev.Recovered {
		b.WriteString("🟢 <b>工作节点已恢复</b>\n")
	} else {
		b.WriteString("⚠️ <b>录制器 / 节点异常告警</b>\n")
	}
	b.WriteString("<blockquote>")
	b.WriteString("🧩 <b>节点</b>　" + esc(ev.WorkerType) + " (<code>" + esc(ev.WorkerID) + "</code>)\n")
	if ev.Hostname != "" {
		b.WriteString("🖥 <b>主机</b>　<code>" + esc(ev.Hostname) + "</code>\n")
	}
	if ev.Recovered {
		b.WriteString("✅ 心跳已恢复正常")
	} else {
		b.WriteString("❌ 心跳超时失联，进程可能已退出或宿主机卡死")
		if !ev.LastSeen.IsZero() {
			loc, err := time.LoadLocation(tz)
			if err != nil {
				loc = time.FixedZone("CST", 8*3600)
			}
			b.WriteString("\n⏱ <b>最后心跳</b>　" + esc(ev.LastSeen.In(loc).Format("2006-01-02 15:04:05")))
		}
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type DiskAlertEvent struct {
	StoragePath string
	Stats       DiskStats
	ThresholdGB int
	ThresholdPc int
}

func FormatDiskAlert(ev DiskAlertEvent, tz string) string {
	var b strings.Builder
	b.WriteString("💾 <b>磁盘空间不足告警</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("📉 <b>可用</b>　<b>" + esc(FormatBytes(ev.Stats.FreeBytes)) + "</b>\n")
	b.WriteString("📊 <b>已用</b>　" + esc(fmt.Sprintf("%s / %s (%.1f%%)", FormatBytes(ev.Stats.UsedBytes), FormatBytes(ev.Stats.TotalBytes), ev.Stats.UsedPct)) + "\n")
	if ev.StoragePath != "" {
		b.WriteString("📁 <b>路径</b>　<code>" + esc(ev.StoragePath) + "</code>\n")
	}
	b.WriteString("💡 建议清理已转存的本地文件或开启「上传后删除本地副本」")
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type DailySummaryEvent struct {
	DateLabel            string
	RecCompleted         int
	RecFailed            int
	RecActive            int
	RecTotalDurationSec  int64
	RecTotalSizeBytes    int64
	UploadSucceeded      int
	UploadFailed         int
	UploadTotalSizeBytes int64
	ParseSavedCount      int
	MonitoredRooms       int
	LiveRoomsNow         int
	ExpiredCookiePlats   []string
	Disk                 *DiskStats
}

func FormatDailySummary(ev DailySummaryEvent, tz string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("📊 <b>Aclex 每日汇总</b>  ·  <code>%s</code>\n", esc(ev.DateLabel)))
	b.WriteString("<blockquote>")
	b.WriteString(fmt.Sprintf("🎬 <b>录制</b>　完成 <b>%d</b> 场 · 失败 <b>%d</b> 场", ev.RecCompleted, ev.RecFailed))
	if ev.RecActive > 0 {
		b.WriteString(fmt.Sprintf(" · 录制中 <b>%d</b>", ev.RecActive))
	}
	if ev.RecTotalSizeBytes > 0 || ev.RecTotalDurationSec > 0 {
		b.WriteString("\n　　　　共 <b>" + esc(FormatBytes(ev.RecTotalSizeBytes)) + "</b>")
		if ev.RecTotalDurationSec > 0 {
			b.WriteString(" · " + esc(FormatDuration(ev.RecTotalDurationSec)))
		}
	}
	b.WriteString(fmt.Sprintf("\n☁️ <b>转存</b>　成功 <b>%d</b> · 失败 <b>%d</b>", ev.UploadSucceeded, ev.UploadFailed))
	if ev.UploadTotalSizeBytes > 0 {
		b.WriteString(" · <b>" + esc(FormatBytes(ev.UploadTotalSizeBytes)) + "</b>")
	}
	if ev.ParseSavedCount > 0 {
		b.WriteString(fmt.Sprintf("\n📥 <b>解析</b>　新增 <b>%d</b> 个文件", ev.ParseSavedCount))
	}
	b.WriteString(fmt.Sprintf("\n📡 <b>监控</b>　开播 <b>%d</b> / 共 <b>%d</b> 房间", ev.LiveRoomsNow, ev.MonitoredRooms))
	if ev.Disk != nil && ev.Disk.TotalBytes > 0 {
		b.WriteString(fmt.Sprintf("\n💾 <b>磁盘</b>　剩余 <b>%s</b>（已用 %.1f%%）", esc(FormatBytes(ev.Disk.FreeBytes)), ev.Disk.UsedPct))
	}
	if len(ev.ExpiredCookiePlats) > 0 {
		labels := make([]string, 0, len(ev.ExpiredCookiePlats))
		for _, c := range ev.ExpiredCookiePlats {
			labels = append(labels, PlatformDisplayName(c))
		}
		b.WriteString("\n🍪 <b>Cookie 异常</b>　" + esc(strings.Join(labels, "、")))
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 统计时间 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type ParseSavedEvent struct {
	Title         string
	Author        string
	PlatformCode  string
	FileCount     int
	TotalBytes    int64
	TargetStorage string
}

func FormatParseSaved(ev ParseSavedEvent, tz string) string {
	title := strings.TrimSpace(ev.Title)
	if title == "" {
		title = "解析媒体"
	}
	var b strings.Builder
	b.WriteString("📥 <b>解析保存完成</b>\n")
	b.WriteString("<blockquote>")
	if ev.Author != "" {
		authorLine := esc(ev.Author)
		if ev.PlatformCode != "" {
			authorLine += "  ·  <b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>"
		}
		b.WriteString("👤 <b>作者</b>　" + authorLine + "\n")
	} else if ev.PlatformCode != "" {
		b.WriteString("🌐 <b>平台</b>　<b>" + esc(PlatformDisplayName(ev.PlatformCode)) + "</b>\n")
	}
	b.WriteString("🏷 <b>标题</b>　" + esc(truncate(title, 120)))
	if ev.FileCount > 1 {
		b.WriteString(fmt.Sprintf("\n🗂 <b>数量</b>　%d 个文件", ev.FileCount))
	}
	if ev.TotalBytes > 0 {
		b.WriteString("\n📦 <b>大小</b>　" + esc(FormatBytes(ev.TotalBytes)))
	}
	if ev.TargetStorage != "" {
		b.WriteString("\n☁️ <b>位置</b>　" + esc(ev.TargetStorage))
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

type SecurityAlertEvent struct {
	Action    string // e.g. "管理员登录", "修改密码", "创建 API 密钥"
	Username  string
	IP        string
	UserAgent string
	Detail    string
}

func FormatSecurityAlert(ev SecurityAlertEvent, tz string) string {
	action := strings.TrimSpace(ev.Action)
	if action == "" {
		action = "账号安全事件"
	}
	var b strings.Builder
	b.WriteString("🔐 <b>安全与登录提醒</b>\n")
	b.WriteString("<blockquote>")
	b.WriteString("📌 <b>事件</b>　" + esc(action) + "\n")
	if ev.Username != "" {
		b.WriteString("👤 <b>账号</b>　<code>" + esc(ev.Username) + "</code>\n")
	}
	if ev.IP != "" {
		b.WriteString("🌐 <b>来源 IP</b>　<code>" + esc(ev.IP) + "</code>\n")
	}
	if ev.Detail != "" {
		b.WriteString("📝 <b>详情</b>　" + esc(truncate(ev.Detail, 160)) + "\n")
	}
	if ev.UserAgent != "" {
		b.WriteString("💻 <b>设备</b>　<code>" + esc(truncate(ev.UserAgent, 100)) + "</code>")
	}
	b.WriteString("</blockquote>\n")
	b.WriteString("<i>🕒 " + esc(nowStr(tz)) + "</i>")
	return b.String()
}

func FormatTestMessage(appVersion, tz string) string {
	ver := strings.TrimSpace(appVersion)
	if ver == "" {
		ver = "unknown"
	}
	return fmt.Sprintf(
		"🔔 <b>Aclex 通知测试成功</b>\n"+
			"<blockquote>✅ Bot Token 与 Chat ID 配置正确，可以正常接收推送。\n"+
			"🏷 <b>版本</b>　<code>v%s</code></blockquote>\n"+
			"<i>🕒 %s</i>",
		esc(ver), esc(nowStr(tz)),
	)
}

// IsCookieErrorText heuristically detects whether an upstream error message
// indicates an expired, missing, or invalid platform Cookie / login session.
func IsCookieErrorText(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	if s == "" {
		return false
	}
	keywords := []string{
		"cookie 已失效",
		"cookie已失效",
		"cookie 过期",
		"cookie过期",
		"cookie 无效",
		"cookie无效",
		"cookie invalid",
		"cookie expired",
		"cookies expired",
		"login required",
		"sign in to confirm",
		"not logged in",
		"未登录",
		"登录态已过期",
		"请重新导入 cookie",
		"请重新登录",
		"重新导出",
	}
	for _, kw := range keywords {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}
