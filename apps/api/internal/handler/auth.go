package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/models"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
	"golang.org/x/crypto/bcrypt"
)

var dummyBcryptHash []byte

func init() {
	h, err := bcrypt.GenerateFromPassword([]byte("aclex-dummy-timing-guard"), bcrypt.DefaultCost)
	if err == nil {
		dummyBcryptHash = h
	}
}

func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "email and password are required")
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	if req.Email == "" || req.Password == "" || utf8.RuneCountInString(req.Email) > 255 || len(req.Password) > 72 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "email and password are required")
		return
	}
	var u models.User
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT id::text, email, username, password_hash, role, membership_tier, is_active,
		       daily_parse_quota, daily_download_quota, storage_quota_bytes, used_storage_bytes, created_at
		FROM users WHERE email = $1 OR username = $1 LIMIT 1
	`, req.Email).Scan(
		&u.ID, &u.Email, &u.Username, &u.PasswordHash, &u.Role, &u.MembershipTier, &u.IsActive,
		&u.DailyParseQuota, &u.DailyDownloadQuota, &u.StorageQuotaBytes, &u.UsedStorageBytes, &u.CreatedAt,
	)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify credentials")
			return
		}
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(req.Password))
		response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid credentials")
		return
	}
	if !u.IsActive {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(req.Password))
		response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid credentials")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)); err != nil {
		response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid credentials")
		return
	}
	_, _ = s.DB.Pool.Exec(r.Context(), `UPDATE users SET last_login_at = NOW() WHERE id = $1::uuid`, u.ID)

	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  u.ID,
		"role": u.Role,
		"exp":  time.Now().Add(72 * time.Hour).Unix(),
		"iat":  time.Now().Unix(),
	})
	signed, err := tok.SignedString([]byte(s.Cfg.JWTSecret))
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to sign token")
		return
	}
	if s.Notifier != nil {
		s.Notifier.NotifySecurityAlert(u.ID, notify.SecurityAlertEvent{
			Action:    "后台账号登录",
			Username:  u.Username,
			IP:        middleware.ClientIP(s.Cfg, r),
			UserAgent: r.UserAgent(),
		})
	}
	response.OK(w, map[string]any{
		"access_token": signed,
		"token_type":   "Bearer",
		"user":         u,
	})
}

// IssueStreamToken issues a short-lived (5 minute) scoped JWT ticket for SSE or media stream/download URLs.
func (s *Server) IssueStreamToken(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	role := middleware.RoleFromContext(r.Context())

	var req struct {
		Purpose    string `json:"purpose"`
		ResourceID string `json:"resource_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}

	req.Purpose = strings.ToLower(strings.TrimSpace(req.Purpose))
	req.ResourceID = strings.TrimSpace(req.ResourceID)

	var resourceID string
	switch req.Purpose {
	case "sse":
		resourceID = ""
	case "media":
		if _, err := uuid.Parse(req.ResourceID); err != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "valid UUID resource_id is required for media stream token")
			return
		}
		resourceID = req.ResourceID
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "purpose must be 'sse' or 'media'")
		return
	}

	signed, ttl, err := s.signStreamTicket(uid, role, req.Purpose, resourceID)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to sign stream token")
		return
	}

	response.OK(w, map[string]any{
		"token":      signed,
		"expires_in": int(ttl.Seconds()),
	})
}

// signStreamTicket mints a scoped stream ticket (purpose "sse" or "media").
// Media tickets are bound to a single resource (parse task / media id) and
// live 12h so download URLs handed to Shortcuts/apps stay usable; SSE
// tickets live 5 minutes.
func (s *Server) signStreamTicket(uid, role, purpose, resourceID string) (string, time.Duration, error) {
	ttl := 5 * time.Minute
	if purpose == "media" {
		ttl = 12 * time.Hour
	}
	now := time.Now()
	claims := middleware.Claims{
		Role:       role,
		TokenType:  middleware.TokenTypeStreamTicket,
		Purpose:    purpose,
		ResourceID: resourceID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   uid,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(s.Cfg.JWTSecret))
	if err != nil {
		return "", 0, err
	}
	return signed, ttl, nil
}

// minPasswordLength matches the install-time rule (install.sh and the
// production config check both require at least 12 characters).
const minPasswordLength = 12

// validateNewPassword checks a candidate password against the length rule.
// bcrypt only uses the first 72 bytes, so longer passwords are rejected
// instead of being silently truncated.
func validateNewPassword(pw string) error {
	if utf8.RuneCountInString(pw) < minPasswordLength {
		return errors.New("新密码至少 12 位")
	}
	if len(pw) > 72 {
		return errors.New("新密码太长（最多 72 字节）")
	}
	return nil
}

// ChangePassword lets a logged-in user change their own password after
// verifying the current one. Existing JWTs are stateless and stay valid
// until they expire (max 72h); the web UI logs the current session out so
// the new password is used from then on. The ADMIN_PASSWORD value in .env
// only seeds the account on first creation and no longer applies after a
// change here.
func (s *Server) ChangePassword(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "请求格式不正确")
		return
	}
	if req.CurrentPassword == "" || req.NewPassword == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "当前密码和新密码不能为空")
		return
	}
	if err := validateNewPassword(req.NewPassword); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}
	if req.NewPassword == req.CurrentPassword {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "新密码不能和当前密码相同")
		return
	}
	var hash string
	err := s.DB.Pool.QueryRow(r.Context(), `SELECT password_hash FROM users WHERE id = $1::uuid AND is_active = TRUE`, uid).Scan(&hash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "用户不存在")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "修改密码失败")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.CurrentPassword)); err != nil {
		response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "当前密码不正确")
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "修改密码失败")
		return
	}
	cmd, err := s.DB.Pool.Exec(r.Context(), `UPDATE users SET password_hash = $1 WHERE id = $2::uuid`, string(newHash), uid)
	if err != nil || cmd.RowsAffected() == 0 {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "修改密码失败")
		return
	}
	if s.Notifier != nil {
		s.Notifier.NotifySecurityAlert(uid, notify.SecurityAlertEvent{
			Action:    "修改登录密码",
			IP:        middleware.ClientIP(s.Cfg, r),
			UserAgent: r.UserAgent(),
		})
	}
	response.OK(w, map[string]any{"changed": true})
}

func (s *Server) GetMe(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var u models.User
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT id::text, email, username, role, membership_tier, is_active,
		       daily_parse_quota, daily_download_quota, storage_quota_bytes, used_storage_bytes, last_login_at, created_at
		FROM users WHERE id = $1::uuid
	`, uid).Scan(
		&u.ID, &u.Email, &u.Username, &u.Role, &u.MembershipTier, &u.IsActive,
		&u.DailyParseQuota, &u.DailyDownloadQuota, &u.StorageQuotaBytes, &u.UsedStorageBytes, &u.LastLoginAt, &u.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "user not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load user profile")
		return
	}
	response.OK(w, u)
}

func (s *Server) ListAPIKeys(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	rows, err := s.DB.Pool.Query(r.Context(), `
		SELECT id::text, name, key_prefix, scopes, COALESCE(save_to, ''), COALESCE(save_dir, ''),
		       rate_limit_per_min, is_active, last_used_at, created_at
		FROM api_keys WHERE user_id = $1::uuid ORDER BY created_at DESC
	`, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list api keys")
		return
	}
	defer rows.Close()
	items := make([]models.APIKey, 0)
	for rows.Next() {
		var k models.APIKey
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.SaveTo, &k.SaveDir, &k.RateLimitPerMin, &k.IsActive, &k.LastUsedAt, &k.CreatedAt); err != nil {
			s.Logger.Error("failed to scan api key row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read api keys")
			return
		}
		items = append(items, k)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating api key rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read api keys")
		return
	}
	response.OK(w, items)
}

func (s *Server) CreateAPIKey(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	role := middleware.RoleFromContext(r.Context())
	var req struct {
		Name            string   `json:"name"`
		Scopes          []string `json:"scopes"`
		SaveTo          string   `json:"save_to"`
		SaveDir         string   `json:"save_dir"`
		RateLimitPerMin *int     `json:"rate_limit_per_min"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "name is required")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > 120 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "name is required and must be at most 120 characters")
		return
	}
	if len(req.Scopes) == 0 {
		req.Scopes = []string{"read", "write"}
	}
	seenScopes := make(map[string]struct{}, len(req.Scopes))
	validScopes := make([]string, 0, len(req.Scopes))
	for _, sc := range req.Scopes {
		sc = strings.TrimSpace(sc)
		switch sc {
		case "read", "write", middleware.ScopeParse:
		case "admin":
			if role != "admin" {
				response.Error(w, http.StatusForbidden, response.CodeForbidden, "only administrators can create API keys with admin scope")
				return
			}
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid scope: must be parse, read, write, or admin")
			return
		}
		if _, dup := seenScopes[sc]; !dup {
			seenScopes[sc] = struct{}{}
			validScopes = append(validScopes, sc)
		}
	}
	req.Scopes = validScopes
	saveTo, saveDir, bindErr := normalizeAPIKeySaveBinding(req.SaveTo, req.SaveDir)
	if bindErr != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, bindErr.Error())
		return
	}
	// Omitted rate limit defaults to 60/min; an explicit 0 means
	// unlimited, for a parse key shared with many people. The middleware
	// limiter already treats limit <= 0 as unlimited.
	rateLimitPerMin := 60
	if req.RateLimitPerMin != nil {
		rateLimitPerMin = *req.RateLimitPerMin
	}
	if rateLimitPerMin < 0 {
		rateLimitPerMin = 0
	} else if rateLimitPerMin > 10000 {
		rateLimitPerMin = 10000
	}
	rawKey, prefix, hash, err := security.GenerateAPIKey()
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to generate key")
		return
	}
	var id string
	err = s.DB.Pool.QueryRow(r.Context(), `
		INSERT INTO api_keys (user_id, name, key_prefix, key_hash, scopes, save_to, save_dir, rate_limit_per_min)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id::text
	`, uid, req.Name, prefix, hash, req.Scopes, saveTo, saveDir, rateLimitPerMin).Scan(&id)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to store api key")
		return
	}
	if s.Notifier != nil {
		s.Notifier.NotifySecurityAlert(uid, notify.SecurityAlertEvent{
			Action:    "创建 API 密钥",
			IP:        middleware.ClientIP(s.Cfg, r),
			UserAgent: r.UserAgent(),
			Detail:    "密钥名称：" + req.Name,
		})
	}
	response.Created(w, map[string]any{
		"id":                 id,
		"name":               req.Name,
		"key_prefix":         prefix,
		"api_key":            rawKey,
		"scopes":             req.Scopes,
		"save_to":            saveTo,
		"save_dir":           saveDir,
		"rate_limit_per_min": rateLimitPerMin,
		"note":               "Save this API key now; it will not be displayed again.",
	})
}

// normalizeAPIKeySaveBinding validates the save destination bound to a key
// at creation time. saveTo "" follows the owner's global Shortcuts auto-save
// setting, "none" is phone-only, and local/openlist/r2/s3/default pin the
// destination so a leaked key cannot redirect saves elsewhere. saveDir is
// the bound OpenList directory or object-storage prefix.
func normalizeAPIKeySaveBinding(rawSaveTo, rawSaveDir string) (string, string, error) {
	saveTo := strings.ToLower(strings.TrimSpace(rawSaveTo))
	saveDir := strings.TrimSpace(rawSaveDir)
	if utf8.RuneCountInString(saveDir) > 512 {
		return "", "", errors.New("save_dir must be at most 512 characters")
	}
	switch saveTo {
	case "", "none":
		return saveTo, "", nil
	case "local", "default", "openlist", "r2", "s3":
	default:
		if norm := normalizeStorageTarget(saveTo); norm != "" && norm != "invalid" {
			saveTo = norm
			break
		}
		return "", "", errors.New("save_to must be empty, none, local, openlist, r2, s3, or default")
	}
	if saveDir == "" {
		return saveTo, "", nil
	}
	switch saveTo {
	case "openlist":
		cleaned, err := validateOpenListDir(saveDir)
		if err != nil {
			return "", "", errors.New("save_dir invalid: " + err.Error())
		}
		return saveTo, cleaned, nil
	case "r2", "s3":
		cleaned, err := validateObjectPrefix(saveDir)
		if err != nil {
			return "", "", errors.New("save_dir invalid: " + err.Error())
		}
		return saveTo, cleaned, nil
	case "default":
		// "default" may resolve to any backend; a leading-slash directory
		// works for OpenList, a plain prefix for object storage. Accept
		// either shape here and let the resolver validate at save time.
		if strings.HasPrefix(saveDir, "/") {
			cleaned, err := validateOpenListDir(saveDir)
			if err != nil {
				return "", "", errors.New("save_dir invalid: " + err.Error())
			}
			return saveTo, cleaned, nil
		}
		cleaned, err := validateObjectPrefix(saveDir)
		if err != nil {
			return "", "", errors.New("save_dir invalid: " + err.Error())
		}
		return saveTo, cleaned, nil
	default: // local: no directory binding
		return saveTo, "", nil
	}
}

func (s *Server) DeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid api key id")
		return
	}
	cmd, err := s.DB.Pool.Exec(r.Context(), `DELETE FROM api_keys WHERE id = $1::uuid AND user_id = $2::uuid`, id, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to delete api key")
		return
	}
	if cmd.RowsAffected() == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "api key not found")
		return
	}
	response.OK(w, map[string]string{"deleted": id})
}

func (s *Server) GetUserSettings(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var resp struct {
		DefaultVideoQuality        string          `json:"default_video_quality"`
		DefaultVideoFormat         string          `json:"default_video_format"`
		DefaultAudioFormat         string          `json:"default_audio_format"`
		MaxConcurrentDownloads     int             `json:"max_concurrent_downloads"`
		MaxConcurrentRecordings    int             `json:"max_concurrent_recordings"`
		AutoDownloadCover          bool            `json:"auto_download_cover"`
		AutoDownloadSubtitles      bool            `json:"auto_download_subtitles"`
		StorageBackend              string          `json:"storage_backend"`
		StorageDeleteLocal          bool            `json:"storage_delete_local"`
		StoragePathTemplate         string          `json:"storage_path_template"`
		AutoCleanSyncedDays         int             `json:"auto_clean_synced_days"`
		WebhookURL                  *string         `json:"webhook_url,omitempty"`
		WebhookFormat               string          `json:"webhook_format"`
		RecordingSegmentMinutes     int             `json:"recording_segment_minutes"`
		RecordingSplitMinutes       int             `json:"recording_split_minutes"`
		MaxRecordingMinutes         int             `json:"max_recording_minutes"`
		RecordingSnapshotCount      int             `json:"recording_snapshot_count"`
		AISnapshotEnabled           bool            `json:"ai_snapshot_enabled"`
		AISnapshotAPIBase           string          `json:"ai_snapshot_api_base"`
		AISnapshotModel             string          `json:"ai_snapshot_model"`
		AISnapshotPrompt            string          `json:"ai_snapshot_prompt"`
		AISnapshotHasAPIKey         bool            `json:"ai_snapshot_has_api_key"`
		AISnapshotConfigured        bool            `json:"ai_snapshot_configured"`
		AISnapshotFallbackAPIBase   string          `json:"ai_snapshot_fallback_api_base"`
		AISnapshotFallbackModel     string          `json:"ai_snapshot_fallback_model"`
		AISnapshotFallbackHasAPIKey bool            `json:"ai_snapshot_fallback_has_api_key"`
		ParserConcurrency          int             `json:"parser_concurrency"`
		MediaWorkerConcurrency     int             `json:"media_worker_concurrency"`
		S3Endpoint                 string          `json:"s3_endpoint"`
		S3Region                   string          `json:"s3_region"`
		S3Bucket                   string          `json:"s3_bucket"`
		S3AccessKey                string          `json:"s3_access_key"`
		S3SecretKey                string          `json:"s3_secret_key"`
		S3HasSecret                bool            `json:"s3_has_secret"`
		S3PublicURL                string          `json:"s3_public_url"`
		S3Prefix                   string          `json:"s3_prefix"`
		S3Configured               bool            `json:"s3_configured"`
		R2Endpoint                 string          `json:"r2_endpoint"`
		R2Region                   string          `json:"r2_region"`
		R2Bucket                   string          `json:"r2_bucket"`
		R2AccessKey                string          `json:"r2_access_key"`
		R2SecretKey                string          `json:"r2_secret_key"`
		R2HasSecret                bool            `json:"r2_has_secret"`
		R2PublicURL                string          `json:"r2_public_url"`
		R2Prefix                   string          `json:"r2_prefix"`
		R2Configured               bool            `json:"r2_configured"`
		OpenListURL                string          `json:"openlist_url"`
		OpenListUsername           string          `json:"openlist_username"`
		OpenListHasPassword        bool            `json:"openlist_has_password"`
		OpenListDefaultDir         string          `json:"openlist_default_dir"`
		OpenListConfigured         bool            `json:"openlist_configured"`
		ShortcutSaveTo             string          `json:"shortcut_save_to"`
		ShortcutDeleteLocal        bool            `json:"shortcut_delete_local"`
		TelegramEnabled            bool            `json:"telegram_enabled"`
		TelegramHasBotToken        bool            `json:"telegram_has_bot_token"`
		TelegramConfigured         bool            `json:"telegram_configured"`
		TelegramChatID             string          `json:"telegram_chat_id"`
		TelegramThreadID           string          `json:"telegram_thread_id"`
		TelegramAPIBase            string          `json:"telegram_api_base"`
		TelegramSilent             bool            `json:"telegram_silent"`
		TGSendCoverPhoto           bool            `json:"tg_send_cover_photo"`
		TGBotInteractiveEnabled    bool            `json:"tg_bot_interactive_enabled"`
		NotifyQuietEnabled         bool            `json:"notify_quiet_enabled"`
		NotifyQuietStart           string          `json:"notify_quiet_start"`
		NotifyQuietEnd             string          `json:"notify_quiet_end"`
		BarkEnabled                bool            `json:"bark_enabled"`
		BarkServerURL              string          `json:"bark_server_url"`
		BarkHasDeviceKey           bool            `json:"bark_has_device_key"`
		BarkConfigured             bool            `json:"bark_configured"`
		TGNotifyTaskFailed         bool            `json:"tg_notify_task_failed"`
		TGNotifyUploadCompleted    bool            `json:"tg_notify_upload_completed"`
		TGNotifyRecordingStarted   bool            `json:"tg_notify_recording_started"`
		TGNotifyRecordingCompleted bool            `json:"tg_notify_recording_completed"`
		TGNotifyLiveOnline         bool            `json:"tg_notify_live_online"`
		TGNotifyCookieExpired      bool            `json:"tg_notify_cookie_expired"`
		TGNotifySystemAlert        bool            `json:"tg_notify_system_alert"`
		TGNotifyDailySummary       bool            `json:"tg_notify_daily_summary"`
		TGNotifySecurityAlert      bool            `json:"tg_notify_security_alert"`
		TGNotifyParseSaved         bool            `json:"tg_notify_parse_saved"`
		TGDailySummaryTime         string          `json:"tg_daily_summary_time"`
		TGTimezone                 string          `json:"tg_timezone"`
		TGDiskAlertThresholdGB     int             `json:"tg_disk_alert_threshold_gb"`
		TGDiskAlertThresholdPct    int             `json:"tg_disk_alert_threshold_pct"`
		TGCookieCheckIntervalHours int             `json:"tg_cookie_check_interval_hours"`
		Preferences                json.RawMessage `json:"preferences"`
	}
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT default_video_quality, default_video_format, default_audio_format,
		       max_concurrent_downloads, max_concurrent_recordings, auto_download_cover,
		       auto_download_subtitles, storage_backend, webhook_url, preferences
		FROM user_settings WHERE user_id = $1::uuid
	`, uid).Scan(
		&resp.DefaultVideoQuality, &resp.DefaultVideoFormat, &resp.DefaultAudioFormat,
		&resp.MaxConcurrentDownloads, &resp.MaxConcurrentRecordings, &resp.AutoDownloadCover,
		&resp.AutoDownloadSubtitles, &resp.StorageBackend, &resp.WebhookURL, &resp.Preferences,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "settings not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load settings")
		return
	}
	resp.RecordingSegmentMinutes = 30
	resp.RecordingSplitMinutes = 0
	resp.MaxRecordingMinutes = 0
	resp.RecordingSnapshotCount = 6
	resp.ParserConcurrency = 0
	resp.MediaWorkerConcurrency = 2
	var prefs map[string]any
	if len(resp.Preferences) > 0 {
		if json.Unmarshal(resp.Preferences, &prefs) == nil {
			if v, ok := prefs["recording_segment_minutes"].(float64); ok && int(v) >= 1 && int(v) <= 1440 {
				resp.RecordingSegmentMinutes = int(v)
			}
			if v, ok := prefs["recording_split_minutes"].(float64); ok && int(v) >= 0 && int(v) <= 1440 {
				resp.RecordingSplitMinutes = int(v)
			}
			if v, ok := prefs["max_recording_minutes"].(float64); ok && int(v) >= 0 && int(v) <= 1440 {
				resp.MaxRecordingMinutes = int(v)
			}
			if v, ok := prefs["recording_snapshot_count"].(float64); ok && int(v) >= 0 {
				resp.RecordingSnapshotCount = int(v)
			}
			if v, ok := prefs["parser_concurrency"].(float64); ok && int(v) >= 0 && int(v) <= 100 {
				resp.ParserConcurrency = int(v)
			}
			if v, ok := prefs["media_worker_concurrency"].(float64); ok && int(v) >= 0 && int(v) <= 32 {
				resp.MediaWorkerConcurrency = int(v)
			}
			resp.StorageDeleteLocal = readPrefBool(prefs, "storage_delete_local")
			if v, ok := prefs["storage_path_template"].(string); ok {
				resp.StoragePathTemplate = normalizeStoragePathTemplate(v)
			}
			if v, ok := prefs["auto_clean_synced_days"].(float64); ok && int(v) >= 0 && int(v) <= 3650 {
				resp.AutoCleanSyncedDays = int(v)
			}
			if v, ok := prefs["openlist_url"].(string); ok {
				resp.OpenListURL = strings.TrimRight(strings.TrimSpace(v), "/")
			}
			if v, ok := prefs["openlist_username"].(string); ok {
				resp.OpenListUsername = v
			}
			if v, ok := prefs["openlist_password_enc"].(string); ok && strings.TrimSpace(v) != "" {
				resp.OpenListHasPassword = true
			}
			if v, ok := prefs["openlist_default_dir"].(string); ok {
				if cleaned, verr := validateOpenListDir(v); verr == nil {
					resp.OpenListDefaultDir = cleaned
				}
			}
			if v, ok := prefs["shortcut_save_to"].(string); ok {
				if norm := normalizeStorageTarget(v); norm != "" && norm != "invalid" {
					resp.ShortcutSaveTo = norm
				} else {
					resp.ShortcutSaveTo = "none"
				}
			}
			resp.ShortcutDeleteLocal = readPrefBool(prefs, "shortcut_delete_local")
		}
	}
	if resp.ShortcutSaveTo == "" {
		resp.ShortcutSaveTo = "none"
	}
	role := middleware.RoleFromContext(r.Context())
	if role == "admin" {
		s3Cfg, s3Err := s.extractObjectStorageFromPrefs(prefs, resp.StorageBackend, "s3")
		resp.S3Endpoint = s3Cfg.Endpoint
		resp.S3Region = s3Cfg.Region
		resp.S3Bucket = s3Cfg.Bucket
		resp.S3AccessKey = s3Cfg.AccessKey
		resp.S3HasSecret = s3Cfg.HasSecret
		resp.S3PublicURL = s3Cfg.PublicURL
		resp.S3Prefix = s3Cfg.Prefix
		resp.S3Configured = s3Err == nil && s3Cfg.configured()

		r2Cfg, r2Err := s.extractObjectStorageFromPrefs(prefs, resp.StorageBackend, "r2")
		resp.R2Endpoint = r2Cfg.Endpoint
		resp.R2Region = r2Cfg.Region
		resp.R2Bucket = r2Cfg.Bucket
		resp.R2AccessKey = r2Cfg.AccessKey
		resp.R2HasSecret = r2Cfg.HasSecret
		resp.R2PublicURL = r2Cfg.PublicURL
		resp.R2Prefix = r2Cfg.Prefix
		resp.R2Configured = r2Err == nil && r2Cfg.configured()
	}
	if resp.OpenListURL == "" {
		resp.OpenListURL = defaultOpenListURL
	}
	if resp.OpenListDefaultDir == "" {
		resp.OpenListDefaultDir = "/"
	}
	resp.OpenListConfigured = strings.TrimSpace(resp.OpenListUsername) != "" && resp.OpenListHasPassword

	aiSnapCfg := parseAISnapshotConfig(prefs, "")
	resp.AISnapshotEnabled = aiSnapCfg.Enabled
	resp.AISnapshotAPIBase = aiSnapCfg.APIBase
	resp.AISnapshotModel = aiSnapCfg.Model
	resp.AISnapshotPrompt = aiSnapCfg.Prompt
	resp.AISnapshotHasAPIKey = aiSnapCfg.HasAPIKey
	resp.AISnapshotConfigured = aiSnapCfg.configured()
	resp.AISnapshotFallbackAPIBase = aiSnapCfg.FallbackAPIBase
	resp.AISnapshotFallbackModel = aiSnapCfg.FallbackModel
	resp.AISnapshotFallbackHasAPIKey = aiSnapCfg.FallbackHasAPIKey

	tgCfg := notify.ParseConfig(prefs, s.Cfg.CredentialEncryptionKey)
	resp.TelegramEnabled = tgCfg.Enabled
	resp.TelegramHasBotToken = tgCfg.HasBotToken
	resp.TelegramConfigured = tgCfg.HasBotToken && strings.TrimSpace(tgCfg.ChatID) != ""
	resp.TelegramChatID = tgCfg.ChatID
	resp.TelegramThreadID = tgCfg.ThreadID
	if tgCfg.APIBase != "" && !strings.EqualFold(tgCfg.APIBase, notify.DefaultTelegramAPIBase) {
		resp.TelegramAPIBase = tgCfg.APIBase
	}
	resp.TelegramSilent = tgCfg.Silent
	resp.TGSendCoverPhoto = tgCfg.SendCoverPhoto
	resp.TGBotInteractiveEnabled = tgCfg.BotInteractive
	resp.NotifyQuietEnabled = tgCfg.QuietEnabled
	resp.NotifyQuietStart = tgCfg.QuietStart
	resp.NotifyQuietEnd = tgCfg.QuietEnd
	resp.BarkEnabled = tgCfg.BarkEnabled
	resp.BarkServerURL = tgCfg.BarkServerURL
	resp.BarkHasDeviceKey = tgCfg.HasBarkDeviceKey
	resp.BarkConfigured = tgCfg.BarkConfigured()
	resp.WebhookFormat = tgCfg.WebhookFormat
	resp.TGNotifyTaskFailed = tgCfg.NotifyTaskFailed
	resp.TGNotifyUploadCompleted = tgCfg.NotifyUploadCompleted
	resp.TGNotifyRecordingStarted = tgCfg.NotifyRecordingStarted
	resp.TGNotifyRecordingCompleted = tgCfg.NotifyRecordingComplete
	resp.TGNotifyLiveOnline = tgCfg.NotifyLiveOnline
	resp.TGNotifyCookieExpired = tgCfg.NotifyCookieExpired
	resp.TGNotifySystemAlert = tgCfg.NotifySystemAlert
	resp.TGNotifyDailySummary = tgCfg.NotifyDailySummary
	resp.TGNotifySecurityAlert = tgCfg.NotifySecurityAlert
	resp.TGNotifyParseSaved = tgCfg.NotifyParseSaved
	resp.TGDailySummaryTime = tgCfg.DailySummaryTime
	resp.TGTimezone = tgCfg.Timezone
	resp.TGDiskAlertThresholdGB = tgCfg.DiskAlertThresholdGB
	resp.TGDiskAlertThresholdPct = tgCfg.DiskAlertThresholdPct
	resp.TGCookieCheckIntervalHours = tgCfg.CookieCheckIntervalHrs

	// Never echo secret material back: strip s3/r2 secret keys,
	// OpenList password, and Telegram bot token (plain or encrypted) from preferences.
	resp.Preferences = sanitizePreferencesForResponse(resp.Preferences)
	response.OK(w, resp)
}

type updateUserSettingsRequest struct {
	DefaultVideoQuality        string  `json:"default_video_quality"`
	DefaultVideoFormat         string  `json:"default_video_format"`
	DefaultAudioFormat         string  `json:"default_audio_format"`
	MaxConcurrentDownloads     int     `json:"max_concurrent_downloads"`
	MaxConcurrentRecordings    int     `json:"max_concurrent_recordings"`
	AutoDownloadCover          bool    `json:"auto_download_cover"`
	AutoDownloadSubtitles      bool    `json:"auto_download_subtitles"`
	StorageBackend                string  `json:"storage_backend"`
	StorageDeleteLocal            *bool   `json:"storage_delete_local"`
	StoragePathTemplate           *string `json:"storage_path_template"`
	AutoCleanSyncedDays           *int    `json:"auto_clean_synced_days"`
	WebhookURL                    *string `json:"webhook_url"`
	WebhookFormat                 *string `json:"webhook_format"`
	RecordingSegmentMinutes       *int    `json:"recording_segment_minutes"`
	RecordingSplitMinutes         *int    `json:"recording_split_minutes"`
	MaxRecordingMinutes           *int    `json:"max_recording_minutes"`
	RecordingSnapshotCount        *int    `json:"recording_snapshot_count"`
	AISnapshotEnabled             *bool   `json:"ai_snapshot_enabled"`
	AISnapshotAPIBase             *string `json:"ai_snapshot_api_base"`
	AISnapshotModel               *string `json:"ai_snapshot_model"`
	AISnapshotPrompt              *string `json:"ai_snapshot_prompt"`
	AISnapshotAPIKey              *string `json:"ai_snapshot_api_key"`
	AISnapshotClearAPIKey         *bool   `json:"ai_snapshot_clear_api_key"`
	AISnapshotFallbackAPIBase     *string `json:"ai_snapshot_fallback_api_base"`
	AISnapshotFallbackModel       *string `json:"ai_snapshot_fallback_model"`
	AISnapshotFallbackAPIKey      *string `json:"ai_snapshot_fallback_api_key"`
	AISnapshotFallbackClearAPIKey *bool   `json:"ai_snapshot_fallback_clear_api_key"`
	ParserConcurrency          *int    `json:"parser_concurrency"`
	MediaWorkerConcurrency     *int    `json:"media_worker_concurrency"`
	S3Endpoint                 *string `json:"s3_endpoint"`
	S3Region                   *string `json:"s3_region"`
	S3Bucket                   *string `json:"s3_bucket"`
	S3AccessKey                *string `json:"s3_access_key"`
	S3SecretKey                *string `json:"s3_secret_key"`
	S3PublicURL                *string `json:"s3_public_url"`
	S3Prefix                   *string `json:"s3_prefix"`
	R2Endpoint                 *string `json:"r2_endpoint"`
	R2Region                   *string `json:"r2_region"`
	R2Bucket                   *string `json:"r2_bucket"`
	R2AccessKey                *string `json:"r2_access_key"`
	R2SecretKey                *string `json:"r2_secret_key"`
	R2PublicURL                *string `json:"r2_public_url"`
	R2Prefix                   *string `json:"r2_prefix"`
	OpenListURL                *string `json:"openlist_url"`
	OpenListUsername           *string `json:"openlist_username"`
	OpenListPassword           *string `json:"openlist_password"`
	OpenListDefaultDir         *string `json:"openlist_default_dir"`
	ShortcutSaveTo             *string `json:"shortcut_save_to"`
	ShortcutDeleteLocal        *bool   `json:"shortcut_delete_local"`
	TelegramEnabled            *bool   `json:"telegram_enabled"`
	TelegramBotToken           *string `json:"telegram_bot_token"`
	TelegramClearBotToken      *bool   `json:"telegram_clear_bot_token"`
	TelegramChatID             *string `json:"telegram_chat_id"`
	TelegramThreadID           *string `json:"telegram_thread_id"`
	TelegramAPIBase            *string `json:"telegram_api_base"`
	TelegramSilent             *bool   `json:"telegram_silent"`
	TGSendCoverPhoto           *bool   `json:"tg_send_cover_photo"`
	TGBotInteractiveEnabled    *bool   `json:"tg_bot_interactive_enabled"`
	NotifyQuietEnabled         *bool   `json:"notify_quiet_enabled"`
	NotifyQuietStart           *string `json:"notify_quiet_start"`
	NotifyQuietEnd             *string `json:"notify_quiet_end"`
	BarkEnabled                *bool   `json:"bark_enabled"`
	BarkServerURL              *string `json:"bark_server_url"`
	BarkDeviceKey              *string `json:"bark_device_key"`
	BarkClearDeviceKey         *bool   `json:"bark_clear_device_key"`
	TGNotifyTaskFailed         *bool   `json:"tg_notify_task_failed"`
	TGNotifyUploadCompleted    *bool   `json:"tg_notify_upload_completed"`
	TGNotifyRecordingStarted   *bool   `json:"tg_notify_recording_started"`
	TGNotifyRecordingCompleted *bool   `json:"tg_notify_recording_completed"`
	TGNotifyLiveOnline         *bool   `json:"tg_notify_live_online"`
	TGNotifyCookieExpired      *bool   `json:"tg_notify_cookie_expired"`
	TGNotifySystemAlert        *bool   `json:"tg_notify_system_alert"`
	TGNotifyDailySummary       *bool   `json:"tg_notify_daily_summary"`
	TGNotifySecurityAlert      *bool   `json:"tg_notify_security_alert"`
	TGNotifyParseSaved         *bool   `json:"tg_notify_parse_saved"`
	TGDailySummaryTime         *string `json:"tg_daily_summary_time"`
	TGTimezone                 *string `json:"tg_timezone"`
	TGDiskAlertThresholdGB     *int    `json:"tg_disk_alert_threshold_gb"`
	TGDiskAlertThresholdPct    *int    `json:"tg_disk_alert_threshold_pct"`
	TGCookieCheckIntervalHours *int    `json:"tg_cookie_check_interval_hours"`
}

// globalSettingsUpdate carries the instance-wide settings that ride along
// with UpdateUserSettings: parser / media-worker / recorder worker
// concurrency and the shared S3 configuration. Only admins may change
// them; for anyone else apply is false and prefs is empty, so the fields
// are silently ignored (the web UI may submit defaults for every user)
// while the personal settings in the same request still save normally.
// MaxConcurrentRecordings itself stays a personal limit either way; only
// the recorder row in the workers table is global.
type globalSettingsUpdate struct {
	apply                  bool
	parserConcurrency      int
	mediaWorkerConcurrency int
	recorderConcurrency    int
	prefs                  map[string]any
	// Trimmed runtime values for s.S3; nil when not submitted.
	s3Endpoint *string
	s3Region   *string
	s3Bucket   *string
	err        error
}

func buildGlobalSettingsUpdate(role, encKey string, req *updateUserSettingsRequest) globalSettingsUpdate {
	if role != "admin" {
		return globalSettingsUpdate{prefs: map[string]any{}}
	}
	parserConc := 0
	if req.ParserConcurrency != nil {
		parserConc = *req.ParserConcurrency
		if parserConc < 0 {
			parserConc = 0
		} else if parserConc > 100 {
			parserConc = 100
		}
	}
	mediaWorkerConc := 2
	if req.MediaWorkerConcurrency != nil {
		mediaWorkerConc = *req.MediaWorkerConcurrency
		if mediaWorkerConc < 0 {
			mediaWorkerConc = 0
		} else if mediaWorkerConc > 32 {
			mediaWorkerConc = 32
		}
	}
	upd := globalSettingsUpdate{
		apply:                  true,
		parserConcurrency:      parserConc,
		mediaWorkerConcurrency: mediaWorkerConc,
		recorderConcurrency:    req.MaxConcurrentRecordings,
		prefs: map[string]any{
			"parser_concurrency":       parserConc,
			"media_worker_concurrency": mediaWorkerConc,
		},
	}
	trimmedPtr := func(v *string) *string {
		if v == nil {
			return nil
		}
		trimmed := strings.TrimSpace(*v)
		return &trimmed
	}
	if upd.s3Endpoint = trimmedPtr(req.S3Endpoint); upd.s3Endpoint != nil {
		upd.prefs["s3_endpoint"] = *upd.s3Endpoint
	}
	if upd.s3Region = trimmedPtr(req.S3Region); upd.s3Region != nil {
		upd.prefs["s3_region"] = *upd.s3Region
	}
	if upd.s3Bucket = trimmedPtr(req.S3Bucket); upd.s3Bucket != nil {
		upd.prefs["s3_bucket"] = *upd.s3Bucket
	}
	if v := trimmedPtr(req.S3AccessKey); v != nil {
		upd.prefs["s3_access_key"] = *v
	}
	if v := trimmedPtr(req.S3SecretKey); v != nil && *v != "" {
		// Stored AES-GCM encrypted, never plaintext; blanking the
		// legacy plaintext key removes any pre-encryption value.
		enc, err := encryptOpenListPassword(encKey, *v)
		if err != nil {
			upd.err = err
		} else {
			upd.prefs["s3_secret_key_enc"] = enc
			upd.prefs["s3_secret_key"] = ""
		}
	}
	if v := trimmedPtr(req.S3PublicURL); v != nil {
		upd.prefs["s3_public_url"] = *v
	}
	if v := trimmedPtr(req.S3Prefix); v != nil {
		upd.prefs["s3_prefix"] = *v
	}
	if v := trimmedPtr(req.R2Endpoint); v != nil {
		upd.prefs["r2_endpoint"] = *v
	}
	if v := trimmedPtr(req.R2Region); v != nil {
		upd.prefs["r2_region"] = *v
	}
	if v := trimmedPtr(req.R2Bucket); v != nil {
		upd.prefs["r2_bucket"] = *v
	}
	if v := trimmedPtr(req.R2AccessKey); v != nil {
		upd.prefs["r2_access_key"] = *v
	}
	if v := trimmedPtr(req.R2SecretKey); v != nil && *v != "" {
		enc, err := encryptOpenListPassword(encKey, *v)
		if err != nil {
			upd.err = err
		} else {
			upd.prefs["r2_secret_key_enc"] = enc
			upd.prefs["r2_secret_key"] = ""
		}
	}
	if v := trimmedPtr(req.R2PublicURL); v != nil {
		upd.prefs["r2_public_url"] = *v
	}
	if v := trimmedPtr(req.R2Prefix); v != nil {
		upd.prefs["r2_prefix"] = *v
	}
	return upd
}

func (s *Server) UpdateUserSettings(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req updateUserSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	if req.MaxConcurrentDownloads <= 0 || req.MaxConcurrentDownloads > 20 {
		req.MaxConcurrentDownloads = 3
	}
	if req.MaxConcurrentRecordings < 0 {
		req.MaxConcurrentRecordings = 0
	} else if req.MaxConcurrentRecordings > 50 {
		req.MaxConcurrentRecordings = 50
	}
	req.DefaultVideoQuality = strings.TrimSpace(req.DefaultVideoQuality)
	if req.DefaultVideoQuality == "" {
		req.DefaultVideoQuality = "best"
	} else if utf8.RuneCountInString(req.DefaultVideoQuality) > 64 || strings.ContainsAny(req.DefaultVideoQuality, "\r\n") {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid default_video_quality")
		return
	}
	req.DefaultVideoFormat = strings.ToLower(strings.TrimSpace(req.DefaultVideoFormat))
	if req.DefaultVideoFormat == "" {
		req.DefaultVideoFormat = "mp4"
	} else {
		switch req.DefaultVideoFormat {
		case "mp4", "mkv", "webm":
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "default_video_format must be mp4, mkv, or webm")
			return
		}
	}
	req.DefaultAudioFormat = strings.ToLower(strings.TrimSpace(req.DefaultAudioFormat))
	if req.DefaultAudioFormat == "" {
		req.DefaultAudioFormat = "mp3"
	} else {
		switch req.DefaultAudioFormat {
		case "mp3", "m4a", "flac", "opus", "wav":
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "default_audio_format must be mp3, m4a, flac, opus, or wav")
			return
		}
	}
	req.StorageBackend = strings.ToLower(strings.TrimSpace(req.StorageBackend))
	if req.StorageBackend == "" {
		req.StorageBackend = "local"
	} else {
		switch req.StorageBackend {
		case "local", "s3", "r2", "openlist":
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "storage_backend must be local, s3, r2, or openlist")
			return
		}
	}
	for _, f := range []struct {
		v   *string
		max int
	}{
		{req.S3Endpoint, 2048}, {req.S3PublicURL, 2048}, {req.S3Prefix, 1024},
		{req.R2Endpoint, 2048}, {req.R2PublicURL, 2048}, {req.R2Prefix, 1024},
		{req.OpenListURL, 2048},
		{req.S3Region, 256}, {req.S3Bucket, 256}, {req.S3AccessKey, 256}, {req.S3SecretKey, 1024},
		{req.R2Region, 256}, {req.R2Bucket, 256}, {req.R2AccessKey, 256}, {req.R2SecretKey, 1024},
		{req.OpenListUsername, 255}, {req.OpenListPassword, 1024}, {req.OpenListDefaultDir, 1024},
		{req.TelegramBotToken, 512}, {req.TelegramChatID, 128}, {req.TelegramThreadID, 32}, {req.TelegramAPIBase, 512},
		{req.AISnapshotAPIBase, 512}, {req.AISnapshotModel, 200}, {req.AISnapshotAPIKey, 512}, {req.AISnapshotPrompt, 1000},
		{req.AISnapshotFallbackAPIBase, 512}, {req.AISnapshotFallbackModel, 200}, {req.AISnapshotFallbackAPIKey, 512},
		{req.BarkServerURL, 512}, {req.BarkDeviceKey, 256}, {req.WebhookFormat, 32},
		{req.NotifyQuietStart, 16}, {req.NotifyQuietEnd, 16}, {req.StoragePathTemplate, 64},
		{req.TGDailySummaryTime, 16}, {req.TGTimezone, 64},
	} {
		if f.v != nil && utf8.RuneCountInString(*f.v) > f.max {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "a settings field exceeds its maximum length")
			return
		}
	}
	if req.WebhookURL != nil {
		trimmed := strings.TrimSpace(*req.WebhookURL)
		if trimmed == "" {
			req.WebhookURL = nil
		} else if utf8.RuneCountInString(trimmed) > 2048 {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "webhook_url is too long")
			return
		} else {
			if _, err := security.ValidateExternalURL(r.Context(), trimmed, s.Cfg.AllowPrivateNetworkURLs); err != nil {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid webhook_url: "+err.Error())
				return
			}
			req.WebhookURL = &trimmed
		}
	}
	// Global items (worker concurrency, shared S3) only take effect for
	// admins; for other users they are ignored, not rejected. The prefs
	// patch merges over the stored preferences, so omitting optional fields
	// leaves any previously stored values untouched.
	global := buildGlobalSettingsUpdate(middleware.RoleFromContext(r.Context()), s.Cfg.CredentialEncryptionKey, &req)
	if global.err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "S3 密钥加密失败，请检查服务器加密密钥配置")
		return
	}
	prefsMap := map[string]any{}
	if req.RecordingSegmentMinutes != nil {
		segMinutes := *req.RecordingSegmentMinutes
		if segMinutes < 1 {
			segMinutes = 1
		} else if segMinutes > 1440 {
			segMinutes = 1440
		}
		prefsMap["recording_segment_minutes"] = segMinutes
	}
	if req.MaxRecordingMinutes != nil {
		maxRecMinutes := *req.MaxRecordingMinutes
		if maxRecMinutes < 0 {
			maxRecMinutes = 0
		} else if maxRecMinutes > 1440 {
			maxRecMinutes = 1440
		}
		prefsMap["max_recording_minutes"] = maxRecMinutes
	}
	if req.RecordingSplitMinutes != nil {
		splitMinutes := *req.RecordingSplitMinutes
		if splitMinutes < 0 {
			splitMinutes = 0
		} else if splitMinutes > 1440 {
			splitMinutes = 1440
		}
		prefsMap["recording_split_minutes"] = splitMinutes
	}
	if req.RecordingSnapshotCount != nil {
		snapCount := *req.RecordingSnapshotCount
		if snapCount < 0 {
			snapCount = 0
		} else if snapCount > 60 {
			snapCount = 60
		}
		prefsMap["recording_snapshot_count"] = snapCount
	}
	if req.AISnapshotEnabled != nil {
		prefsMap["ai_snapshot_enabled"] = *req.AISnapshotEnabled
	}
	if req.AISnapshotAPIBase != nil {
		cleanedBase, verr := validateAISnapshotAPIBase(r.Context(), *req.AISnapshotAPIBase, s.Cfg.AllowPrivateNetworkURLs)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		}
		prefsMap["ai_snapshot_api_base"] = cleanedBase
	}
	if req.AISnapshotModel != nil {
		model := strings.TrimSpace(*req.AISnapshotModel)
		if model == "" {
			model = defaultAISnapshotModel
		}
		prefsMap["ai_snapshot_model"] = model
	}
	if req.AISnapshotPrompt != nil {
		prefsMap["ai_snapshot_prompt"] = truncateRunes(strings.TrimSpace(*req.AISnapshotPrompt), 1000)
	}
	if req.AISnapshotClearAPIKey != nil && *req.AISnapshotClearAPIKey {
		prefsMap["ai_snapshot_api_key_enc"] = ""
	} else if req.AISnapshotAPIKey != nil && strings.TrimSpace(*req.AISnapshotAPIKey) != "" {
		enc, encErr := notify.EncryptSecret(s.Cfg.CredentialEncryptionKey, strings.TrimSpace(*req.AISnapshotAPIKey))
		if encErr != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "AI 视觉模型 API Key 加密失败，请检查服务器加密密钥配置")
			return
		}
		prefsMap["ai_snapshot_api_key_enc"] = enc
	}
	if req.AISnapshotFallbackAPIBase != nil {
		rawFB := strings.TrimSpace(*req.AISnapshotFallbackAPIBase)
		if rawFB == "" {
			prefsMap["ai_snapshot_fallback_api_base"] = ""
		} else {
			cleanedFB, verr := validateAISnapshotAPIBase(r.Context(), rawFB, s.Cfg.AllowPrivateNetworkURLs)
			if verr != nil {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "备用 "+verr.Error())
				return
			}
			prefsMap["ai_snapshot_fallback_api_base"] = cleanedFB
		}
	}
	if req.AISnapshotFallbackModel != nil {
		prefsMap["ai_snapshot_fallback_model"] = strings.TrimSpace(*req.AISnapshotFallbackModel)
	}
	if req.AISnapshotFallbackClearAPIKey != nil && *req.AISnapshotFallbackClearAPIKey {
		prefsMap["ai_snapshot_fallback_api_key_enc"] = ""
	} else if req.AISnapshotFallbackAPIKey != nil && strings.TrimSpace(*req.AISnapshotFallbackAPIKey) != "" {
		enc, encErr := notify.EncryptSecret(s.Cfg.CredentialEncryptionKey, strings.TrimSpace(*req.AISnapshotFallbackAPIKey))
		if encErr != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "备用 AI 模型 API Key 加密失败")
			return
		}
		prefsMap["ai_snapshot_fallback_api_key_enc"] = enc
	}
	if req.StorageDeleteLocal != nil {
		prefsMap["storage_delete_local"] = *req.StorageDeleteLocal
	}
	if req.StoragePathTemplate != nil {
		prefsMap["storage_path_template"] = normalizeStoragePathTemplate(*req.StoragePathTemplate)
	}
	if req.AutoCleanSyncedDays != nil {
		days := *req.AutoCleanSyncedDays
		if days < 0 {
			days = 0
		} else if days > 3650 {
			days = 3650
		}
		prefsMap["auto_clean_synced_days"] = days
	}
	if req.WebhookFormat != nil {
		normFmt, ferr := notify.ValidateWebhookFormat(*req.WebhookFormat)
		if ferr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, ferr.Error())
			return
		}
		prefsMap["webhook_format"] = normFmt
	}
	if req.ShortcutSaveTo != nil {
		raw := strings.ToLower(strings.TrimSpace(*req.ShortcutSaveTo))
		if raw == "" || raw == "none" {
			prefsMap["shortcut_save_to"] = "none"
		} else {
			norm := normalizeStorageTarget(raw)
			if norm == "invalid" {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "shortcut_save_to must be none, local, openlist, r2, s3, or default")
				return
			}
			prefsMap["shortcut_save_to"] = norm
		}
	}
	if req.ShortcutDeleteLocal != nil {
		prefsMap["shortcut_delete_local"] = *req.ShortcutDeleteLocal
	}
	if req.S3PublicURL != nil {
		if cleaned, verr := validateObjectPublicURL(*req.S3PublicURL); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "S3 "+verr.Error())
			return
		} else {
			req.S3PublicURL = &cleaned
		}
	}
	if req.R2PublicURL != nil {
		if cleaned, verr := validateObjectPublicURL(*req.R2PublicURL); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "R2 "+verr.Error())
			return
		} else {
			req.R2PublicURL = &cleaned
		}
	}
	if req.S3Prefix != nil {
		if cleaned, verr := validateObjectPrefix(*req.S3Prefix); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "S3 默认目录无效："+verr.Error())
			return
		} else {
			req.S3Prefix = &cleaned
		}
	}
	if req.R2Prefix != nil {
		if cleaned, verr := validateObjectPrefix(*req.R2Prefix); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "R2 默认目录无效："+verr.Error())
			return
		} else {
			req.R2Prefix = &cleaned
		}
	}
	for k, v := range global.prefs {
		prefsMap[k] = v
	}
	if req.S3PublicURL != nil && global.apply {
		prefsMap["s3_public_url"] = *req.S3PublicURL
	}
	if req.R2PublicURL != nil && global.apply {
		prefsMap["r2_public_url"] = *req.R2PublicURL
	}
	if req.S3Prefix != nil && global.apply {
		prefsMap["s3_prefix"] = *req.S3Prefix
	}
	if req.R2Prefix != nil && global.apply {
		prefsMap["r2_prefix"] = *req.R2Prefix
	}
	// Migrate legacy R2 secret from s3_secret_key_enc -> r2_secret_key_enc when
	// saving R2 settings for the first time with a blank secret field.
	if global.apply && req.R2Endpoint != nil && strings.TrimSpace(*req.R2Endpoint) != "" && (req.R2SecretKey == nil || strings.TrimSpace(*req.R2SecretKey) == "") {
		var existingPrefsRaw json.RawMessage
		var existingBackend string
		if qErr := s.DB.Pool.QueryRow(r.Context(), `SELECT storage_backend, preferences FROM user_settings WHERE user_id = $1::uuid`, uid).Scan(&existingBackend, &existingPrefsRaw); qErr == nil && len(existingPrefsRaw) > 0 {
			var existingPrefs map[string]any
			if json.Unmarshal(existingPrefsRaw, &existingPrefs) == nil {
				if readPrefString(existingPrefs, "r2_secret_key_enc") == "" {
					oldS3Ep := readPrefString(existingPrefs, "s3_endpoint")
					if isR2EndpointURL(oldS3Ep) || existingBackend == "r2" {
						if oldEnc := readPrefString(existingPrefs, "s3_secret_key_enc"); oldEnc != "" {
							prefsMap["r2_secret_key_enc"] = oldEnc
							if req.S3Endpoint == nil || strings.TrimSpace(*req.S3Endpoint) == "" {
								prefsMap["s3_secret_key_enc"] = ""
							}
						}
					}
				}
			}
		}
	}
	if req.OpenListURL != nil {
		cleanedURL, verr := validateOpenListURL(*req.OpenListURL)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		}
		prefsMap["openlist_url"] = cleanedURL
	}
	if req.OpenListUsername != nil {
		prefsMap["openlist_username"] = strings.TrimSpace(*req.OpenListUsername)
	}
	if req.OpenListDefaultDir != nil {
		cleanedDir, verr := validateOpenListDir(*req.OpenListDefaultDir)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "OpenList 默认目录无效："+verr.Error())
			return
		}
		prefsMap["openlist_default_dir"] = cleanedDir
	}
	// Write-only, like s3_secret_key: an empty value keeps the stored
	// password. It is stored AES-GCM encrypted, never in plain text.
	if req.OpenListPassword != nil && *req.OpenListPassword != "" {
		enc, encErr := encryptOpenListPassword(s.Cfg.CredentialEncryptionKey, *req.OpenListPassword)
		if encErr != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "OpenList 密码加密失败，请检查服务器加密密钥配置")
			return
		}
		prefsMap["openlist_password_enc"] = enc
	}
	// Telegram Notification settings
	if req.TelegramEnabled != nil {
		prefsMap["telegram_enabled"] = *req.TelegramEnabled
	}
	if req.TelegramClearBotToken != nil && *req.TelegramClearBotToken {
		prefsMap["telegram_bot_token_enc"] = ""
	} else if req.TelegramBotToken != nil && strings.TrimSpace(*req.TelegramBotToken) != "" {
		tok := strings.TrimSpace(*req.TelegramBotToken)
		if verr := notify.ValidateBotToken(tok); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		}
		enc, encErr := notify.EncryptSecret(s.Cfg.CredentialEncryptionKey, tok)
		if encErr != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "Telegram Bot Token 加密失败，请检查服务器加密密钥配置")
			return
		}
		prefsMap["telegram_bot_token_enc"] = enc
	}
	if req.TelegramChatID != nil {
		cid := strings.TrimSpace(*req.TelegramChatID)
		if cid != "" {
			if verr := notify.ValidateChatID(cid); verr != nil {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
				return
			}
		}
		prefsMap["telegram_chat_id"] = cid
	}
	if req.TelegramThreadID != nil {
		cleanedTID, verr := notify.ValidateThreadID(*req.TelegramThreadID)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		}
		prefsMap["telegram_thread_id"] = cleanedTID
	}
	if req.TelegramAPIBase != nil && global.apply {
		rawBase := strings.TrimSpace(*req.TelegramAPIBase)
		if rawBase == "" {
			prefsMap["telegram_api_base"] = ""
		} else {
			cleanedBase, verr := notify.ValidateAPIBase(r.Context(), rawBase, s.Cfg.AllowPrivateNetworkURLs)
			if verr != nil {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
				return
			}
			prefsMap["telegram_api_base"] = cleanedBase
		}
	}
	if req.TelegramSilent != nil {
		prefsMap["telegram_silent"] = *req.TelegramSilent
	}
	if req.TGSendCoverPhoto != nil {
		prefsMap["tg_send_cover_photo"] = *req.TGSendCoverPhoto
	}
	if req.TGBotInteractiveEnabled != nil {
		prefsMap["tg_bot_interactive_enabled"] = *req.TGBotInteractiveEnabled
	}
	if req.NotifyQuietEnabled != nil {
		prefsMap["notify_quiet_enabled"] = *req.NotifyQuietEnabled
	}
	if req.NotifyQuietStart != nil {
		cleaned, verr := notify.ValidateDailyTime(*req.NotifyQuietStart)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "免打扰开始时间无效："+verr.Error())
			return
		}
		prefsMap["notify_quiet_start"] = cleaned
	}
	if req.NotifyQuietEnd != nil {
		cleaned, verr := notify.ValidateDailyTime(*req.NotifyQuietEnd)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "免打扰结束时间无效："+verr.Error())
			return
		}
		prefsMap["notify_quiet_end"] = cleaned
	}
	if req.BarkEnabled != nil {
		prefsMap["bark_enabled"] = *req.BarkEnabled
	}
	if req.BarkServerURL != nil {
		rawBark := strings.TrimSpace(*req.BarkServerURL)
		if rawBark == "" {
			prefsMap["bark_server_url"] = ""
		} else {
			cleanedBark, verr := notify.ValidateBarkServerURL(r.Context(), rawBark, s.Cfg.AllowPrivateNetworkURLs)
			if verr != nil {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
				return
			}
			prefsMap["bark_server_url"] = cleanedBark
		}
	}
	if req.BarkClearDeviceKey != nil && *req.BarkClearDeviceKey {
		prefsMap["bark_device_key_enc"] = ""
	} else if req.BarkDeviceKey != nil && strings.TrimSpace(*req.BarkDeviceKey) != "" {
		dk := strings.TrimSpace(*req.BarkDeviceKey)
		if verr := notify.ValidateBarkDeviceKey(dk); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		}
		enc, encErr := notify.EncryptSecret(s.Cfg.CredentialEncryptionKey, dk)
		if encErr != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "Bark Device Key 加密失败")
			return
		}
		prefsMap["bark_device_key_enc"] = enc
	}
	if req.TGNotifyTaskFailed != nil {
		prefsMap["tg_notify_task_failed"] = *req.TGNotifyTaskFailed
	}
	if req.TGNotifyUploadCompleted != nil {
		prefsMap["tg_notify_upload_completed"] = *req.TGNotifyUploadCompleted
	}
	if req.TGNotifyRecordingStarted != nil {
		prefsMap["tg_notify_recording_started"] = *req.TGNotifyRecordingStarted
	}
	if req.TGNotifyRecordingCompleted != nil {
		prefsMap["tg_notify_recording_completed"] = *req.TGNotifyRecordingCompleted
	}
	if req.TGNotifyLiveOnline != nil {
		prefsMap["tg_notify_live_online"] = *req.TGNotifyLiveOnline
	}
	if req.TGNotifyCookieExpired != nil {
		prefsMap["tg_notify_cookie_expired"] = *req.TGNotifyCookieExpired
	}
	if req.TGNotifySystemAlert != nil {
		prefsMap["tg_notify_system_alert"] = *req.TGNotifySystemAlert
	}
	if req.TGNotifyDailySummary != nil {
		prefsMap["tg_notify_daily_summary"] = *req.TGNotifyDailySummary
	}
	if req.TGNotifySecurityAlert != nil {
		prefsMap["tg_notify_security_alert"] = *req.TGNotifySecurityAlert
	}
	if req.TGNotifyParseSaved != nil {
		prefsMap["tg_notify_parse_saved"] = *req.TGNotifyParseSaved
	}
	if req.TGDailySummaryTime != nil {
		cleanedTime, verr := notify.ValidateDailyTime(*req.TGDailySummaryTime)
		if verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		}
		prefsMap["tg_daily_summary_time"] = cleanedTime
	}
	if req.TGTimezone != nil {
		tz := strings.TrimSpace(*req.TGTimezone)
		if tz == "" {
			tz = notify.DefaultTimezone
		}
		if _, err := time.LoadLocation(tz); err != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "无效的时区标识："+tz)
			return
		}
		prefsMap["tg_timezone"] = tz
	}
	if req.TGDiskAlertThresholdGB != nil {
		v := *req.TGDiskAlertThresholdGB
		if v < 0 {
			v = 0
		} else if v > 10000 {
			v = 10000
		}
		prefsMap["tg_disk_alert_threshold_gb"] = v
	}
	if req.TGDiskAlertThresholdPct != nil {
		v := *req.TGDiskAlertThresholdPct
		if v < 0 {
			v = 0
		} else if v > 99 {
			v = 99
		}
		prefsMap["tg_disk_alert_threshold_pct"] = v
	}
	if req.TGCookieCheckIntervalHours != nil {
		v := *req.TGCookieCheckIntervalHours
		if v < 0 {
			v = 0
		} else if v > 168 {
			v = 168
		}
		prefsMap["tg_cookie_check_interval_hours"] = v
	}
	prefsPatch, _ := json.Marshal(prefsMap)
	_, err := s.DB.Pool.Exec(r.Context(), `
		INSERT INTO user_settings (
			user_id, default_video_quality, default_video_format, default_audio_format,
			max_concurrent_downloads, max_concurrent_recordings,
			auto_download_cover, auto_download_subtitles, storage_backend, webhook_url, preferences
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb)
		ON CONFLICT (user_id) DO UPDATE SET
			default_video_quality = EXCLUDED.default_video_quality,
			default_video_format = EXCLUDED.default_video_format,
			default_audio_format = EXCLUDED.default_audio_format,
			max_concurrent_downloads = EXCLUDED.max_concurrent_downloads,
			max_concurrent_recordings = EXCLUDED.max_concurrent_recordings,
			auto_download_cover = EXCLUDED.auto_download_cover,
			auto_download_subtitles = EXCLUDED.auto_download_subtitles,
			storage_backend = EXCLUDED.storage_backend,
			webhook_url = EXCLUDED.webhook_url,
			preferences = COALESCE(user_settings.preferences, '{}'::jsonb) || EXCLUDED.preferences
	`, uid, req.DefaultVideoQuality, req.DefaultVideoFormat, req.DefaultAudioFormat,
		req.MaxConcurrentDownloads, req.MaxConcurrentRecordings, req.AutoDownloadCover,
		req.AutoDownloadSubtitles, req.StorageBackend, req.WebhookURL, string(prefsPatch))
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update settings")
		return
	}
	if global.apply {
		_, _ = s.DB.Pool.Exec(r.Context(), `UPDATE workers SET max_concurrency = $1 WHERE worker_type = 'parser'`, global.parserConcurrency)
		_, _ = s.DB.Pool.Exec(r.Context(), `UPDATE workers SET max_concurrency = $1 WHERE worker_type = 'recorder'`, global.recorderConcurrency)
		_, _ = s.DB.Pool.Exec(r.Context(), `UPDATE workers SET max_concurrency = $1 WHERE worker_type = 'media-worker'`, global.mediaWorkerConcurrency)
		s.s3Mu.Lock()
		if global.s3Endpoint != nil {
			s.S3.Endpoint = *global.s3Endpoint
		}
		if global.s3Region != nil {
			s.S3.Region = *global.s3Region
		}
		if global.s3Bucket != nil {
			s.S3.Bucket = *global.s3Bucket
		}
		s.s3Mu.Unlock()
	}
	s.GetUserSettings(w, r)
}

func normalizeStoragePathTemplate(raw string) string {
	switch strings.TrimSpace(raw) {
	case "{platform}/{streamer}", "{streamer}", "{platform}":
		return strings.TrimSpace(raw)
	default:
		return ""
	}
}
