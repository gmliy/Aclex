package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/openlist"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

// defaultOpenListURL points at an OpenList container joined to the
// aclex Docker network (docker network connect aclex_default
// openlist). Users can override it in settings; compose.yaml also maps
// host.docker.internal for an OpenList listening on the host.
const defaultOpenListURL = "http://openlist:5244"

// openListUploadTimeout bounds one background upload goroutine. Large
// recordings over a slow link can take hours; the HTTP client itself has
// no total timeout for fs/put.
const openListUploadTimeout = 6 * time.Hour

// Stall detection and auto-retry knobs for OpenList uploads. Cloud drives
// (e.g. 115 Open / Quark) occasionally stall mid-transfer on a hung OSS
// connection or expired upload token; detecting zero-progress stalls and
// retrying once with a fresh task prevents uploads from hanging for 6 hours.
const (
	openListRemoteStallTimeout = 4 * time.Minute
	openListLocalStallTimeout  = 3 * time.Minute
	openListPollInterval       = 1500 * time.Millisecond
	openListSpeedDecayWindow   = 45 * time.Second
	openListMaxAttempts        = 2
	openListRetryBackoff       = 5 * time.Second
)

var errOpenListUploadStalled = errors.New("OpenList 上传长时间无进度")

type openListConfig struct {
	URL         string
	Username    string
	Password    string // decrypted, memory only; never logged or returned
	HasPassword bool
	DefaultDir  string
}

func (c openListConfig) configured() bool {
	return strings.TrimSpace(c.Username) != "" && c.Password != ""
}

// encryptOpenListPassword returns base64(nonce || ciphertext) for storage
// in user_settings.preferences under openlist_password_enc.
func encryptOpenListPassword(hexKey, password string) (string, error) {
	ciphertext, nonce, err := security.EncryptAESGCM(hexKey, []byte(password))
	if err != nil {
		return "", err
	}
	blob := make([]byte, 0, len(nonce)+len(ciphertext))
	blob = append(blob, nonce...)
	blob = append(blob, ciphertext...)
	return base64.StdEncoding.EncodeToString(blob), nil
}

func decryptOpenListPassword(hexKey, encoded string) (string, error) {
	blob, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return "", err
	}
	// AES-GCM standard nonce size, as produced by security.EncryptAESGCM.
	const nonceSize = 12
	if len(blob) <= nonceSize {
		return "", errors.New("stored openlist password blob too short")
	}
	plain, err := security.DecryptAESGCM(hexKey, blob[nonceSize:], blob[:nonceSize])
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// sanitizePreferencesForResponse strips secret material (S3 secret key and
// OpenList password, plain or encrypted) from the preferences JSON before
// it is returned to the client.
func sanitizePreferencesForResponse(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	var prefs map[string]any
	if err := json.Unmarshal(raw, &prefs); err != nil || prefs == nil {
		return json.RawMessage(`{}`)
	}
	delete(prefs, "s3_secret_key")
	delete(prefs, "s3_secret_key_enc")
	delete(prefs, "r2_secret_key")
	delete(prefs, "r2_secret_key_enc")
	delete(prefs, "openlist_password")
	delete(prefs, "openlist_password_enc")
	delete(prefs, "telegram_bot_token")
	delete(prefs, "telegram_bot_token_enc")
	delete(prefs, "bark_device_key")
	delete(prefs, "bark_device_key_enc")
	delete(prefs, "ai_snapshot_api_key")
	delete(prefs, "ai_snapshot_api_key_enc")
	delete(prefs, "ai_snapshot_fallback_api_key")
	delete(prefs, "ai_snapshot_fallback_api_key_enc")
	out, err := json.Marshal(prefs)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

// validateOpenListDir checks a user-supplied OpenList directory and returns
// its cleaned form ("/" for root, no trailing slash otherwise).
func validateOpenListDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "/", nil
	}
	if !strings.HasPrefix(dir, "/") {
		return "", errors.New("目录必须以 / 开头")
	}
	if strings.ContainsAny(dir, "\\\x00") || strings.ContainsFunc(dir, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", errors.New("目录包含非法字符")
	}
	for _, seg := range strings.Split(dir, "/") {
		if seg == ".." {
			return "", errors.New("目录不能包含 ..")
		}
	}
	return path.Clean(dir), nil
}

// validateOpenListURL checks and normalizes a user-supplied OpenList base
// URL. Private/LAN addresses are allowed on purpose: the whole point is
// reaching an OpenList on the same host/LAN, and only the authenticated
// account owner can set it.
func validateOpenListURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("OpenList 地址无效，需为 http:// 或 https:// 开头的完整地址")
	}
	if parsed.User != nil {
		return "", errors.New("OpenList 地址不能包含用户名/密码，请单独填写账号")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("OpenList 地址不能包含查询参数")
	}
	return raw, nil
}

// loadOpenListConfig reads the user's OpenList settings from
// user_settings.preferences and decrypts the password. It also returns the
// user's storage_backend. A user without a settings row gets defaults and
// an unconfigured config.
func (s *Server) loadOpenListConfig(ctx context.Context, uid string) (openListConfig, string, error) {
	cfg := openListConfig{URL: defaultOpenListURL, DefaultDir: "/"}
	var backend string
	var prefsRaw json.RawMessage
	err := s.DB.Pool.QueryRow(ctx, `
		SELECT storage_backend, preferences FROM user_settings WHERE user_id = $1::uuid
	`, uid).Scan(&backend, &prefsRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return cfg, "local", nil
		}
		return cfg, "", errors.New("读取 OpenList 设置失败")
	}
	if len(prefsRaw) > 0 {
		var prefs map[string]any
		if json.Unmarshal(prefsRaw, &prefs) == nil {
			if v, ok := prefs["openlist_url"].(string); ok && strings.TrimSpace(v) != "" {
				cfg.URL = strings.TrimRight(strings.TrimSpace(v), "/")
			}
			if v, ok := prefs["openlist_username"].(string); ok {
				cfg.Username = strings.TrimSpace(v)
			}
			if v, ok := prefs["openlist_default_dir"].(string); ok && strings.TrimSpace(v) != "" {
				if cleaned, verr := validateOpenListDir(v); verr == nil {
					cfg.DefaultDir = cleaned
				}
			}
			if v, ok := prefs["openlist_password_enc"].(string); ok && strings.TrimSpace(v) != "" {
				cfg.HasPassword = true
				password, derr := decryptOpenListPassword(s.Cfg.CredentialEncryptionKey, v)
				if derr != nil {
					return cfg, backend, errors.New("OpenList 密码解密失败，请在设置中重新填写密码")
				}
				cfg.Password = password
			}
		}
	}
	return cfg, backend, nil
}

// openListMetaJSON builds the metadata.openlist object stored on
// media_files: {status, path, target_dir, delete_local, canceled, error, progress, started_at, updated_at}.
// progress is 0-100; started_at marks when this upload began so the
// task center can list it as an upload task.
func openListMetaJSON(status, remotePath, targetDir string, deleteLocal, canceled bool, errMsg string, progress float64, startedAt string) string {
	raw, _ := json.Marshal(map[string]any{
		"status":       status,
		"path":         remotePath,
		"target_dir":   targetDir,
		"delete_local": deleteLocal,
		"canceled":     canceled,
		"error":        errMsg,
		"progress":     progress,
		"started_at":   startedAt,
		"finished_at": func() string {
			if status == "uploading" {
				return ""
			}
			return time.Now().UTC().Format(time.RFC3339)
		}(),
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	return string(raw)
}

// uploadProgressReader counts bytes read by the HTTP transport during
// an OpenList PUT and reports progress + smoothed real-time speed,
// throttled to changes of at least 1% or 1 second.
type uploadProgressReader struct {
	r               io.Reader
	total           int64
	read            int64
	lastPct         float64
	startedAt       time.Time
	lastSample      time.Time
	lastSampleBytes int64
	lastReport      time.Time
	speedBps        float64
	report          func(pct float64)
	reportStats     func(uploaded, total int64, pct, speedBps float64)
}

func (u *uploadProgressReader) Read(buf []byte) (int, error) {
	n, err := u.r.Read(buf)
	if n > 0 && u.total > 0 {
		now := time.Now()
		if u.startedAt.IsZero() {
			u.startedAt = now
			u.lastSample = now
		}
		u.read += int64(n)
		pct := float64(u.read) / float64(u.total) * 100
		if pct > 100 {
			pct = 100
		}
		if pct-u.lastPct >= 1 || now.Sub(u.lastReport) >= time.Second {
			dt := now.Sub(u.lastSample).Seconds()
			if dt >= 0.2 {
				inst := float64(u.read-u.lastSampleBytes) / dt
				if u.speedBps <= 0 {
					u.speedBps = inst
				} else {
					u.speedBps = 0.45*inst + 0.55*u.speedBps
				}
				u.lastSample = now
				u.lastSampleBytes = u.read
			} else if u.speedBps <= 0 {
				elapsed := now.Sub(u.startedAt).Seconds()
				if elapsed > 0.05 {
					u.speedBps = float64(u.read) / elapsed
				}
			}
			u.lastPct = pct
			u.lastReport = now
			if u.reportStats != nil {
				u.reportStats(u.read, u.total, pct, u.speedBps)
			} else if u.report != nil {
				u.report(pct)
			}
		}
	}
	return n, err
}

// sanitizeOpenListError makes an upstream error safe to store/return:
// the account password is redacted if it somehow appears, and the text is
// truncated.
func sanitizeOpenListError(err error, password string) string {
	msg := err.Error()
	if password != "" {
		msg = strings.ReplaceAll(msg, password, "***")
	}
	if utf8.RuneCountInString(msg) > 500 {
		msg = string([]rune(msg)[:500]) + "…"
	}
	return msg
}

// localFileMissingMessage explains a missing local file for stream /
// download: when the file was synced to OpenList (and the local copy
// deleted), point the user there instead of a bare storage error.
func localFileMissingMessage(uploadStatus string, metadata json.RawMessage) string {
	if uploadStatus == "synced" && len(metadata) > 0 {
		var meta struct {
			Upload struct {
				Provider string `json:"provider"`
				Path     string `json:"path"`
			} `json:"upload"`
			OpenList struct {
				Path string `json:"path"`
			} `json:"openlist"`
		}
		if json.Unmarshal(metadata, &meta) == nil {
			if meta.Upload.Provider != "" {
				name := providerDisplayName(meta.Upload.Provider)
				if meta.Upload.Path != "" {
					return "本地文件已删除，该文件已同步到 " + name + "（" + meta.Upload.Path + "），请在 " + name + " 中查看或下载"
				}
				return "本地文件已删除，该文件已同步到 " + name + "，请在 " + name + " 中查看或下载"
			}
			if meta.OpenList.Path != "" {
				return "本地文件已删除，该文件已同步到 OpenList（" + meta.OpenList.Path + "），请在 OpenList 中查看或下载"
			}
		}
		return "本地文件已删除，该文件已同步到远程存储，请在对应存储中查看或下载"
	}
	return "file not present on storage volume"
}

// ListOpenListDirs handles GET /api/v1/openlist/dirs?path=/ — lists only
// sub-directories so the frontend can offer a target-directory picker.
func (s *Server) ListOpenListDirs(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	dirPath, err := validateOpenListDir(r.URL.Query().Get("path"))
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "目录路径无效："+err.Error())
		return
	}
	cfg, _, err := s.loadOpenListConfig(r.Context(), uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, err.Error())
		return
	}
	if !cfg.configured() {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "OpenList 未配置：请先在设置中填写 OpenList 用户名和密码")
		return
	}
	client, err := openlist.New(cfg.URL, cfg.Username, cfg.Password)
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	token, err := client.Login(ctx)
	if err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, sanitizeOpenListError(err, cfg.Password))
		return
	}
	dirs, err := client.ListDirs(ctx, token, dirPath)
	if err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, sanitizeOpenListError(err, cfg.Password))
		return
	}
	response.OK(w, map[string]any{"path": dirPath, "dirs": dirs})
}

// UploadMediaToOpenList handles POST /api/v1/media/{id}/upload-openlist
// with body {target_dir, delete_local}. The upload runs in the background;
// progress is visible via media_files.upload_status / metadata.openlist.
func (s *Server) UploadMediaToOpenList(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var req struct {
		TargetDir   string `json:"target_dir"`
		DeleteLocal bool   `json:"delete_local"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	status, errMsg := s.startOpenListUpload(r.Context(), uid, id, req.TargetDir, req.DeleteLocal)
	if status != 0 {
		code := response.CodeInternalError
		switch status {
		case http.StatusBadRequest:
			code = response.CodeInvalidArgument
		case http.StatusNotFound:
			code = response.CodeNotFound
		case http.StatusConflict:
			code = response.CodeConflict
		}
		response.Error(w, status, code, errMsg)
		return
	}
	response.JSON(w, http.StatusAccepted, response.Envelope{
		Code:    response.CodeOK,
		Message: "success",
		Data:    map[string]string{"status": "uploading"},
	})
}

// startOpenListUpload validates config/file, atomically claims the media
// file (upload_status -> uploading) and launches the background upload.
// An empty targetDir falls back to the configured default directory.
// Returns (0, "") when the upload was started, otherwise an HTTP status
// and a Chinese-readable message.
func (s *Server) startOpenListUpload(ctx context.Context, uid, mediaID, targetDir string, deleteLocal bool) (int, string) {
	cfg, _, err := s.loadOpenListConfig(ctx, uid)
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	if !cfg.configured() {
		return http.StatusBadRequest, "OpenList 未配置：请先在设置中填写 OpenList 用户名和密码"
	}
	if strings.TrimSpace(targetDir) == "" {
		targetDir = cfg.DefaultDir
	}
	cleanDir, err := validateOpenListDir(targetDir)
	if err != nil {
		return http.StatusBadRequest, "目标目录无效：" + err.Error()
	}
	client, err := openlist.New(cfg.URL, cfg.Username, cfg.Password)
	if err != nil {
		return http.StatusBadRequest, err.Error()
	}

	var fileName, storagePath, uploadStatus string
	var fileSize int64
	err = s.DB.Pool.QueryRow(ctx, `
		SELECT file_name, storage_path, file_size_bytes, upload_status
		FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, mediaID, uid).Scan(&fileName, &storagePath, &fileSize, &uploadStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return http.StatusNotFound, "media file not found"
		}
		return http.StatusInternalServerError, "读取媒体文件失败"
	}
	if uploadStatus == "uploading" {
		return http.StatusConflict, "该文件正在上传到 OpenList，请勿重复提交"
	}
	absPath, err := s.Storage.ResolvePath(storagePath)
	if err != nil {
		return http.StatusBadRequest, "本地文件路径无效，无法上传"
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return http.StatusNotFound, "本地文件不存在，无法上传（可能已删除或已同步到 OpenList 后清理）"
	}

	remoteName := path.Base(strings.ReplaceAll(fileName, "\\", "/"))
	if remoteName == "" || remoteName == "." || remoteName == "/" || remoteName == ".." {
		remoteName = path.Base(strings.ReplaceAll(storagePath, "\\", "/"))
	}
	if remoteName == "" || remoteName == "." || remoteName == "/" || remoteName == ".." {
		return http.StatusBadRequest, "文件名无效，无法确定 OpenList 目标路径"
	}
	remotePath := path.Join(cleanDir, remoteName)

	// Atomic claim: only one concurrent request may flip the row to
	// uploading; the loser sees 0 rows and reports 409.
	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	olMeta := openListMetaJSON("uploading", remotePath, cleanDir, deleteLocal, false, "", 0, startedAt)
	upMeta := uploadMetaJSON("openlist", "", remotePath, "", cleanDir, deleteLocal, false, "uploading", "", 0, startedAt)
	tag, err := s.DB.Pool.Exec(ctx, `
		UPDATE media_files
		SET upload_status = 'uploading',
		    metadata = jsonb_set(
		        jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}', $3::jsonb, true),
		        '{upload}', $4::jsonb, true
		    ),
		    updated_at = NOW()
		WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status <> 'uploading'
	`, mediaID, uid, olMeta, upMeta)
	if err != nil {
		return http.StatusInternalServerError, "启动上传失败"
	}
	if tag.RowsAffected() == 0 {
		return http.StatusConflict, "该文件正在上传到 OpenList，请勿重复提交"
	}

	_ = s.Queue.PublishEvent(ctx, queue.TaskEvent{
		UserID:    uid,
		TaskType:  "upload",
		TaskID:    mediaID,
		EventType: "status_change",
		Status:    "running",
		Payload:   map[string]any{"provider": "openlist", "path": remotePath},
	})

	go s.runOpenListUpload(client, cfg.Password, uid, mediaID, absPath, storagePath, fileSize, cleanDir, remotePath, deleteLocal, startedAt)
	return 0, ""
}

// RecoverInterruptedUploads marks uploads left in "uploading" by a previous
// process (restart/deploy) as failed so they do not spin forever; the local
// file is untouched and the user can retry from the media library.
func (s *Server) RecoverInterruptedUploads(ctx context.Context) {
	tag, err := s.DB.Pool.Exec(ctx, `
		UPDATE media_files
		SET upload_status = 'upload_failed',
		    metadata = CASE
		        WHEN metadata ? 'upload' THEN jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}',
		            COALESCE(metadata->'upload', '{}'::jsonb) || '{"status":"upload_failed","error":"服务重启，上传中断，请重试"}'::jsonb, true)
		        ELSE jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}',
		            COALESCE(metadata->'openlist', '{}'::jsonb) || '{"status":"upload_failed","error":"服务重启，上传中断，请重试"}'::jsonb, true)
		    END,
		    updated_at = now()
		WHERE upload_status = 'uploading'`)
	if err != nil {
		s.Logger.Warn("recover interrupted uploads failed", "error", err)
		return
	}
	if tag.RowsAffected() > 0 {
		s.Logger.Info("marked interrupted uploads as failed", "count", tag.RowsAffected())
	}
}

// stallWatchReader wraps an io.Reader and cancels a derived context if no bytes
// are read for stallTimeout before EOF. Calling Stop releases the watchdog
// goroutine immediately.
type stallWatchReader struct {
	r        io.Reader
	cancel   context.CancelFunc
	lastUnix atomic.Int64
	eof      atomic.Bool
	stalled  atomic.Bool
	stopCh   chan struct{}
	stopOnce sync.Once
}

func newStallWatchReader(parent context.Context, r io.Reader, stallTimeout time.Duration) (context.Context, *stallWatchReader) {
	wCtx, wCancel := context.WithCancel(parent)
	w := &stallWatchReader{
		r:      r,
		cancel: wCancel,
		stopCh: make(chan struct{}),
	}
	w.lastUnix.Store(time.Now().UnixNano())
	if stallTimeout <= 0 {
		return wCtx, w
	}
	checkEvery := stallTimeout / 4
	if checkEvery < 50*time.Millisecond {
		checkEvery = 50 * time.Millisecond
	}
	if checkEvery > 15*time.Second {
		checkEvery = 15 * time.Second
	}
	go func() {
		ticker := time.NewTicker(checkEvery)
		defer ticker.Stop()
		for {
			select {
			case <-w.stopCh:
				return
			case <-parent.Done():
				return
			case <-ticker.C:
				if w.eof.Load() {
					return
				}
				last := time.Unix(0, w.lastUnix.Load())
				if time.Since(last) >= stallTimeout {
					w.stalled.Store(true)
					w.cancel()
					return
				}
			}
		}
	}()
	return wCtx, w
}

func (w *stallWatchReader) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if n > 0 {
		w.lastUnix.Store(time.Now().UnixNano())
	}
	if errors.Is(err, io.EOF) {
		w.eof.Store(true)
	}
	return n, err
}

func (w *stallWatchReader) Stalled() bool {
	return w.stalled.Load()
}

func (w *stallWatchReader) Stop() {
	w.stopOnce.Do(func() {
		close(w.stopCh)
		if w.cancel != nil {
			w.cancel()
		}
	})
}

type openListPollOptions struct {
	PollInterval     time.Duration
	StallTimeout     time.Duration
	SpeedDecayWindow time.Duration
	OnProgress       func(remoteBytes, totalBytes int64, displayPct, smoothSpeed float64, forceDB bool)
}

// pollOpenListUploadTask polls an OpenList async upload task until it succeeds,
// fails, is canceled, or stalls without progress for opts.StallTimeout.
// On stall or ctx cancellation, it requests OpenList to cancel the remote task
// so OpenList releases its temp file and stops the stuck upstream transfer.
func pollOpenListUploadTask(
	ctx context.Context,
	client *openlist.Client,
	token, taskID string,
	totalBytes int64,
	opts openListPollOptions,
) error {
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = openListPollInterval
	}
	stallTimeout := opts.StallTimeout
	if stallTimeout <= 0 {
		stallTimeout = openListRemoteStallTimeout
	}
	speedDecay := opts.SpeedDecayWindow
	if speedDecay <= 0 {
		speedDecay = openListSpeedDecayWindow
	}

	cancelRemote := func() {
		cancelCtx, cancelDone := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelDone()
		_ = client.CancelUploadTask(cancelCtx, token, taskID)
	}

	nowStart := time.Now()
	lastSampleAt := nowStart
	lastProgressAt := nowStart
	var lastRawPct float64 = -1
	var lastRemoteBytes int64
	var smoothSpeed float64
	consecutivePollErrs := 0

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			cancelRemote()
			return ctx.Err()
		case <-ticker.C:
			pCtx, pCancel := context.WithTimeout(ctx, 15*time.Second)
			tInfo, pErr := client.GetUploadTaskInfo(pCtx, token, taskID)
			pCancel()
			if pErr != nil {
				if ctx.Err() != nil {
					cancelRemote()
					return ctx.Err()
				}
				// Some OpenList builds prune finished tasks quickly; check done list first.
				dCtx, dCancel := context.WithTimeout(ctx, 10*time.Second)
				doneTask, _ := client.FindDoneUploadTask(dCtx, token, taskID)
				dCancel()
				if doneTask != nil {
					tInfo = doneTask
					pErr = nil
				} else {
					consecutivePollErrs++
					// Re-authenticate once in case OpenList's JWT expired during a long upload.
					if consecutivePollErrs == 2 {
						rCtx, rCancel := context.WithTimeout(ctx, 15*time.Second)
						if freshTok, lErr := client.Login(rCtx); lErr == nil && freshTok != "" {
							token = freshTok
						}
						rCancel()
					}
					if consecutivePollErrs >= 5 {
						return pErr
					}
					continue
				}
			}
			consecutivePollErrs = 0
			switch tInfo.State {
			case openlist.TaskStateSucceeded:
				return nil
			case openlist.TaskStateCanceled:
				return errors.New("OpenList 上传任务已被取消")
			case openlist.TaskStateErrored:
				errText := strings.TrimSpace(tInfo.Error)
				if errText == "" {
					errText = strings.TrimSpace(tInfo.Status)
				}
				if errText == "" {
					errText = "OpenList 后台转存失败"
				}
				return errors.New(errText)
			}

			rawPct := tInfo.Progress
			if rawPct < 0 {
				rawPct = 0
			}
			if rawPct > 100 {
				rawPct = 100
			}
			now := time.Now()
			progressAdvanced := rawPct > lastRawPct+0.0001
			if lastRawPct < 0 || progressAdvanced {
				lastRawPct = rawPct
				lastProgressAt = now
			} else if now.Sub(lastProgressAt) >= stallTimeout {
				cancelRemote()
				return errOpenListUploadStalled
			}

			displayPct := 5 + rawPct*0.95
			if displayPct > 99.5 {
				displayPct = 99.5
			}
			remoteBytes := int64(float64(totalBytes) * (rawPct / 100.0))
			if remoteBytes > lastRemoteBytes {
				dt := now.Sub(lastSampleAt).Seconds()
				if dt >= 0.5 {
					inst := float64(remoteBytes-lastRemoteBytes) / dt
					if smoothSpeed <= 0 {
						smoothSpeed = inst
					} else {
						smoothSpeed = 0.45*inst + 0.55*smoothSpeed
					}
					lastRemoteBytes = remoteBytes
					lastSampleAt = now
				}
			} else if now.Sub(lastSampleAt) > speedDecay {
				smoothSpeed = 0
			}
			if opts.OnProgress != nil {
				opts.OnProgress(remoteBytes, totalBytes, displayPct, smoothSpeed, progressAdvanced)
			}
		}
	}
}

func (s *Server) runOpenListUpload(client *openlist.Client, password, uid, mediaID, absPath, storagePath string, fileSize int64, targetDir, remotePath string, deleteLocal bool, startedAt string) {
	ctx, cancel := context.WithTimeout(context.Background(), openListUploadTimeout)
	defer cancel()
	s.registerUploadCancel(mediaID, cancel)
	defer s.clearUploadCancel(mediaID)
	s.setUploadMetric(mediaID, uploadLiveMetric{
		TotalBytes: fileSize,
		Provider:   "openlist",
		Stage:      "local_transfer",
		UpdatedAt:  time.Now(),
	})
	defer s.clearUploadMetric(mediaID)

	fail := func(err error) {
		msg := sanitizeOpenListError(err, password)
		manualCancel := errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		if manualCancel {
			msg = "已手动取消上传"
		}
		if s.Logger != nil {
			s.Logger.Warn("openlist upload failed", "media_id", mediaID, "remote_path", remotePath, "error", msg)
		}
		dbCtx, dbCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dbCancel()
		tag, _ := s.DB.Pool.Exec(dbCtx, `
			UPDATE media_files
			SET upload_status = 'upload_failed',
			    metadata = jsonb_set(
			        jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}', $3::jsonb, true),
			        '{upload}', $4::jsonb, true
			    ),
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid
			  AND upload_status = 'uploading'
			  AND COALESCE(metadata->'upload'->>'started_at', metadata->'openlist'->>'started_at', '') = $5
		`, mediaID, uid, openListMetaJSON("upload_failed", remotePath, targetDir, deleteLocal, manualCancel, msg, 0, startedAt), uploadMetaJSON("openlist", "", remotePath, "", targetDir, deleteLocal, manualCancel, "upload_failed", msg, 0, startedAt), startedAt)
		if tag.RowsAffected() > 0 {
			_ = s.Queue.PublishEvent(dbCtx, queue.TaskEvent{
				UserID:    uid,
				TaskType:  "upload",
				TaskID:    mediaID,
				EventType: "status_change",
				Status:    "failed",
				Message:   msg,
			})
			if !manualCancel {
				s.notifyMediaUploadFailed(uid, mediaID, "openlist", msg)
			}
		}
	}

	writeProgressDB := func(uploaded, total int64, pct, speedBps float64, stage string) {
		now := time.Now()
		dbCtx, dbCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dbCancel()
		patch, _ := json.Marshal(map[string]any{
			"progress":       pct,
			"uploaded_bytes": uploaded,
			"speed_bps":      speedBps,
			"stage":          stage,
			"updated_at":     now.UTC().Format(time.RFC3339),
		})
		_, _ = s.DB.Pool.Exec(dbCtx, `
			UPDATE media_files
			SET metadata = jsonb_set(
			        jsonb_set(
			            COALESCE(metadata, '{}'::jsonb),
			            '{openlist}', COALESCE(metadata->'openlist', '{}'::jsonb) || $3::jsonb, true
			        ),
			        '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true
			    ),
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status = 'uploading'
			  AND COALESCE(metadata->'upload'->>'started_at', metadata->'openlist'->>'started_at', '') = $4
		`, mediaID, uid, string(patch), startedAt)
	}

	// Serialize OpenList uploads so concurrent multi-GB recordings do not
	// hammer cloud-drive rate limits (115/Quark/etc.) or exhaust OpenList temp disk.
	releaseSlot, slotErr := s.acquireUploadSlot(ctx, "openlist", func() {
		s.setUploadMetric(mediaID, uploadLiveMetric{
			TotalBytes: fileSize,
			Provider:   "openlist",
			Stage:      "queued",
			UpdatedAt:  time.Now(),
		})
		writeProgressDB(0, fileSize, 0, 0, "queued")
	})
	if slotErr != nil {
		fail(slotErr)
		return
	}
	defer releaseSlot()

	var attemptErr error
	for attempt := 1; attempt <= openListMaxAttempts; attempt++ {
		if ctx.Err() != nil {
			fail(ctx.Err())
			return
		}
		if attempt > 1 {
			if s.Logger != nil {
				s.Logger.Warn("openlist upload stalled, retrying with fresh task", "media_id", mediaID, "remote_path", remotePath, "attempt", attempt)
			}
			s.setUploadMetric(mediaID, uploadLiveMetric{
				TotalBytes: fileSize,
				Provider:   "openlist",
				Stage:      "retrying",
				UpdatedAt:  time.Now(),
			})
			writeProgressDB(0, fileSize, 0, 0, "retrying")
			timer := time.NewTimer(openListRetryBackoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				fail(ctx.Err())
				return
			case <-timer.C:
			}
		}

		loginCtx, loginCancel := context.WithTimeout(ctx, 30*time.Second)
		token, err := client.Login(loginCtx)
		loginCancel()
		if err != nil {
			fail(err)
			return
		}

		// Ensure target directory (e.g. archive template {platform}/{streamer}) exists on OpenList.
		if targetDir != "" && targetDir != "/" {
			mkdirCtx, mkdirCancel := context.WithTimeout(ctx, 15*time.Second)
			_ = client.Mkdir(mkdirCtx, token, targetDir)
			mkdirCancel()
		}

		// Probe whether this OpenList account can poll background upload tasks.
		// When supported, As-Task: true lets us track real cloud-drive progress
		// (e.g. 115 / Quark / Google Drive) instead of jumping to 100% over the
		// local Docker bridge and appearing frozen while OpenList forwards bytes.
		probeCtx, probeCancel := context.WithTimeout(ctx, 8*time.Second)
		useAsyncTask := client.SupportsUploadTaskAPI(probeCtx, token)
		probeCancel()

		f, err := os.Open(absPath)
		if err != nil {
			fail(errors.New("打开本地文件失败：" + err.Error()))
			return
		}
		info, statErr := f.Stat()
		if statErr != nil || info.IsDir() {
			_ = f.Close()
			fail(errors.New("本地文件不存在或不可读，上传中止"))
			return
		}
		totalBytes := info.Size()
		var lastDBWrite time.Time
		var lastDBPct float64

		s.setUploadMetric(mediaID, uploadLiveMetric{
			TotalBytes: totalBytes,
			Provider:   "openlist",
			Stage:      "local_transfer",
			UpdatedAt:  time.Now(),
		})
		writeProgressDB(0, totalBytes, 0, 0, "local_transfer")

		if useAsyncTask {
			// Phase 1: stream local file to OpenList temp (mapped to 0..5%).
			progressReader := &uploadProgressReader{
				r:          f,
				total:      totalBytes,
				startedAt:  time.Now(),
				lastSample: time.Now(),
				reportStats: func(uploaded, total int64, pct, speedBps float64) {
					scaledPct := pct * 0.05
					if scaledPct > 5 {
						scaledPct = 5
					}
					now := time.Now()
					s.setUploadMetric(mediaID, uploadLiveMetric{
						UploadedBytes: 0,
						TotalBytes:    total,
						SpeedBps:      speedBps,
						Progress:      scaledPct,
						Provider:      "openlist",
						Stage:         "local_transfer",
						UpdatedAt:     now,
					})
					if now.Sub(lastDBWrite) < 2*time.Second && scaledPct-lastDBPct < 2 {
						return
					}
					lastDBWrite = now
					lastDBPct = scaledPct
					writeProgressDB(0, total, scaledPct, speedBps, "local_transfer")
				},
			}
			putCtx, watchReader := newStallWatchReader(ctx, progressReader, openListLocalStallTimeout)
			taskID, putErr := client.PutFileAsTask(putCtx, token, remotePath, totalBytes, watchReader)
			watchReader.Stop()
			_ = f.Close()
			if putErr != nil {
				if watchReader.Stalled() && ctx.Err() == nil {
					attemptErr = errOpenListUploadStalled
					continue
				}
				fail(putErr)
				return
			}
			if taskID != "" {
				// Phase 2: poll OpenList's real cloud-drive upload progress (5..100%).
				s.setUploadMetric(mediaID, uploadLiveMetric{
					UploadedBytes: 0,
					TotalBytes:    totalBytes,
					SpeedBps:      0,
					Progress:      5,
					Provider:      "openlist",
					Stage:         "remote_transfer",
					UpdatedAt:     time.Now(),
				})
				writeProgressDB(0, totalBytes, 5, 0, "remote_transfer")

				var lastTaskDBWrite time.Time
				var lastTaskDBPct float64 = 5
				pollErr := pollOpenListUploadTask(ctx, client, token, taskID, totalBytes, openListPollOptions{
					PollInterval:     openListPollInterval,
					StallTimeout:     openListRemoteStallTimeout,
					SpeedDecayWindow: openListSpeedDecayWindow,
					OnProgress: func(remoteBytes, total int64, displayPct, smoothSpeed float64, progressAdvanced bool) {
						now := time.Now()
						s.setUploadMetric(mediaID, uploadLiveMetric{
							UploadedBytes: remoteBytes,
							TotalBytes:    total,
							SpeedBps:      smoothSpeed,
							Progress:      displayPct,
							Provider:      "openlist",
							Stage:         "remote_transfer",
							UpdatedAt:     now,
						})
						if (progressAdvanced && (now.Sub(lastTaskDBWrite) >= 2*time.Second || displayPct-lastTaskDBPct >= 2)) ||
							now.Sub(lastTaskDBWrite) >= 15*time.Second {
							lastTaskDBWrite = now
							lastTaskDBPct = displayPct
							writeProgressDB(remoteBytes, total, displayPct, smoothSpeed, "remote_transfer")
						}
					},
				})
				if pollErr != nil {
					if errors.Is(pollErr, errOpenListUploadStalled) && ctx.Err() == nil {
						attemptErr = pollErr
						continue
					}
					fail(pollErr)
					return
				}
			}
		} else {
			// Fallback for non-admin OpenList accounts: synchronous PUT. Cap local
			// stream progress at 95% and switch to remote_transfer with 0 speed once
			// EOF is reached so UI never appears frozen at "100% · 400 MB/s".
			progressReader := &uploadProgressReader{
				r:          f,
				total:      totalBytes,
				startedAt:  time.Now(),
				lastSample: time.Now(),
				reportStats: func(uploaded, total int64, pct, speedBps float64) {
					now := time.Now()
					stage := "local_transfer"
					displayPct := pct * 0.95
					displaySpeed := speedBps
					if uploaded >= total {
						stage = "remote_transfer"
						displayPct = 95
						displaySpeed = 0
					}
					s.setUploadMetric(mediaID, uploadLiveMetric{
						UploadedBytes: uploaded,
						TotalBytes:    total,
						SpeedBps:      displaySpeed,
						Progress:      displayPct,
						Provider:      "openlist",
						Stage:         stage,
						UpdatedAt:     now,
					})
					if stage != "remote_transfer" && now.Sub(lastDBWrite) < 2*time.Second && displayPct-lastDBPct < 2 {
						return
					}
					lastDBWrite = now
					lastDBPct = displayPct
					writeProgressDB(uploaded, total, displayPct, displaySpeed, stage)
				},
			}
			putCtx, watchReader := newStallWatchReader(ctx, progressReader, openListLocalStallTimeout)
			putErr := client.PutFile(putCtx, token, remotePath, totalBytes, watchReader)
			watchReader.Stop()
			_ = f.Close()
			if putErr != nil {
				if watchReader.Stalled() && ctx.Err() == nil {
					attemptErr = errOpenListUploadStalled
					continue
				}
				fail(putErr)
				return
			}
		}
		attemptErr = nil
		break
	}
	if attemptErr != nil {
		if errors.Is(attemptErr, errOpenListUploadStalled) {
			fail(errors.New("OpenList 后台转存长时间无进度（已自动重试仍卡住），请检查网盘连接后重试"))
		} else {
			fail(attemptErr)
		}
		return
	}

	// Upload succeeded. Record it; when deleteLocal is set the record's
	// storage_backend flips to "openlist" and the local quota is released
	// exactly once here (deleteMediaFileWithStorage skips the deduction
	// for remote-backed rows so a later record delete cannot double-count).
	dbCtx, dbCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer dbCancel()
	tx, err := s.DB.Pool.Begin(dbCtx)
	if err != nil {
		fail(errors.New("上传成功，但更新同步状态失败：" + err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(dbCtx) }()

	var otherRefs int
	if deleteLocal {
		_ = tx.QueryRow(dbCtx, `
			SELECT COUNT(*) FROM media_files
			WHERE id <> $1::uuid AND (storage_path = $2 OR cover_path = $2)
		`, mediaID, storagePath).Scan(&otherRefs)
	}
	tag, err := tx.Exec(dbCtx, `
		UPDATE media_files
		SET upload_status = 'synced',
		    storage_backend = CASE WHEN $4 THEN 'openlist' ELSE storage_backend END,
		    metadata = jsonb_set(
		        jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}', $3::jsonb, true),
		        '{upload}', $5::jsonb, true
		    ),
		    updated_at = NOW()
		WHERE id = $1::uuid AND user_id = $2::uuid
		  AND upload_status = 'uploading'
		  AND COALESCE(metadata->'upload'->>'started_at', metadata->'openlist'->>'started_at', '') = $6
	`, mediaID, uid, openListMetaJSON("synced", remotePath, targetDir, deleteLocal, false, "", 100, startedAt), deleteLocal, uploadMetaJSON("openlist", "", remotePath, "", targetDir, deleteLocal, false, "synced", "", 100, startedAt), startedAt)
	if err != nil {
		fail(errors.New("上传成功，但更新同步状态失败：" + err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		return
	}
	if deleteLocal && fileSize > 0 {
		if _, err := tx.Exec(dbCtx, `
			UPDATE users SET used_storage_bytes = GREATEST(0, used_storage_bytes - $2) WHERE id = $1::uuid
		`, uid, fileSize); err != nil {
			fail(errors.New("上传成功，但更新存储用量失败：" + err.Error()))
			return
		}
	}
	if err := tx.Commit(dbCtx); err != nil {
		fail(errors.New("上传成功，但更新同步状态失败：" + err.Error()))
		return
	}
	if s.Logger != nil {
		s.Logger.Info("openlist upload synced", "media_id", mediaID, "remote_path", remotePath, "delete_local", deleteLocal)
	}

	if deleteLocal && otherRefs == 0 {
		if rmErr := os.Remove(absPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			note := "已同步到 OpenList，但本地文件删除失败：" + rmErr.Error()
			if s.Logger != nil {
				s.Logger.Warn("openlist upload: local delete failed", "media_id", mediaID, "error", rmErr)
			}
			noteCtx, noteCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer noteCancel()
			_, _ = s.DB.Pool.Exec(noteCtx, `
				UPDATE media_files
				SET metadata = jsonb_set(
				        jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}', $3::jsonb, true),
				        '{upload}', $4::jsonb, true
				    ),
				    updated_at = NOW()
				WHERE id = $1::uuid AND user_id = $2::uuid
			`, mediaID, uid, openListMetaJSON("synced", remotePath, targetDir, deleteLocal, false, note, 100, startedAt), uploadMetaJSON("openlist", "", remotePath, "", targetDir, deleteLocal, false, "synced", note, 100, startedAt))
		}
		s.diskUsageMu.Lock()
		s.diskUsageCachedAt = time.Time{}
		s.diskUsageMu.Unlock()
	}

	_ = s.Queue.PublishEvent(dbCtx, queue.TaskEvent{
		UserID:    uid,
		TaskType:  "upload",
		TaskID:    mediaID,
		EventType: "status_change",
		Status:    "completed",
		Payload:   map[string]any{"provider": "openlist", "path": remotePath},
	})
	s.notifyMediaUploadCompleted(uid, mediaID, "openlist", remotePath, deleteLocal)
}

// CancelMediaUpload handles POST /api/v1/media/{id}/cancel-upload.
//   - While uploading: cancels the active OpenList / R2 / S3 upload goroutine
//     (and OpenList async task if any). By default transitions to upload_failed
//     ("已手动取消上传") so the user can either retry or dismiss; if dismiss=true
//     is passed, resets directly back to local_only.
//   - When upload_failed: cancels/dismisses the failed state, resetting the file
//     back to local_only and clearing it from the task list.
func (s *Server) CancelMediaUpload(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var req struct {
		Dismiss bool `json:"dismiss"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	var uploadStatus string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT upload_status FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&uploadStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "读取媒体文件失败")
		return
	}
	canceledActive := s.cancelActiveUpload(id)
	s.clearUploadMetric(id)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	if uploadStatus == "upload_failed" || (uploadStatus == "uploading" && req.Dismiss) {
		patch, _ := json.Marshal(map[string]any{
			"status":      "cancelled",
			"canceled":    true,
			"cleared":     true,
			"error":       "",
			"finished_at": nowStr,
			"updated_at":  nowStr,
		})
		_, _ = s.DB.Pool.Exec(r.Context(), `
			UPDATE media_files
			SET upload_status = 'local_only',
			    metadata = CASE
			        WHEN metadata ? 'upload' AND metadata ? 'openlist' THEN
			            jsonb_set(
			                jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true),
			                '{openlist}', COALESCE(metadata->'openlist', '{}'::jsonb) || $3::jsonb, true
			            )
			        WHEN metadata ? 'upload' THEN
			            jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true)
			        WHEN metadata ? 'openlist' THEN
			            jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}', COALESCE(metadata->'openlist', '{}'::jsonb) || $3::jsonb, true)
			        ELSE COALESCE(metadata, '{}'::jsonb)
			    END,
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status IN ('uploading', 'upload_failed')
		`, id, uid, string(patch))
		_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
			UserID:    uid,
			TaskType:  "upload",
			TaskID:    id,
			EventType: "status_change",
			Status:    "cancelled",
			Message:   "已取消上传",
		})
		response.OK(w, map[string]any{"canceled": true, "dismissed": true, "was_active": canceledActive, "upload_status": "local_only"})
		return
	}

	if uploadStatus == "uploading" {
		patch, _ := json.Marshal(map[string]any{
			"status":      "upload_failed",
			"canceled":    true,
			"error":       "已手动取消上传",
			"finished_at": nowStr,
			"updated_at":  nowStr,
		})
		_, _ = s.DB.Pool.Exec(r.Context(), `
			UPDATE media_files
			SET upload_status = 'upload_failed',
			    metadata = CASE
			        WHEN metadata ? 'upload' AND metadata ? 'openlist' THEN
			            jsonb_set(
			                jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true),
			                '{openlist}', COALESCE(metadata->'openlist', '{}'::jsonb) || $3::jsonb, true
			            )
			        WHEN metadata ? 'upload' THEN
			            jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true)
			        ELSE
			            jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist}', COALESCE(metadata->'openlist', '{}'::jsonb) || $3::jsonb, true)
			    END,
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status = 'uploading'
		`, id, uid, string(patch))
		_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
			UserID:    uid,
			TaskType:  "upload",
			TaskID:    id,
			EventType: "status_change",
			Status:    "failed",
			Message:   "已手动取消上传",
		})
		response.OK(w, map[string]any{"canceled": true, "dismissed": false, "was_active": canceledActive, "upload_status": "upload_failed"})
		return
	}
	response.OK(w, map[string]any{"canceled": true, "dismissed": false, "was_active": canceledActive, "upload_status": uploadStatus})
}

// RetryMediaUpload handles POST /api/v1/media/{id}/retry-upload — restarts a
// failed or manually canceled upload using the previously chosen target
// provider, directory/prefix, and delete_local setting (with optional overrides).
func (s *Server) RetryMediaUpload(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var req struct {
		Provider    string `json:"provider"`
		TargetDir   string `json:"target_dir"`
		Prefix      string `json:"prefix"`
		DeleteLocal *bool  `json:"delete_local"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}

	var uploadStatus string
	var metadataRaw json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT upload_status, metadata FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&uploadStatus, &metadataRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "读取媒体文件失败")
		return
	}
	if uploadStatus == "uploading" {
		response.Error(w, http.StatusConflict, response.CodeConflict, "该文件正在上传中，请勿重复重试")
		return
	}
	if uploadStatus == "synced" {
		response.Error(w, http.StatusConflict, response.CodeConflict, "该文件已上传完成，无需重试")
		return
	}

	var meta struct {
		Upload *struct {
			Provider    string `json:"provider"`
			Path        string `json:"path"`
			TargetDir   string `json:"target_dir"`
			Prefix      string `json:"prefix"`
			DeleteLocal *bool  `json:"delete_local"`
		} `json:"upload"`
		OpenList *struct {
			Path        string `json:"path"`
			TargetDir   string `json:"target_dir"`
			DeleteLocal *bool  `json:"delete_local"`
		} `json:"openlist"`
	}
	if len(metadataRaw) > 0 {
		_ = json.Unmarshal(metadataRaw, &meta)
	}

	state, _ := s.loadUserStorageState(r.Context(), uid)
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider == "" && meta.Upload != nil {
		provider = strings.ToLower(strings.TrimSpace(meta.Upload.Provider))
	}
	if provider == "" && meta.OpenList != nil {
		provider = "openlist"
	}
	if provider == "" && (state.Backend == "openlist" || state.Backend == "r2" || state.Backend == "s3") {
		provider = state.Backend
	}
	if provider == "" {
		if state.OpenList.configured() {
			provider = "openlist"
		} else if state.R2.configured() {
			provider = "r2"
		} else if state.S3.configured() {
			provider = "s3"
		}
	}

	deleteLocal := state.DeleteLocal
	if meta.Upload != nil && meta.Upload.DeleteLocal != nil {
		deleteLocal = *meta.Upload.DeleteLocal
	} else if meta.OpenList != nil && meta.OpenList.DeleteLocal != nil {
		deleteLocal = *meta.OpenList.DeleteLocal
	}
	if req.DeleteLocal != nil {
		deleteLocal = *req.DeleteLocal
	}

	var status int
	var errMsg string
	switch provider {
	case "openlist":
		targetDir := strings.TrimSpace(req.TargetDir)
		if targetDir == "" && meta.OpenList != nil {
			targetDir = strings.TrimSpace(meta.OpenList.TargetDir)
		}
		if targetDir == "" && meta.Upload != nil {
			targetDir = strings.TrimSpace(meta.Upload.TargetDir)
		}
		if targetDir == "" {
			var p string
			if meta.OpenList != nil && meta.OpenList.Path != "" {
				p = meta.OpenList.Path
			} else if meta.Upload != nil && meta.Upload.Path != "" {
				p = meta.Upload.Path
			}
			if p != "" {
				d := path.Dir(p)
				if strings.HasPrefix(d, "/") {
					targetDir = d
				}
			}
		}
		status, errMsg = s.startOpenListUpload(r.Context(), uid, id, targetDir, deleteLocal)
	case "r2", "s3":
		prefix := strings.TrimSpace(req.Prefix)
		if prefix == "" && meta.Upload != nil {
			prefix = firstNonEmpty(meta.Upload.Prefix, meta.Upload.TargetDir)
		}
		if prefix == "" && meta.Upload != nil && meta.Upload.Path != "" {
			d := strings.Trim(path.Dir(meta.Upload.Path), "/")
			if d != "" && d != "." {
				prefix = d
			}
		}
		status, errMsg = s.startObjectStorageUpload(r.Context(), uid, id, provider, prefix, deleteLocal)
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "未找到可用的远程存储目标，请先在系统设置中配置 OpenList、R2 或 S3")
		return
	}

	if status != 0 {
		code := response.CodeInternalError
		switch status {
		case http.StatusBadRequest:
			code = response.CodeInvalidArgument
		case http.StatusNotFound:
			code = response.CodeNotFound
		case http.StatusConflict:
			code = response.CodeConflict
		}
		response.Error(w, status, code, errMsg)
		return
	}
	response.JSON(w, http.StatusAccepted, response.Envelope{
		Code:    response.CodeOK,
		Message: "success",
		Data:    map[string]string{"status": "uploading", "provider": provider},
	})
}

// maybeAutoUploadRecording is kept as an alias for maybeAutoUploadMedia.
func (s *Server) maybeAutoUploadRecording(uid, mediaID string) {
	s.maybeAutoUploadMedia(uid, mediaID)
}
