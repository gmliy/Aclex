package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/openlist"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/s3client"
)

const objectUploadTimeout = 6 * time.Hour

type objectStorageConfig struct {
	Provider    string // "s3" or "r2"
	Endpoint    string
	Region      string
	Bucket      string
	AccessKey   string
	SecretKey   string // decrypted, memory only; never logged or returned
	HasSecret   bool
	PublicURL   string
	Prefix      string
}

func (c objectStorageConfig) configured() bool {
	return strings.TrimSpace(c.Endpoint) != "" &&
		strings.TrimSpace(c.Bucket) != "" &&
		strings.TrimSpace(c.AccessKey) != "" &&
		c.SecretKey != ""
}

func isR2EndpointURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return strings.HasSuffix(host, ".r2.cloudflarestorage.com")
}

func validateObjectPublicURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("公开访问域名无效，需以 http:// 或 https:// 开头")
	}
	if u.User != nil {
		return "", errors.New("公开访问域名不能包含用户名或密码")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("公开访问域名不能包含查询参数")
	}
	return trimmed, nil
}

func providerDisplayName(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "r2":
		return "Cloudflare R2"
	case "s3":
		return "S3"
	case "openlist":
		return "OpenList"
	default:
		return provider
	}
}

func validateObjectPrefix(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if strings.ContainsAny(p, "\\\x00") || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", errors.New("目录前缀包含非法字符")
	}
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return "", errors.New("目录前缀不能包含 .. 或空段")
		}
	}
	return p, nil
}

func readPrefString(prefs map[string]any, key string) string {
	if prefs == nil {
		return ""
	}
	if v, ok := prefs[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func readPrefBool(prefs map[string]any, key string) bool {
	if prefs == nil {
		return false
	}
	if v, ok := prefs[key].(bool); ok {
		return v
	}
	return false
}

func extractSecretFromPrefs(prefs map[string]any, encKey, encField, legacyPlainField string) (secret string, hasSecret bool, err error) {
	if v := readPrefString(prefs, encField); v != "" {
		hasSecret = true
		plain, derr := decryptOpenListPassword(encKey, v)
		if derr != nil {
			return "", true, derr
		}
		return plain, true, nil
	}
	if legacyPlainField != "" {
		if v := readPrefString(prefs, legacyPlainField); v != "" {
			return v, true, nil
		}
	}
	return "", false, nil
}

// extractObjectStorageFromPrefs extracts either "r2" or "s3" config from user preferences.
// For backward compatibility, if a user previously saved an R2 config under s3_* keys
// (before R2 and S3 had separate keys), it transparently maps that legacy config to R2
// without falsely marking S3 as configured.
func (s *Server) extractObjectStorageFromPrefs(prefs map[string]any, backend, provider string) (objectStorageConfig, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	cfg := objectStorageConfig{Provider: provider}

	hasDedicatedR2 := readPrefString(prefs, "r2_endpoint") != "" ||
		readPrefString(prefs, "r2_bucket") != "" ||
		readPrefString(prefs, "r2_access_key") != "" ||
		readPrefString(prefs, "r2_secret_key_enc") != ""
	legacyS3Endpoint := readPrefString(prefs, "s3_endpoint")
	legacyIsR2 := !hasDedicatedR2 && (isR2EndpointURL(legacyS3Endpoint) || (backend == "r2" && legacyS3Endpoint != ""))

	if provider == "r2" {
		if hasDedicatedR2 {
			cfg.Endpoint = readPrefString(prefs, "r2_endpoint")
			cfg.Region = readPrefString(prefs, "r2_region")
			cfg.Bucket = readPrefString(prefs, "r2_bucket")
			cfg.AccessKey = readPrefString(prefs, "r2_access_key")
			cfg.PublicURL = readPrefString(prefs, "r2_public_url")
			cfg.Prefix = readPrefString(prefs, "r2_prefix")
			sec, has, err := extractSecretFromPrefs(prefs, s.Cfg.CredentialEncryptionKey, "r2_secret_key_enc", "r2_secret_key")
			cfg.HasSecret = has
			if err != nil {
				return cfg, errors.New("Cloudflare R2 密钥解密失败，请在设置中重新填写 Secret Access Key")
			}
			cfg.SecretKey = sec
		} else if legacyIsR2 {
			cfg.Endpoint = legacyS3Endpoint
			cfg.Region = readPrefString(prefs, "s3_region")
			cfg.Bucket = readPrefString(prefs, "s3_bucket")
			cfg.AccessKey = readPrefString(prefs, "s3_access_key")
			cfg.PublicURL = readPrefString(prefs, "s3_public_url")
			cfg.Prefix = readPrefString(prefs, "s3_prefix")
			sec, has, err := extractSecretFromPrefs(prefs, s.Cfg.CredentialEncryptionKey, "s3_secret_key_enc", "s3_secret_key")
			cfg.HasSecret = has
			if err != nil {
				return cfg, errors.New("Cloudflare R2 密钥解密失败，请在设置中重新填写 Secret Access Key")
			}
			cfg.SecretKey = sec
		}
		if cfg.Region == "" {
			cfg.Region = "auto"
		}
		return cfg, nil
	}

	// provider == "s3"
	if !legacyIsR2 {
		cfg.Endpoint = legacyS3Endpoint
		cfg.Region = readPrefString(prefs, "s3_region")
		cfg.Bucket = readPrefString(prefs, "s3_bucket")
		cfg.AccessKey = readPrefString(prefs, "s3_access_key")
		cfg.PublicURL = readPrefString(prefs, "s3_public_url")
		cfg.Prefix = readPrefString(prefs, "s3_prefix")
		sec, has, err := extractSecretFromPrefs(prefs, s.Cfg.CredentialEncryptionKey, "s3_secret_key_enc", "s3_secret_key")
		cfg.HasSecret = has
		if err != nil {
			return cfg, errors.New("S3 密钥解密失败，请在设置中重新填写 Secret Access Key")
		}
		cfg.SecretKey = sec
	}
	// Env fallback only if prefs do not specify S3 and env is not an R2 endpoint.
	if cfg.Endpoint == "" && s.Cfg.S3Endpoint != "" && !isR2EndpointURL(s.Cfg.S3Endpoint) {
		cfg.Endpoint = s.Cfg.S3Endpoint
		if cfg.Region == "" {
			cfg.Region = s.Cfg.S3Region
		}
		if cfg.Bucket == "" {
			cfg.Bucket = s.Cfg.S3Bucket
		}
		if cfg.AccessKey == "" {
			cfg.AccessKey = s.Cfg.S3AccessKeyID
		}
		if cfg.SecretKey == "" && s.Cfg.S3SecretAccessKey != "" {
			cfg.SecretKey = s.Cfg.S3SecretAccessKey
			cfg.HasSecret = true
		}
	}
	return cfg, nil
}

type userStorageState struct {
	Backend      string
	DeleteLocal  bool
	PathTemplate string
	OpenList     openListConfig
	R2           objectStorageConfig
	S3           objectStorageConfig
}

func (s *Server) loadUserStorageState(ctx context.Context, uid string) (userStorageState, error) {
	state := userStorageState{
		Backend:  "local",
		OpenList: openListConfig{URL: defaultOpenListURL, DefaultDir: "/"},
		R2:       objectStorageConfig{Provider: "r2", Region: "auto"},
		S3:       objectStorageConfig{Provider: "s3"},
	}
	var backend string
	var prefsRaw json.RawMessage
	err := s.DB.Pool.QueryRow(ctx, `
		SELECT storage_backend, preferences FROM user_settings WHERE user_id = $1::uuid
	`, uid).Scan(&backend, &prefsRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return state, nil
		}
		return state, errors.New("读取存储设置失败")
	}
	if backend != "" {
		state.Backend = backend
	}
	var prefs map[string]any
	if len(prefsRaw) > 0 {
		_ = json.Unmarshal(prefsRaw, &prefs)
	}
	state.DeleteLocal = readPrefBool(prefs, "storage_delete_local")
	state.PathTemplate = normalizeStoragePathTemplate(readPrefString(prefs, "storage_path_template"))

	if v := readPrefString(prefs, "openlist_url"); v != "" {
		state.OpenList.URL = strings.TrimRight(v, "/")
	}
	state.OpenList.Username = readPrefString(prefs, "openlist_username")
	if v := readPrefString(prefs, "openlist_default_dir"); v != "" {
		if cleaned, verr := validateOpenListDir(v); verr == nil {
			state.OpenList.DefaultDir = cleaned
		}
	}
	if sec, has, derr := extractSecretFromPrefs(prefs, s.Cfg.CredentialEncryptionKey, "openlist_password_enc", ""); derr == nil {
		state.OpenList.HasPassword = has
		state.OpenList.Password = sec
	} else {
		state.OpenList.HasPassword = has
	}

	if r2Cfg, r2Err := s.extractObjectStorageFromPrefs(prefs, state.Backend, "r2"); r2Err == nil {
		state.R2 = r2Cfg
	}
	if s3Cfg, s3Err := s.extractObjectStorageFromPrefs(prefs, state.Backend, "s3"); s3Err == nil {
		state.S3 = s3Cfg
	}
	return state, nil
}

func (s *Server) loadObjectStorageConfig(ctx context.Context, uid, provider string) (objectStorageConfig, string, bool, error) {
	var backend string
	var prefsRaw json.RawMessage
	err := s.DB.Pool.QueryRow(ctx, `
		SELECT storage_backend, preferences FROM user_settings WHERE user_id = $1::uuid
	`, uid).Scan(&backend, &prefsRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return objectStorageConfig{Provider: provider}, "local", false, nil
		}
		return objectStorageConfig{Provider: provider}, "", false, errors.New("读取对象存储设置失败")
	}
	var prefs map[string]any
	if len(prefsRaw) > 0 {
		_ = json.Unmarshal(prefsRaw, &prefs)
	}
	cfg, cerr := s.extractObjectStorageFromPrefs(prefs, backend, provider)
	return cfg, backend, readPrefBool(prefs, "storage_delete_local"), cerr
}

func uploadMetaJSON(provider, bucket, remotePath, publicURL, targetDirOrPrefix string, deleteLocal, canceled bool, status, errMsg string, progress float64, startedAt string) string {
	payload := map[string]any{
		"provider":     provider,
		"bucket":       bucket,
		"path":         remotePath,
		"public_url":   publicURL,
		"delete_local": deleteLocal,
		"canceled":     canceled,
		"status":       status,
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
	}
	if provider == "openlist" {
		payload["target_dir"] = targetDirOrPrefix
	} else {
		payload["prefix"] = targetDirOrPrefix
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

// TestStorageConnection handles POST /api/v1/storage/test so users can verify
// R2, S3, or OpenList credentials before or after saving settings.
func (s *Server) TestStorageConnection(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	role := middleware.RoleFromContext(r.Context())
	var req struct {
		Provider         string `json:"provider"` // r2, s3, openlist
		Endpoint         string `json:"endpoint"`
		Region           string `json:"region"`
		Bucket           string `json:"bucket"`
		AccessKey        string `json:"access_key"`
		SecretKey        string `json:"secret_key"`
		PublicURL        string `json:"public_url"`
		OpenListURL      string `json:"openlist_url"`
		OpenListUsername string `json:"openlist_username"`
		OpenListPassword string `json:"openlist_password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	switch provider {
	case "r2", "s3":
		if role != "admin" {
			response.Error(w, http.StatusForbidden, response.CodeForbidden, "仅管理员可测试对象存储连接")
			return
		}
		stored, _, _, err := s.loadObjectStorageConfig(ctx, uid, provider)
		if err != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, err.Error())
			return
		}
		reqEndpoint := strings.TrimRight(strings.TrimSpace(req.Endpoint), "/")
		storedEndpoint := strings.TrimRight(strings.TrimSpace(stored.Endpoint), "/")
		sameEndpoint := reqEndpoint == "" || strings.EqualFold(reqEndpoint, storedEndpoint)
		accessKey := strings.TrimSpace(req.AccessKey)
		secretKey := strings.TrimSpace(req.SecretKey)
		if sameEndpoint {
			accessKey = firstNonEmpty(accessKey, stored.AccessKey)
			secretKey = firstNonEmpty(secretKey, stored.SecretKey)
		}
		cfg := s3client.Config{
			Endpoint:        firstNonEmpty(reqEndpoint, storedEndpoint),
			Region:          firstNonEmpty(req.Region, stored.Region),
			Bucket:          firstNonEmpty(req.Bucket, stored.Bucket),
			AccessKeyID:     accessKey,
			SecretAccessKey: secretKey,
			PublicURL:       firstNonEmpty(req.PublicURL, stored.PublicURL),
		}
		client, err := s3client.New(cfg)
		if err != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
			return
		}
		defer client.Close()
		if err := client.TestConnection(ctx); err != nil {
			response.Error(w, http.StatusBadGateway, response.CodeInternalError, sanitizeOpenListError(err, cfg.SecretAccessKey))
			return
		}
		response.OK(w, map[string]any{
			"provider": provider,
			"ok":       true,
			"message":  providerDisplayName(provider) + " 连接成功（存储桶：" + cfg.Bucket + "）",
		})
	case "openlist":
		stored, _, err := s.loadOpenListConfig(ctx, uid)
		if err != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, err.Error())
			return
		}
		reqOLURL := strings.TrimRight(strings.TrimSpace(req.OpenListURL), "/")
		storedOLURL := strings.TrimRight(strings.TrimSpace(stored.URL), "/")
		olURL := firstNonEmpty(reqOLURL, storedOLURL)
		if cleaned, verr := validateOpenListURL(olURL); verr != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, verr.Error())
			return
		} else if cleaned != "" {
			olURL = cleaned
		}
		sameOLURL := reqOLURL == "" || strings.EqualFold(olURL, storedOLURL)
		olUser := firstNonEmpty(req.OpenListUsername, stored.Username)
		olPass := strings.TrimSpace(req.OpenListPassword)
		if sameOLURL {
			olPass = firstNonEmpty(olPass, stored.Password)
		}
		client, err := openlist.New(olURL, olUser, olPass)
		if err != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
			return
		}
		if _, err := client.Login(ctx); err != nil {
			response.Error(w, http.StatusBadGateway, response.CodeInternalError, sanitizeOpenListError(err, olPass))
			return
		}
		response.OK(w, map[string]any{
			"provider": "openlist",
			"ok":       true,
			"message":  "OpenList 登录连接成功",
		})
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "provider must be r2, s3, or openlist")
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

// UploadMediaToObjectStorage handles POST /api/v1/media/{id}/upload-storage
// with body {provider: "r2"|"s3", prefix?: string, delete_local: bool}.
func (s *Server) UploadMediaToObjectStorage(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var req struct {
		Provider    string `json:"provider"`
		Prefix      string `json:"prefix"`
		DeleteLocal bool   `json:"delete_local"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider != "r2" && provider != "s3" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "provider must be r2 or s3")
		return
	}
	status, errMsg := s.startObjectStorageUpload(r.Context(), uid, id, provider, req.Prefix, req.DeleteLocal)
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

func (s *Server) startObjectStorageUpload(
	ctx context.Context,
	uid, mediaID, provider, prefixOverride string,
	deleteLocal bool,
) (int, string) {
	cfg, _, _, err := s.loadObjectStorageConfig(ctx, uid, provider)
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	if !cfg.configured() {
		return http.StatusBadRequest, providerDisplayName(provider) + " 未配置：请先在系统设置中填写服务地址、存储桶、Access Key 和 Secret Key"
	}
	prefix := strings.TrimSpace(prefixOverride)
	if prefix == "" {
		prefix = cfg.Prefix
	}
	cleanPrefix, err := validateObjectPrefix(prefix)
	if err != nil {
		return http.StatusBadRequest, "目标目录无效：" + err.Error()
	}
	client, err := s3client.New(s3client.Config{
		Endpoint:        cfg.Endpoint,
		Region:          cfg.Region,
		Bucket:          cfg.Bucket,
		AccessKeyID:     cfg.AccessKey,
		SecretAccessKey: cfg.SecretKey,
		PublicURL:       cfg.PublicURL,
		Prefix:          cleanPrefix,
	})
	if err != nil {
		return http.StatusBadRequest, err.Error()
	}

	var fileName, storagePath, uploadStatus string
	var mimeType *string
	var fileSize int64
	err = s.DB.Pool.QueryRow(ctx, `
		SELECT file_name, storage_path, file_size_bytes, upload_status, mime_type
		FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, mediaID, uid).Scan(&fileName, &storagePath, &fileSize, &uploadStatus, &mimeType)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return http.StatusNotFound, "media file not found"
		}
		return http.StatusInternalServerError, "读取媒体文件失败"
	}
	if uploadStatus == "uploading" {
		return http.StatusConflict, "该文件正在上传中，请勿重复提交"
	}
	absPath, err := s.Storage.ResolvePath(storagePath)
	if err != nil {
		return http.StatusBadRequest, "本地文件路径无效，无法上传"
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return http.StatusNotFound, "本地文件不存在，无法上传（可能已删除或已同步到远程存储后清理）"
	}

	remoteName := path.Base(strings.ReplaceAll(fileName, "\\", "/"))
	if remoteName == "" || remoteName == "." || remoteName == "/" || remoteName == ".." {
		remoteName = path.Base(strings.ReplaceAll(storagePath, "\\", "/"))
	}
	objectKey := s3client.BuildObjectKey(cleanPrefix, remoteName)
	publicURL := client.PublicObjectURL(objectKey)

	contentType := ""
	if mimeType != nil {
		contentType = strings.TrimSpace(*mimeType)
	}
	if contentType == "" {
		contentType = mime.TypeByExtension(strings.ToLower(filepath.Ext(remoteName)))
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	metaJSON := uploadMetaJSON(provider, cfg.Bucket, objectKey, publicURL, cleanPrefix, deleteLocal, false, "uploading", "", 0, startedAt)
	tag, err := s.DB.Pool.Exec(ctx, `
		UPDATE media_files
		SET upload_status = 'uploading',
		    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', $3::jsonb, true),
		    updated_at = NOW()
		WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status <> 'uploading'
	`, mediaID, uid, metaJSON)
	if err != nil {
		return http.StatusInternalServerError, "启动上传失败"
	}
	if tag.RowsAffected() == 0 {
		return http.StatusConflict, "该文件正在上传中，请勿重复提交"
	}

	_ = s.Queue.PublishEvent(ctx, queue.TaskEvent{
		UserID:    uid,
		TaskType:  "upload",
		TaskID:    mediaID,
		EventType: "status_change",
		Status:    "running",
		Payload:   map[string]any{"provider": provider, "path": objectKey},
	})

	go s.runObjectStorageUpload(client, cfg, uid, mediaID, absPath, storagePath, fileSize, cleanPrefix, objectKey, publicURL, contentType, deleteLocal, startedAt)
	return 0, ""
}

func (s *Server) runObjectStorageUpload(
	client *s3client.Client,
	cfg objectStorageConfig,
	uid, mediaID, absPath, storagePath string,
	fileSize int64,
	prefix, objectKey, publicURL, contentType string,
	deleteLocal bool,
	startedAt string,
) {
	ctx, cancel := context.WithTimeout(context.Background(), objectUploadTimeout)
	defer cancel()
	s.registerUploadCancel(mediaID, cancel)
	defer s.clearUploadCancel(mediaID)
	defer client.Close()

	provider := cfg.Provider
	s.setUploadMetric(mediaID, uploadLiveMetric{
		TotalBytes: fileSize,
		Provider:   provider,
		UpdatedAt:  time.Now(),
	})
	defer s.clearUploadMetric(mediaID)
	fail := func(err error) {
		msg := sanitizeOpenListError(err, cfg.SecretKey)
		manualCancel := errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		if manualCancel {
			msg = "已手动取消上传"
		}
		if s.Logger != nil {
			s.Logger.Warn("object storage upload failed", "provider", provider, "media_id", mediaID, "object_key", objectKey, "error", msg)
		}
		dbCtx, dbCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dbCancel()
		tag, _ := s.DB.Pool.Exec(dbCtx, `
			UPDATE media_files
			SET upload_status = 'upload_failed',
			    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', $3::jsonb, true),
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid
			  AND upload_status = 'uploading'
			  AND COALESCE(metadata->'upload'->>'started_at', '') = $4
		`, mediaID, uid, uploadMetaJSON(provider, cfg.Bucket, objectKey, publicURL, prefix, deleteLocal, manualCancel, "upload_failed", msg, 0, startedAt), startedAt)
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
				s.notifyMediaUploadFailed(uid, mediaID, provider, msg)
			}
		}
	}

	releaseSlot, slotErr := s.acquireUploadSlot(ctx, provider, func() {
		now := time.Now()
		s.setUploadMetric(mediaID, uploadLiveMetric{
			TotalBytes: fileSize,
			Provider:   provider,
			Stage:      "queued",
			UpdatedAt:  now,
		})
		dbCtx, dbCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dbCancel()
		patch, _ := json.Marshal(map[string]any{
			"progress":       0,
			"uploaded_bytes": 0,
			"speed_bps":      0,
			"stage":          "queued",
			"updated_at":     now.UTC().Format(time.RFC3339),
		})
		_, _ = s.DB.Pool.Exec(dbCtx, `
			UPDATE media_files
			SET metadata = jsonb_set(
			        COALESCE(metadata, '{}'::jsonb),
			        '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true
			    ),
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status = 'uploading'
			  AND COALESCE(metadata->'upload'->>'started_at', '') = $4
		`, mediaID, uid, string(patch), startedAt)
	})
	if slotErr != nil {
		fail(slotErr)
		return
	}
	defer releaseSlot()

	var lastDBWrite time.Time
	var lastDBPct float64
	uploadErr := client.UploadFileWithStats(ctx, absPath, objectKey, contentType, func(p s3client.UploadProgress) {
		now := time.Now()
		s.setUploadMetric(mediaID, uploadLiveMetric{
			UploadedBytes: p.UploadedBytes,
			TotalBytes:    p.TotalBytes,
			SpeedBps:      p.SpeedBps,
			Progress:      p.Percent,
			Provider:      provider,
			Stage:         "uploading",
			UpdatedAt:     now,
		})
		if now.Sub(lastDBWrite) < 2*time.Second && p.Percent-lastDBPct < 2 && p.Percent < 100 {
			return
		}
		lastDBWrite = now
		lastDBPct = p.Percent
		dbCtx, dbCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dbCancel()
		patch, _ := json.Marshal(map[string]any{
			"progress":       p.Percent,
			"uploaded_bytes": p.UploadedBytes,
			"speed_bps":      p.SpeedBps,
			"stage":          "uploading",
			"updated_at":     now.UTC().Format(time.RFC3339),
		})
		_, _ = s.DB.Pool.Exec(dbCtx, `
			UPDATE media_files
			SET metadata = jsonb_set(
			        COALESCE(metadata, '{}'::jsonb),
			        '{upload}', COALESCE(metadata->'upload', '{}'::jsonb) || $3::jsonb, true
			    ),
			    updated_at = NOW()
			WHERE id = $1::uuid AND user_id = $2::uuid AND upload_status = 'uploading'
			  AND COALESCE(metadata->'upload'->>'started_at', '') = $4
		`, mediaID, uid, string(patch), startedAt)
	})
	if uploadErr != nil {
		fail(uploadErr)
		return
	}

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
	metaJSON := uploadMetaJSON(provider, cfg.Bucket, objectKey, publicURL, prefix, deleteLocal, false, "synced", "", 100, startedAt)
	tag, err := tx.Exec(dbCtx, `
		UPDATE media_files
		SET upload_status = 'synced',
		    storage_backend = CASE WHEN $4 THEN $5 ELSE storage_backend END,
		    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', $3::jsonb, true),
		    updated_at = NOW()
		WHERE id = $1::uuid AND user_id = $2::uuid
		  AND upload_status = 'uploading'
		  AND COALESCE(metadata->'upload'->>'started_at', '') = $6
	`, mediaID, uid, metaJSON, deleteLocal, provider, startedAt)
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
		s.Logger.Info("object storage upload synced", "provider", provider, "bucket", cfg.Bucket, "media_id", mediaID, "object_key", objectKey, "delete_local", deleteLocal)
	}

	if deleteLocal && otherRefs == 0 {
		if rmErr := os.Remove(absPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			note := fmt.Sprintf("已同步到 %s，但本地文件删除失败：%s", providerDisplayName(provider), rmErr.Error())
			if s.Logger != nil {
				s.Logger.Warn("object storage upload: local delete failed", "provider", provider, "media_id", mediaID, "error", rmErr)
			}
			noteCtx, noteCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer noteCancel()
			_, _ = s.DB.Pool.Exec(noteCtx, `
				UPDATE media_files
				SET metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{upload}', $3::jsonb, true),
				    updated_at = NOW()
				WHERE id = $1::uuid AND user_id = $2::uuid
			`, mediaID, uid, uploadMetaJSON(provider, cfg.Bucket, objectKey, publicURL, prefix, deleteLocal, false, "synced", note, 100, startedAt))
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
		Payload:   map[string]any{"provider": provider, "path": objectKey},
	})
	s.notifyMediaUploadCompleted(uid, mediaID, provider, objectKey, deleteLocal)
}

func sanitizeArchiveSegment(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_", "\r", "", "\n", "")
	s = strings.TrimSpace(replacer.Replace(s))
	s = strings.Trim(s, ". ")
	if s == "" || s == "." || s == ".." {
		return ""
	}
	return truncateRunes(s, 64)
}

func (s *Server) resolveAutoUploadDestination(ctx context.Context, uid, mediaID, backend, baseDirOrPrefix, pathTemplate string) string {
	var platCode, author, recStreamer, roomTargetDir *string
	_ = s.DB.Pool.QueryRow(ctx, `
		SELECT mf.platform_code,
		       NULLIF(mf.metadata->>'author', ''),
		       lr.streamer_name,
		       NULLIF(lr.record_rules->>'target_dir', '')
		FROM media_files mf
		LEFT JOIN recording_sessions rs ON mf.source_type IN ('recording', 'recording_snapshot') AND rs.id = mf.source_task_id
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE mf.id = $1::uuid AND mf.user_id = $2::uuid
	`, mediaID, uid).Scan(&platCode, &author, &recStreamer, &roomTargetDir)

	// Per-room target_dir override wins over global template when present and valid.
	if roomTargetDir != nil && strings.TrimSpace(*roomTargetDir) != "" {
		td := strings.TrimSpace(*roomTargetDir)
		if backend == "openlist" {
			if cleaned, err := validateOpenListDir(td); err == nil {
				return cleaned
			}
		} else {
			if cleaned, err := validateObjectPrefix(strings.TrimPrefix(td, "/")); err == nil {
				return cleaned
			}
		}
	}

	if pathTemplate == "" {
		return ""
	}
	platLabel := ""
	if platCode != nil && strings.TrimSpace(*platCode) != "" {
		platLabel = sanitizeArchiveSegment(notify.PlatformDisplayName(*platCode))
	}
	streamerLabel := ""
	if recStreamer != nil && strings.TrimSpace(*recStreamer) != "" {
		streamerLabel = sanitizeArchiveSegment(*recStreamer)
	} else if author != nil && strings.TrimSpace(*author) != "" {
		streamerLabel = sanitizeArchiveSegment(*author)
	}

	var segs []string
	switch pathTemplate {
	case "{platform}/{streamer}":
		if platLabel != "" {
			segs = append(segs, platLabel)
		}
		if streamerLabel != "" {
			segs = append(segs, streamerLabel)
		}
	case "{platform}":
		if platLabel != "" {
			segs = append(segs, platLabel)
		}
	case "{streamer}":
		if streamerLabel != "" {
			segs = append(segs, streamerLabel)
		}
	}
	if len(segs) == 0 {
		return ""
	}
	sub := strings.Join(segs, "/")
	if backend == "openlist" {
		base := strings.TrimSpace(baseDirOrPrefix)
		if base == "" {
			base = "/"
		}
		joined := path.Join(base, sub)
		if cleaned, err := validateOpenListDir(joined); err == nil {
			return cleaned
		}
		return ""
	}
	base := strings.Trim(strings.TrimSpace(baseDirOrPrefix), "/")
	joined := sub
	if base != "" {
		joined = base + "/" + sub
	}
	if cleaned, err := validateObjectPrefix(joined); err == nil {
		return cleaned
	}
	return ""
}

// maybeAutoUploadMedia runs after a recording or download media file is registered.
// Depending on user_settings.storage_backend ("r2", "s3", "openlist") and
// preferences.storage_delete_local, it automatically uploads the file in the background.
func (s *Server) maybeAutoUploadMedia(uid, mediaID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, err := s.loadUserStorageState(ctx, uid)
	if err != nil {
		return
	}
	switch state.Backend {
	case "openlist":
		if !state.OpenList.configured() {
			return
		}
		targetDir := s.resolveAutoUploadDestination(ctx, uid, mediaID, "openlist", state.OpenList.DefaultDir, state.PathTemplate)
		if status, msg := s.startOpenListUpload(ctx, uid, mediaID, targetDir, state.DeleteLocal); status != 0 {
			if s.Logger != nil {
				s.Logger.Warn("openlist auto-upload not started", "media_id", mediaID, "status", status, "message", msg)
			}
		}
	case "r2":
		if !state.R2.configured() {
			return
		}
		prefix := s.resolveAutoUploadDestination(ctx, uid, mediaID, "r2", state.R2.Prefix, state.PathTemplate)
		if status, msg := s.startObjectStorageUpload(ctx, uid, mediaID, "r2", prefix, state.DeleteLocal); status != 0 {
			if s.Logger != nil {
				s.Logger.Warn("r2 auto-upload not started", "media_id", mediaID, "status", status, "message", msg)
			}
		}
	case "s3":
		if !state.S3.configured() {
			return
		}
		prefix := s.resolveAutoUploadDestination(ctx, uid, mediaID, "s3", state.S3.Prefix, state.PathTemplate)
		if status, msg := s.startObjectStorageUpload(ctx, uid, mediaID, "s3", prefix, state.DeleteLocal); status != 0 {
			if s.Logger != nil {
				s.Logger.Warn("s3 auto-upload not started", "media_id", mediaID, "status", status, "message", msg)
			}
		}
	}
}

// resolveRemoteMediaRedirect returns a presigned GET URL (or public URL) when a media file's
// local copy has been removed after syncing to R2 or S3.
func (s *Server) resolveRemoteMediaRedirect(
	ctx context.Context,
	uid string,
	uploadStatus string,
	metadata json.RawMessage,
	disposition string,
	contentType string,
) string {
	if uploadStatus != "synced" || len(metadata) == 0 {
		return ""
	}
	var meta struct {
		Upload struct {
			Provider  string `json:"provider"`
			Path      string `json:"path"`
			PublicURL string `json:"public_url"`
		} `json:"upload"`
	}
	if json.Unmarshal(metadata, &meta) != nil {
		return ""
	}
	prov := strings.ToLower(strings.TrimSpace(meta.Upload.Provider))
	if (prov != "r2" && prov != "s3") || strings.TrimSpace(meta.Upload.Path) == "" {
		return ""
	}
	cfg, _, _, err := s.loadObjectStorageConfig(ctx, uid, prov)
	if err == nil && cfg.configured() {
		if client, cerr := s3client.New(s3client.Config{
			Endpoint:        cfg.Endpoint,
			Region:          cfg.Region,
			Bucket:          cfg.Bucket,
			AccessKeyID:     cfg.AccessKey,
			SecretAccessKey: cfg.SecretKey,
			PublicURL:       cfg.PublicURL,
		}); cerr == nil {
			defer client.Close()
			return client.PresignGetURL(meta.Upload.Path, time.Hour, disposition, contentType)
		}
	}
	if cleanedPub, verr := validateObjectPublicURL(meta.Upload.PublicURL); verr == nil && cleanedPub != "" {
		return cleanedPub
	}
	return ""
}
