package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

const (
	trimJobKeyPrefix   = "aclex:trim:"
	trimJobTTL         = 24 * time.Hour
	minTrimDurationSec = 0.5
)

type mediaTrimJobState struct {
	JobID           string    `json:"job_id"`
	UserID          string    `json:"user_id,omitempty"`
	SourceMediaID   string    `json:"source_media_id"`
	Status          string    `json:"status"`
	StartSec        float64   `json:"start_sec"`
	EndSec          float64   `json:"end_sec"`
	Title           string    `json:"title,omitempty"`
	NewMediaID      string    `json:"new_media_id,omitempty"`
	NewFileName     string    `json:"new_file_name,omitempty"`
	NewMediaType    string    `json:"new_media_type,omitempty"`
	DurationSeconds *float64  `json:"duration_seconds,omitempty"`
	FileSizeBytes   int64     `json:"file_size_bytes,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func validateTrimRange(startSec, endSec float64, mediaDuration *float64) error {
	if math.IsNaN(startSec) || math.IsInf(startSec, 0) || math.IsNaN(endSec) || math.IsInf(endSec, 0) {
		return errors.New("裁剪起止时间必须是有效数字")
	}
	if startSec < 0 {
		return errors.New("起始时间不能小于 0")
	}
	if endSec <= startSec {
		return errors.New("结束时间必须大于起始时间")
	}
	if endSec-startSec < minTrimDurationSec {
		return errors.New("裁剪片段时长不能小于 0.5 秒")
	}
	if mediaDuration != nil && !math.IsNaN(*mediaDuration) && !math.IsInf(*mediaDuration, 0) && *mediaDuration > 0 {
		if endSec > *mediaDuration {
			return fmt.Errorf("结束时间不能超过视频总时长 (%.1fs)", *mediaDuration)
		}
	}
	return nil
}

func formatTrimTimestamp(sec float64) string {
	total := int(math.Floor(math.Max(0, sec)))
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func defaultTrimTitle(origTitle string, startSec, endSec float64) string {
	base := strings.TrimSpace(origTitle)
	if base == "" {
		base = "视频片段"
	}
	label := fmt.Sprintf("%s-%s", formatTrimTimestamp(startSec), formatTrimTimestamp(endSec))
	return truncateRunes(fmt.Sprintf("%s 剪辑 %s", base, label), 200)
}

func (s *Server) saveTrimJobState(ctx context.Context, st *mediaTrimJobState) error {
	if s.Queue == nil || s.Queue.RDB == nil {
		return errors.New("queue unavailable")
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.Queue.RDB.Set(ctx, trimJobKeyPrefix+st.JobID, data, trimJobTTL).Err()
}

func (s *Server) loadTrimJobState(ctx context.Context, jobID string) (*mediaTrimJobState, error) {
	if s.Queue == nil || s.Queue.RDB == nil {
		return nil, errors.New("queue unavailable")
	}
	raw, err := s.Queue.RDB.Get(ctx, trimJobKeyPrefix+jobID).Bytes()
	if err != nil {
		return nil, err
	}
	var st mediaTrimJobState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// TrimMediaFile handles POST /api/v1/media/{id}/trim:
// validates ownership, media type, time range, disk watermark, and storage quota,
// then enqueues a lossless FFmpeg stream-copy job to media-worker.
func (s *Server) TrimMediaFile(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}

	var req struct {
		StartSec *float64 `json:"start_sec"`
		EndSec   *float64 `json:"end_sec"`
		Title    string   `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	if req.StartSec == nil || req.EndSec == nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "start_sec 和 end_sec 不能为空")
		return
	}
	startSec := math.Round(*req.StartSec*1000) / 1000
	endSec := math.Round(*req.EndSec*1000) / 1000

	if err := s.checkDiskWatermark(); err != nil {
		response.Error(w, http.StatusInsufficientStorage, response.CodeDiskFull, err.Error())
		return
	}

	quotaOK, usedBytes, quotaBytes, qErr := s.checkStorageQuota(r.Context(), uid)
	if qErr != nil {
		s.Logger.Error("failed to check storage quota for trim", "user_id", uid, "error", qErr)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify storage quota")
		return
	}
	if !quotaOK {
		response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
			fmt.Sprintf("storage quota exceeded (%d/%d bytes used)", usedBytes, quotaBytes))
		return
	}

	var (
		mediaType, sourceType, platformCode, sourceURL, origTitle, fileName string
		storageBackend, storagePath, fileExt                                string
		fileSizeBytes                                                       int64
		durationSeconds                                                     *float64
		author, authorURL, authorID, authorAvatar, streamTitle              string
	)
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT mf.media_type, mf.source_type,
		       COALESCE(NULLIF(mf.platform_code, ''), NULLIF(lr.platform_code, ''), ''),
		       COALESCE(NULLIF(mf.source_url, ''), NULLIF(lr.room_url, ''), ''),
		       mf.title, mf.file_name, mf.storage_backend, mf.storage_path, COALESCE(mf.file_ext, ''),
		       mf.file_size_bytes, mf.duration_seconds,
		       COALESCE(NULLIF(mf.metadata->>'author', ''), NULLIF(pt.result_summary->>'author', ''), NULLIF(lr.streamer_name, ''), ''),
		       COALESCE(NULLIF(mf.metadata->>'author_url', ''), NULLIF(pt.result_summary->>'author_url', ''), NULLIF(lr.room_url, ''), ''),
		       COALESCE(NULLIF(mf.metadata->>'author_id', ''), NULLIF(pt.result_summary->'raw_summary'->>'author_id', ''), NULLIF(lr.room_id, ''), ''),
		       COALESCE(NULLIF(mf.metadata->>'author_avatar', ''), NULLIF(pt.result_summary->>'author_avatar', ''), NULLIF(lr.avatar_url, ''), ''),
		       COALESCE(NULLIF(mf.metadata->>'stream_title', ''), NULLIF(rs.stream_title, ''), NULLIF(lr.room_title, ''), '')
		FROM media_files mf
		LEFT JOIN parse_tasks pt ON mf.source_type = 'download' AND pt.id = mf.source_task_id
		LEFT JOIN recording_sessions rs ON mf.source_type IN ('recording', 'recording_snapshot') AND rs.id = mf.source_task_id
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE mf.id = $1::uuid AND mf.user_id = $2::uuid
	`, id, uid).Scan(
		&mediaType, &sourceType, &platformCode, &sourceURL,
		&origTitle, &fileName, &storageBackend, &storagePath, &fileExt,
		&fileSizeBytes, &durationSeconds,
		&author, &authorURL, &authorID, &authorAvatar, &streamTitle,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		s.Logger.Error("failed to load media file for trim", "media_id", id, "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load media file")
		return
	}

	if mediaType != "recording" && mediaType != "video" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "仅视频或录播文件支持无损裁剪")
		return
	}

	if err := validateTrimRange(startSec, endSec, durationSeconds); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}

	if quotaBytes > 0 && durationSeconds != nil && *durationSeconds > 0 && fileSizeBytes > 0 {
		ratio := (endSec - startSec) / *durationSeconds
		if ratio > 1 {
			ratio = 1
		}
		estBytes := int64(float64(fileSizeBytes) * ratio)
		if usedBytes+estBytes > quotaBytes {
			response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
				fmt.Sprintf("storage quota exceeded for estimated clip size (%d+%d/%d bytes)", usedBytes, estBytes, quotaBytes))
			return
		}
	}

	if storageBackend != "local" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "仅本地存储的视频支持无损裁剪（当前文件已转存至远程存储）")
		return
	}
	absPath, rErr := s.Storage.ResolvePath(storagePath)
	if rErr != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "本地文件路径无效")
		return
	}
	if info, statErr := os.Stat(absPath); statErr != nil || info.IsDir() {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "本地视频文件不存在（若已转存并删除本地副本，无法裁剪）")
		return
	}

	clipTitle := truncateRunes(strings.TrimSpace(req.Title), 200)
	if clipTitle == "" {
		baseTitle := origTitle
		if baseTitle == "" {
			baseTitle = author
		}
		clipTitle = defaultTrimTitle(baseTitle, startSec, endSec)
	}

	jobID := uuid.NewString()
	now := time.Now().UTC()
	state := &mediaTrimJobState{
		JobID:         jobID,
		UserID:        uid,
		SourceMediaID: id,
		Status:        "queued",
		StartSec:      startSec,
		EndSec:        endSec,
		Title:         clipTitle,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.saveTrimJobState(r.Context(), state); err != nil {
		s.Logger.Error("failed to persist trim job state", "job_id", jobID, "error", err)
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "后处理队列不可用，请稍后重试")
		return
	}

	jobPayload := map[string]any{
		"job_type":        "media_trim",
		"job_id":          jobID,
		"user_id":         uid,
		"source_media_id": id,
		"media_type":      mediaType,
		"source_type":     sourceType,
		"platform_code":   platformCode,
		"source_url":      sourceURL,
		"storage_path":    storagePath,
		"file_name":       fileName,
		"file_ext":        fileExt,
		"orig_title":      origTitle,
		"title":           clipTitle,
		"start_sec":       startSec,
		"end_sec":         endSec,
		"author":          author,
		"author_url":      authorURL,
		"author_id":       authorID,
		"author_avatar":   authorAvatar,
		"stream_title":    streamTitle,
	}
	if err := s.Queue.EnqueueForce(r.Context(), queue.QueueMediaPostprocess, jobPayload); err != nil {
		_ = s.Queue.RDB.Del(r.Context(), trimJobKeyPrefix+jobID).Err()
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "后处理队列不可用，请稍后重试")
		return
	}

	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "media_trim",
		TaskID:    jobID,
		EventType: "status_change",
		Status:    "queued",
		Payload: map[string]any{
			"job_id":          jobID,
			"source_media_id": id,
			"start_sec":       startSec,
			"end_sec":         endSec,
			"title":           clipTitle,
		},
	})

	response.JSON(w, http.StatusAccepted, response.Envelope{
		Code:    response.CodeOK,
		Message: "success",
		Data: map[string]any{
			"job_id":          jobID,
			"source_media_id": id,
			"status":          "queued",
			"start_sec":       startSec,
			"end_sec":         endSec,
			"title":           clipTitle,
			"message":         "已提交无损裁剪任务，后台处理中",
		},
	})
}

// GetMediaTrimJob handles GET /api/v1/media/trim-jobs/{job_id}/status:
// returns the current status of a lossless trim job owned by the authenticated user.
func (s *Server) GetMediaTrimJob(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	jobID := r.PathValue("job_id")
	if !isValidUUID(jobID) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid trim job id")
		return
	}
	st, err := s.loadTrimJobState(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, redis.Nil) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "trim job not found")
			return
		}
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "failed to load trim job status")
		return
	}
	if st.UserID != uid {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "trim job not found")
		return
	}
	st.UserID = ""
	response.OK(w, st)
}

// InternalUpdateMediaTrimJob handles PATCH /api/v1/internal/trim-jobs/{job_id}:
// called by media-worker to update trim progress/result and notify the user over SSE.
func (s *Server) InternalUpdateMediaTrimJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("job_id")
	if !isValidUUID(jobID) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid trim job id")
		return
	}
	var req struct {
		Status          string   `json:"status"`
		NewMediaID      string   `json:"new_media_id"`
		NewFileName     string   `json:"new_file_name"`
		NewMediaType    string   `json:"new_media_type"`
		Title           string   `json:"title"`
		DurationSeconds *float64 `json:"duration_seconds"`
		FileSizeBytes   int64    `json:"file_size_bytes"`
		ErrorMessage    string   `json:"error_message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	incoming := strings.ToLower(strings.TrimSpace(req.Status))
	switch incoming {
	case "running", "completed", "failed":
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid trim job status")
		return
	}

	st, err := s.loadTrimJobState(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, redis.Nil) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "trim job not found")
			return
		}
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "failed to load trim job")
		return
	}
	if st.Status == "completed" || st.Status == "failed" {
		response.OK(w, map[string]string{"job_id": jobID, "status": st.Status})
		return
	}

	st.Status = incoming
	st.UpdatedAt = time.Now().UTC()
	if trimmedID := strings.TrimSpace(req.NewMediaID); isValidUUID(trimmedID) {
		st.NewMediaID = trimmedID
	}
	if fn := truncateRunes(strings.TrimSpace(req.NewFileName), 512); fn != "" {
		st.NewFileName = fn
	}
	if mt := strings.ToLower(strings.TrimSpace(req.NewMediaType)); mt != "" {
		st.NewMediaType = mt
	}
	if t := truncateRunes(strings.TrimSpace(req.Title), 200); t != "" {
		st.Title = t
	}
	if req.DurationSeconds != nil && !math.IsNaN(*req.DurationSeconds) && !math.IsInf(*req.DurationSeconds, 0) && *req.DurationSeconds >= 0 {
		v := *req.DurationSeconds
		st.DurationSeconds = &v
	}
	if req.FileSizeBytes > 0 {
		st.FileSizeBytes = req.FileSizeBytes
	}
	if msg := truncateRunes(strings.TrimSpace(req.ErrorMessage), 500); msg != "" {
		st.ErrorMessage = msg
	}

	if err := s.saveTrimJobState(r.Context(), st); err != nil {
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "failed to persist trim job state")
		return
	}

	payload := map[string]any{
		"job_id":          jobID,
		"source_media_id": st.SourceMediaID,
		"start_sec":       st.StartSec,
		"end_sec":         st.EndSec,
		"title":           st.Title,
	}
	if st.NewMediaID != "" {
		payload["new_media_id"] = st.NewMediaID
	}
	if st.NewFileName != "" {
		payload["new_file_name"] = st.NewFileName
	}
	if st.NewMediaType != "" {
		payload["new_media_type"] = st.NewMediaType
	}
	if st.DurationSeconds != nil {
		payload["duration_seconds"] = *st.DurationSeconds
	}
	if st.FileSizeBytes > 0 {
		payload["file_size_bytes"] = st.FileSizeBytes
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    st.UserID,
		TaskType:  "media_trim",
		TaskID:    jobID,
		EventType: "status_change",
		Status:    st.Status,
		Message:   st.ErrorMessage,
		Payload:   payload,
	})

	response.OK(w, map[string]string{"job_id": jobID, "status": st.Status})
}
