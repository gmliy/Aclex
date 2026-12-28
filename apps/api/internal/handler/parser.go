package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/models"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

// badIPCache remembers upstream CDN IPs that recently timed out on TCP/TLS handshake
// so subsequent images in a multi-image gallery immediately skip dead CDN nodes.
var (
	badIPMu    sync.RWMutex
	badIPUntil = make(map[string]time.Time)
)

const badIPCooldown = 5 * time.Minute

func isBadIP(ip string) bool {
	badIPMu.RLock()
	until, ok := badIPUntil[ip]
	badIPMu.RUnlock()
	if !ok {
		return false
	}
	if time.Now().After(until) {
		badIPMu.Lock()
		delete(badIPUntil, ip)
		badIPMu.Unlock()
		return false
	}
	return true
}

func markBadIP(ip string) {
	if ip == "" {
		return
	}
	now := time.Now()
	badIPMu.Lock()
	if len(badIPUntil) > 512 {
		for k, v := range badIPUntil {
			if now.After(v) {
				delete(badIPUntil, k)
			}
		}
	}
	badIPUntil[ip] = now.Add(badIPCooldown)
	badIPMu.Unlock()
}

func hasOutboundProxyEnv() bool {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

type cleanupReadCloser struct {
	io.ReadCloser
	onClose func()
	once    sync.Once
}

func (c *cleanupReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
	})
	return err
}

func dedupeNonEmptyStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func extractStringSlice(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func extractStringMap(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			ks := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(k), "\r", ""), "\n", "")
			vs := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(s), "\r", ""), "\n", "")
			if ks != "" && vs != "" {
				out[ks] = vs
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func applyExtraHeaders(req *http.Request, extra map[string]string) {
	if len(extra) == 0 {
		return
	}
	for k, v := range extra {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "user-agent":
			req.Header.Set("User-Agent", v)
		case "referer":
			req.Header.Set("Referer", v)
		case "cookie":
			req.Header.Set("Cookie", v)
		}
	}
}

func (s *Server) CreateParseTask(w http.ResponseWriter, r *http.Request) {
	s.createParseTasksInternal(w, r, "video")
}

func (s *Server) CreateImageParseTask(w http.ResponseWriter, r *http.Request) {
	s.createParseTasksInternal(w, r, "image")
}

func (s *Server) ListParseTasks(w http.ResponseWriter, r *http.Request) {
	s.listParseTasksInternal(w, r, "")
}

func (s *Server) ListImageParseTasks(w http.ResponseWriter, r *http.Request) {
	s.listParseTasksInternal(w, r, "image")
}

func (s *Server) createParseTasksInternal(w http.ResponseWriter, r *http.Request, defaultKind string) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		URL           string   `json:"url"`
		URLs          []string `json:"urls"`
		MediaKind     string   `json:"media_kind"`
		SaveTo        string   `json:"save_to"`
		StorageTarget string   `json:"storage_target"`
		TargetDir     string   `json:"target_dir"`
		Prefix        string   `json:"prefix"`
		DeleteLocal   *bool    `json:"delete_local"`
		LivePhotoMode string   `json:"live_photo_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	req.MediaKind = strings.ToLower(strings.TrimSpace(req.MediaKind))
	if defaultKind == "image" {
		req.MediaKind = "image"
	} else if req.MediaKind == "" {
		req.MediaKind = defaultKind
	}
	switch req.MediaKind {
	case "video", "image", "live", "auto":
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "media_kind must be video, image, live, or auto")
		return
	}
	urls := make([]string, 0)
	if t := extractCleanURL(req.URL); t != "" {
		urls = append(urls, t)
	}
	for _, u := range req.URLs {
		if t := extractCleanURL(u); t != "" {
			urls = append(urls, t)
		}
	}
	if len(urls) == 0 || len(urls) > 50 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "provide between 1 and 50 valid URLs")
		return
	}

	var batchID *string
	if len(urls) > 1 {
		b := uuid.NewString()
		batchID = &b
	}

	for _, rawURL := range urls {
		if _, err := security.ValidateExternalURL(r.Context(), rawURL, s.Cfg.AllowPrivateNetworkURLs); err != nil {
			response.Error(w, http.StatusBadRequest, response.CodeSSRFBlocked, err.Error())
			return
		}
		if pCode, disabled := s.isPlatformDisabledForURL(r.Context(), rawURL); disabled {
			response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+pCode+" is disabled by administrator")
			return
		}
	}

	tx, err := s.DB.Pool.Begin(r.Context())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to start transaction")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := lockUserQuotaTx(r.Context(), tx, uid, "parse"); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify parse quota")
		return
	}
	if ok, used, limit, err := checkDailyParseQuotaQ(r.Context(), tx, uid, len(urls), s.Cfg.QuotaTimezone); err != nil {
		s.Logger.Error("failed to check daily parse quota", "user_id", uid, "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify parse quota")
		return
	} else if !ok {
		response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
			fmt.Sprintf("daily parse quota exceeded (%d/%d used)", used, limit))
		return
	}

	var autoSaveInitJSON *string
	rawSaveTo := strings.TrimSpace(req.SaveTo)
	if rawSaveTo == "" {
		rawSaveTo = strings.TrimSpace(req.StorageTarget)
	}
	if normSave := normalizeStorageTarget(rawSaveTo); normSave != "" {
		resolvedTarget, cleanDir, cleanPrefix, delLocal, stCode, errMsg := s.resolveAndValidateSaveTarget(r.Context(), uid, parseSaveOptions{
			StorageTarget: normSave,
			TargetDir:     req.TargetDir,
			Prefix:        req.Prefix,
			DeleteLocal:   req.DeleteLocal,
			LivePhotoMode: req.LivePhotoMode,
		})
		if stCode != 0 {
			code := response.CodeInvalidArgument
			if stCode == http.StatusTooManyRequests {
				code = response.CodeQuotaExceeded
			} else if stCode == http.StatusInsufficientStorage {
				code = response.CodeDiskFull
			} else if stCode >= 500 {
				code = response.CodeInternalError
			}
			response.Error(w, stCode, code, errMsg)
			return
		}
		b, _ := json.Marshal(map[string]any{
			"_auto_save": map[string]any{
				"storage_target":  resolvedTarget,
				"target_dir":      cleanDir,
				"prefix":          cleanPrefix,
				"delete_local":    delLocal,
				"live_photo_mode": strings.TrimSpace(req.LivePhotoMode),
			},
		})
		sVal := string(b)
		autoSaveInitJSON = &sVal
	}

	created := make([]models.ParseTask, 0, len(urls))
	for _, rawURL := range urls {
		var task models.ParseTask
		err := tx.QueryRow(r.Context(), `
			INSERT INTO parse_tasks (user_id, batch_id, source_url, media_kind, status, result_summary)
			VALUES ($1::uuid, $2::uuid, $3, $4, 'queued', $5::jsonb)
			RETURNING id::text, batch_id::text, source_url, media_kind, platform_code, engine, status::text, progress, retry_count, created_at, updated_at
		`, uid, batchID, rawURL, req.MediaKind, autoSaveInitJSON).Scan(
			&task.ID, &task.BatchID, &task.SourceURL, &task.MediaKind, &task.PlatformCode,
			&task.Engine, &task.Status, &task.Progress, &task.RetryCount, &task.CreatedAt, &task.UpdatedAt,
		)
		if err != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to create parse task")
			return
		}
		created = append(created, task)
	}
	if err := tx.Commit(r.Context()); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to create parse task")
		return
	}

	for i, task := range created {
		if err := s.Queue.Enqueue(r.Context(), queue.QueueParse, map[string]any{
			"task_id":    task.ID,
			"user_id":    uid,
			"url":        urls[i],
			"media_kind": req.MediaKind,
		}); err != nil {
			for _, rest := range created[i:] {
				_, _ = s.DB.Pool.Exec(r.Context(), `
					UPDATE parse_tasks SET status = 'failed', error_message = 'failed to enqueue task to Redis' WHERE id = $1::uuid AND status = 'queued'
				`, rest.ID)
			}
			response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "parse queue unavailable; please retry")
			return
		}
		_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
			UserID:    uid,
			TaskType:  "parse",
			TaskID:    task.ID,
			EventType: "status_change",
			Status:    "queued",
			Message:   "Parse task queued",
		})
		s.recordSystemLog(r.Context(), "api", "info", &task.ID, nil, "parse task queued", map[string]any{
			"url":        security.RedactURL(urls[i]),
			"media_kind": req.MediaKind,
		})
	}

	if len(created) == 1 && len(req.URLs) == 0 {
		response.Created(w, created[0])
		return
	}
	response.Created(w, map[string]any{"batch_id": batchID, "tasks": created})
}

func (s *Server) listParseTasksInternal(w http.ResponseWriter, r *http.Request, defaultKind string) {
	uid := middleware.UserIDFromContext(r.Context())
	mediaKind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("media_kind")))
	if defaultKind == "image" {
		mediaKind = "image"
	} else if mediaKind == "" {
		mediaKind = defaultKind
	}
	if mediaKind != "" {
		switch mediaKind {
		case "video", "image", "live":
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media_kind filter")
			return
		}
	}
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if status != "" && !isValidTaskStatus(status) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid status filter")
		return
	}
	page, pageSize, offset := parsePagination(r)

	where := `WHERE user_id = $1::uuid`
	args := []any{uid}
	idx := 2
	if mediaKind != "" {
		where += ` AND media_kind = $` + strconv.Itoa(idx)
		args = append(args, mediaKind)
		idx++
	}
	if status != "" {
		where += ` AND status = $` + strconv.Itoa(idx) + `::task_status`
		args = append(args, status)
		idx++
	}

	var total int64
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM parse_tasks `+where, args...).Scan(&total)

	query := `
		SELECT id::text, batch_id::text, source_url, media_kind, platform_code, engine,
		       status::text, progress, retry_count, error_code, error_message, result_summary, created_at, updated_at
		FROM parse_tasks ` + where + ` ORDER BY created_at DESC LIMIT $` + strconv.Itoa(idx) + ` OFFSET $` + strconv.Itoa(idx+1)
	args = append(args, pageSize, offset)

	rows, err := s.DB.Pool.Query(r.Context(), query, args...)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list parse tasks")
		return
	}
	defer rows.Close()

	items := make([]models.ParseTask, 0)
	for rows.Next() {
		var t models.ParseTask
		if err := rows.Scan(
			&t.ID, &t.BatchID, &t.SourceURL, &t.MediaKind, &t.PlatformCode, &t.Engine,
			&t.Status, &t.Progress, &t.RetryCount, &t.ErrorCode, &t.ErrorMessage, &t.ResultSummary, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			s.Logger.Error("failed to scan parse task row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read parse tasks")
			return
		}
		items = append(items, t)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating parse task rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read parse tasks")
		return
	}
	response.Paginated(w, items, page, pageSize, total)
}

func (s *Server) GetParseTask(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid parse task id")
		return
	}
	var t models.ParseTask
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT id::text, batch_id::text, source_url, media_kind, platform_code, engine,
		       status::text, progress, retry_count, error_code, error_message, result_summary, created_at, updated_at
		FROM parse_tasks WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(
		&t.ID, &t.BatchID, &t.SourceURL, &t.MediaKind, &t.PlatformCode, &t.Engine,
		&t.Status, &t.Progress, &t.RetryCount, &t.ErrorCode, &t.ErrorMessage, &t.ResultSummary, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "parse task not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load parse task")
		return
	}
	response.OK(w, t)
}

// InternalUpdateParseTask is called by Python parser worker upon status/result update.
func (s *Server) InternalUpdateParseTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid parse task id")
		return
	}
	var req struct {
		Status        string          `json:"status"`
		Progress      *int            `json:"progress"`
		PlatformCode  *string         `json:"platform_code"`
		Engine        *string         `json:"engine"`
		WorkerID      *string         `json:"worker_id"`
		ErrorCode     *string         `json:"error_code"`
		ErrorMessage  *string         `json:"error_message"`
		ResultSummary json.RawMessage `json:"result_summary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json")
		return
	}
	if req.Status != "" && !isValidTaskStatus(req.Status) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid task status")
		return
	}
	if req.Progress != nil {
		if *req.Progress < 0 {
			v := 0
			req.Progress = &v
		} else if *req.Progress > 100 {
			v := 100
			req.Progress = &v
		}
	}

	var detectedKind *string
	if len(req.ResultSummary) > 0 {
		var kindProbe struct {
			MediaKind string `json:"media_kind"`
		}
		if json.Unmarshal(req.ResultSummary, &kindProbe) == nil {
			k := strings.ToLower(strings.TrimSpace(kindProbe.MediaKind))
			if k == "gallery" {
				k = "image"
			}
			if k == "video" || k == "image" || k == "live" {
				detectedKind = &k
			}
		}
	}

	req.PlatformCode = truncatePtrRunes(req.PlatformCode, 64)
	req.Engine = truncatePtrRunes(req.Engine, 32)
	req.WorkerID = truncatePtrRunes(req.WorkerID, 128)
	req.ErrorCode = truncatePtrRunes(req.ErrorCode, 64)

	var userID, sourceURL string
	var prevAutoSave json.RawMessage
	var finalPlatformCode *string
	var finalResultSummary json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		WITH prev AS (SELECT result_summary->'_auto_save' AS auto_save FROM parse_tasks WHERE id = $1::uuid)
		UPDATE parse_tasks
		SET status = COALESCE(NULLIF($2, '')::task_status, status),
		    progress = COALESCE($3, progress),
		    platform_code = COALESCE($4, platform_code),
		    engine = COALESCE($5, engine),
		    worker_id = COALESCE($6, worker_id),
		    error_code = COALESCE($7, error_code),
		    error_message = COALESCE($8, error_message),
		    result_summary = CASE
		        WHEN $9::jsonb IS NOT NULL AND (SELECT auto_save FROM prev) IS NOT NULL
		            THEN jsonb_set($9::jsonb, '{_auto_save}', (SELECT auto_save FROM prev), true)
		        ELSE COALESCE($9::jsonb, result_summary)
		    END,
		    media_kind = COALESCE($10, media_kind),
		    started_at = CASE WHEN $2 = 'running' AND started_at IS NULL THEN NOW() ELSE started_at END,
		    completed_at = CASE WHEN $2 IN ('completed', 'failed', 'cancelled') THEN NOW() ELSE completed_at END
		WHERE id = $1::uuid AND status NOT IN ('completed', 'failed', 'cancelled') AND NOT (status = 'interrupted' AND $2 NOT IN ('completed', 'failed'))
		RETURNING user_id::text, source_url, platform_code, result_summary, (SELECT auto_save FROM prev)
	`, id, req.Status, req.Progress, req.PlatformCode, req.Engine, req.WorkerID, req.ErrorCode, req.ErrorMessage, nullableJSON(req.ResultSummary), detectedKind).Scan(&userID, &sourceURL, &finalPlatformCode, &finalResultSummary, &prevAutoSave)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "parse task not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update parse task")
		return
	}
	var evProgress float64
	if req.Progress != nil {
		evProgress = float64(*req.Progress)
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    userID,
		TaskType:  "parse",
		TaskID:    id,
		EventType: "status_change",
		Status:    req.Status,
		Progress:  evProgress,
	})
	if req.Status == "completed" && len(prevAutoSave) > 0 && string(prevAutoSave) != "null" && len(finalResultSummary) > 0 {
		var autoCfg struct {
			StorageTarget string `json:"storage_target"`
			TargetDir     string `json:"target_dir"`
			Prefix        string `json:"prefix"`
			DeleteLocal   bool   `json:"delete_local"`
			LivePhotoMode string `json:"live_photo_mode"`
		}
		if json.Unmarshal(prevAutoSave, &autoCfg) == nil && autoCfg.StorageTarget != "" {
			s.launchSaveParseTask(userID, id, sourceURL, finalPlatformCode, finalResultSummary, autoCfg.StorageTarget, autoCfg.TargetDir, autoCfg.Prefix, autoCfg.DeleteLocal, nil, autoCfg.LivePhotoMode)
		}
	}
	response.OK(w, map[string]string{"updated": id})
}

func (s *Server) ClearParseTasks(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	tag, err := s.DB.Pool.Exec(r.Context(), `
		DELETE FROM parse_tasks
		WHERE user_id = $1::uuid AND status IN ('completed', 'failed', 'cancelled', 'interrupted')
	`, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to clear parse history")
		return
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "parse",
		EventType: "cleared",
		Status:    "deleted",
	})
	response.OK(w, map[string]int64{"deleted": tag.RowsAffected()})
}

func timestampDownloadFilename(ext string) string {
	return authorTimestampDownloadFilename("", "", ext)
}

func authorTimestampDownloadFilename(platformCode, author, ext string) string {
	cst := time.FixedZone("CST", 8*3600)
	ts := time.Now().In(cst).Format("20060102_1504")
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "" {
		ext = "mp4"
	}
	platLabel := platformFilenamePrefix(platformCode)
	safeAuthor := sanitizeSavedFilenameBase(strings.TrimSpace(author), "")
	parts := make([]string, 0, 3)
	if platLabel != "" {
		parts = append(parts, platLabel)
	}
	if safeAuthor != "" {
		parts = append(parts, safeAuthor)
	}
	parts = append(parts, ts)
	return strings.Join(parts, "_") + "." + ext
}

func formatAttachmentDisposition(fname, fallbackExt string) string {
	asciiFallback := timestampDownloadFilename(fallbackExt)
	isASCII := true
	for _, r := range fname {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			isASCII = false
			break
		}
	}
	if isASCII && fname != "" {
		asciiFallback = fname
	}
	return fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s", asciiFallback, url.PathEscape(fname))
}

func extFromContentType(ct, fallback string) string {
	lower := strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch lower {
	case "image/webp":
		return "webp"
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "video/mp4":
		return "mp4"
	case "video/quicktime":
		return "mov"
	case "video/webm":
		return "webm"
	}
	return fallback
}

// directFirstReferer reports whether a platform's direct media URL may be
// handed to the client (e.g. an iOS Shortcut) for direct download from the
// platform CDN instead of proxying through this server, and the Referer the
// client must send ("" = none). Only platforms verified on 2026-12-22 from
// a different IP with no cookie are listed: douyin/kuaishou/pipixia direct
// URLs download as-is; weibo requires a Referer. Bilibili/YouTube are
// excluded on purpose: their direct URL is video-only or low-res and the
// proxy path remuxes audio in. Callers must still fall back to the proxy
// URL when a direct download fails.
func directFirstReferer(platformCode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(platformCode)) {
	case "douyin", "kuaishou", "pipixia":
		return "", true
	case "weibo":
		return "https://weibo.com/", true
	}
	return "", false
}

// isDirectFirstURL rejects URLs a phone cannot usefully download as a file:
// non-HTTP(S) schemes and HLS playlists (the proxy remuxes those to MP4).
func isDirectFirstURL(raw string) bool {
	u := strings.TrimSpace(raw)
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return false
	}
	path := u
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	return !strings.HasSuffix(strings.ToLower(path), ".m3u8")
}

func applyPlatformHeaders(req *http.Request, platformCode string) {
	ua := "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
	switch strings.ToLower(strings.TrimSpace(platformCode)) {
	case "bilibili":
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
		req.Header.Set("Referer", "https://www.bilibili.com/")
	case "pixiv":
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
		req.Header.Set("Referer", "https://www.pixiv.net/")
	case "youtube":
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
		req.Header.Set("Referer", "https://www.youtube.com/")
	case "douyin":
		req.Header.Set("Referer", "https://www.douyin.com/")
	case "kuaishou":
		req.Header.Set("Referer", "https://www.kuaishou.com/")
	case "tiktok":
		req.Header.Set("Referer", "https://www.tiktok.com/")
	case "instagram":
		req.Header.Set("Referer", "https://www.instagram.com/")
	case "twitter":
		req.Header.Set("Referer", "https://x.com/")
	case "weibo":
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
		req.Header.Set("Referer", "https://weibo.com/")
	case "xiaohongshu":
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
		req.Header.Set("Referer", "https://www.xiaohongshu.com/")
	case "pipixia":
		req.Header.Set("Referer", "https://h5.pipix.com/")
	case "yy":
		req.Header.Set("Referer", "https://www.yy.com/")
	case "huya":
		req.Header.Set("Referer", "https://www.huya.com/")
	case "douyu":
		req.Header.Set("Referer", "https://www.douyu.com/")
	case "netease_cc":
		req.Header.Set("Referer", "https://cc.163.com/")
	case "longzhu":
		req.Header.Set("Referer", "https://www.longzhu.com/")
	case "soop":
		req.Header.Set("Referer", "https://play.sooplive.co.kr/")
	case "pandatv":
		req.Header.Set("Referer", "https://www.pandalive.co.kr/")
	case "inke":
		req.Header.Set("Referer", "https://www.inke.cn/")
	case "huajiao":
		req.Header.Set("Referer", "https://www.huajiao.com/")
	case "v6cn":
		req.Header.Set("Referer", "https://v.6.cn/")
	case "jiuxiu":
		req.Header.Set("Referer", "https://www.9xiu.com/")
	}
	req.Header.Set("User-Agent", ua)
}

// serveProxiedAvatar safely proxies a DB-stored avatar URL via the SSRF-guarded HTTP client
// with platform-appropriate headers, a strict 2MB cap, and image content-type enforcement.
func (s *Server) serveProxiedAvatar(w http.ResponseWriter, r *http.Request, avatarURL, platformCode string) {
	u := strings.TrimSpace(avatarURL)
	if u == "" {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "avatar not available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	upResp, statusCode, err := s.fetchUpstreamMedia(ctx, []string{u}, platformCode, "")
	if err != nil {
		code := response.CodeInternalError
		if statusCode == http.StatusBadRequest {
			code = response.CodeSSRFBlocked
		}
		response.Error(w, statusCode, code, err.Error())
		return
	}
	defer upResp.Body.Close()

	const maxAvatarBytes = 2 << 20
	data, err := io.ReadAll(io.LimitReader(upResp.Body, maxAvatarBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxAvatarBytes {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "failed to load avatar image")
		return
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(upResp.Header.Get("Content-Type"), ";")[0]))
	if !strings.HasPrefix(ct, "image/") || ct == "image/svg+xml" {
		detected := strings.ToLower(http.DetectContentType(data))
		if !strings.HasPrefix(detected, "image/") || detected == "image/svg+xml" {
			response.Error(w, http.StatusBadGateway, response.CodeInternalError, "upstream avatar is not an image")
			return
		}
		ct = detected
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) resolveOrderedCandidateIPs(ctx context.Context, host string) ([]string, error) {
	if ip := net.ParseIP(host); ip != nil {
		if !s.Cfg.AllowPrivateNetworkURLs && security.IsBlockedIP(ip) {
			return nil, security.ErrSSRFBlocked
		}
		return []string{ip.String()}, nil
	}
	resolveCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
	if err != nil {
		return nil, err
	}
	var healthyV4, badV4, healthyV6, badV6 []string
	seen := make(map[string]struct{}, len(addrs))
	for _, a := range addrs {
		if !s.Cfg.AllowPrivateNetworkURLs && security.IsBlockedIP(a.IP) {
			return nil, security.ErrSSRFBlocked
		}
		ipStr := a.IP.String()
		if _, dup := seen[ipStr]; dup {
			continue
		}
		seen[ipStr] = struct{}{}
		isV4 := a.IP.To4() != nil
		if isBadIP(ipStr) {
			if isV4 {
				badV4 = append(badV4, ipStr)
			} else {
				badV6 = append(badV6, ipStr)
			}
		} else {
			if isV4 {
				healthyV4 = append(healthyV4, ipStr)
			} else {
				healthyV6 = append(healthyV6, ipStr)
			}
		}
	}
	ordered := make([]string, 0, len(seen))
	ordered = append(ordered, healthyV4...)
	ordered = append(ordered, badV4...)
	ordered = append(ordered, healthyV6...)
	ordered = append(ordered, badV6...)
	return ordered, nil
}

// fetchUpstreamMedia fetches the first healthy upstream response across candidate URLs
// and across multiple resolved IPv4 addresses with fast connect/TLS timeouts and bad-IP cooldowns.
func (s *Server) fetchUpstreamMedia(
	ctx context.Context,
	candidateURLs []string,
	platformCode string,
	rangeHeader string,
	extraHeaders ...map[string]string,
) (*http.Response, int, error) {
	var extra map[string]string
	if len(extraHeaders) > 0 {
		extra = extraHeaders[0]
	}
	urls := dedupeNonEmptyStrings(candidateURLs)
	if len(urls) == 0 {
		return nil, http.StatusNotFound, errors.New("no upstream media URL available")
	}

	useProxy := hasOutboundProxyEnv()
	var lastErr error
	lastStatus := 0
	ssrfOnly := true

	doSingleAttempt := func(targetURL string, targetHost string, pinnedIP string) (*http.Response, error) {
		dialer := &net.Dialer{
			Timeout:   4 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		guardedDial := guardedDialContext(s.Cfg.AllowPrivateNetworkURLs, dialer)
		tr := &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 12 * time.Second,
			IdleConnTimeout:       30 * time.Second,
			// googlevideo intermittently 403s Go HTTP/2 requests; media
			// range streaming works fine over HTTP/1.1.
			ForceAttemptHTTP2: false,
			TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
			DialContext: func(dCtx context.Context, network, addr string) (net.Conn, error) {
				if pinnedIP != "" {
					if h, port, err := net.SplitHostPort(addr); err == nil && strings.EqualFold(h, targetHost) {
						netType := "tcp4"
						if parsedIP := net.ParseIP(pinnedIP); parsedIP != nil && parsedIP.To4() == nil {
							netType = "tcp6"
						}
						return dialer.DialContext(dCtx, netType, net.JoinHostPort(pinnedIP, port))
					}
				}
				if useProxy {
					// The proxy resolves the target host; dialing the
					// proxy itself must not be IP-pinned.
					return dialer.DialContext(dCtx, network, addr)
				}
				// Redirect hops land here: CheckRedirect re-validates
				// each URL, but dialing the hostname directly would
				// resolve it a second time unchecked (DNS rebinding).
				// The guarded dialer resolves once, rejects any blocked
				// address, and dials only the validated IPs.
				return guardedDial(dCtx, network, addr)
			},
		}
		client := &http.Client{
			Timeout:   0, // bounded by request context + transport header/handshake/dial timeouts
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 8 {
					return errors.New("too many redirects")
				}
				if _, err := security.ValidateExternalURL(req.Context(), req.URL.String(), s.Cfg.AllowPrivateNetworkURLs); err != nil {
					return err
				}
				applyPlatformHeaders(req, platformCode)
				applyExtraHeaders(req, extra)
				return nil
			},
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			tr.CloseIdleConnections()
			return nil, err
		}
		applyPlatformHeaders(req, platformCode)
		applyExtraHeaders(req, extra)
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}

		resp, err := client.Do(req)
		if err != nil {
			tr.CloseIdleConnections()
			return nil, err
		}
		resp.Body = &cleanupReadCloser{
			ReadCloser: resp.Body,
			onClose:    tr.CloseIdleConnections,
		}
		return resp, nil
	}

	for _, rawURL := range urls {
		if ctx.Err() != nil {
			return nil, http.StatusGatewayTimeout, ctx.Err()
		}
		parsedURL, err := security.ValidateExternalURL(ctx, rawURL, s.Cfg.AllowPrivateNetworkURLs)
		if err != nil {
			lastErr = err
			continue
		}
		ssrfOnly = false
		host := strings.ToLower(parsedURL.Hostname())

		if useProxy {
			resp, err := doSingleAttempt(rawURL, host, "")
			if err != nil {
				lastErr = err
				continue
			}
			if resp.StatusCode >= 400 {
				lastStatus = resp.StatusCode
				resp.Body.Close()
				lastErr = fmt.Errorf("upstream returned HTTP %d", lastStatus)
				continue
			}
			return resp, resp.StatusCode, nil
		}

		ips, err := s.resolveOrderedCandidateIPs(ctx, host)
		if err != nil || len(ips) == 0 {
			lastErr = err
			continue
		}
		maxIPs := 4
		if len(ips) < maxIPs {
			maxIPs = len(ips)
		}
		for i := 0; i < maxIPs; i++ {
			if ctx.Err() != nil {
				return nil, http.StatusGatewayTimeout, ctx.Err()
			}
			ip := ips[i]
			resp, err := doSingleAttempt(rawURL, host, ip)
			if err != nil {
				markBadIP(ip)
				lastErr = err
				continue
			}
			if resp.StatusCode >= 400 {
				lastStatus = resp.StatusCode
				resp.Body.Close()
				lastErr = fmt.Errorf("upstream returned HTTP %d", lastStatus)
				// 403/429 from CDN nodes (e.g. googlevideo) is often per-IP
				// and transient; try the next resolved IP before giving up.
				if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) && i < maxIPs-1 {
					markBadIP(ip)
					continue
				}
				// Other 4xx/5xx is usually URL/signature-level; move to next candidate URL.
				break
			}
			return resp, resp.StatusCode, nil
		}
	}

	if ssrfOnly {
		return nil, http.StatusBadRequest, errors.New("upstream media URL blocked by SSRF policy")
	}
	if lastStatus >= 400 {
		return nil, http.StatusBadGateway, fmt.Errorf("upstream returned HTTP %d", lastStatus)
	}
	if lastErr == nil {
		lastErr = errors.New("failed to fetch upstream media")
	}
	return nil, http.StatusBadGateway, lastErr
}

func (s *Server) requestLivePhotoBuild(
	ctx context.Context,
	imageURLs []string,
	videoURLs []string,
	platformCode string,
	outputFormat string,
) (*http.Response, error) {
	payload, err := json.Marshal(map[string]any{
		"image_urls":    dedupeNonEmptyStrings(imageURLs),
		"video_urls":    dedupeNonEmptyStrings(videoURLs),
		"platform_code": platformCode,
		"output_format": outputFormat,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode live photo request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Cfg.ParserServiceURL+"/internal/livephoto/build", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("failed to build live photo request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)

	client := &http.Client{Timeout: 60 * time.Second}
	return client.Do(req)
}

func (s *Server) serveLivePhotoBuild(
	w http.ResponseWriter,
	r *http.Request,
	imageURLs []string,
	videoURLs []string,
	platformCode string,
	outputFormat string,
	isDownload bool,
	author string,
) {
	resp, err := s.requestLivePhotoBuild(r.Context(), imageURLs, videoURLs, platformCode, outputFormat)
	if err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "failed to build live photo artifact")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("live photo builder returned HTTP %d", resp.StatusCode)
		}
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, msg)
		return
	}

	ext := strings.TrimSpace(resp.Header.Get("X-LivePhoto-Ext"))
	if ext == "" {
		switch outputFormat {
		case "mov":
			ext = "mov"
		case "motion":
			ext = "jpg"
		default:
			ext = "livp"
		}
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		switch ext {
		case "mov":
			ct = "video/quicktime"
		case "jpg", "jpeg":
			ct = "image/jpeg"
		default:
			ct = "application/octet-stream"
		}
	}
	w.Header().Set("Content-Type", ct)
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	if isDownload || ext == "livp" {
		fname := authorTimestampDownloadFilename(platformCode, author, ext)
		if outputFormat == "motion" && (ext == "jpg" || ext == "jpeg") {
			// MVIMG_ prefix improves Motion Photo recognition across Xiaomi, Samsung, OPPO, and Google Photos.
			fname = "MVIMG_" + fname
		}
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(fname, ext))
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 200<<20))
}

func (s *Server) serveMuxedMedia(
	w http.ResponseWriter,
	r *http.Request,
	videoURLs []string,
	audioURLs []string,
	platformCode string,
	extraHeaders map[string]string,
	isDownload bool,
	author string,
) bool {
	payload, err := json.Marshal(map[string]any{
		"video_urls":    dedupeNonEmptyStrings(videoURLs),
		"audio_urls":    dedupeNonEmptyStrings(audioURLs),
		"platform_code": platformCode,
		"headers":       extraHeaders,
	})
	if err != nil {
		return false
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.Cfg.ParserServiceURL+"/internal/media/mux", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)

	// No fixed total client timeout: bounded by request context (2h proxyCtx) and parser ffmpeg exit.
	tr := &http.Transport{
		ResponseHeaderTimeout: 35 * time.Second,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return false
	}

	maxBytes := s.Cfg.MaxDownloadSizeMB << 20
	if maxBytes <= 0 {
		maxBytes = 10 << 30
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if isDownload {
		fname := authorTimestampDownloadFilename(platformCode, author, "mp4")
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(fname, "mp4"))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxBytes))
	return true
}

func (s *Server) serveExtractedAudio(
	w http.ResponseWriter,
	r *http.Request,
	videoURLs []string,
	audioURLs []string,
	platformCode string,
	extraHeaders map[string]string,
	audioFormat string,
	isDownload bool,
	author string,
) bool {
	audioFormat = strings.ToLower(strings.TrimSpace(audioFormat))
	if audioFormat != "mp3" {
		audioFormat = "m4a"
	}
	payload, err := json.Marshal(map[string]any{
		"video_urls":    dedupeNonEmptyStrings(videoURLs),
		"audio_urls":    dedupeNonEmptyStrings(audioURLs),
		"platform_code": platformCode,
		"headers":       extraHeaders,
		"audio_only":    true,
		"audio_format":  audioFormat,
	})
	if err != nil {
		return false
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.Cfg.ParserServiceURL+"/internal/media/mux", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)

	tr := &http.Transport{ResponseHeaderTimeout: 35 * time.Second}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return false
	}

	maxBytes := s.Cfg.MaxDownloadSizeMB << 20
	if maxBytes <= 0 {
		maxBytes = 10 << 30
	}
	ct := "audio/mp4"
	if audioFormat == "mp3" {
		ct = "audio/mpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if isDownload {
		fname := authorTimestampDownloadFilename(platformCode, author, audioFormat)
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(fname, audioFormat))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxBytes))
	return true
}

type parsedSummaryItem struct {
	URL                 string   `json:"url"`
	BackupURLs          []string `json:"backup_urls"`
	LiveVideoURL        string   `json:"live_video_url"`
	LiveVideoBackupURLs []string `json:"live_video_backup_urls"`
	IsLivePhoto         bool     `json:"is_live_photo"`
	Filename            string   `json:"filename"`
	Ext                 string   `json:"ext"`
	Width               int      `json:"width"`
	Height              int      `json:"height"`
}

func (item parsedSummaryItem) imageCandidates() []string {
	cands := make([]string, 0, 1+len(item.BackupURLs))
	if u := strings.TrimSpace(item.URL); u != "" {
		cands = append(cands, u)
	}
	cands = append(cands, item.BackupURLs...)
	return dedupeNonEmptyStrings(cands)
}

func (item parsedSummaryItem) liveVideoCandidates() []string {
	cands := make([]string, 0, 1+len(item.LiveVideoBackupURLs))
	if u := strings.TrimSpace(item.LiveVideoURL); u != "" {
		cands = append(cands, u)
	}
	cands = append(cands, item.LiveVideoBackupURLs...)
	return dedupeNonEmptyStrings(cands)
}

// rewriteM3U8RelativeURLs absolutizes segment/key URIs in an HLS playlist
// against the final upstream URL. Without this the browser resolves
// relative segment paths against our own domain and 404s (seen with
// X/Twitter amplify_video playlists).
var m3u8URIAttrRe = regexp.MustCompile(`URI="([^"]+)"`)

func rewriteM3U8RelativeURLs(body []byte, base *url.URL) []byte {
	if base == nil {
		return body
	}
	lines := strings.Split(string(body), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			lines[i] = m3u8URIAttrRe.ReplaceAllStringFunc(line, func(m string) string {
				sub := m3u8URIAttrRe.FindStringSubmatch(m)
				if len(sub) != 2 {
					return m
				}
				if ref, err := url.Parse(sub[1]); err == nil && !ref.IsAbs() {
					return `URI="` + base.ResolveReference(ref).String() + `"`
				}
				return m
			})
			continue
		}
		if ref, err := url.Parse(trimmed); err == nil && !ref.IsAbs() {
			lines[i] = base.ResolveReference(ref).String()
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func isM3U8Response(contentType string, candidateURLs []string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8") {
		return true
	}
	for _, u := range candidateURLs {
		if strings.Contains(strings.ToLower(strings.Split(u, "?")[0]), ".m3u8") {
			return true
		}
	}
	return false
}

// safeProxyContentType whitelists upstream content types that may be
// served inline from our origin; anything else (html/svg/js/...) is
// downgraded to an octet-stream attachment to avoid stored XSS.
func safeProxyContentType(ct string) (string, bool) {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	switch {
	case strings.HasPrefix(base, "image/") && base != "image/svg+xml":
		return base, true
	case strings.HasPrefix(base, "video/"), strings.HasPrefix(base, "audio/"):
		return base, true
	case base == "application/vnd.apple.mpegurl" || base == "application/x-mpegurl":
		return base, true
	default:
		return "application/octet-stream", false
	}
}

func sanitizeExt(ext, fallback string) string {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "" || len(ext) > 10 {
		return fallback
	}
	for _, c := range ext {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return fallback
		}
	}
	return ext
}

// ProxyParseTaskMedia streams parsed video/image/live-photo directly from upstream CDN to the user's browser/phone
// without writing anything to server storage.
func (s *Server) ProxyParseTaskMedia(w http.ResponseWriter, r *http.Request) {
	// Bound total proxy duration so a stalled upstream cannot pin a
	// connection forever (generous: large video downloads are slow).
	proxyCtx, cancelProxy := context.WithTimeout(r.Context(), 2*time.Hour)
	defer cancelProxy()
	r = r.WithContext(proxyCtx)
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid parse task id")
		return
	}
	var rawSummary json.RawMessage
	var platformCode *string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT platform_code, result_summary
		FROM parse_tasks
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&platformCode, &rawSummary)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "parse task not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load parse task")
		return
	}
	if len(rawSummary) == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "no parsed media available")
		return
	}
	var summary struct {
		MediaKind    string              `json:"media_kind"`
		Title        string              `json:"title"`
		Author       string              `json:"author"`
		AuthorAvatar string              `json:"author_avatar"`
		ThumbnailURL string              `json:"thumbnail_url"`
		Items        []parsedSummaryItem `json:"items"`
		RawSummary   map[string]any      `json:"raw_summary"`
	}
	if err := json.Unmarshal(rawSummary, &summary); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "invalid parse summary")
		return
	}

	pCode := ""
	if platformCode != nil {
		pCode = strings.ToLower(strings.TrimSpace(*platformCode))
	}

	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	part := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("part")))
	liveMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("live_mode")))
	index, _ := strconv.Atoi(r.URL.Query().Get("index"))
	if index < 0 {
		index = 0
	}
	isDownload := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
	isAll := r.URL.Query().Get("all") == "1" || strings.EqualFold(r.URL.Query().Get("all"), "true")

	// Stream all gallery images (and any Live Photo motion videos) as a
	// single ZIP archive. Entries are fetched and written one at a time
	// (never all resident in memory), with entry-count, per-entry and
	// total-size caps; oversized entries are skipped, not truncated.
	if isAll && len(summary.Items) > 0 {
		const (
			maxZipItems      = 200
			maxZipImageBytes = 30 << 20
			maxZipVideoBytes = 50 << 20
			maxZipTotalBytes = 1 << 30
		)
		items := summary.Items
		if len(items) > maxZipItems {
			items = items[:maxZipItems]
		}
		fname := authorTimestampDownloadFilename(pCode, summary.Author, "zip")
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(fname, "zip"))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)

		zipCtx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
		defer cancel()
		zw := zip.NewWriter(w)
		defer zw.Close()
		var totalWritten int64
		writeEntry := func(name string, cands []string, fallbackExt string, limit int64) {
			if totalWritten >= maxZipTotalBytes {
				return
			}
			upResp, _, err := s.fetchUpstreamMedia(zipCtx, cands, pCode, "")
			if err != nil {
				return
			}
			defer upResp.Body.Close()
			if upResp.ContentLength > limit {
				return
			}
			// Peek limit+1 bytes via a bounded copy: if the entry is
			// oversized we have already started writing it, so first
			// verify size from headers when available and otherwise
			// stream with a hard cap (entry is then truncated only
			// when upstream lied about/absent Content-Length).
			ext := extFromContentType(upResp.Header.Get("Content-Type"), fallbackExt)
			if ext == "" {
				ext = "jpg"
			}
			hdr := &zip.FileHeader{
				Name:     fmt.Sprintf(name, ext),
				Method:   zip.Store, // media is already compressed
				Modified: time.Now(),
			}
			ew, err := zw.CreateHeader(hdr)
			if err != nil {
				return
			}
			remaining := maxZipTotalBytes - totalWritten
			if limit > remaining {
				limit = remaining
			}
			n, _ := io.Copy(ew, io.LimitReader(upResp.Body, limit))
			totalWritten += n
		}
		writeBuiltLiveEntry := func(entryName string, imgCands, vidCands []string, outFmt string, limit int64) bool {
			if totalWritten >= maxZipTotalBytes {
				return false
			}
			resp, err := s.requestLivePhotoBuild(zipCtx, imgCands, vidCands, pCode, outFmt)
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			if resp.StatusCode >= 400 || resp.ContentLength > limit {
				return false
			}
			hdr := &zip.FileHeader{
				Name:     entryName,
				Method:   zip.Store,
				Modified: time.Now(),
			}
			ew, err := zw.CreateHeader(hdr)
			if err != nil {
				return false
			}
			remaining := maxZipTotalBytes - totalWritten
			if limit > remaining {
				limit = remaining
			}
			n, _ := io.Copy(ew, io.LimitReader(resp.Body, limit))
			totalWritten += n
			return n > 0
		}
		for i, item := range items {
			if zipCtx.Err() != nil {
				break
			}
			imgCands := item.imageCandidates()
			vidCands := item.liveVideoCandidates()
			if len(imgCands) > 0 && len(vidCands) > 0 && (liveMode == "motion" || liveMode == "livp") {
				entryName := fmt.Sprintf("MVIMG_%02d.jpg", i+1)
				if liveMode == "livp" {
					entryName = fmt.Sprintf("%02d_live.livp", i+1)
				}
				if writeBuiltLiveEntry(entryName, imgCands, vidCands, liveMode, maxZipImageBytes+maxZipVideoBytes) {
					continue
				}
			}
			if len(imgCands) > 0 {
				writeEntry(fmt.Sprintf("%02d.%%s", i+1), imgCands, item.Ext, maxZipImageBytes)
			}
			if len(vidCands) > 0 {
				writeEntry(fmt.Sprintf("%02d_live.%%s", i+1), vidCands, "mp4", maxZipVideoBytes)
			}
		}
		return
	}

	var candidateURLs []string
	var extraHeaders map[string]string
	ext := "mp4"

	if kind == "avatar" {
		s.serveProxiedAvatar(w, r, summary.AuthorAvatar, pCode)
		return
	}
	if kind == "thumb" {
		if u := strings.TrimSpace(summary.ThumbnailURL); u != "" {
			candidateURLs = []string{u}
		}
		ext = "jpg"
	} else if len(summary.Items) > 0 {
		if index >= len(summary.Items) {
			index = 0
		}
		item := summary.Items[index]
		liveVideos := item.liveVideoCandidates()
		imgCands := item.imageCandidates()

		if (part == "livp" || part == "mov" || part == "motion") && len(liveVideos) > 0 {
			s.serveLivePhotoBuild(w, r, imgCands, liveVideos, pCode, part, isDownload, summary.Author)
			return
		}
		if part == "video" && len(liveVideos) > 0 {
			candidateURLs = liveVideos
			ext = "mp4"
		} else {
			candidateURLs = imgCands
			ext = sanitizeExt(item.Ext, "jpg")
		}
	} else if summary.RawSummary != nil {
		extraHeaders = extractStringMap(summary.RawSummary["play_headers"])
		if pu, ok := summary.RawSummary["play_url"].(string); ok && strings.TrimSpace(pu) != "" {
			candidateURLs = append(candidateURLs, strings.TrimSpace(pu))
		}
		candidateURLs = append(candidateURLs, extractStringSlice(summary.RawSummary["backup_play_urls"])...)

		// DASH audio+video remuxing:
		// - Always remux when needs_mux is true (e.g. Bilibili video-only DASH .m4s has no audio track).
		// - On download, remux high-res H.264 video + AAC audio when available (e.g. YouTube 1080p vs 360p).
		needsMux, _ := summary.RawSummary["needs_mux"].(bool)
		var muxVideoURLs, muxAudioURLs []string
		if mv, ok := summary.RawSummary["mux_video_url"].(string); ok && strings.TrimSpace(mv) != "" {
			muxVideoURLs = append(muxVideoURLs, strings.TrimSpace(mv))
		}
		muxVideoURLs = append(muxVideoURLs, extractStringSlice(summary.RawSummary["backup_mux_video_urls"])...)
		if au, ok := summary.RawSummary["audio_url"].(string); ok && strings.TrimSpace(au) != "" {
			muxAudioURLs = append(muxAudioURLs, strings.TrimSpace(au))
		}
		muxAudioURLs = append(muxAudioURLs, extractStringSlice(summary.RawSummary["backup_audio_urls"])...)

		// On-demand audio extraction (part=audio&audio_format=m4a|mp3)
		if part == "audio" {
			aFmt := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("audio_format")))
			vCands := muxVideoURLs
			if len(vCands) == 0 {
				vCands = candidateURLs
			}
			if s.serveExtractedAudio(w, r, vCands, muxAudioURLs, pCode, extraHeaders, aFmt, isDownload, summary.Author) {
				return
			}
			response.Error(w, http.StatusBadGateway, response.CodeInternalError, "音频提取失败，请稍后重试")
			return
		}

		if len(muxAudioURLs) > 0 && (needsMux || isDownload) {
			vCands := muxVideoURLs
			if len(vCands) == 0 {
				vCands = candidateURLs
			}
			if len(vCands) > 0 && s.serveMuxedMedia(w, r, vCands, muxAudioURLs, pCode, extraHeaders, isDownload, summary.Author) {
				return
			}
		}

		// HLS VOD download (e.g. Twitch VOD .m3u8): remux playlist into a real MP4
		// instead of serving the raw #EXTM3U text file renamed as .mp4.
		if isDownload && isM3U8Response("", candidateURLs) {
			if s.serveMuxedMedia(w, r, candidateURLs, nil, pCode, extraHeaders, true, summary.Author) {
				return
			}
		}
	}

	if len(candidateURLs) == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "no direct streamable media URL found for this parse task")
		return
	}

	upResp, statusCode, err := s.fetchUpstreamMedia(r.Context(), candidateURLs, pCode, r.Header.Get("Range"), extraHeaders)
	if err != nil {
		code := response.CodeInternalError
		if statusCode == http.StatusBadRequest {
			code = response.CodeSSRFBlocked
		}
		response.Error(w, statusCode, code, err.Error())
		return
	}
	defer upResp.Body.Close()

	// HLS playlists: rewrite relative URIs for preview, or remux into real MP4 for download.
	if isM3U8Response(upResp.Header.Get("Content-Type"), candidateURLs) {
		if isDownload {
			upResp.Body.Close()
			if s.serveMuxedMedia(w, r, candidateURLs, nil, pCode, extraHeaders, true, summary.Author) {
				return
			}
			response.Error(w, http.StatusBadGateway, response.CodeInternalError, "failed to remux HLS stream for download")
			return
		}
		if upResp.StatusCode == http.StatusPartialContent {
			// A ranged manifest fragment cannot be rewritten safely; refetch whole.
			upResp.Body.Close()
			fullResp, _, ferr := s.fetchUpstreamMedia(r.Context(), candidateURLs, pCode, "", extraHeaders)
			if ferr != nil {
				response.Error(w, http.StatusBadGateway, response.CodeInternalError, ferr.Error())
				return
			}
			upResp = fullResp
			defer upResp.Body.Close()
		}
		body, readErr := io.ReadAll(io.LimitReader(upResp.Body, 2<<20))
		if readErr != nil {
			response.Error(w, http.StatusBadGateway, response.CodeInternalError, "failed to read upstream playlist")
			return
		}
		var baseURL *url.URL
		if upResp.Request != nil {
			baseURL = upResp.Request.URL
		}
		body = rewriteM3U8RelativeURLs(body, baseURL)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}

	ct := upResp.Header.Get("Content-Type")
	baseCT := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	ext = sanitizeExt(extFromContentType(ct, ext), "mp4")
	// Some video/image CDNs (e.g. Twitch Clips) serve MP4s as binary/octet-stream
	// or application/octet-stream. Map those to the known media MIME type so inline
	// <video>/<img> preview works while still blocking HTML/SVG/JS.
	if baseCT == "" || baseCT == "application/octet-stream" || baseCT == "binary/octet-stream" {
		switch ext {
		case "jpg", "jpeg":
			ct = "image/jpeg"
		case "png", "webp", "gif":
			ct = "image/" + ext
		case "mov":
			ct = "video/quicktime"
		case "webm":
			ct = "video/webm"
		case "mp4":
			ct = "video/mp4"
		}
	}
	safeCT, inlineOK := safeProxyContentType(ct)
	// Size cap: refuse a declared-oversized body up front and hard-cap
	// the copy otherwise. Range requests declare only their slice.
	maxBytes := s.Cfg.MaxDownloadSizeMB << 20
	if maxBytes <= 0 {
		maxBytes = 10 << 30
	}
	if upResp.ContentLength > maxBytes {
		response.Error(w, http.StatusRequestEntityTooLarge, response.CodeInvalidArgument, "upstream media exceeds size limit")
		return
	}
	w.Header().Set("Content-Type", safeCT)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if cl := upResp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	if cr := upResp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	if ar := upResp.Header.Get("Accept-Ranges"); ar != "" {
		w.Header().Set("Accept-Ranges", ar)
	} else {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	if isDownload || !inlineOK {
		fname := authorTimestampDownloadFilename(pCode, summary.Author, ext)
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(fname, ext))
	}
	w.WriteHeader(upResp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(upResp.Body, maxBytes))
}

// requestBaseURL builds the public base URL for download links.
// X-Forwarded-Host/Proto are believed only from a configured trusted
// proxy or a loopback/private peer (the compose deployment binds the
// API to loopback + the container network, so a private peer is the
// reverse proxy / web container, never a public client). Values are
// validated regardless; anything malformed falls back to r.Host.
func (s *Server) requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	trusted := middleware.IsTrustedProxyRequest(s.Cfg, r)
	if !trusted {
		remote := r.RemoteAddr
		if h, _, err := net.SplitHostPort(remote); err == nil {
			remote = h
		}
		if ip := net.ParseIP(remote); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
			trusted = true
		}
	}
	if trusted {
		if proto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); proto == "http" || proto == "https" {
			scheme = proto
		}
		if fh := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); fh != "" && validHostHeader(fh) {
			host = fh
		}
	}
	if !validHostHeader(host) {
		host = "localhost"
	}
	return scheme + "://" + host
}

func validHostHeader(host string) bool {
	if host == "" || len(host) > 255 || strings.ContainsAny(host, " \t\r\n/@?#\\") {
		return false
	}
	u, err := url.Parse("//" + host)
	return err == nil && u.Hostname() != "" && u.User == nil && u.Path == ""
}

func (s *Server) SyncAutoParse(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		URL           string `json:"url"`
		MediaKind     string `json:"media_kind"`
		AudioFormat   string `json:"audio_format"`
		LivePhotoMode string `json:"live_photo_mode"`
		SaveTo        string `json:"save_to"`
		StorageTarget string `json:"storage_target"`
		TargetDir     string `json:"target_dir"`
		Prefix        string `json:"prefix"`
		DeleteLocal   *bool  `json:"delete_local"`
		SaveWait      bool   `json:"save_wait"`
		SaveOnly      bool   `json:"save_only"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	cleanURL := extractCleanURL(req.URL)
	if cleanURL == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "valid url is required")
		return
	}
	wantAudio := false
	mediaKind := strings.ToLower(strings.TrimSpace(req.MediaKind))
	if mediaKind == "" {
		mediaKind = "auto"
	}
	if mediaKind == "audio" {
		wantAudio = true
		mediaKind = "video"
	}
	switch mediaKind {
	case "auto", "video", "image":
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "media_kind must be auto, video, image, or audio")
		return
	}
	audioFormat := strings.ToLower(strings.TrimSpace(req.AudioFormat))
	if audioFormat != "mp3" {
		audioFormat = "m4a"
	}
	livePhotoMode := strings.ToLower(strings.TrimSpace(req.LivePhotoMode))
	if livePhotoMode == "" || livePhotoMode == "auto" {
		livePhotoMode = "video"
	}
	switch livePhotoMode {
	case "video", "mov", "livp", "motion", "image", "both":
	default:
		livePhotoMode = "video"
	}

	if _, err := security.ValidateExternalURL(r.Context(), cleanURL, s.Cfg.AllowPrivateNetworkURLs); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeSSRFBlocked, err.Error())
		return
	}
	if pCode, disabled := s.isPlatformDisabledForURL(r.Context(), cleanURL); disabled {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+pCode+" is disabled by administrator")
		return
	}
	rawSaveTo := strings.TrimSpace(req.SaveTo)
	if rawSaveTo == "" {
		rawSaveTo = strings.TrimSpace(req.StorageTarget)
	}
	explicitSaveTo := rawSaveTo != ""
	effectiveDeleteLocal := req.DeleteLocal
	effectiveTargetDir := req.TargetDir
	effectivePrefix := req.Prefix
	// A save destination bound to the API key at creation time wins over
	// anything the request asks for, so a leaked Shortcuts key can only
	// ever save where its owner pinned it. Parse-only keys without a
	// binding cannot choose a destination in the request at all; they
	// fall back to the owner's global auto-save setting below.
	if boundSaveTo, boundSaveDir := middleware.APIKeySaveBindingFromContext(r.Context()); boundSaveTo != "" {
		rawSaveTo = boundSaveTo
		explicitSaveTo = false
		effectiveTargetDir = boundSaveDir
		effectivePrefix = boundSaveDir
		effectiveDeleteLocal = nil
	} else if middleware.IsParseOnlyKey(r.Context()) {
		rawSaveTo = ""
		explicitSaveTo = false
		effectiveTargetDir = ""
		effectivePrefix = ""
		effectiveDeleteLocal = nil
	}
	if !explicitSaveTo {
		// Fall back to user's saved "快捷指令自动保存位置" setting in user_settings.preferences
		// so existing Apple Shortcuts auto-save without needing any JSON modifications.
		var rawPrefs json.RawMessage
		if err := s.DB.Pool.QueryRow(r.Context(), `SELECT preferences FROM user_settings WHERE user_id = $1::uuid`, uid).Scan(&rawPrefs); err == nil && len(rawPrefs) > 0 {
			var prefs map[string]any
			if json.Unmarshal(rawPrefs, &prefs) == nil {
				// Only fill from the global setting when neither the
				// request nor a per-key binding chose a destination
				// (a bound "none" must stay phone-only).
				if rawSaveTo == "" {
					if v, ok := prefs["shortcut_save_to"].(string); ok {
						rawSaveTo = strings.TrimSpace(v)
					}
				}
				if effectiveDeleteLocal == nil {
					if delVal, ok := prefs["shortcut_delete_local"].(bool); ok {
						effectiveDeleteLocal = &delVal
					}
				}
			}
		}
	}
	var saveResolvedTarget, saveCleanDir, saveCleanPrefix string
	var saveDeleteLocal bool
	var prefSaveWarning string
	if normSave := normalizeStorageTarget(rawSaveTo); normSave != "" {
		var stCode int
		var errMsg string
		saveResolvedTarget, saveCleanDir, saveCleanPrefix, saveDeleteLocal, stCode, errMsg = s.resolveAndValidateSaveTarget(r.Context(), uid, parseSaveOptions{
			StorageTarget: normSave,
			TargetDir:     effectiveTargetDir,
			Prefix:        effectivePrefix,
			DeleteLocal:   effectiveDeleteLocal,
			LivePhotoMode: livePhotoMode,
		})
		if stCode != 0 {
			if explicitSaveTo {
				code := response.CodeInvalidArgument
				if stCode == http.StatusTooManyRequests {
					code = response.CodeQuotaExceeded
				} else if stCode == http.StatusInsufficientStorage {
					code = response.CodeDiskFull
				} else if stCode >= 500 {
					code = response.CodeInternalError
				}
				response.Error(w, stCode, code, errMsg)
				return
			}
			// Non-explicit default preference failed validation (e.g. remote storage not yet configured):
			// still let the Shortcut parse and return download_urls instead of failing the user's download.
			prefSaveWarning = errMsg
			saveResolvedTarget = ""
		}
	}

	if ok, used, limit, err := s.checkDailyParseQuota(r.Context(), uid, 1); err != nil {
		s.Logger.Error("failed to check daily parse quota", "user_id", uid, "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify parse quota")
		return
	} else if !ok {
		response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
			fmt.Sprintf("daily parse quota exceeded (%d/%d used)", used, limit))
		return
	}

	payloadBytes, err := json.Marshal(map[string]any{
		"url":        cleanURL,
		"media_kind": mediaKind,
		"user_id":    uid,
	})
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to encode parser request")
		return
	}

	parserReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.Cfg.ParserServiceURL+"/internal/parse", bytes.NewReader(payloadBytes))
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to build parser request")
		return
	}
	parserReq.Header.Set("Content-Type", "application/json")
	parserReq.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)

	client := &http.Client{Timeout: 90 * time.Second}
	parserResp, err := client.Do(parserReq)
	if err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "parser service request failed: "+err.Error())
		return
	}
	defer parserResp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(parserResp.Body, 4<<20))
	if err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "failed to read parser response")
		return
	}
	if parserResp.StatusCode >= 400 {
		var errPayload struct {
			Detail string `json:"detail"`
		}
		msg := strings.TrimSpace(string(respBody))
		if json.Unmarshal(respBody, &errPayload) == nil && strings.TrimSpace(errPayload.Detail) != "" {
			msg = strings.TrimSpace(errPayload.Detail)
		}
		if len(msg) > 400 {
			msg = msg[:400]
		}
		statusCode := http.StatusBadGateway
		if parserResp.StatusCode == http.StatusBadRequest {
			statusCode = http.StatusBadRequest
		}
		response.Error(w, statusCode, response.CodeInternalError, msg)
		return
	}

	var parsed struct {
		PlatformCode string              `json:"platform_code"`
		MediaKind    string              `json:"media_kind"`
		Engine       string              `json:"engine"`
		Title        string              `json:"title"`
		Author       string              `json:"author"`
		AuthorURL    string              `json:"author_url"`
		AuthorAvatar string              `json:"author_avatar"`
		Resolution   string              `json:"resolution"`
		ItemCount    int                 `json:"item_count"`
		Items        []parsedSummaryItem `json:"items"`
		RawSummary   map[string]any      `json:"raw_summary"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "invalid parser response json")
		return
	}

	detectedKind := strings.ToLower(strings.TrimSpace(parsed.MediaKind))
	if detectedKind == "" {
		if len(parsed.Items) > 0 {
			detectedKind = "image"
		} else {
			detectedKind = "video"
		}
	}
	storedKind := detectedKind
	if storedKind == "gallery" {
		storedKind = "image"
	}

	// No downloadable URL: do not persist a completed parse task, so a
	// fruitless parse does not consume daily quota.
	hasUsable := false
	for _, item := range parsed.Items {
		if strings.TrimSpace(item.URL) != "" || strings.TrimSpace(item.LiveVideoURL) != "" {
			hasUsable = true
			break
		}
	}
	if !hasUsable && parsed.RawSummary != nil {
		if pu, ok := parsed.RawSummary["play_url"].(string); ok && strings.TrimSpace(pu) != "" {
			hasUsable = true
		}
	}
	if !hasUsable {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "parsed successfully but no direct downloadable video or image URL was found")
		return
	}
	parsed.PlatformCode = truncateRunes(strings.TrimSpace(parsed.PlatformCode), 64)
	parsed.Engine = truncateRunes(strings.TrimSpace(parsed.Engine), 32)
	if storedKind != "video" && storedKind != "image" && storedKind != "live" {
		storedKind = "video"
	}

	// Re-check quota under the per-user lock at insert time: the
	// pre-parse check alone is check-then-act across a slow parser call.
	tx, err := s.DB.Pool.Begin(r.Context())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to save parse result")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := lockUserQuotaTx(r.Context(), tx, uid, "parse"); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify parse quota")
		return
	}
	if ok, used, limit, err := checkDailyParseQuotaQ(r.Context(), tx, uid, 1, s.Cfg.QuotaTimezone); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify parse quota")
		return
	} else if !ok {
		response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
			fmt.Sprintf("daily parse quota exceeded (%d/%d used)", used, limit))
		return
	}
	var taskID string
	err = tx.QueryRow(r.Context(), `
		INSERT INTO parse_tasks (user_id, source_url, media_kind, platform_code, engine, status, progress, result_summary, started_at, completed_at)
		VALUES ($1::uuid, $2, $3, $4, $5, 'completed', 100, $6::jsonb, NOW(), NOW())
		RETURNING id::text
	`, uid, cleanURL, storedKind, parsed.PlatformCode, parsed.Engine, string(respBody)).Scan(&taskID)
	if err != nil {
		s.Logger.Error("failed to persist sync parse task", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to save parse result")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to save parse result")
		return
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "parse",
		TaskID:    taskID,
		EventType: "status_change",
		Status:    "completed",
		Progress:  100,
	})

	var saveStatus string
	var savedMediaIDs []string
	var saveError string
	if saveResolvedTarget != "" {
		var pCodePtr *string
		if parsed.PlatformCode != "" {
			pc := parsed.PlatformCode
			pCodePtr = &pc
		}
		doneCh := s.launchSaveParseTask(uid, taskID, cleanURL, pCodePtr, respBody, saveResolvedTarget, saveCleanDir, saveCleanPrefix, saveDeleteLocal, nil, livePhotoMode)
		saveStatus = "saving"
		if req.SaveWait {
			waitCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			defer cancel()
			select {
			case sr := <-doneCh:
				saveStatus = sr.Status
				savedMediaIDs = sr.MediaFileIDs
				saveError = sr.Error
			case <-waitCtx.Done():
			}
		}
	}

	baseURL := s.requestBaseURL(r)

	// Sign every proxy URL with a scoped media ticket so the download step
	// works even when the client (e.g. an iOS Shortcut) sends a stale/wrong
	// X-API-Key header or no header at all on the second request.
	ticketSuffix := ""
	if !middleware.CanRead(r.Context()) && !middleware.HasParseScope(r.Context()) {
		// Write-only API key: return URLs without a media ticket; the
		// download step itself requires read scope. Parse-only keys do
		// get the ticket: it is bound to this one parse result, which is
		// exactly what the Shortcut download step needs.
	} else if ticket, _, err := s.signStreamTicket(uid, middleware.RoleFromContext(r.Context()), "media", taskID); err != nil {
		s.Logger.Error("failed to sign media ticket for sync parse", "error", err)
	} else {
		ticketSuffix = "&token=" + ticket
	}

	downloadURLs := make([]string, 0)
	directURLs := make([]string, 0)
	// Direct-first download plan for Shortcuts: preferredURLs[i] is the
	// platform direct URL when that platform is verified direct-safe,
	// otherwise the proxy URL; fallbackURLs[i] is always the proxy URL to
	// retry when a direct download fails. Both align with downloadURLs.
	preferredURLs := make([]string, 0)
	fallbackURLs := make([]string, 0)
	directReferer, directPlatform := directFirstReferer(parsed.PlatformCode)
	directCount := 0
	addDownload := func(proxyURL, directURL string, directOK bool) {
		downloadURLs = append(downloadURLs, proxyURL)
		fallbackURLs = append(fallbackURLs, proxyURL)
		if directOK && directPlatform && isDirectFirstURL(directURL) {
			preferredURLs = append(preferredURLs, strings.TrimSpace(directURL))
			directCount++
		} else {
			preferredURLs = append(preferredURLs, proxyURL)
		}
	}
	imageURLs := make([]string, 0)
	liveVideoURLs := make([]string, 0)
	livePhotoURLs := make([]string, 0)
	motionPhotoURLs := make([]string, 0)
	structuredItems := make([]map[string]any, 0)
	livePhotoCount := 0
	zipURL := ""

	if len(parsed.Items) > 0 {
		for i, item := range parsed.Items {
			imgProxy := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?index=%d&download=1%s", baseURL, taskID, i, ticketSuffix)
			imageURLs = append(imageURLs, imgProxy)
			directImg := strings.TrimSpace(item.URL)
			directVid := strings.TrimSpace(item.LiveVideoURL)
			isLive := item.IsLivePhoto && directVid != ""

			entry := map[string]any{
				"index":            i,
				"is_live_photo":    isLive,
				"image_url":        imgProxy,
				"direct_image_url": directImg,
			}

			if isLive {
				livePhotoCount++
				vidProxy := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?index=%d&part=video&download=1%s", baseURL, taskID, i, ticketSuffix)
				movProxy := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?index=%d&part=mov&download=1%s", baseURL, taskID, i, ticketSuffix)
				livpProxy := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?index=%d&part=livp&download=1%s", baseURL, taskID, i, ticketSuffix)
				motionProxy := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?index=%d&part=motion&download=1%s", baseURL, taskID, i, ticketSuffix)
				liveVideoURLs = append(liveVideoURLs, vidProxy)
				livePhotoURLs = append(livePhotoURLs, livpProxy)
				motionPhotoURLs = append(motionPhotoURLs, motionProxy)
				entry["video_url"] = vidProxy
				entry["mov_url"] = movProxy
				entry["livp_url"] = livpProxy
				entry["motion_jpg_url"] = motionProxy
				entry["direct_video_url"] = directVid

				switch livePhotoMode {
				case "image":
					addDownload(imgProxy, directImg, true)
					if directImg != "" {
						directURLs = append(directURLs, directImg)
					}
				case "livp":
					addDownload(livpProxy, directVid, false) // server-built file
					directURLs = append(directURLs, directVid)
				case "motion":
					addDownload(motionProxy, directVid, false) // server-built file
					directURLs = append(directURLs, directVid)
				case "mov":
					addDownload(movProxy, directVid, false) // server-built file
					directURLs = append(directURLs, directVid)
				case "both":
					addDownload(imgProxy, directImg, true)
					addDownload(vidProxy, directVid, true)
					if directImg != "" {
						directURLs = append(directURLs, directImg)
					}
					directURLs = append(directURLs, directVid)
				default: // "video"
					addDownload(vidProxy, directVid, true)
					directURLs = append(directURLs, directVid)
				}
			} else {
				addDownload(imgProxy, directImg, true)
				if directImg != "" {
					directURLs = append(directURLs, directImg)
				}
			}
			structuredItems = append(structuredItems, entry)
		}
		if len(parsed.Items) > 1 || livePhotoCount > 0 {
			zipURL = fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?all=1&download=1%s", baseURL, taskID, ticketSuffix)
		}
	} else if parsed.RawSummary != nil {
		if pu, ok := parsed.RawSummary["play_url"].(string); ok && strings.TrimSpace(pu) != "" {
			if wantAudio {
				audioProxyURL := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?part=audio&audio_format=%s&download=1%s", baseURL, taskID, audioFormat, ticketSuffix)
				addDownload(audioProxyURL, "", false)
			} else {
				proxyURL := fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?download=1%s", baseURL, taskID, ticketSuffix)
				// Direct only for a single self-contained file: DASH results
				// (needs_mux / separate audio) must go through the proxy remux.
				needsMux, _ := parsed.RawSummary["needs_mux"].(bool)
				audioURL, _ := parsed.RawSummary["audio_url"].(string)
				muxVideoURL, _ := parsed.RawSummary["mux_video_url"].(string)
				directOK := !needsMux && strings.TrimSpace(audioURL) == "" && strings.TrimSpace(muxVideoURL) == ""
				addDownload(proxyURL, pu, directOK)
				directURLs = append(directURLs, strings.TrimSpace(pu))
			}
		}
	}

	if len(downloadURLs) == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "parsed successfully but no direct downloadable video or image URL was found")
		return
	}

	var audioDownloadURLs []string
	if parsed.RawSummary != nil && len(parsed.Items) == 0 {
		if pu, ok := parsed.RawSummary["play_url"].(string); ok && strings.TrimSpace(pu) != "" {
			audioDownloadURLs = []string{
				fmt.Sprintf("%s/api/v1/parser/tasks/%s/media?part=audio&audio_format=%s&download=1%s", baseURL, taskID, audioFormat, ticketSuffix),
			}
		}
	}

	downloadMode := "proxy"
	if directCount == len(preferredURLs) && directCount > 0 {
		downloadMode = "direct"
	} else if directCount > 0 {
		downloadMode = "mixed"
	}
	downloadHeaders := map[string]string{}
	if directCount > 0 && directReferer != "" {
		downloadHeaders["Referer"] = directReferer
	}

	resolution := strings.TrimSpace(parsed.Resolution)
	if resolution == "" && len(parsed.Items) > 0 && parsed.Items[0].Width > 0 && parsed.Items[0].Height > 0 {
		resolution = fmt.Sprintf("%dx%d", parsed.Items[0].Width, parsed.Items[0].Height)
	}

	summaryTitle := truncateRunes(strings.TrimSpace(parsed.Title), 60)
	if summaryTitle == "" {
		summaryTitle = "媒体文件"
	}
	summaryText := fmt.Sprintf("已解析「%s」(%d项)", summaryTitle, len(downloadURLs))
	if saveResolvedTarget != "" {
		summaryText = fmt.Sprintf("已保存「%s」到 %s", summaryTitle, saveResolvedTarget)
	}
	if req.SaveOnly {
		downloadURLs = []string{}
		preferredURLs = []string{}
		fallbackURLs = []string{}
		directURLs = []string{}
	}

	respData := map[string]any{
		"task_id":                 taskID,
		"media_kind":              detectedKind,
		"platform_code":           parsed.PlatformCode,
		"title":                   parsed.Title,
		"author":                  parsed.Author,
		"author_url":              parsed.AuthorURL,
		"author_avatar":           parsed.AuthorAvatar,
		"resolution":              resolution,
		"item_count":              len(downloadURLs),
		"has_live_photos":         livePhotoCount > 0,
		"live_photo_count":        livePhotoCount,
		"download_urls":           downloadURLs,
		"direct_urls":             directURLs,
		"preferred_download_urls": preferredURLs,
		"fallback_download_urls":  fallbackURLs,
		"audio_download_urls":     audioDownloadURLs,
		"download_mode":           downloadMode,
		"download_headers":        downloadHeaders,
		"image_urls":              imageURLs,
		"live_video_urls":         liveVideoURLs,
		"live_photo_urls":         livePhotoURLs,
		"motion_photo_urls":       motionPhotoURLs,
		"items":                   structuredItems,
		"zip_url":                 zipURL,
		"save_only":               req.SaveOnly,
		"summary_text":            summaryText,
	}
	if saveResolvedTarget != "" {
		respData["storage_target"] = saveResolvedTarget
		respData["save_status"] = saveStatus
		if len(savedMediaIDs) > 0 {
			respData["media_file_ids"] = savedMediaIDs
		}
		if saveError != "" {
			respData["save_error"] = saveError
		}
	} else if prefSaveWarning != "" {
		respData["save_status"] = "skipped"
		respData["save_error"] = prefSaveWarning
	}
	response.OK(w, respData)
}

func nullableJSON(raw json.RawMessage) *string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	return &trimmed
}
