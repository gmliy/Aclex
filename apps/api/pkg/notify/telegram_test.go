package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEncryptDecryptAndParseConfig(t *testing.T) {
	hexKey := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	token := "123456789:AAH_test_secret_token_value"
	enc, err := EncryptSecret(hexKey, token)
	if err != nil {
		t.Fatalf("EncryptSecret failed: %v", err)
	}
	if strings.Contains(enc, token) {
		t.Fatalf("encrypted output leaked plaintext token")
	}

	prefs := map[string]any{
		"telegram_enabled":               true,
		"telegram_bot_token_enc":         enc,
		"telegram_chat_id":               "-1001234567890",
		"telegram_thread_id":             "42",
		"telegram_api_base":              "https://tg-proxy.example.com/",
		"telegram_silent":                true,
		"tg_notify_task_failed":          true,
		"tg_notify_upload_completed":     true,
		"tg_notify_recording_started":    true,
		"tg_notify_recording_completed":  false,
		"tg_notify_live_online":          true,
		"tg_notify_cookie_expired":       false,
		"tg_notify_system_alert":         true,
		"tg_notify_daily_summary":        true,
		"tg_notify_parse_saved":          true,
		"tg_daily_summary_time":          "23:30",
		"tg_disk_alert_threshold_gb":     float64(10),
		"tg_disk_alert_threshold_pct":    float64(85),
		"tg_cookie_check_interval_hours": float64(12),
	}

	cfg := ParseConfig(prefs, hexKey)
	if !cfg.Active() {
		t.Fatalf("expected cfg.Active() == true")
	}
	if cfg.BotToken != token || !cfg.HasBotToken {
		t.Fatalf("unexpected token decryption: got %q has=%v", cfg.BotToken, cfg.HasBotToken)
	}
	if cfg.APIBase != "https://tg-proxy.example.com" {
		t.Fatalf("expected trailing slash trimmed, got %q", cfg.APIBase)
	}
	if !cfg.NotifyRecordingStarted || cfg.NotifyRecordingComplete || cfg.NotifyCookieExpired || !cfg.NotifyLiveOnline || !cfg.NotifyParseSaved {
		t.Fatalf("toggle mismatch: %+v", cfg)
	}
	if cfg.DailySummaryTime != "23:30" || cfg.DiskAlertThresholdGB != 10 || cfg.DiskAlertThresholdPct != 85 || cfg.CookieCheckIntervalHrs != 12 {
		t.Fatalf("schedule/threshold mismatch: %+v", cfg)
	}
}

func TestDefaultConfigSafeDefaults(t *testing.T) {
	cfg := ParseConfig(nil, "")
	if cfg.Enabled {
		t.Fatalf("expected disabled by default")
	}
	if !cfg.NotifyTaskFailed || !cfg.NotifyUploadCompleted || !cfg.NotifyCookieExpired || !cfg.NotifySystemAlert || !cfg.NotifyDailySummary {
		t.Fatalf("expected core alerts enabled by default: %+v", cfg)
	}
	if cfg.NotifyRecordingStarted || cfg.NotifyRecordingComplete || cfg.NotifyLiveOnline || cfg.NotifyParseSaved {
		t.Fatalf("expected noisy/optional alerts disabled by default: %+v", cfg)
	}
}

func TestValidationHelpers(t *testing.T) {
	if err := ValidateBotToken("123456:ABCdef_123"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if err := ValidateBotToken("notoken"); err == nil {
		t.Fatalf("invalid token accepted")
	}
	if err := ValidateBotToken("123:abc/../../evil"); err == nil {
		t.Fatalf("path traversal token accepted")
	}
	if err := ValidateChatID("-1001234567890"); err != nil {
		t.Fatalf("valid chat id rejected: %v", err)
	}
	if err := ValidateChatID("@my_channel"); err != nil {
		t.Fatalf("valid channel username rejected: %v", err)
	}
	if err := ValidateChatID("invalid chat"); err == nil {
		t.Fatalf("invalid chat id accepted")
	}
	if got, err := ValidateDailyTime("9:5"); err != nil || got != "09:05" {
		t.Fatalf("ValidateDailyTime(9:5) = %q, %v", got, err)
	}
	if _, err := ValidateDailyTime("25:00"); err == nil {
		t.Fatalf("invalid daily time accepted")
	}
	if got, err := ValidateThreadID("123"); err != nil || got != "123" {
		t.Fatalf("ValidateThreadID failed: %q, %v", got, err)
	}
	if _, err := ValidateThreadID("-5"); err == nil {
		t.Fatalf("negative thread id accepted")
	}
	if _, err := ValidateAPIBase(context.Background(), "http://127.0.0.1:8080", false); err == nil {
		t.Fatalf("loopback API base should be blocked when allowPrivate=false")
	}
}

func TestSendTelegramMessageSuccessAndErrorRedaction(t *testing.T) {
	token := "999888777:SECRET_TOKEN_XYZ"
	var gotPath string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BotToken = token
	cfg.ChatID = "-100999"
	cfg.ThreadID = "77"
	cfg.APIBase = srv.URL
	cfg.Silent = true

	err := SendTelegramMessage(context.Background(), srv.Client(), cfg, true, "<b>hello</b>")
	if err != nil {
		t.Fatalf("SendTelegramMessage failed: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/sendMessage") {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotBody["chat_id"] != "-100999" || gotBody["parse_mode"] != "HTML" || gotBody["disable_notification"] != true {
		t.Fatalf("unexpected payload: %+v", gotBody)
	}
	if tid, ok := gotBody["message_thread_id"].(float64); !ok || int(tid) != 77 {
		t.Fatalf("expected message_thread_id=77, got %v", gotBody["message_thread_id"])
	}

	// Error case must never leak Bot Token.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized for ` + token + `"}`))
	}))
	defer errSrv.Close()
	cfg.APIBase = errSrv.URL
	err = SendTelegramMessage(context.Background(), errSrv.Client(), cfg, true, "test")
	if err == nil {
		t.Fatalf("expected error on 401")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("bot token leaked in error: %v", err)
	}
}

func TestFormattersEscapeHTML(t *testing.T) {
	msg := FormatTaskFailed(TaskFailedEvent{
		StreamerName: "<script>alert(1)</script>",
		PlatformCode: "douyin",
		Stage:        "转存/上传 (OpenList)",
		Reason:       "HTTP 502 & timeout",
	}, DefaultTimezone)
	if strings.Contains(msg, "<script>") {
		t.Fatalf("HTML not escaped: %s", msg)
	}
	if !strings.Contains(msg, "抖音") || !strings.Contains(msg, "转存/上传") {
		t.Fatalf("missing expected fields: %s", msg)
	}

	upMsg := FormatUploadCompleted(UploadCompletedEvent{
		StreamerName:    "主播A",
		PlatformCode:    "bilibili",
		SourceType:      "recording",
		DurationSeconds: 3725,
		FileSizeBytes:   1500 * 1024 * 1024,
		Provider:        "openlist",
		RemotePath:      "/录播/a.mp4",
		DeleteLocal:     true,
	}, DefaultTimezone)
	if !strings.Contains(upMsg, "录制 → 合并 → 上传") || !strings.Contains(upMsg, "1小时2分5秒") || !strings.Contains(upMsg, "GB") {
		t.Fatalf("unexpected upload completed message: %s", upMsg)
	}

	sumMsg := FormatDailySummary(DailySummaryEvent{
		DateLabel:            "2026-12-18",
		RecCompleted:         5,
		RecFailed:            1,
		RecTotalSizeBytes:    12 * 1024 * 1024 * 1024,
		UploadSucceeded:      5,
		UploadFailed:         0,
		MonitoredRooms:       8,
		LiveRoomsNow:         2,
		ExpiredCookiePlats:   []string{"douyin", "bilibili"},
		Disk:                 &DiskStats{TotalBytes: 100 << 30, FreeBytes: 20 << 30, UsedBytes: 80 << 30, UsedPct: 80},
	}, DefaultTimezone)
	if !strings.Contains(sumMsg, "完成 <b>5</b> 场") || !strings.Contains(sumMsg, "失败 <b>1</b> 场") || !strings.Contains(sumMsg, "抖音、Bilibili") {
		t.Fatalf("unexpected daily summary: %s", sumMsg)
	}

	wMsg := FormatWorkerAlert(WorkerAlertEvent{
		WorkerID:   "recorder-1",
		WorkerType: "recorder",
		Hostname:   "host-a",
		Recovered:  false,
		LastSeen:   time.Now().Add(-5 * time.Minute),
	}, DefaultTimezone)
	if !strings.Contains(wMsg, "录制器") || !strings.Contains(wMsg, "recorder-1") {
		t.Fatalf("unexpected worker alert: %s", wMsg)
	}

	if !IsCookieErrorText("抖音 Cookie 已失效，请重新导入") {
		t.Fatalf("expected cookie error detected")
	}
	if IsCookieErrorText("network connection reset by peer") {
		t.Fatalf("false positive on non-cookie error")
	}
}

func TestV040QuietHoursRetryBarkAndFormattedWebhooks(t *testing.T) {
	// Platform display names include huya.
	if PlatformDisplayName("huya") != "虎牙" {
		t.Fatalf("missing huya platform display name")
	}

	// Quiet hours overnight (23:00 - 08:00) and daytime (13:00 - 15:00).
	cfg := DefaultConfig()
	cfg.QuietEnabled = true
	cfg.QuietStart = "23:00"
	cfg.QuietEnd = "08:00"
	cfg.Timezone = "UTC"
	if !cfg.InQuietHours(time.Date(2026, 12, 27, 23, 30, 0, 0, time.UTC)) {
		t.Fatalf("23:30 should be inside overnight quiet hours")
	}
	if !cfg.InQuietHours(time.Date(2026, 12, 27, 3, 15, 0, 0, time.UTC)) {
		t.Fatalf("03:15 should be inside overnight quiet hours")
	}
	if cfg.InQuietHours(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("12:00 should be outside overnight quiet hours")
	}

	// Telegram retry succeeds on 2nd attempt after transient 502.
	attempts := 0
	retrySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Gateway"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":2}}`))
	}))
	defer retrySrv.Close()
	cfg.BotToken = "123456:ABCDEF_valid_token"
	cfg.ChatID = "12345"
	cfg.APIBase = retrySrv.URL
	if err := SendTelegramMessage(context.Background(), retrySrv.Client(), cfg, true, "<b>retry test</b>"); err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}

	// PlainTextFromHTML + formatted webhook serializers.
	title, body := PlainTextFromHTML("🎬 <b>录制完成</b>\n<blockquote>主播 A &amp; B</blockquote>")
	if title != "🎬 录制完成" || body != "主播 A & B" {
		t.Fatalf("unexpected plain text: title=%q body=%q", title, body)
	}
	for _, fmtName := range []string{"discord", "feishu", "wecom", "dingtalk", "ntfy", "generic"} {
		ct, raw, _, err := BuildFormattedWebhookPayload(fmtName, title, body, nil)
		if err != nil || len(raw) == 0 || ct == "" {
			t.Fatalf("format %s failed: err=%v ct=%q len=%d", fmtName, err, ct, len(raw))
		}
	}
	if err := ValidateBarkDeviceKey("abcDEF123456"); err != nil {
		t.Fatalf("valid bark device key rejected: %v", err)
	}
	if err := ValidateBarkDeviceKey("bad/key"); err == nil {
		t.Fatalf("invalid bark device key accepted")
	}
}
