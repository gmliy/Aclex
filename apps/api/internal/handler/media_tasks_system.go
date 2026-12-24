package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/models"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
)

func escapeILIKE(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (s *Server) ListMediaFiles(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	mediaType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("media_type")))
	platformCode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("platform_code")))
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	if runes := []rune(search); len(runes) > 200 {
		search = string(runes[:200])
	}
	sortBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))
	page, pageSize, offset := parsePagination(r)

	// file_id locates the page containing that file (used when jumping
	// from the task center): ignore filters/sort and jump to its page
	// under the default newest-first ordering.
	if locateID := strings.TrimSpace(r.URL.Query().Get("file_id")); isValidUUID(locateID) {
		var rank int64
		err := s.DB.Pool.QueryRow(r.Context(), `
			SELECT COUNT(*) FROM media_files mf
			WHERE mf.user_id = $1::uuid
			  AND (mf.created_at, mf.id) > (SELECT created_at, id FROM media_files WHERE id = $2::uuid AND user_id = $1::uuid)
		`, uid, locateID).Scan(&rank)
		if err == nil {
			// rank counts rows before the target; if the target does not
			// exist the subquery is NULL and rank is 0, which would jump
			// to page 1 — verify existence before applying.
			var exists bool
			_ = s.DB.Pool.QueryRow(r.Context(),
				`SELECT EXISTS(SELECT 1 FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid)`,
				locateID, uid).Scan(&exists)
			if exists {
				mediaType, platformCode, search, sortBy = "", "", "", ""
				page = int(rank)/pageSize + 1
				offset = (page - 1) * pageSize
			}
		}
	}

	where := `WHERE mf.user_id = $1::uuid`
	args := []any{uid}
	idx := 2
	if mediaType != "" {
		where += ` AND mf.media_type = $` + strconv.Itoa(idx)
		args = append(args, mediaType)
		idx++
	}
	if platformCode != "" {
		where += ` AND mf.platform_code = $` + strconv.Itoa(idx)
		args = append(args, platformCode)
		idx++
	}
	if search != "" {
		p := strconv.Itoa(idx)
		where += ` AND (mf.title ILIKE $` + p + ` ESCAPE '\' OR mf.file_name ILIKE $` + p + ` ESCAPE '\' OR COALESCE(NULLIF(mf.metadata->>'author', ''), NULLIF(pt.result_summary->>'author', ''), NULLIF(lr.streamer_name, ''), '') ILIKE $` + p + ` ESCAPE '\' OR COALESCE(NULLIF(rs.stream_title, ''), NULLIF(lr.room_title, ''), '') ILIKE $` + p + ` ESCAPE '\')`
		args = append(args, "%"+escapeILIKE(search)+"%")
		idx++
	}

	orderClause := `ORDER BY mf.created_at DESC, mf.id DESC`
	switch sortBy {
	case "size_desc":
		orderClause = `ORDER BY mf.file_size_bytes DESC, mf.id DESC`
	case "size_asc":
		orderClause = `ORDER BY mf.file_size_bytes ASC, mf.id DESC`
	case "oldest":
		orderClause = `ORDER BY mf.created_at ASC, mf.id ASC`
	}

	fromClause := `FROM media_files mf
		LEFT JOIN parse_tasks pt ON mf.source_type = 'download' AND pt.id = mf.source_task_id
		LEFT JOIN recording_sessions rs ON mf.source_type = 'recording' AND rs.id = mf.source_task_id
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id `
	var total int64
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) `+fromClause+where, args...).Scan(&total)

	query := `
		SELECT mf.id::text, mf.media_type, mf.source_type, mf.platform_code, mf.source_url, mf.title, mf.file_name,
		       mf.storage_backend, mf.storage_path, mf.cover_path, mf.mime_type, mf.file_ext, mf.file_size_bytes, mf.sha256_hash,
		       mf.width, mf.height, mf.duration_seconds, mf.integrity_status, mf.upload_status,
		       COALESCE(mf.metadata, '{}'::jsonb) || jsonb_strip_nulls(jsonb_build_object(
		           'author', COALESCE(NULLIF(mf.metadata->>'author', ''), NULLIF(pt.result_summary->>'author', ''), NULLIF(lr.streamer_name, '')),
		           'author_url', COALESCE(NULLIF(mf.metadata->>'author_url', ''), NULLIF(pt.result_summary->>'author_url', ''), NULLIF(lr.room_url, '')),
		           'author_id', COALESCE(NULLIF(mf.metadata->>'author_id', ''), NULLIF(pt.result_summary->'raw_summary'->>'author_id', ''), NULLIF(lr.room_id, '')),
		           'author_avatar', COALESCE(NULLIF(mf.metadata->>'author_avatar', ''), NULLIF(pt.result_summary->>'author_avatar', ''), NULLIF(lr.avatar_url, '')),
		           'stream_title', COALESCE(
		               NULLIF(CASE WHEN lr.streamer_name IS NOT NULL AND rs.stream_title LIKE lr.streamer_name || ' (live)%' THEN '' ELSE rs.stream_title END, ''),
		               NULLIF(lr.room_title, ''),
		               NULLIF(rs.stream_title, '')
		           )
		       )) AS metadata,
		       mf.created_at
		` + fromClause + where + ` ` + orderClause + ` LIMIT $` + strconv.Itoa(idx) + ` OFFSET $` + strconv.Itoa(idx+1)
	args = append(args, pageSize, offset)

	rows, err := s.DB.Pool.Query(r.Context(), query, args...)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list media files")
		return
	}
	defer rows.Close()
	items := make([]models.MediaFile, 0)
	for rows.Next() {
		var f models.MediaFile
		if err := rows.Scan(
			&f.ID, &f.MediaType, &f.SourceType, &f.PlatformCode, &f.SourceURL, &f.Title, &f.FileName,
			&f.StorageBackend, &f.StoragePath, &f.CoverPath, &f.MimeType, &f.FileExt, &f.FileSizeBytes, &f.SHA256Hash,
			&f.Width, &f.Height, &f.DurationSeconds, &f.IntegrityStatus, &f.UploadStatus, &f.Metadata, &f.CreatedAt,
		); err != nil {
			s.Logger.Error("failed to scan media file row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read media files")
			return
		}
		items = append(items, f)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating media file rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read media files")
		return
	}
	response.Paginated(w, items, page, pageSize, total)
}

func (s *Server) StreamMediaFile(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var storagePath, fileName, mimeType, uploadStatus string
	var metadata json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT storage_path, file_name, COALESCE(mime_type, ''), upload_status, metadata FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&storagePath, &fileName, &mimeType, &uploadStatus, &metadata)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load media file")
		return
	}
	absPath, err := s.Storage.ResolvePath(storagePath)
	if err != nil {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "invalid storage path")
		return
	}
	lowerMime := strings.ToLower(strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0]))
	lowerExt := strings.ToLower(filepath.Ext(fileName))
	lowerStorageExt := strings.ToLower(filepath.Ext(absPath))
	isUnsafeExt := func(ext string) bool {
		switch ext {
		case ".html", ".htm", ".svg", ".xhtml", ".js", ".mjs", ".xml":
			return true
		default:
			return false
		}
	}
	disposition := "inline"
	if lowerMime == "text/html" || lowerMime == "application/xhtml+xml" || lowerMime == "image/svg+xml" ||
		lowerMime == "application/javascript" || lowerMime == "text/javascript" ||
		lowerMime == "text/xml" || lowerMime == "application/xml" ||
		isUnsafeExt(lowerExt) || isUnsafeExt(lowerStorageExt) {
		disposition = "attachment"
		mimeType = "application/octet-stream"
	}
	safeName := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, filepath.Base(fileName))
	cd := mime.FormatMediaType(disposition, map[string]string{"filename": safeName})
	if cd == "" {
		cd = disposition
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		remoteDisp := ""
		if disposition == "attachment" {
			remoteDisp = cd
		}
		if redirectURL := s.resolveRemoteMediaRedirect(r.Context(), uid, uploadStatus, metadata, remoteDisp, mimeType); redirectURL != "" {
			http.Redirect(w, r, redirectURL, http.StatusFound)
			return
		}
		response.Error(w, http.StatusNotFound, response.CodeNotFound, localFileMissingMessage(uploadStatus, metadata))
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if mimeType != "" {
		w.Header().Set("Content-Type", mimeType)
	}
	w.Header().Set("Content-Disposition", cd)
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeFile(w, r, absPath)
}

func (s *Server) DownloadMediaFile(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var storagePath, fileName, uploadStatus string
	var metadata json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT storage_path, file_name, upload_status, metadata FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&storagePath, &fileName, &uploadStatus, &metadata)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load media file")
		return
	}
	absPath, err := s.Storage.ResolvePath(storagePath)
	if err != nil {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "invalid storage path")
		return
	}
	safeName := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, filepath.Base(fileName))
	cd := mime.FormatMediaType("attachment", map[string]string{"filename": safeName})
	if cd == "" {
		cd = "attachment"
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		if redirectURL := s.resolveRemoteMediaRedirect(r.Context(), uid, uploadStatus, metadata, cd, "application/octet-stream"); redirectURL != "" {
			http.Redirect(w, r, redirectURL, http.StatusFound)
			return
		}
		response.Error(w, http.StatusNotFound, response.CodeNotFound, localFileMissingMessage(uploadStatus, metadata))
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", cd)
	http.ServeFile(w, r, absPath)
}

func coverContentType(path string) (string, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".png":
		return "image/png", true
	case ".webp":
		return "image/webp", true
	case ".gif":
		return "image/gif", true
	case ".avif":
		return "image/avif", true
	default:
		return "application/octet-stream", false
	}
}

func (s *Server) ServeMediaAvatar(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var avatarURL, platformCode string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT COALESCE(NULLIF(mf.metadata->>'author_avatar', ''), NULLIF(pt.result_summary->>'author_avatar', ''), NULLIF(lr.avatar_url, ''), ''),
		       COALESCE(mf.platform_code, lr.platform_code, '')
		FROM media_files mf
		LEFT JOIN parse_tasks pt ON mf.source_type = 'download' AND pt.id = mf.source_task_id
		LEFT JOIN recording_sessions rs ON mf.source_type = 'recording' AND rs.id = mf.source_task_id
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE mf.id = $1::uuid AND mf.user_id = $2::uuid
	`, id, uid).Scan(&avatarURL, &platformCode)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load media avatar")
		return
	}
	s.serveProxiedAvatar(w, r, avatarURL, platformCode)
}

func (s *Server) ServeMediaCover(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	var coverPath, title string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT COALESCE(cover_path, ''), COALESCE(title, '') FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&coverPath, &title)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load media cover")
		return
	}
	if coverPath == "" {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "cover not available")
		return
	}
	absPath, err := s.Storage.ResolvePath(coverPath)
	if err != nil {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "invalid cover path")
		return
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "cover file not found on disk")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Only raster image covers may render inline; SVG/HTML (or anything
	// else) is forced to an octet-stream attachment so a crafted cover
	// cannot run script on our origin.
	coverCT, coverInline := coverContentType(absPath)
	w.Header().Set("Content-Type", coverCT)
	if r.URL.Query().Get("download") == "1" || !coverInline {
		ext := filepath.Ext(absPath)
		if ext == "" {
			ext = ".jpg"
		}
		base := strings.TrimSpace(title)
		if base == "" {
			base = strings.TrimSuffix(filepath.Base(absPath), ext)
		}
		safeName := strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
				return -1
			}
			return r
		}, base+"_cover"+ext)
		if cd := mime.FormatMediaType("attachment", map[string]string{"filename": safeName}); cd != "" {
			w.Header().Set("Content-Disposition", cd)
		} else {
			w.Header().Set("Content-Disposition", "attachment")
		}
	} else {
		w.Header().Set("Cache-Control", "private, max-age=3600")
	}
	http.ServeFile(w, r, absPath)
}

func (s *Server) deleteMediaFileWithStorage(r *http.Request, uid, id string) (int64, bool, error) {
	if !isValidUUID(id) {
		return 0, false, nil
	}
	tx, err := s.DB.Pool.Begin(r.Context())
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()

	var storagePath, coverPath, sourceType, storageBackend string
	var sourceTaskID *string
	var fileSize int64
	err = tx.QueryRow(r.Context(), `
		SELECT storage_path, COALESCE(cover_path, ''), file_size_bytes, source_type, source_task_id::text, storage_backend
		FROM media_files
		WHERE id = $1::uuid AND user_id = $2::uuid
		FOR UPDATE
	`, id, uid).Scan(&storagePath, &coverPath, &fileSize, &sourceType, &sourceTaskID, &storageBackend)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}

	segPaths := make([]string, 0)
	var recTempDir string
	if sourceType == "recording" && sourceTaskID != nil && *sourceTaskID != "" {
		segRows, qErr := tx.Query(r.Context(), `
			SELECT storage_path FROM media_segments WHERE recording_session_id = $1::uuid
		`, *sourceTaskID)
		if qErr != nil {
			return 0, true, qErr
		}
		for segRows.Next() {
			var sp string
			if scanErr := segRows.Scan(&sp); scanErr != nil {
				segRows.Close()
				return 0, true, scanErr
			}
			if sp != "" {
				segPaths = append(segPaths, sp)
			}
		}
		if iterErr := segRows.Err(); iterErr != nil {
			segRows.Close()
			return 0, true, iterErr
		}
		segRows.Close()

		var tempDir *string
		if tdErr := tx.QueryRow(r.Context(), `
			SELECT temp_dir FROM recording_sessions WHERE id = $1::uuid AND user_id = $2::uuid
		`, *sourceTaskID, uid).Scan(&tempDir); tdErr != nil && !errors.Is(tdErr, pgx.ErrNoRows) {
			return 0, true, tdErr
		} else if tdErr == nil && tempDir != nil {
			recTempDir = *tempDir
		}
		if _, updErr := tx.Exec(r.Context(), `
			UPDATE recording_sessions
			SET final_media_file_id = NULL, file_size_bytes = 0
			WHERE id = $1::uuid AND user_id = $2::uuid AND final_media_file_id = $3::uuid
		`, *sourceTaskID, uid, id); updErr != nil {
			return 0, true, updErr
		}
	}

	if _, err := tx.Exec(r.Context(), `
		DELETE FROM media_files WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid); err != nil {
		return 0, true, err
	}
	// Rows backed by remote storage (OpenList/R2/S3) already released their
	// local quota when the local copy was deleted after a successful upload;
	// deducting again here would double-count.
	if fileSize > 0 && storageBackend == "local" {
		if _, err := tx.Exec(r.Context(), `
			UPDATE users SET used_storage_bytes = GREATEST(0, used_storage_bytes - $2) WHERE id = $1::uuid
		`, uid, fileSize); err != nil {
			return 0, true, err
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		return 0, true, err
	}

	// Delete physical files only AFTER DB transaction commits so concurrent deletes cannot double-subtract quota or leave orphan rows.
	isPathReferenced := func(relPath string) bool {
		if relPath == "" {
			return false
		}
		var refs int
		if qErr := s.DB.Pool.QueryRow(r.Context(), `
			SELECT COUNT(*) FROM media_files
			WHERE storage_path = $1 OR cover_path = $1
		`, relPath).Scan(&refs); qErr != nil {
			return true
		}
		return refs > 0
	}

	if !isPathReferenced(storagePath) {
		if delErr := s.Storage.Delete(r.Context(), storagePath); delErr != nil {
			s.Logger.Warn("failed to delete media file from storage after DB commit", "media_id", id, "path", storagePath, "error", delErr)
		}
	}
	if coverPath != "" && coverPath != storagePath && !isPathReferenced(coverPath) {
		_ = s.Storage.Delete(r.Context(), coverPath)
	}
	for _, sp := range segPaths {
		_ = s.Storage.Delete(r.Context(), sp)
	}
	if sourceType == "recording" && sourceTaskID != nil && *sourceTaskID != "" {
		if recTempDir != "" {
			_ = s.Storage.DeleteDir(r.Context(), recTempDir)
		}
		_ = s.Storage.DeleteDir(r.Context(), "tmp/rec_"+*sourceTaskID)
	}

	s.diskUsageMu.Lock()
	s.diskUsageCachedAt = time.Time{}
	s.diskUsageMu.Unlock()

	if storageBackend != "local" {
		// Local quota was already released at upload time.
		return 0, true, nil
	}
	return fileSize, true, nil
}

func (s *Server) DeleteMediaFile(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media file id")
		return
	}
	fileSize, found, err := s.deleteMediaFileWithStorage(r, uid, id)
	if err != nil {
		s.Logger.Error("failed to delete media file", "media_id", id, "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to delete media file")
		return
	}
	if !found {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "media file not found")
		return
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "media",
		TaskID:    id,
		EventType: "deleted",
		Status:    "deleted",
	})
	response.OK(w, map[string]any{"deleted": id, "freed_bytes": fileSize})
}

func (s *Server) BatchDeleteMediaFiles(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.IDs) == 0 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "ids are required")
		return
	}
	if len(req.IDs) > 200 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "cannot batch delete more than 200 media files at once")
		return
	}
	for _, id := range req.IDs {
		if !isValidUUID(id) {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "ids must contain valid UUIDs")
			return
		}
	}
	deleted := 0
	var freedBytes int64
	for _, id := range req.IDs {
		sz, found, err := s.deleteMediaFileWithStorage(r, uid, id)
		if found && err == nil {
			freedBytes += sz
			deleted++
		} else if err != nil {
			s.Logger.Error("batch delete failed to remove media file", "media_id", id, "error", err)
		}
	}
	if deleted > 0 {
		_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
			UserID:    uid,
			TaskType:  "media",
			EventType: "batch_deleted",
			Status:    "deleted",
		})
	}
	response.OK(w, map[string]any{"deleted_count": deleted, "freed_bytes": freedBytes})
}

func (s *Server) InternalRegisterMediaFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID          string   `json:"user_id"`
		MediaType       string   `json:"media_type"`
		SourceType      string   `json:"source_type"`
		SourceTaskID    *string  `json:"source_task_id"`
		PlatformCode    *string  `json:"platform_code"`
		SourceURL       *string  `json:"source_url"`
		Title           string   `json:"title"`
		FileName        string   `json:"file_name"`
		StoragePath     string   `json:"storage_path"`
		CoverPath       *string  `json:"cover_path"`
		MimeType        *string  `json:"mime_type"`
		FileExt         *string  `json:"file_ext"`
		FileSizeBytes   int64    `json:"file_size_bytes"`
		SHA256Hash      *string  `json:"sha256_hash"`
		Width           *int     `json:"width"`
		Height          *int     `json:"height"`
		DurationSeconds *float64 `json:"duration_seconds"`
		IntegrityStatus string   `json:"integrity_status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.StoragePath == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media registration payload")
		return
	}
	if !isValidUUID(req.UserID) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid user_id")
		return
	}
	if req.FileSizeBytes < 0 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "file_size_bytes cannot be negative")
		return
	}
	absStoragePath, err := s.Storage.ResolvePath(req.StoragePath)
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid storage_path")
		return
	}
	// Trust the file on disk, not the reported size: quota accounting
	// uses the actual byte count, and a missing file is rejected.
	if info, statErr := os.Stat(absStoragePath); statErr != nil || info.IsDir() {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "storage_path does not exist on disk")
		return
	} else {
		req.FileSizeBytes = info.Size()
	}
	req.MediaType = strings.ToLower(strings.TrimSpace(req.MediaType))
	switch req.MediaType {
	case "video", "image", "audio", "recording", "cover", "subtitle":
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid media_type")
		return
	}
	req.SourceType = strings.ToLower(strings.TrimSpace(req.SourceType))
	switch req.SourceType {
	case "download", "recording", "cover", "subtitle":
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid source_type")
		return
	}
	req.Title = truncateRunes(strings.TrimSpace(req.Title), 500)
	if req.Title == "" {
		req.Title = truncateRunes(filepath.Base(req.StoragePath), 500)
	}
	req.FileName = truncateRunes(strings.TrimSpace(req.FileName), 512)
	if req.FileName == "" {
		req.FileName = truncateRunes(filepath.Base(req.StoragePath), 512)
	}
	req.PlatformCode = truncatePtrRunes(req.PlatformCode, 64)
	req.MimeType = truncatePtrRunes(req.MimeType, 128)
	req.FileExt = truncatePtrRunes(req.FileExt, 32)
	req.SHA256Hash = truncatePtrRunes(req.SHA256Hash, 64)
	if req.CoverPath != nil {
		trimmedCover := strings.TrimSpace(*req.CoverPath)
		if trimmedCover == "" {
			req.CoverPath = nil
		} else if absCover, err := s.Storage.ResolvePath(trimmedCover); err != nil {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid cover_path")
			return
		} else if info, statErr := os.Stat(absCover); statErr != nil || info.IsDir() {
			// A vanished cover must not fail registration of the media.
			req.CoverPath = nil
		} else {
			req.CoverPath = &trimmedCover
		}
	}
	if req.Width != nil && *req.Width < 0 {
		req.Width = nil
	}
	if req.Height != nil && *req.Height < 0 {
		req.Height = nil
	}
	if req.DurationSeconds != nil && (math.IsNaN(*req.DurationSeconds) || math.IsInf(*req.DurationSeconds, 0) || *req.DurationSeconds < 0) {
		req.DurationSeconds = nil
	}
	if req.SourceTaskID != nil {
		trimmed := strings.TrimSpace(*req.SourceTaskID)
		if trimmed == "" {
			req.SourceTaskID = nil
		} else if !isValidUUID(trimmed) {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid source_task_id")
			return
		} else {
			req.SourceTaskID = &trimmed
		}
	}
	switch strings.ToLower(strings.TrimSpace(req.IntegrityStatus)) {
	case "pending", "verified", "failed":
		req.IntegrityStatus = strings.ToLower(strings.TrimSpace(req.IntegrityStatus))
	default:
		req.IntegrityStatus = "verified"
	}
	if req.SourceType == "recording" && req.SourceTaskID != nil && *req.SourceTaskID != "" {
		var exists int
		if err := s.DB.Pool.QueryRow(r.Context(), `
			SELECT 1 FROM recording_sessions WHERE id = $1::uuid AND user_id = $2::uuid
		`, *req.SourceTaskID, req.UserID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				response.Error(w, http.StatusNotFound, response.CodeNotFound, "recording session no longer exists")
				return
			}
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify recording session")
			return
		}
	}
	tx, err := s.DB.Pool.Begin(r.Context())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to start transaction")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()

	// Idempotency: serialize registrations of the same (user, path) and
	// return the existing row instead of double-counting quota when a
	// worker retries a registration it already completed.
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, "aclex:media-register:"+req.UserID+":"+req.StoragePath); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to register media file")
		return
	}
	var existingID string
	if err := tx.QueryRow(r.Context(), `
		SELECT id::text FROM media_files WHERE user_id = $1::uuid AND storage_path = $2 ORDER BY created_at ASC LIMIT 1
	`, req.UserID, req.StoragePath).Scan(&existingID); err == nil {
		if err := tx.Commit(r.Context()); err != nil {
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to register media file")
			return
		}
		response.OK(w, map[string]string{"id": existingID})
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to register media file")
		return
	}

	var id string
	err = tx.QueryRow(r.Context(), `
		INSERT INTO media_files (
			user_id, media_type, source_type, source_task_id, platform_code, source_url,
			title, file_name, storage_backend, storage_path, cover_path, mime_type, file_ext,
			file_size_bytes, sha256_hash, width, height, duration_seconds, integrity_status
		) VALUES (
			$1::uuid, $2, $3, $4::uuid, $5, $6,
			$7, $8, 'local', $9, $10, $11, $12,
			$13, $14, $15, $16, $17, $18
		) RETURNING id::text
	`, req.UserID, req.MediaType, req.SourceType, req.SourceTaskID, req.PlatformCode, req.SourceURL,
		req.Title, req.FileName, req.StoragePath, req.CoverPath, req.MimeType, req.FileExt,
		req.FileSizeBytes, req.SHA256Hash, req.Width, req.Height, req.DurationSeconds, req.IntegrityStatus).Scan(&id)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to register media file")
		return
	}
	if _, err = tx.Exec(r.Context(), `UPDATE users SET used_storage_bytes = used_storage_bytes + $2 WHERE id = $1::uuid`, req.UserID, req.FileSizeBytes); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update user storage quota")
		return
	}
	if err = tx.Commit(r.Context()); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to commit media registration")
		return
	}
	// Recordings and downloads auto-upload when the user selected a remote
	// storage backend (R2, S3, or OpenList); purely asynchronous and never
	// blocks registration.
	if req.SourceType == "recording" || req.SourceType == "download" {
		go s.maybeAutoUploadMedia(req.UserID, id)
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    req.UserID,
		TaskType:  "media",
		TaskID:    id,
		EventType: "created",
		Status:    "completed",
	})
	response.Created(w, map[string]string{"id": id})
}

func (s *Server) ListUnifiedTasks(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	rows, err := s.DB.Pool.Query(r.Context(), `
		SELECT task_type, id::text, title, status::text, stage, progress, duration_seconds, file_size_bytes, streamer_name, media_file_id, platform_code, error_message, created_at, updated_at, file_name, upload_speed_bps, uploaded_bytes, upload_provider, upload_stage, author_url, author_id, source_url, avatar_proxy_path
		FROM (
			SELECT 'recording' AS task_type, rs.id,
			       COALESCE(NULLIF(rs.stream_title, ''), lr.streamer_name, rs.live_room_id::text) AS title,
			       rs.status::text AS status,
			       CASE
			           WHEN rs.status = 'running' AND rs.ended_at IS NOT NULL THEN 'finalizing'
			           WHEN rs.status = 'running' THEN 'recording'
			           ELSE NULL
			       END::text AS stage,
			       0::double precision AS progress, rs.duration_seconds, rs.file_size_bytes,
			       lr.streamer_name,
			       COALESCE(rs.final_media_file_id, mf_rec.id)::text AS media_file_id,
			       lr.platform_code, rs.error_message, rs.created_at, rs.updated_at,
			       mf_rec.file_name,
			       0::double precision AS upload_speed_bps, 0::bigint AS uploaded_bytes, NULL::text AS upload_provider, NULL::text AS upload_stage,
			       NULLIF(lr.room_url, '') AS author_url,
			       NULLIF(lr.room_id, '') AS author_id,
			       NULLIF(lr.room_url, '') AS source_url,
			       CASE WHEN NULLIF(lr.avatar_url, '') IS NOT NULL THEN '/api/v1/live/rooms/' || rs.live_room_id::text || '/avatar' ELSE NULL END AS avatar_proxy_path
			FROM recording_sessions rs
			LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
			LEFT JOIN LATERAL (
				SELECT m.id, m.file_name
				FROM media_files m
				WHERE m.id = rs.final_media_file_id OR m.source_task_id = rs.id
				ORDER BY (m.id = rs.final_media_file_id) DESC NULLS LAST, m.created_at DESC
				LIMIT 1
			) mf_rec ON TRUE
			WHERE rs.user_id = $1::uuid
			UNION ALL
			SELECT 'upload' AS task_type, mf.id,
			       COALESCE(NULLIF(rs_up.stream_title, ''), mf.title) AS title,
			       CASE mf.upload_status WHEN 'uploading' THEN 'running' WHEN 'synced' THEN 'completed' ELSE 'failed' END::text AS status,
			       NULL::text AS stage,
			       COALESCE(
			           (mf.metadata->'upload'->>'progress')::double precision,
			           (mf.metadata->'openlist'->>'progress')::double precision,
			           CASE WHEN mf.upload_status = 'synced' THEN 100 ELSE 0 END
			       ) AS progress,
			       COALESCE(mf.duration_seconds, 0)::bigint AS duration_seconds, mf.file_size_bytes,
			       COALESCE(
			           NULLIF(mf.metadata->>'author', ''),
			           NULLIF(lr_up.streamer_name, ''),
			           CASE WHEN mf.source_type = 'recording' THEN NULLIF(mf.title, '') ELSE NULL END
			       ) AS streamer_name,
			       mf.id::text AS media_file_id, mf.platform_code,
			       COALESCE(NULLIF(mf.metadata->'upload'->>'error', ''), NULLIF(mf.metadata->'openlist'->>'error', '')) AS error_message,
			       COALESCE(
			           (mf.metadata->'upload'->>'started_at')::timestamptz,
			           (mf.metadata->'openlist'->>'started_at')::timestamptz,
			           mf.updated_at
			       ) AS created_at,
			       mf.updated_at, mf.file_name,
			       COALESCE(
			           (mf.metadata->'upload'->>'speed_bps')::double precision,
			           (mf.metadata->'openlist'->>'speed_bps')::double precision,
			           0
			       ) AS upload_speed_bps,
			       COALESCE(
			           (mf.metadata->'upload'->>'uploaded_bytes')::bigint,
			           (mf.metadata->'openlist'->>'uploaded_bytes')::bigint,
			           0
			       ) AS uploaded_bytes,
			       COALESCE(
			           NULLIF(mf.metadata->'upload'->>'provider', ''),
			           CASE WHEN mf.metadata ? 'openlist' THEN 'openlist' ELSE NULL END
			       ) AS upload_provider,
			       COALESCE(
			           NULLIF(mf.metadata->'upload'->>'stage', ''),
			           NULLIF(mf.metadata->'openlist'->>'stage', '')
			       ) AS upload_stage,
			       COALESCE(NULLIF(mf.metadata->>'author_url', ''), NULLIF(lr_up.room_url, '')) AS author_url,
			       COALESCE(NULLIF(mf.metadata->>'author_id', ''), NULLIF(lr_up.room_id, '')) AS author_id,
			       COALESCE(NULLIF(mf.source_url, ''), NULLIF(lr_up.room_url, '')) AS source_url,
			       CASE
			           WHEN NULLIF(mf.metadata->>'author_avatar', '') IS NOT NULL THEN '/api/v1/media/' || mf.id::text || '/avatar'
			           WHEN NULLIF(lr_up.avatar_url, '') IS NOT NULL THEN '/api/v1/live/rooms/' || lr_up.id::text || '/avatar'
			           ELSE NULL
			       END AS avatar_proxy_path
			FROM media_files mf
			LEFT JOIN recording_sessions rs_up ON mf.source_type = 'recording' AND rs_up.id = mf.source_task_id
			LEFT JOIN LATERAL (
				SELECT lr.id, lr.streamer_name, lr.room_url, lr.room_id, lr.avatar_url
				FROM live_rooms lr
				WHERE lr.user_id = mf.user_id
				  AND (
				      (rs_up.live_room_id IS NOT NULL AND lr.id = rs_up.live_room_id)
				      OR (
				          mf.source_type = 'recording'
				          AND lr.platform_code = mf.platform_code
				          AND LOWER(COALESCE(lr.streamer_name, '')) = LOWER(COALESCE(NULLIF(mf.metadata->>'author', ''), mf.title, ''))
				      )
				  )
				ORDER BY (rs_up.live_room_id IS NOT NULL AND lr.id = rs_up.live_room_id) DESC, lr.updated_at DESC
				LIMIT 1
			) lr_up ON TRUE
			WHERE mf.user_id = $1::uuid AND mf.upload_status IN ('uploading', 'synced', 'upload_failed')
			  AND COALESCE(mf.metadata->'upload'->>'cleared', 'false') <> 'true'
			  AND COALESCE(mf.metadata->'openlist'->>'cleared', 'false') <> 'true'
		) t
		ORDER BY (status::text IN ('running', 'queued', 'retrying', 'pending')) DESC, created_at DESC
	`, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list unified tasks")
		return
	}
	defer rows.Close()

	type UnifiedTask struct {
		TaskType        string    `json:"task_type"`
		ID              string    `json:"id"`
		Title           string    `json:"title"`
		Status          string    `json:"status"`
		Stage           *string   `json:"stage,omitempty"`
		Progress        float64   `json:"progress"`
		DurationSeconds int64     `json:"duration_seconds"`
		FileSizeBytes   int64     `json:"file_size_bytes"`
		UploadSpeedBps  float64   `json:"upload_speed_bps,omitempty"`
		UploadedBytes   int64     `json:"uploaded_bytes,omitempty"`
		UploadProvider  *string   `json:"upload_provider,omitempty"`
		UploadStage     *string   `json:"upload_stage,omitempty"`
		StreamerName    *string   `json:"streamer_name,omitempty"`
		AuthorURL       *string   `json:"author_url,omitempty"`
		AuthorID        *string   `json:"author_id,omitempty"`
		SourceURL       *string   `json:"source_url,omitempty"`
		AvatarProxyPath *string   `json:"avatar_proxy_path,omitempty"`
		MediaFileID     *string   `json:"media_file_id,omitempty"`
		PlatformCode    *string   `json:"platform_code,omitempty"`
		ErrorMessage    *string   `json:"error_message,omitempty"`
		FileName        *string   `json:"file_name,omitempty"`
		CreatedAt       time.Time `json:"created_at"`
		UpdatedAt       time.Time `json:"updated_at"`
	}
	items := make([]UnifiedTask, 0)
	for rows.Next() {
		var u UnifiedTask
		if err := rows.Scan(&u.TaskType, &u.ID, &u.Title, &u.Status, &u.Stage, &u.Progress, &u.DurationSeconds, &u.FileSizeBytes, &u.StreamerName, &u.MediaFileID, &u.PlatformCode, &u.ErrorMessage, &u.CreatedAt, &u.UpdatedAt, &u.FileName, &u.UploadSpeedBps, &u.UploadedBytes, &u.UploadProvider, &u.UploadStage, &u.AuthorURL, &u.AuthorID, &u.SourceURL, &u.AvatarProxyPath); err != nil {
			s.Logger.Error("failed to scan unified task row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read unified tasks")
			return
		}
		if u.TaskType == "recording" && u.Status == "running" && (u.Stage == nil || *u.Stage != "finalizing") {
			if s.Queue != nil && s.Queue.GetTaskControl(r.Context(), u.ID) == "stop" {
				st := "stopping"
				u.Stage = &st
			}
		}
		if u.TaskType == "upload" && u.Status == "running" {
			if live, ok := s.getUploadMetric(u.ID); ok {
				u.UploadSpeedBps = live.SpeedBps
				if live.UploadedBytes > 0 {
					u.UploadedBytes = live.UploadedBytes
				}
				if live.Progress > 0 {
					u.Progress = live.Progress
				}
				if live.Provider != "" && (u.UploadProvider == nil || *u.UploadProvider == "") {
					prov := live.Provider
					u.UploadProvider = &prov
				}
				if live.Stage != "" {
					st := live.Stage
					u.UploadStage = &st
				}
			}
		} else {
			// Finished/failed uploads shouldn't show a live speed rate.
			u.UploadSpeedBps = 0
		}
		items = append(items, u)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating unified task rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read unified tasks")
		return
	}
	response.OK(w, items)
}

func (s *Server) PrometheusMetrics(w http.ResponseWriter, r *http.Request) {
	dbOK := 1
	if s.DB.Health(r.Context()) != nil {
		dbOK = 0
	}
	redisOK := 1
	if s.Queue.Health(r.Context()) != nil {
		redisOK = 0
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	queues := s.Queue.QueueLengths(r.Context())

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintf(w, "# HELP aclex_up Aclex API server status (1 = up).\n# TYPE aclex_up gauge\naclex_up 1\n")
	_, _ = fmt.Fprintf(w, "# HELP aclex_uptime_seconds API server uptime in seconds.\n# TYPE aclex_uptime_seconds gauge\naclex_uptime_seconds %d\n", int64(time.Since(s.StartedAt).Seconds()))
	_, _ = fmt.Fprintf(w, "# HELP aclex_postgres_ok PostgreSQL health status (1 = healthy, 0 = unhealthy).\n# TYPE aclex_postgres_ok gauge\naclex_postgres_ok %d\n", dbOK)
	_, _ = fmt.Fprintf(w, "# HELP aclex_redis_ok Redis health status (1 = healthy, 0 = unhealthy).\n# TYPE aclex_redis_ok gauge\naclex_redis_ok %d\n", redisOK)
	_, _ = fmt.Fprintf(w, "# HELP aclex_goroutines Number of active Go routines.\n# TYPE aclex_goroutines gauge\naclex_goroutines %d\n", runtime.NumGoroutine())
	_, _ = fmt.Fprintf(w, "# HELP aclex_heap_alloc_bytes Current Go heap allocation in bytes.\n# TYPE aclex_heap_alloc_bytes gauge\naclex_heap_alloc_bytes %d\n", mem.HeapAlloc)
	_, _ = fmt.Fprintf(w, "# HELP aclex_queue_depth Number of queued jobs per Redis queue.\n# TYPE aclex_queue_depth gauge\n")
	queueNames := make([]string, 0, len(queues))
	for q := range queues {
		queueNames = append(queueNames, q)
	}
	sort.Strings(queueNames)
	for _, q := range queueNames {
		_, _ = fmt.Fprintf(w, "aclex_queue_depth{queue=%q} %d\n", q, queues[q])
	}
}

func (s *Server) SystemHealth(w http.ResponseWriter, r *http.Request) {
	dbErr := s.DB.Health(r.Context())
	redisErr := s.Queue.Health(r.Context())
	status := "healthy"
	httpCode := http.StatusOK
	code := response.CodeOK
	if dbErr != nil || redisErr != nil || s.BootstrapErr != nil {
		status = "degraded"
		httpCode = http.StatusServiceUnavailable
		code = response.CodeInternalError
	}
	response.JSON(w, httpCode, response.Envelope{
		Code:    code,
		Message: status,
		Data: map[string]any{
			"status":         status,
			"version":        s.Cfg.AppVersion,
			"uptime_seconds": int64(time.Since(s.StartedAt).Seconds()),
			"postgres_ok":    dbErr == nil,
			"redis_ok":       redisErr == nil,
			"admin_ok":       s.BootstrapErr == nil,
		},
	})
}

func overviewQueues(s *Server, r *http.Request, isAdmin bool) map[string]int64 {
	if !isAdmin {
		return map[string]int64{}
	}
	return s.Queue.QueueLengths(r.Context())
}

func overviewContainers(r *http.Request, isAdmin bool) any {
	if !isAdmin {
		return []any{}
	}
	return collectContainerStats()
}

func overviewRuntime(s *Server, mem *runtime.MemStats, isAdmin bool) map[string]any {
	if !isAdmin {
		return map[string]any{}
	}
	return map[string]any{
		"go_version":     runtime.Version(),
		"num_cpu":        runtime.NumCPU(),
		"num_goroutine":  runtime.NumGoroutine(),
		"heap_alloc_mb":  float64(mem.HeapAlloc) / (1024 * 1024),
		"uptime_seconds": int64(time.Since(s.StartedAt).Seconds()),
	}
}

func (s *Server) SystemOverview(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	role := middleware.RoleFromContext(r.Context())
	var todayParses, runningTasks, activeRecordings, totalMediaFiles int64
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM parse_tasks WHERE user_id = $1::uuid AND created_at >= (date_trunc('day', now() AT TIME ZONE 'Asia/Shanghai') AT TIME ZONE 'Asia/Shanghai')`, uid).Scan(&todayParses)
	_ = s.DB.Pool.QueryRow(r.Context(), `
		SELECT (SELECT COUNT(*) FROM parse_tasks WHERE user_id = $1::uuid AND status IN ('queued','running','retrying'))
		     + (SELECT COUNT(*) FROM media_files WHERE user_id = $1::uuid AND upload_status = 'uploading')
		     + (SELECT COUNT(*) FROM recording_sessions WHERE user_id = $1::uuid AND status IN ('queued','running','retrying'))
	`, uid).Scan(&runningTasks)
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM recording_sessions WHERE user_id = $1::uuid AND status IN ('queued','running','retrying') AND ended_at IS NULL`, uid).Scan(&activeRecordings)
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM media_files WHERE user_id = $1::uuid`, uid).Scan(&totalMediaFiles)

	var storageBytes, diskFiles int64
	if role == "admin" {
		du := s.getDiskUsageCached(r.Context())
		storageBytes, diskFiles = du.TotalBytes, du.FileCount
	} else {
		_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COALESCE(SUM(file_size_bytes), 0), COUNT(*) FROM media_files WHERE user_id = $1::uuid`, uid).Scan(&storageBytes, &diskFiles)
	}

	// Host-level detail (disk, queues, containers, runtime, S3) is
	// admin-only; other users get their own counts and zeroed fields.
	isAdmin := role == "admin"
	var diskTotalBytes, diskFreeBytes, diskUsedBytes uint64
	var recDiskTotalBytes, recDiskFreeBytes, recDiskUsedBytes uint64
	if isAdmin {
		var st syscall.Statfs_t
		if err := syscall.Statfs(s.Cfg.StorageRoot, &st); err == nil {
			bsize := uint64(st.Bsize)
			diskTotalBytes = st.Blocks * bsize
			diskFreeBytes = st.Bavail * bsize
			if diskTotalBytes >= diskFreeBytes {
				diskUsedBytes = diskTotalBytes - diskFreeBytes
			}
			// Recordings may be on a separate disk; report it apart
			// from the system disk instead of hiding it.
			var rst syscall.Statfs_t
			if err := syscall.Statfs(filepath.Join(s.Cfg.StorageRoot, "recordings"), &rst); err == nil && sameDevice(s.Cfg.StorageRoot, filepath.Join(s.Cfg.StorageRoot, "recordings")) == false {
				rbsize := uint64(rst.Bsize)
				recDiskTotalBytes = rst.Blocks * rbsize
				recDiskFreeBytes = rst.Bavail * rbsize
				if recDiskTotalBytes >= recDiskFreeBytes {
					recDiskUsedBytes = recDiskTotalBytes - recDiskFreeBytes
				}
			}
		}
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	storageBackend := s.Cfg.StorageBackend
	storageDeleteLocal := false
	s.s3Mu.RLock()
	s3Configured := isAdmin && s.S3.Configured()
	s.s3Mu.RUnlock()
	r2Configured := false
	openlistConfigured := false
	if st, stErr := s.loadUserStorageState(r.Context(), uid); stErr == nil {
		if st.Backend != "" {
			storageBackend = st.Backend
		}
		storageDeleteLocal = st.DeleteLocal
		if isAdmin {
			s3Configured = st.S3.configured()
			r2Configured = st.R2.configured()
		}
		openlistConfigured = st.OpenList.configured()
	}

	response.OK(w, map[string]any{
		"today_parses":                todayParses,
		"running_tasks":               runningTasks,
		"active_recordings":           activeRecordings,
		"total_media_files":           totalMediaFiles,
		"storage_used_bytes":          storageBytes,
		"storage_disk_files":          diskFiles,
		"disk_total_bytes":            diskTotalBytes,
		"disk_used_bytes":             diskUsedBytes,
		"disk_free_bytes":             diskFreeBytes,
		"recordings_disk_total_bytes": recDiskTotalBytes,
		"recordings_disk_used_bytes":  recDiskUsedBytes,
		"recordings_disk_free_bytes":  recDiskFreeBytes,
		"storage_backend":             storageBackend,
		"storage_delete_local":        storageDeleteLocal,
		"s3_configured":               s3Configured,
		"r2_configured":               r2Configured,
		"openlist_configured":         openlistConfigured,
		"queues":                      overviewQueues(s, r, isAdmin),
		"containers":                  overviewContainers(r, isAdmin),
		"runtime":                     overviewRuntime(s, &mem, isAdmin),
	})
}

func (s *Server) ClearSystemLogs(w http.ResponseWriter, r *http.Request) {
	if middleware.RoleFromContext(r.Context()) != "admin" {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "admin role required to clear system logs")
		return
	}
	tag, err := s.DB.Pool.Exec(r.Context(), `DELETE FROM system_logs`)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to clear system logs")
		return
	}
	response.OK(w, map[string]int64{"deleted": tag.RowsAffected()})
}

func (s *Server) ClearFinishedTasks(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var deleted int64
	if tag, err := s.DB.Pool.Exec(r.Context(), `
		UPDATE media_files
		SET metadata = jsonb_set(
		        jsonb_set(COALESCE(metadata, '{}'::jsonb), '{openlist,cleared}', 'true'::jsonb, true),
		        '{upload,cleared}', 'true'::jsonb, true
		    )
		WHERE user_id = $1::uuid AND upload_status IN ('synced', 'upload_failed')
		  AND COALESCE(metadata->'openlist'->>'cleared', 'false') <> 'true'
		  AND COALESCE(metadata->'upload'->>'cleared', 'false') <> 'true'
	`, uid); err == nil {
		deleted += tag.RowsAffected()
	}
	if tag, err := s.DB.Pool.Exec(r.Context(), `
		DELETE FROM recording_sessions
		WHERE user_id = $1::uuid AND status IN ('completed', 'failed', 'cancelled', 'interrupted')
	`, uid); err == nil {
		deleted += tag.RowsAffected()
	}
	if deleted > 0 {
		_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
			UserID:    uid,
			TaskType:  "upload",
			EventType: "cleared",
			Status:    "deleted",
		})
	}
	response.OK(w, map[string]int64{"deleted": deleted})
}

func (s *Server) ListWorkers(w http.ResponseWriter, r *http.Request) {
	if middleware.RoleFromContext(r.Context()) != "admin" {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "admin role required to view workers")
		return
	}
	// Prune stale offline container records left behind after container restarts/rebuilds.
	_, _ = s.DB.Pool.Exec(r.Context(), `DELETE FROM workers WHERE last_heartbeat_at < NOW() - INTERVAL '5 minutes'`)
	rows, err := s.DB.Pool.Query(r.Context(), `
		SELECT id, worker_type, hostname, version,
		       CASE WHEN last_heartbeat_at < NOW() - INTERVAL '90 seconds' THEN 'offline' ELSE status END AS effective_status,
		       active_tasks, max_concurrency, COALESCE(cpu_percent, 0), COALESCE(memory_percent, 0), capabilities, last_heartbeat_at
		FROM workers ORDER BY worker_type, id
	`)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list workers")
		return
	}
	defer rows.Close()
	items := make([]models.Worker, 0)
	for rows.Next() {
		var wk models.Worker
		if err := rows.Scan(
			&wk.ID, &wk.WorkerType, &wk.Hostname, &wk.Version, &wk.Status,
			&wk.ActiveTasks, &wk.MaxConcurrency, &wk.CPUPercent, &wk.MemoryPercent, &wk.Capabilities, &wk.LastHeartbeatAt,
		); err != nil {
			s.Logger.Error("failed to scan worker row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read workers")
			return
		}
		items = append(items, wk)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating worker rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read workers")
		return
	}
	response.OK(w, items)
}

func (s *Server) WorkerHeartbeat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID             string         `json:"id"`
		WorkerType     string         `json:"worker_type"`
		Hostname       string         `json:"hostname"`
		Version        string         `json:"version"`
		Status         string         `json:"status"`
		ActiveTasks    int            `json:"active_tasks"`
		MaxConcurrency int            `json:"max_concurrency"`
		CPUPercent     float64        `json:"cpu_percent"`
		MemoryPercent  float64        `json:"memory_percent"`
		Capabilities   map[string]any `json:"capabilities"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "worker id is required")
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "worker id is required")
		return
	}
	req.ID = truncateRunes(req.ID, 128)
	req.WorkerType = truncateRunes(strings.TrimSpace(req.WorkerType), 64)
	req.Hostname = truncateRunes(strings.TrimSpace(req.Hostname), 255)
	req.Version = truncateRunes(strings.TrimSpace(req.Version), 64)
	req.Status = strings.ToLower(strings.TrimSpace(req.Status))
	switch req.Status {
	case "online", "busy", "degraded", "offline":
	default:
		req.Status = "online"
	}
	if req.ActiveTasks < 0 {
		req.ActiveTasks = 0
	}
	if req.MaxConcurrency < 0 {
		req.MaxConcurrency = 0
	}
	if math.IsNaN(req.CPUPercent) || math.IsInf(req.CPUPercent, 0) || req.CPUPercent < 0 {
		req.CPUPercent = 0
	} else if req.CPUPercent > 100 {
		req.CPUPercent = 100
	}
	if math.IsNaN(req.MemoryPercent) || math.IsInf(req.MemoryPercent, 0) || req.MemoryPercent < 0 {
		req.MemoryPercent = 0
	} else if req.MemoryPercent > 100 {
		req.MemoryPercent = 100
	}
	if req.Capabilities == nil {
		req.Capabilities = map[string]any{}
	}
	capBytes, _ := json.Marshal(req.Capabilities)
	_, err := s.DB.Pool.Exec(r.Context(), `
		INSERT INTO workers (id, worker_type, hostname, version, status, active_tasks, max_concurrency, cpu_percent, memory_percent, capabilities, last_heartbeat_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, NOW())
		ON CONFLICT (id) DO UPDATE SET
			version = EXCLUDED.version,
			status = EXCLUDED.status,
			active_tasks = EXCLUDED.active_tasks,
			max_concurrency = EXCLUDED.max_concurrency,
			cpu_percent = EXCLUDED.cpu_percent,
			memory_percent = EXCLUDED.memory_percent,
			capabilities = EXCLUDED.capabilities,
			last_heartbeat_at = NOW()
	`, req.ID, req.WorkerType, req.Hostname, req.Version, req.Status, req.ActiveTasks, req.MaxConcurrency, req.CPUPercent, req.MemoryPercent, string(capBytes))
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to record heartbeat")
		return
	}
	parserLimit := 0
	recorderLimit := 3
	mediaWorkerLimit := 2
	var prefsRaw []byte
	var recCol int
	if qErr := s.DB.Pool.QueryRow(r.Context(), `
		SELECT us.max_concurrent_recordings, us.preferences
		FROM user_settings us
		JOIN users u ON u.id = us.user_id
		ORDER BY (u.role = 'admin') DESC, us.updated_at DESC
		LIMIT 1
	`).Scan(&recCol, &prefsRaw); qErr == nil {
		if recCol >= 0 {
			recorderLimit = recCol
		}
		if len(prefsRaw) > 0 {
			var prefs map[string]any
			if json.Unmarshal(prefsRaw, &prefs) == nil {
				if v, ok := prefs["parser_concurrency"].(float64); ok && int(v) >= 0 {
					parserLimit = int(v)
				}
				if v, ok := prefs["media_worker_concurrency"].(float64); ok && int(v) >= 0 {
					mediaWorkerLimit = int(v)
				}
			}
		}
	}
	response.OK(w, map[string]any{
		"status": "ok",
		"limits": map[string]int{
			"parser":       parserLimit,
			"recorder":     recorderLimit,
			"media_worker": mediaWorkerLimit,
		},
	})
}

func (s *Server) ListSystemLogs(w http.ResponseWriter, r *http.Request) {
	if middleware.RoleFromContext(r.Context()) != "admin" {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "admin role required to view system logs")
		return
	}
	service := strings.TrimSpace(r.URL.Query().Get("service"))
	level := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level")))
	page, pageSize, offset := parsePagination(r)

	where := `WHERE 1=1`
	args := make([]any, 0)
	idx := 1
	if service != "" {
		where += ` AND service = $` + strconv.Itoa(idx)
		args = append(args, service)
		idx++
	}
	if level != "" {
		where += ` AND level = $` + strconv.Itoa(idx)
		args = append(args, level)
		idx++
	}

	var total int64
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM system_logs `+where, args...).Scan(&total)

	query := `
		SELECT id, service, level, task_id::text, platform_code, message, context, created_at
		FROM system_logs ` + where + ` ORDER BY created_at DESC LIMIT $` + strconv.Itoa(idx) + ` OFFSET $` + strconv.Itoa(idx+1)
	args = append(args, pageSize, offset)

	rows, err := s.DB.Pool.Query(r.Context(), query, args...)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to query system logs")
		return
	}
	defer rows.Close()
	items := make([]models.SystemLog, 0)
	for rows.Next() {
		var l models.SystemLog
		if err := rows.Scan(&l.ID, &l.Service, &l.Level, &l.TaskID, &l.PlatformCode, &l.Message, &l.Context, &l.CreatedAt); err != nil {
			s.Logger.Error("failed to scan system log row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read system logs")
			return
		}
		items = append(items, l)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating system log rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read system logs")
		return
	}
	response.Paginated(w, items, page, pageSize, total)
}
