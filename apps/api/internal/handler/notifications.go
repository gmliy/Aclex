package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/response"
)

// TestTelegramNotification handles POST /api/v1/notifications/telegram/test so users
// can verify their Bot Token and Chat ID before or after saving settings.
// For SSRF safety, the request always uses the official Telegram API host unless
// an administrator has already saved a validated custom API base in settings.
func (s *Server) TestTelegramNotification(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	isAdmin := middleware.RoleFromContext(r.Context()) == "admin"
	var req struct {
		BotToken string `json:"bot_token"`
		ChatID   string `json:"chat_id"`
		ThreadID string `json:"thread_id"`
		Silent   *bool  `json:"silent"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && err != io.EOF {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	stored, err := s.Notifier.LoadUserConfig(ctx, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "读取 Telegram 配置失败")
		return
	}

	apiBase := notify.DefaultTelegramAPIBase
	if isAdmin && strings.TrimSpace(stored.APIBase) != "" {
		if cleanedBase, verr := notify.ValidateAPIBase(ctx, stored.APIBase, s.Cfg.AllowPrivateNetworkURLs); verr == nil {
			apiBase = cleanedBase
		}
	}

	token := strings.TrimSpace(req.BotToken)
	if token == "" {
		token = stored.BotToken
	}
	if err := notify.ValidateBotToken(token); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}
	chatID := firstNonEmpty(req.ChatID, stored.ChatID)
	if err := notify.ValidateChatID(chatID); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}
	threadRaw := strings.TrimSpace(req.ThreadID)
	if threadRaw == "" && req.ChatID == "" {
		threadRaw = stored.ThreadID
	}
	threadID, terr := notify.ValidateThreadID(threadRaw)
	if terr != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, terr.Error())
		return
	}

	silent := stored.Silent
	if req.Silent != nil {
		silent = *req.Silent
	}

	testCfg := stored
	testCfg.Enabled = true
	testCfg.BotToken = token
	testCfg.ChatID = chatID
	testCfg.ThreadID = threadID
	testCfg.APIBase = apiBase
	testCfg.Silent = silent

	msg := notify.FormatTestMessage(s.Cfg.AppVersion, testCfg.Timezone)
	if err := notify.SendTelegramMessage(ctx, s.WebhookClient, testCfg, s.Cfg.AllowPrivateNetworkURLs, msg); err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, err.Error())
		return
	}
	response.OK(w, map[string]any{
		"ok":      true,
		"message": "Telegram 测试消息已发送，请查收",
	})
}

// SendTelegramDailySummary handles POST /api/v1/notifications/telegram/daily-summary
// to let users trigger and preview today's summary on demand.
func (s *Server) SendTelegramDailySummary(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	isAdmin := middleware.RoleFromContext(r.Context()) == "admin"
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	summary, err := s.Notifier.SendDailySummaryNow(ctx, uid, isAdmin, s.Cfg.StorageRoot)
	if err != nil {
		status := http.StatusBadGateway
		code := response.CodeInternalError
		if strings.Contains(err.Error(), "请先配置") {
			status = http.StatusBadRequest
			code = response.CodeInvalidArgument
		}
		response.Error(w, status, code, err.Error())
		return
	}
	response.OK(w, map[string]any{
		"ok":      true,
		"message": "今日汇总已发送到 Telegram",
		"summary": summary,
	})
}

// TestBarkNotification handles POST /api/v1/notifications/bark/test.
func (s *Server) TestBarkNotification(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		ServerURL string `json:"bark_server_url"`
		DeviceKey string `json:"bark_device_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && err != io.EOF {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	stored, err := s.Notifier.LoadUserConfig(ctx, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "读取 Bark 配置失败")
		return
	}
	serverURL := firstNonEmpty(req.ServerURL, stored.BarkServerURL)
	if serverURL == "" {
		serverURL = notify.DefaultBarkServerURL
	}
	deviceKey := firstNonEmpty(req.DeviceKey, stored.BarkDeviceKey)
	if err := notify.ValidateBarkDeviceKey(deviceKey); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}
	cleanedServer, err := notify.ValidateBarkServerURL(ctx, serverURL, s.Cfg.AllowPrivateNetworkURLs)
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}
	testCfg := stored
	testCfg.BarkEnabled = true
	testCfg.BarkServerURL = cleanedServer
	testCfg.BarkDeviceKey = deviceKey

	body := "Bark 推送配置正确，可以正常接收 Aclex 通知（v" + s.Cfg.AppVersion + "）。"
	if err := notify.SendBarkNotification(ctx, s.WebhookClient, testCfg, s.Cfg.AllowPrivateNetworkURLs, "Aclex 通知测试成功", body, "Aclex", false); err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, err.Error())
		return
	}
	response.OK(w, map[string]any{
		"ok":      true,
		"message": "Bark 测试推送已发送，请查收",
	})
}

// TestWebhookNotification handles POST /api/v1/notifications/webhook/test.
func (s *Server) TestWebhookNotification(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		WebhookURL    string `json:"webhook_url"`
		WebhookFormat string `json:"webhook_format"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && err != io.EOF {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	storedCfg, storedURL, err := s.Notifier.LoadUserConfigWithWebhook(ctx, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "读取 Webhook 配置失败")
		return
	}
	targetURL := firstNonEmpty(req.WebhookURL, storedURL)
	if targetURL == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "请先填写 Webhook 地址")
		return
	}
	format := firstNonEmpty(req.WebhookFormat, storedCfg.WebhookFormat)
	normFmt, ferr := notify.ValidateWebhookFormat(format)
	if ferr != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, ferr.Error())
		return
	}
	genericPayload := map[string]any{
		"event":     "webhook.test",
		"task_type": "system",
		"status":    "ok",
		"version":   s.Cfg.AppVersion,
		"message":   "Aclex Webhook 测试通知",
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	if err := notify.SendFormattedWebhook(
		ctx,
		s.WebhookClient,
		targetURL,
		normFmt,
		s.Cfg.WebhookSigningSecret,
		s.Cfg.AppVersion,
		"🔔 Aclex Webhook 测试成功",
		"Webhook ("+normFmt+") 配置正确，版本 v"+s.Cfg.AppVersion,
		genericPayload,
		s.Cfg.AllowPrivateNetworkURLs,
	); err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, err.Error())
		return
	}
	response.OK(w, map[string]any{
		"ok":      true,
		"format":  normFmt,
		"message": "Webhook 测试消息已发送（格式：" + normFmt + "）",
	})
}

// InternalRecorderNotification receives recording lifecycle alerts from the
// least-privilege recorder service (which has no CREDENTIAL_ENCRYPTION_KEY)
// and dispatches them through the API's full notification dispatcher.
func (s *Server) InternalRecorderNotification(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EventType    string `json:"event_type"`
		UserID       string `json:"user_id"`
		SessionID    string `json:"session_id"`
		StreamerName string `json:"streamer_name"`
		PlatformCode string `json:"platform_code"`
		StreamTitle  string `json:"stream_title"`
		TriggerMode  string `json:"trigger_mode"`
		Stage        string `json:"stage"`
		Reason       string `json:"reason"`
		Source       string `json:"source"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	if !isValidUUID(req.UserID) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "valid user_id is required")
		return
	}
	if s.Notifier != nil {
		switch strings.ToLower(strings.TrimSpace(req.EventType)) {
		case "recording_started":
			s.Notifier.NotifyRecordingStarted(req.UserID, notify.RecordingStartedEvent{
				StreamerName: req.StreamerName,
				PlatformCode: req.PlatformCode,
				StreamTitle:  req.StreamTitle,
				TriggerMode:  req.TriggerMode,
			})
		case "task_failed":
			dedupeKey := ""
			if strings.TrimSpace(req.SessionID) != "" {
				dedupeKey = "rec:" + strings.TrimSpace(req.SessionID)
			}
			s.Notifier.NotifyTaskFailed(req.UserID, notify.TaskFailedEvent{
				StreamerName: req.StreamerName,
				PlatformCode: req.PlatformCode,
				Stage:        req.Stage,
				Reason:       req.Reason,
				DedupeKey:    dedupeKey,
			})
		case "cookie_expired":
			s.Notifier.NotifyCookieExpired(req.UserID, notify.CookieExpiredEvent{
				PlatformCode: req.PlatformCode,
				Reason:       req.Reason,
				Source:       firstNonEmpty(req.Source, "直播录制"),
				ForceAlert:   true,
			})
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "unsupported recorder notification event_type")
			return
		}
	}
	response.OK(w, map[string]any{"accepted": true})
}

func (s *Server) lookupMediaNotifyInfo(ctx context.Context, uid, mediaID string) (streamerName, platformCode, sourceType, fileName, coverAbsPath string, durationSec, fileSize int64) {
	if s == nil || s.DB == nil {
		return
	}
	var title, fName, sType string
	var pCode, author, recStreamer, coverRel *string
	var dur *float64
	err := s.DB.Pool.QueryRow(ctx, `
		SELECT mf.title, mf.file_name, mf.source_type, mf.platform_code,
		       mf.file_size_bytes, mf.duration_seconds,
		       NULLIF(mf.metadata->>'author', ''),
		       lr.streamer_name,
		       mf.cover_path
		FROM media_files mf
		LEFT JOIN recording_sessions rs ON mf.source_type IN ('recording', 'recording_snapshot') AND rs.id = mf.source_task_id
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE mf.id = $1::uuid AND mf.user_id = $2::uuid
	`, mediaID, uid).Scan(&title, &fName, &sType, &pCode, &fileSize, &dur, &author, &recStreamer, &coverRel)
	if err != nil {
		return
	}
	fileName = fName
	sourceType = sType
	if pCode != nil {
		platformCode = *pCode
	}
	if dur != nil && *dur > 0 {
		durationSec = int64(*dur)
	}
	if coverRel != nil && strings.TrimSpace(*coverRel) != "" && s.Storage != nil {
		if abs, rErr := s.Storage.ResolvePath(strings.TrimSpace(*coverRel)); rErr == nil {
			coverAbsPath = abs
		}
	}
	switch {
	case recStreamer != nil && strings.TrimSpace(*recStreamer) != "":
		streamerName = strings.TrimSpace(*recStreamer)
	case author != nil && strings.TrimSpace(*author) != "":
		streamerName = strings.TrimSpace(*author)
	case strings.TrimSpace(title) != "":
		streamerName = strings.TrimSpace(title)
	default:
		streamerName = fName
	}
	return
}

func (s *Server) notifyMediaUploadFailed(uid, mediaID, provider, errMsg string) {
	if s == nil || s.Notifier == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		name, platform, _, fileName, _, _, _ := s.lookupMediaNotifyInfo(ctx, uid, mediaID)
		s.Notifier.NotifyTaskFailed(uid, notify.TaskFailedEvent{
			StreamerName: name,
			PlatformCode: platform,
			Stage:        "转存/上传（" + notify.ProviderDisplayName(provider) + "）",
			Reason:       errMsg,
			FileName:     fileName,
		})
	}()
}

func (s *Server) notifyMediaUploadCompleted(uid, mediaID, provider, remotePath string, deleteLocal bool) {
	if s == nil || s.Notifier == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		name, platform, sourceType, fileName, coverAbsPath, dur, size := s.lookupMediaNotifyInfo(ctx, uid, mediaID)
		// Recording snapshots auto-upload alongside the recording; skip per-snapshot
		// Telegram completion notifications to avoid spamming 6 alerts per recording.
		if sourceType == "recording_snapshot" {
			return
		}
		s.Notifier.NotifyUploadCompleted(uid, notify.UploadCompletedEvent{
			StreamerName:    name,
			PlatformCode:    platform,
			SourceType:      sourceType,
			DurationSeconds: dur,
			FileSizeBytes:   size,
			Provider:        provider,
			RemotePath:      remotePath,
			DeleteLocal:     deleteLocal,
			FileName:        fileName,
			CoverPath:       coverAbsPath,
		})
	}()
}
