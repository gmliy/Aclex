package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
)

type parseSaveOptions struct {
	StorageTarget string `json:"storage_target"` // "default" | "local" | "openlist" | "r2" | "s3"
	TargetDir     string `json:"target_dir,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	DeleteLocal   *bool  `json:"delete_local,omitempty"`
	Index         *int   `json:"index,omitempty"`
	LivePhotoMode string `json:"live_photo_mode,omitempty"`
}

type parseSaveResult struct {
	Target        string   `json:"target"`
	Status        string   `json:"status"` // "saving" | "saved" | "failed"
	Count         int      `json:"count"`
	MediaFileIDs  []string `json:"media_file_ids,omitempty"`
	Error         string   `json:"error,omitempty"`
	UpdatedAt     string   `json:"updated_at"`
}

func normalizeStorageTarget(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "none", "false", "0":
		return ""
	case "default", "auto":
		return "default"
	case "local", "server", "disk":
		return "local"
	case "openlist", "drive", "pan":
		return "openlist"
	case "r2", "cloudflare_r2":
		return "r2"
	case "s3":
		return "s3"
	default:
		return "invalid"
	}
}

func (s *Server) resolveAndValidateSaveTarget(
	ctx context.Context,
	uid string,
	opts parseSaveOptions,
) (resolvedTarget string, cleanTargetDir string, cleanPrefix string, deleteLocal bool, statusCode int, errMsg string) {
	norm := normalizeStorageTarget(opts.StorageTarget)
	if norm == "" {
		norm = "default"
	}
	if norm == "invalid" {
		return "", "", "", false, http.StatusBadRequest, "storage_target 必须是 local、openlist、r2、s3 或 default"
	}

	state, err := s.loadUserStorageState(ctx, uid)
	if err != nil {
		return "", "", "", false, http.StatusInternalServerError, err.Error()
	}

	resolvedTarget = norm
	if resolvedTarget == "default" {
		resolvedTarget = strings.ToLower(strings.TrimSpace(state.Backend))
		if resolvedTarget == "" {
			resolvedTarget = "local"
		}
	}

	deleteLocal = state.DeleteLocal
	if opts.DeleteLocal != nil {
		deleteLocal = *opts.DeleteLocal
	}
	if resolvedTarget == "local" {
		deleteLocal = false
	}

	switch resolvedTarget {
	case "local":
		// always ready
	case "openlist":
		if !state.OpenList.configured() {
			return "", "", "", false, http.StatusBadRequest, "OpenList 未配置：请先在系统设置中填写 OpenList 地址、用户名和密码"
		}
		dir := strings.TrimSpace(opts.TargetDir)
		if dir == "" {
			dir = state.OpenList.DefaultDir
		}
		cleaned, verr := validateOpenListDir(dir)
		if verr != nil {
			return "", "", "", false, http.StatusBadRequest, "目标目录无效：" + verr.Error()
		}
		cleanTargetDir = cleaned
	case "r2":
		if !state.R2.configured() {
			return "", "", "", false, http.StatusBadRequest, "Cloudflare R2 未配置：请先在系统设置中填写 R2 参数"
		}
		pref := strings.TrimSpace(opts.Prefix)
		if pref == "" {
			pref = state.R2.Prefix
		}
		cleaned, verr := validateObjectPrefix(pref)
		if verr != nil {
			return "", "", "", false, http.StatusBadRequest, "目录前缀无效：" + verr.Error()
		}
		cleanPrefix = cleaned
	case "s3":
		if !state.S3.configured() {
			return "", "", "", false, http.StatusBadRequest, "S3 未配置：请先在系统设置中填写 S3 参数"
		}
		pref := strings.TrimSpace(opts.Prefix)
		if pref == "" {
			pref = state.S3.Prefix
		}
		cleaned, verr := validateObjectPrefix(pref)
		if verr != nil {
			return "", "", "", false, http.StatusBadRequest, "目录前缀无效：" + verr.Error()
		}
		cleanPrefix = cleaned
	default:
		return "", "", "", false, http.StatusBadRequest, "不支持的存储目标：" + resolvedTarget
	}

	if err := s.checkDiskWatermark(); err != nil {
		return "", "", "", false, http.StatusInsufficientStorage, err.Error()
	}
	if ok, usedBytes, quotaBytes, qErr := s.checkStorageQuota(ctx, uid); qErr != nil {
		return "", "", "", false, http.StatusInternalServerError, "校验存储配额失败"
	} else if !ok {
		return "", "", "", false, http.StatusTooManyRequests, fmt.Sprintf("存储空间配额已满（%d / %d bytes）", usedBytes, quotaBytes)
	}

	return resolvedTarget, cleanTargetDir, cleanPrefix, deleteLocal, 0, ""
}

// SaveParseTaskToStorage handles POST /api/v1/parser/tasks/{id}/save.
// It downloads the parsed media directly on the server into Media Library,
// and when storage_target is openlist/r2/s3, automatically triggers background upload.
func (s *Server) SaveParseTaskToStorage(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid parse task id")
		return
	}

	var req struct {
		StorageTarget string `json:"storage_target"`
		SaveTo        string `json:"save_to"`
		TargetDir     string `json:"target_dir"`
		Prefix        string `json:"prefix"`
		DeleteLocal   *bool  `json:"delete_local"`
		Index         *int   `json:"index"`
		LivePhotoMode string `json:"live_photo_mode"`
		Wait          bool   `json:"wait"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}

	target := strings.TrimSpace(req.StorageTarget)
	if target == "" {
		target = strings.TrimSpace(req.SaveTo)
	}
	if target == "" {
		target = "default"
	}

	opts := parseSaveOptions{
		StorageTarget: target,
		TargetDir:     req.TargetDir,
		Prefix:        req.Prefix,
		DeleteLocal:   req.DeleteLocal,
		Index:         req.Index,
		LivePhotoMode: req.LivePhotoMode,
	}

	resolvedTarget, cleanDir, cleanPrefix, deleteLocal, statusCode, errMsg := s.resolveAndValidateSaveTarget(r.Context(), uid, opts)
	if statusCode != 0 {
		code := response.CodeInternalError
		switch statusCode {
		case http.StatusBadRequest:
			code = response.CodeInvalidArgument
		case http.StatusTooManyRequests:
			code = response.CodeQuotaExceeded
		case http.StatusInsufficientStorage:
			code = response.CodeDiskFull
		}
		response.Error(w, statusCode, code, errMsg)
		return
	}

	var statusStr, sourceURL string
	var platformCode *string
	var rawSummary json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT status::text, source_url, platform_code, result_summary
		FROM parse_tasks WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&statusStr, &sourceURL, &platformCode, &rawSummary)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "parse task not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load parse task")
		return
	}
	if statusStr != "completed" || len(rawSummary) == 0 {
		response.Error(w, http.StatusConflict, response.CodeConflict, "该解析任务尚未完成，无法保存到存储")
		return
	}

	doneCh := s.launchSaveParseTask(uid, id, sourceURL, platformCode, rawSummary, resolvedTarget, cleanDir, cleanPrefix, deleteLocal, opts.Index, opts.LivePhotoMode)

	if req.Wait {
		waitCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		select {
		case res := <-doneCh:
			if res.Status == "failed" {
				response.Error(w, http.StatusBadGateway, response.CodeInternalError, res.Error)
				return
			}
			response.OK(w, res)
			return
		case <-waitCtx.Done():
			// Fall through to 202 Accepted so caller knows it continues in background.
		}
	}

	response.JSON(w, http.StatusAccepted, response.Envelope{
		Code:    response.CodeOK,
		Message: "success",
		Data: parseSaveResult{
			Target:    resolvedTarget,
			Status:    "saving",
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		},
	})
}

func (s *Server) updateParseTaskSavedStatus(uid, taskID string, res parseSaveResult) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	raw, _ := json.Marshal(res)
	_, _ = s.DB.Pool.Exec(ctx, `
		UPDATE parse_tasks
		SET result_summary = jsonb_set(COALESCE(result_summary, '{}'::jsonb), '{saved_storage}', $3::jsonb, true),
		    updated_at = NOW()
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, taskID, uid, string(raw))
	_ = s.Queue.PublishEvent(ctx, queue.TaskEvent{
		UserID:    uid,
		TaskType:  "parse",
		TaskID:    taskID,
		EventType: "save_status",
		Status:    res.Status,
		Payload:   map[string]any{"target": res.Target, "count": res.Count, "media_file_ids": res.MediaFileIDs},
	})
}

func platformFilenamePrefix(platformCode string) string {
	switch strings.ToLower(strings.TrimSpace(platformCode)) {
	case "douyin":
		return "抖音"
	case "kuaishou":
		return "快手"
	case "bilibili":
		return "Bilibili"
	case "youtube":
		return "YouTube"
	case "tiktok":
		return "TikTok"
	case "twitter", "x":
		return "X"
	case "twitch":
		return "Twitch"
	case "instagram":
		return "Instagram"
	case "pinterest":
		return "Pinterest"
	case "pixiv":
		return "Pixiv"
	case "weibo":
		return "微博"
	case "xiaohongshu":
		return "小红书"
	case "pipixia":
		return "皮皮虾"
	case "yy":
		return "YY"
	case "douyu":
		return "斗鱼"
	case "huya":
		return "虎牙"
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
	default:
		return ""
	}
}

func sanitizeSavedFilenameBase(title string, fallback string) string {
	base := strings.TrimSpace(title)
	if base == "" {
		base = fallback
	}
	replacer := strings.NewReplacer(
		"/", "_", "\\", "_", ":", "_", "*", "_", "?", "_",
		"\"", "_", "<", "_", ">", "_", "|", "_", "\n", " ", "\r", " ", "\t", " ",
	)
	base = strings.TrimSpace(replacer.Replace(base))
	base = strings.Trim(base, ". ")
	base = truncateRunes(base, 80)
	if base == "" {
		base = fallback
	}
	return base
}

func (s *Server) saveToLocalTempFromMux(ctx context.Context, videoURLs, audioURLs []string, platformCode string, extraHeaders map[string]string, maxBytes int64) (string, error) {
	payload, err := json.Marshal(map[string]any{
		"video_urls":    dedupeNonEmptyStrings(videoURLs),
		"audio_urls":    dedupeNonEmptyStrings(audioURLs),
		"platform_code": platformCode,
		"headers":       extraHeaders,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Cfg.ParserServiceURL+"/internal/media/mux", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)

	tr := &http.Transport{ResponseHeaderTimeout: 35 * time.Second}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("音视频合并服务返回 HTTP %d", resp.StatusCode)
	}
	return s.writeStreamToStorageTemp(resp.Body, maxBytes, ".mp4")
}

func (s *Server) writeStreamToStorageTemp(r io.Reader, maxBytes int64, suffix string) (string, error) {
	tmpDir, err := s.Storage.ResolvePath("tmp")
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(tmpDir, "parse_save_*"+suffix)
	if err != nil {
		return "", err
	}
	tmpPath := f.Name()
	n, copyErr := io.Copy(f, io.LimitReader(r, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", closeErr
	}
	if n == 0 {
		_ = os.Remove(tmpPath)
		return "", errors.New("上游返回空文件内容")
	}
	if n > maxBytes {
		_ = os.Remove(tmpPath)
		return "", errors.New("媒体文件超出单文件大小限制")
	}
	return tmpPath, nil
}

func (s *Server) tryDownloadCoverForParsed(ctx context.Context, thumbURL, platformCode string) *string {
	u := strings.TrimSpace(thumbURL)
	if u == "" {
		return nil
	}
	coverCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, _, err := s.fetchUpstreamMedia(coverCtx, []string{u}, platformCode, "")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	ext := sanitizeExt(extFromContentType(resp.Header.Get("Content-Type"), "jpg"), "jpg")
	tmpPath, err := s.writeStreamToStorageTemp(resp.Body, 10<<20, "."+ext)
	if err != nil {
		return nil
	}
	rel := filepath.ToSlash(filepath.Join("covers", "parse_"+uuid.NewString()[:12]+"_cover."+ext))
	finalRel, _, _, err := s.Storage.PromoteFromTemp(coverCtx, tmpPath, rel)
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil
	}
	return &finalRel
}

func (s *Server) registerSavedMediaFile(
	ctx context.Context,
	uid, mediaType, taskID string,
	platformCode *string,
	sourceURL, title, author, authorURL, authorID, authorAvatar, fileName, storagePath string,
	coverPath *string,
	mimeType, fileExt string,
	fileSize int64,
	sha256Hex string,
	width, height *int,
	durationSec *float64,
) (string, error) {
	tx, err := s.DB.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	metaMap := map[string]any{}
	if trimmedAuthor := strings.TrimSpace(author); trimmedAuthor != "" {
		metaMap["author"] = truncateRunes(trimmedAuthor, 200)
	}
	if trimmedURL := strings.TrimSpace(authorURL); trimmedURL != "" {
		metaMap["author_url"] = truncateRunes(trimmedURL, 1024)
	}
	if trimmedID := strings.TrimSpace(authorID); trimmedID != "" {
		metaMap["author_id"] = truncateRunes(trimmedID, 128)
	}
	if trimmedAvatar := strings.TrimSpace(authorAvatar); trimmedAvatar != "" {
		metaMap["author_avatar"] = truncateRunes(trimmedAvatar, 1024)
	}
	metaJSON := "{}"
	if len(metaMap) > 0 {
		if b, mErr := json.Marshal(metaMap); mErr == nil {
			metaJSON = string(b)
		}
	}

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO media_files (
			user_id, media_type, source_type, source_task_id, platform_code, source_url,
			title, file_name, storage_backend, storage_path, cover_path, mime_type, file_ext,
			file_size_bytes, sha256_hash, width, height, duration_seconds, integrity_status, metadata
		) VALUES (
			$1::uuid, $2, 'download', $3::uuid, $4, $5,
			$6, $7, 'local', $8, $9, $10, $11,
			$12, $13, $14, $15, $16, 'verified', $17::jsonb
		) RETURNING id::text
	`, uid, mediaType, taskID, platformCode, sourceURL,
		truncateRunes(title, 500), truncateRunes(fileName, 512), storagePath, coverPath, mimeType, fileExt,
		fileSize, sha256Hex, width, height, durationSec, metaJSON).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET used_storage_bytes = used_storage_bytes + $2 WHERE id = $1::uuid`, uid, fileSize); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}

	s.diskUsageMu.Lock()
	s.diskUsageCachedAt = time.Time{}
	s.diskUsageMu.Unlock()

	_ = s.Queue.PublishEvent(ctx, queue.TaskEvent{
		UserID:    uid,
		TaskType:  "media",
		TaskID:    id,
		EventType: "created",
		Status:    "completed",
	})
	return id, nil
}

func (s *Server) launchSaveParseTask(
	uid, taskID, sourceURL string,
	platformCode *string,
	rawSummary json.RawMessage,
	resolvedTarget, cleanDir, cleanPrefix string,
	deleteLocal bool,
	onlyIndex *int,
	livePhotoMode string,
) <-chan parseSaveResult {
	done := make(chan parseSaveResult, 1)

	s.updateParseTaskSavedStatus(uid, taskID, parseSaveResult{
		Target:    resolvedTarget,
		Status:    "saving",
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()

		finishFail := func(msg string) {
			if s.Logger != nil {
				s.Logger.Warn("save parsed media failed", "task_id", taskID, "target", resolvedTarget, "error", msg)
			}
			res := parseSaveResult{
				Target:    resolvedTarget,
				Status:    "failed",
				Error:     truncateRunes(msg, 300),
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			}
			s.updateParseTaskSavedStatus(uid, taskID, res)
			done <- res
		}

		var summary struct {
			MediaKind       string              `json:"media_kind"`
			Title           string              `json:"title"`
			Author          string              `json:"author"`
			AuthorURL       string              `json:"author_url"`
			AuthorAvatar    string              `json:"author_avatar"`
			ThumbnailURL    string              `json:"thumbnail_url"`
			DurationSeconds *float64            `json:"duration_seconds"`
			Items           []parsedSummaryItem `json:"items"`
			RawSummary      map[string]any      `json:"raw_summary"`
		}
		if err := json.Unmarshal(rawSummary, &summary); err != nil {
			finishFail("解析结果数据异常，无法保存")
			return
		}

		pCode := ""
		if platformCode != nil {
			pCode = strings.ToLower(strings.TrimSpace(*platformCode))
		}
		maxBytes := s.Cfg.MaxDownloadSizeMB << 20
		if maxBytes <= 0 {
			maxBytes = 10 << 30
		}
		title := strings.TrimSpace(summary.Title)
		if title == "" {
			title = "media_" + taskID[:8]
		}
		author := strings.TrimSpace(summary.Author)
		authorURL := strings.TrimSpace(summary.AuthorURL)
		authorAvatar := strings.TrimSpace(summary.AuthorAvatar)
		authorID := ""
		if summary.RawSummary != nil {
			if v, ok := summary.RawSummary["author_id"].(string); ok {
				authorID = strings.TrimSpace(v)
			}
		}
		nameSource := author
		if nameSource == "" {
			nameSource = title
		}
		safeName := sanitizeSavedFilenameBase(nameSource, "media_"+taskID[:8])
		platLabel := platformFilenamePrefix(pCode)
		safeBase := safeName
		if platLabel != "" {
			safeBase = platLabel + "_" + safeName
		}
		cst := time.FixedZone("CST", 8*3600)
		nowCST := time.Now().In(cst)
		ts := nowCST.Format("20060102_1504")
		diskTS := nowCST.Format("20060102_150405")

		mediaIDs := make([]string, 0)
		lpMode := strings.ToLower(strings.TrimSpace(livePhotoMode))
		if lpMode == "" {
			lpMode = "auto"
		}

		dispatchUpload := func(mediaID string) error {
			switch resolvedTarget {
			case "openlist":
				st, msg := s.startOpenListUpload(ctx, uid, mediaID, cleanDir, deleteLocal)
				if st != 0 {
					return errors.New(msg)
				}
			case "r2", "s3":
				st, msg := s.startObjectStorageUpload(ctx, uid, mediaID, resolvedTarget, cleanPrefix, deleteLocal)
				if st != 0 {
					return errors.New(msg)
				}
			}
			return nil
		}

		if len(summary.Items) > 0 {
			// Gallery / Image / Live Photo task
			items := summary.Items
			startIdx := 0
			endIdx := len(items)
			if onlyIndex != nil && *onlyIndex >= 0 && *onlyIndex < len(items) {
				startIdx = *onlyIndex
				endIdx = startIdx + 1
			} else if endIdx > 50 {
				endIdx = 50
			}

			saveImageFile := func(idx int, imgCands []string, fallbackExt string, wPtr, hPtr *int) error {
				upResp, _, err := s.fetchUpstreamMedia(ctx, imgCands, pCode, "")
				if err != nil {
					return err
				}
				defer upResp.Body.Close()
				ext := sanitizeExt(extFromContentType(upResp.Header.Get("Content-Type"), fallbackExt), "jpg")
				tmpPath, err := s.writeStreamToStorageTemp(upResp.Body, maxBytes, "."+ext)
				if err != nil {
					return err
				}
				suffix := ""
				if endIdx-startIdx > 1 {
					suffix = fmt.Sprintf("_%02d", idx+1)
				}
				fileName := fmt.Sprintf("%s_%s%s.%s", safeBase, ts, suffix, ext)
				relPath := filepath.ToSlash(filepath.Join("images", fmt.Sprintf("%s_%s%s.%s", taskID[:8], diskTS, suffix, ext)))
				finalRel, size, sha, err := s.Storage.PromoteFromTemp(ctx, tmpPath, relPath)
				if err != nil {
					_ = os.Remove(tmpPath)
					return err
				}
				ct := mime.TypeByExtension("." + ext)
				if ct == "" {
					ct = "image/jpeg"
				}
				itemTitle := title
				if endIdx-startIdx > 1 {
					itemTitle = fmt.Sprintf("%s (%d/%d)", title, idx+1, len(items))
				}
				mid, err := s.registerSavedMediaFile(ctx, uid, "image", taskID, platformCode, sourceURL, itemTitle, author, authorURL, authorID, authorAvatar, fileName, finalRel, &finalRel, ct, ext, size, sha, wPtr, hPtr, nil)
				if err != nil {
					return err
				}
				mediaIDs = append(mediaIDs, mid)
				return dispatchUpload(mid)
			}

			saveLiveVideoFile := func(idx int, vidCands []string) error {
				upResp, _, err := s.fetchUpstreamMedia(ctx, vidCands, pCode, "")
				if err != nil {
					return err
				}
				defer upResp.Body.Close()
				ext := sanitizeExt(extFromContentType(upResp.Header.Get("Content-Type"), "mp4"), "mp4")
				tmpPath, err := s.writeStreamToStorageTemp(upResp.Body, maxBytes, "."+ext)
				if err != nil {
					return err
				}
				suffix := ""
				if endIdx-startIdx > 1 {
					suffix = fmt.Sprintf("_%02d", idx+1)
				}
				fileName := fmt.Sprintf("%s_%s%s_live.%s", safeBase, ts, suffix, ext)
				relPath := filepath.ToSlash(filepath.Join("videos", fmt.Sprintf("%s_%s%s_live.%s", taskID[:8], diskTS, suffix, ext)))
				finalRel, size, sha, err := s.Storage.PromoteFromTemp(ctx, tmpPath, relPath)
				if err != nil {
					_ = os.Remove(tmpPath)
					return err
				}
				itemTitle := title + " (Live)"
				if endIdx-startIdx > 1 {
					itemTitle = fmt.Sprintf("%s Live (%d/%d)", title, idx+1, len(items))
				}
				mid, err := s.registerSavedMediaFile(ctx, uid, "video", taskID, platformCode, sourceURL, itemTitle, author, authorURL, authorID, authorAvatar, fileName, finalRel, nil, "video/mp4", ext, size, sha, nil, nil, nil)
				if err != nil {
					return err
				}
				mediaIDs = append(mediaIDs, mid)
				return dispatchUpload(mid)
			}

			saveBuiltLivePhoto := func(idx int, imgCands, vidCands []string, format string) error {
				resp, err := s.requestLivePhotoBuild(ctx, imgCands, vidCands, pCode, format)
				if err != nil {
					return err
				}
				defer resp.Body.Close()
				if resp.StatusCode >= 400 {
					return fmt.Errorf("实况合成失败 (HTTP %d)", resp.StatusCode)
				}
				ext := "jpg"
				mediaType := "image"
				ct := "image/jpeg"
				prefixTag := "MVIMG_"
				if format == "livp" {
					ext = "livp"
					mediaType = "image"
					ct = "application/octet-stream"
					prefixTag = ""
				} else if format == "mov" {
					ext = "mov"
					mediaType = "video"
					ct = "video/quicktime"
					prefixTag = ""
				}
				tmpPath, err := s.writeStreamToStorageTemp(resp.Body, 200<<20, "."+ext)
				if err != nil {
					return err
				}
				suffix := ""
				if endIdx-startIdx > 1 {
					suffix = fmt.Sprintf("_%02d", idx+1)
				}
				fileName := fmt.Sprintf("%s%s_%s%s.%s", prefixTag, safeBase, ts, suffix, ext)
				subDir := "images"
				if mediaType == "video" {
					subDir = "videos"
				}
				relPath := filepath.ToSlash(filepath.Join(subDir, fmt.Sprintf("%s%s_%s%s.%s", prefixTag, taskID[:8], diskTS, suffix, ext)))
				finalRel, size, sha, err := s.Storage.PromoteFromTemp(ctx, tmpPath, relPath)
				if err != nil {
					_ = os.Remove(tmpPath)
					return err
				}
				var coverPtr *string
				if mediaType == "image" && ext == "jpg" {
					coverPtr = &finalRel
				}
				mid, err := s.registerSavedMediaFile(ctx, uid, mediaType, taskID, platformCode, sourceURL, title, author, authorURL, authorID, authorAvatar, fileName, finalRel, coverPtr, ct, ext, size, sha, nil, nil, nil)
				if err != nil {
					return err
				}
				mediaIDs = append(mediaIDs, mid)
				return dispatchUpload(mid)
			}

			var firstErr error
			for i := startIdx; i < endIdx; i++ {
				item := items[i]
				imgCands := item.imageCandidates()
				vidCands := item.liveVideoCandidates()
				var wPtr, hPtr *int
				if item.Width > 0 {
					v := item.Width
					wPtr = &v
				}
				if item.Height > 0 {
					v := item.Height
					hPtr = &v
				}
				isLive := item.IsLivePhoto && len(vidCands) > 0
				if isLive {
					switch lpMode {
					case "motion", "livp", "mov":
						if err := saveBuiltLivePhoto(i, imgCands, vidCands, lpMode); err != nil && firstErr == nil {
							firstErr = err
						}
					case "video":
						if err := saveLiveVideoFile(i, vidCands); err != nil && firstErr == nil {
							firstErr = err
						}
					case "image":
						if len(imgCands) > 0 {
							if err := saveImageFile(i, imgCands, item.Ext, wPtr, hPtr); err != nil && firstErr == nil {
								firstErr = err
							}
						}
					default: // "auto" or "both"
						if len(imgCands) > 0 {
							if err := saveImageFile(i, imgCands, item.Ext, wPtr, hPtr); err != nil && firstErr == nil {
								firstErr = err
							}
						}
						if err := saveLiveVideoFile(i, vidCands); err != nil && firstErr == nil {
							firstErr = err
						}
					}
				} else if len(imgCands) > 0 {
					if err := saveImageFile(i, imgCands, item.Ext, wPtr, hPtr); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}

			if len(mediaIDs) == 0 {
				msg := "未能下载任何媒体文件"
				if firstErr != nil {
					msg = firstErr.Error()
				}
				finishFail(msg)
				return
			}
		} else if summary.RawSummary != nil {
			// Video task
			extraHeaders := extractStringMap(summary.RawSummary["play_headers"])
			var candidateURLs []string
			if pu, ok := summary.RawSummary["play_url"].(string); ok && strings.TrimSpace(pu) != "" {
				candidateURLs = append(candidateURLs, strings.TrimSpace(pu))
			}
			candidateURLs = append(candidateURLs, extractStringSlice(summary.RawSummary["backup_play_urls"])...)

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

			var tmpPath string
			ext := "mp4"
			ct := "video/mp4"
			var err error

			if len(muxAudioURLs) > 0 && (needsMux || len(muxVideoURLs) > 0) {
				vCands := muxVideoURLs
				if len(vCands) == 0 {
					vCands = candidateURLs
				}
				tmpPath, err = s.saveToLocalTempFromMux(ctx, vCands, muxAudioURLs, pCode, extraHeaders, maxBytes)
			} else if isM3U8Response("", candidateURLs) {
				tmpPath, err = s.saveToLocalTempFromMux(ctx, candidateURLs, nil, pCode, extraHeaders, maxBytes)
			} else {
				var upResp *http.Response
				upResp, _, err = s.fetchUpstreamMedia(ctx, candidateURLs, pCode, "", extraHeaders)
				if err == nil {
					if isM3U8Response(upResp.Header.Get("Content-Type"), candidateURLs) {
						_ = upResp.Body.Close()
						tmpPath, err = s.saveToLocalTempFromMux(ctx, candidateURLs, nil, pCode, extraHeaders, maxBytes)
					} else {
						ext = sanitizeExt(extFromContentType(upResp.Header.Get("Content-Type"), "mp4"), "mp4")
						tmpPath, err = s.writeStreamToStorageTemp(upResp.Body, maxBytes, "."+ext)
						_ = upResp.Body.Close()
						if m := mime.TypeByExtension("." + ext); m != "" {
							ct = m
						}
					}
				}
			}
			if err != nil {
				finishFail("下载视频到服务器失败：" + err.Error())
				return
			}

			fileName := fmt.Sprintf("%s_%s.%s", safeBase, ts, ext)
			relPath := filepath.ToSlash(filepath.Join("videos", fmt.Sprintf("%s_%s.%s", taskID[:8], diskTS, ext)))
			finalRel, size, sha, err := s.Storage.PromoteFromTemp(ctx, tmpPath, relPath)
			if err != nil {
				_ = os.Remove(tmpPath)
				finishFail("保存文件到本地存储失败：" + err.Error())
				return
			}

			coverPtr := s.tryDownloadCoverForParsed(ctx, summary.ThumbnailURL, pCode)
			mid, err := s.registerSavedMediaFile(ctx, uid, "video", taskID, platformCode, sourceURL, title, author, authorURL, authorID, authorAvatar, fileName, finalRel, coverPtr, ct, ext, size, sha, nil, nil, summary.DurationSeconds)
			if err != nil {
				finishFail("写入媒体库记录失败：" + err.Error())
				return
			}
			mediaIDs = append(mediaIDs, mid)
			if uErr := dispatchUpload(mid); uErr != nil {
				finishFail("已保存到本机，但触发云端上传失败：" + uErr.Error())
				return
			}
		} else {
			finishFail("该解析结果没有可保存的媒体链接")
			return
		}

		res := parseSaveResult{
			Target:       resolvedTarget,
			Status:       "saved",
			Count:        len(mediaIDs),
			MediaFileIDs: mediaIDs,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
		s.updateParseTaskSavedStatus(uid, taskID, res)
		if s.Notifier != nil {
			targetLabel := "本地存储"
			if resolvedTarget != "" && resolvedTarget != "local" {
				targetLabel = notify.ProviderDisplayName(resolvedTarget)
			}
			s.Notifier.NotifyParseSaved(uid, notify.ParseSavedEvent{
				Title:         title,
				Author:        author,
				PlatformCode:  pCode,
				FileCount:     len(mediaIDs),
				TargetStorage: targetLabel,
			})
		}
		s.recordSystemLog(ctx, "api", "info", &taskID, platformCode, "parsed media saved to storage", map[string]any{
			"storage_target": resolvedTarget,
			"count":          len(mediaIDs),
			"delete_local":   deleteLocal,
		})
		done <- res
	}()

	return done
}
