package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/models"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

func (s *Server) loadRecordingDurationSettings(ctx context.Context, userID string) (int, int, int) {
	segSec := 1800
	splitSec := 0
	maxDurSec := 0
	var rawPrefs json.RawMessage
	if err := s.DB.Pool.QueryRow(ctx, `SELECT preferences FROM user_settings WHERE user_id = $1::uuid`, userID).Scan(&rawPrefs); err == nil && len(rawPrefs) > 0 {
		var prefs map[string]any
		if json.Unmarshal(rawPrefs, &prefs) == nil {
			if v, ok := prefs["recording_segment_minutes"].(float64); ok && int(v) >= 1 && int(v) <= 1440 {
				segSec = int(v) * 60
			}
			if v, ok := prefs["recording_split_minutes"].(float64); ok && int(v) >= 0 && int(v) <= 1440 {
				splitSec = int(v) * 60
			}
			if v, ok := prefs["max_recording_minutes"].(float64); ok && int(v) >= 0 && int(v) <= 1440 {
				maxDurSec = int(v) * 60
			}
		}
	}
	return segSec, splitSec, maxDurSec
}

func (s *Server) ListLiveRooms(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("live_status")))
	if status != "" && !isValidLiveRoomStatus(status) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live_status filter")
		return
	}
	query := `
		SELECT id::text, platform_code, room_id, room_url, streamer_name, room_title, cover_url, avatar_url,
		       monitor_enabled, auto_record, check_interval_seconds, record_rules, live_status::text,
		       last_checked_at, next_check_at, last_live_at, last_error, created_at, updated_at
		FROM live_rooms WHERE user_id = $1::uuid
	`
	args := []any{uid}
	if status != "" {
		query += ` AND live_status = $2::live_room_status`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC`

	rows, err := s.DB.Pool.Query(r.Context(), query, args...)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list live rooms")
		return
	}
	defer rows.Close()
	items := make([]models.LiveRoom, 0)
	for rows.Next() {
		var rm models.LiveRoom
		if err := rows.Scan(
			&rm.ID, &rm.PlatformCode, &rm.RoomID, &rm.RoomURL, &rm.StreamerName, &rm.RoomTitle, &rm.CoverURL, &rm.AvatarURL,
			&rm.MonitorEnabled, &rm.AutoRecord, &rm.CheckIntervalSeconds, &rm.RecordRules, &rm.LiveStatus,
			&rm.LastCheckedAt, &rm.NextCheckAt, &rm.LastLiveAt, &rm.LastError, &rm.CreatedAt, &rm.UpdatedAt,
		); err != nil {
			s.Logger.Error("failed to scan live room row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read live rooms")
			return
		}
		items = append(items, rm)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating live room rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read live rooms")
		return
	}
	response.OK(w, items)
}

// sanitizeRecordRules whitelists the record-rule keys the recorder
// actually reads; unknown keys are dropped, values typed/clamped.
func sanitizeRecordRules(raw map[string]any) map[string]any {
	out := map[string]any{}
	quality := "best"
	if q, ok := raw["quality"].(string); ok {
		q = strings.TrimSpace(q)
		if q != "" && utf8.RuneCountInString(q) <= 64 && !strings.ContainsAny(q, "\r\n") && !strings.HasPrefix(q, "-") {
			quality = q
		}
	}
	out["quality"] = quality

	format := "ts"
	if f, ok := raw["format"].(string); ok {
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "mp4", "mkv", "ts":
			format = strings.ToLower(strings.TrimSpace(f))
		}
	}
	out["format"] = format

	segSec := 1800
	if seg, ok := raw["segment_seconds"].(float64); ok && seg >= 60 {
		if seg > 86400 {
			segSec = 86400
		} else {
			segSec = int(seg)
		}
	}
	out["segment_seconds"] = segSec

	autoRemux := true
	if v, ok := raw["auto_remux_mp4"].(bool); ok {
		autoRemux = v
	}
	out["auto_remux_mp4"] = autoRemux
	return out
}

var schemelessDomainRe = regexp.MustCompile(`(?i)\b((?:[a-z0-9-]+\.)?(?:douyin\.com|iesdouyin\.com|bilibili\.com|kuaishou\.com|huya\.com|twitch\.tv|youtube\.com|youtu\.be|yy\.com|douyu\.com|cc\.163\.com|longzhu\.com|sooplive\.co\.kr|sooplive\.com|afreecatv\.com|pandalive\.co\.kr|inke\.cn|huajiao\.com|6\.cn|9xiu\.com)/[^\s<>\"']+)`)

var bilibiliUIDRe = regexp.MustCompile(`(?i)^(?:uid|mid)\s*[:：]?\s*(\d+)$`)

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func normalizeLiveRoomInput(platformCode, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	candidate := ""
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "http://") || strings.Contains(lower, "https://") {
		candidate = extractCleanURL(trimmed)
	} else if m := schemelessDomainRe.FindStringSubmatch(trimmed); len(m) > 1 {
		candidate = "https://" + strings.TrimRight(m[1], ".,;!?，。；！？)")
	}

	if candidate != "" {
		if u, err := url.Parse(candidate); err == nil {
			host := strings.ToLower(u.Hostname())
			pathTrim := strings.Trim(u.Path, "/")
			segs := strings.Split(pathTrim, "/")
			if (host == "douyin.com" || host == "www.douyin.com") && len(segs) == 1 && segs[0] != "" {
				return "https://live.douyin.com/" + segs[0]
			}
			if (host == "bilibili.com" || host == "www.bilibili.com") && len(segs) == 1 && segs[0] != "" {
				return "https://live.bilibili.com/" + segs[0]
			}
			if (host == "kuaishou.com" || host == "www.kuaishou.com") && len(segs) == 1 && segs[0] != "" {
				return "https://live.kuaishou.com/u/" + segs[0]
			}
		}
		return candidate
	}

	// Bare room ID / streamer ID (e.g. QQ11227777777, 123456, @channel)
	id := strings.Trim(strings.Fields(trimmed)[0], "/.,;!?，。；！？)")
	if id == "" || strings.Contains(id, "/") {
		return extractCleanURL(trimmed)
	}
	switch strings.ToLower(strings.TrimSpace(platformCode)) {
	case "douyin":
		return "https://live.douyin.com/" + id
	case "bilibili":
		// A streamer UID (mid) is not a room ID: live.bilibili.com/<uid>
		// resolves to a nonexistent room. Accept explicit "UID:123" /
		// "mid:123" input, and treat bare numbers far longer than any
		// room ID (currently <=10 digits; UIDs run to 16) as UIDs. The
		// space URL is resolved to the real room by the parser adapter.
		if m := bilibiliUIDRe.FindStringSubmatch(trimmed); len(m) > 1 {
			return "https://space.bilibili.com/" + m[1]
		}
		if isAllDigits(id) && len(id) >= 13 {
			return "https://space.bilibili.com/" + id
		}
		return "https://live.bilibili.com/" + id
	case "kuaishou":
		return "https://live.kuaishou.com/u/" + id
	case "twitch":
		return "https://www.twitch.tv/" + id
	case "yy":
		return "https://www.yy.com/" + id
	case "douyu":
		return "https://www.douyu.com/" + id
	case "huya":
		return "https://www.huya.com/" + id
	case "netease_cc":
		return "https://cc.163.com/" + id + "/"
	case "longzhu":
		return "https://www.longzhu.com/live/" + id
	case "soop":
		return "https://play.sooplive.co.kr/" + id
	case "pandatv":
		return "https://www.pandalive.co.kr/live/play/" + id
	case "inke":
		return "https://mlive.inke.cn/app/hot/live?uid=" + id
	case "huajiao":
		return "https://www.huajiao.com/l/" + id
	case "v6cn":
		return "https://v.6.cn/" + id
	case "jiuxiu":
		return "https://www.9xiu.com/" + id
	case "youtube":
		if strings.HasPrefix(id, "@") {
			return "https://www.youtube.com/" + id + "/live"
		}
		if strings.HasPrefix(id, "UC") && len(id) >= 16 {
			return "https://www.youtube.com/channel/" + id + "/live"
		}
		return "https://www.youtube.com/@" + id + "/live"
	default:
		return extractCleanURL(trimmed)
	}
}

// extractLiveRoomID derives a stable, unique room_id from a normalized live room URL.
// Simply taking the last path segment collides on suffixes like YouTube's /@channel/live,
// making it impossible to add more than one such room.
func extractLiveRoomID(platformCode string, parsedURL *url.URL) string {
	if parsedURL == nil {
		return ""
	}
	pathTrim := strings.Trim(parsedURL.Path, "/")
	var parts []string
	if pathTrim != "" {
		for _, seg := range strings.Split(pathTrim, "/") {
			if s := strings.TrimSpace(seg); s != "" {
				parts = append(parts, s)
			}
		}
	}

	switch strings.ToLower(strings.TrimSpace(platformCode)) {
	case "youtube":
		// /watch?v=<id>
		if v := strings.TrimSpace(parsedURL.Query().Get("v")); v != "" {
			return v
		}
		// Strip trailing view suffixes (/live, /streams, /featured, /videos)
		for len(parts) > 1 {
			last := strings.ToLower(parts[len(parts)-1])
			if last == "live" || last == "streams" || last == "featured" || last == "videos" {
				parts = parts[:len(parts)-1]
			} else {
				break
			}
		}
		if len(parts) >= 2 {
			first := strings.ToLower(parts[0])
			if first == "channel" || first == "c" || first == "user" || first == "live" || first == "shorts" {
				return parts[1]
			}
		}
		if len(parts) > 0 {
			return parts[0]
		}
		return ""
	case "twitch":
		if len(parts) > 0 {
			return parts[0]
		}
		return ""
	case "kuaishou":
		if len(parts) >= 3 && strings.EqualFold(parts[0], "fw") {
			return parts[2]
		}
		if len(parts) >= 2 && (strings.EqualFold(parts[0], "u") || strings.EqualFold(parts[0], "profile") || strings.EqualFold(parts[0], "user")) {
			return parts[1]
		}
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return ""
	case "bilibili":
		// space.bilibili.com/<uid>/... or live.bilibili.com/<room_id>
		if len(parts) >= 2 && strings.EqualFold(parts[0], "space") {
			return parts[1]
		}
		if len(parts) > 0 {
			return parts[0]
		}
		return ""
	case "yy", "huya", "douyu", "netease_cc", "v6cn", "jiuxiu":
		if rid := strings.TrimSpace(parsedURL.Query().Get("rid")); rid != "" {
			return rid
		}
		if len(parts) > 0 {
			return parts[0]
		}
		return ""
	case "longzhu":
		if rid := strings.TrimSpace(parsedURL.Query().Get("roomId")); rid != "" {
			return rid
		}
		if len(parts) >= 2 && strings.EqualFold(parts[0], "live") {
			return parts[1]
		}
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return ""
	case "soop":
		if len(parts) >= 2 && (strings.EqualFold(parts[0], "station") || strings.EqualFold(parts[0], "live")) {
			return parts[1]
		}
		if len(parts) > 0 {
			return parts[0]
		}
		return ""
	case "pandatv":
		if len(parts) >= 3 && strings.EqualFold(parts[0], "live") && strings.EqualFold(parts[1], "play") {
			return parts[2]
		}
		if len(parts) >= 2 && strings.EqualFold(parts[0], "channel") {
			return parts[1]
		}
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return ""
	case "inke":
		if uid := strings.TrimSpace(parsedURL.Query().Get("uid")); uid != "" {
			return uid
		}
		if id := strings.TrimSpace(parsedURL.Query().Get("id")); id != "" {
			return id
		}
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return ""
	case "huajiao":
		if len(parts) >= 2 && (strings.EqualFold(parts[0], "l") || strings.EqualFold(parts[0], "user")) {
			return parts[1]
		}
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return ""
	default:
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return ""
	}
}

func (s *Server) CreateLiveRoom(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		PlatformCode         string         `json:"platform_code"`
		RoomID               string         `json:"room_id"`
		RoomURL              string         `json:"room_url"`
		StreamerName         *string        `json:"streamer_name"`
		MonitorEnabled       *bool          `json:"monitor_enabled"`
		AutoRecord           bool           `json:"auto_record"`
		CheckIntervalSeconds int            `json:"check_interval_seconds"`
		RecordRules          map[string]any `json:"record_rules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json")
		return
	}
	req.PlatformCode = strings.ToLower(strings.TrimSpace(req.PlatformCode))
	req.RoomURL = normalizeLiveRoomInput(req.PlatformCode, req.RoomURL)
	if req.RoomURL == "" || req.PlatformCode == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "platform_code and room_url are required")
		return
	}
	parsedURL, err := security.ValidateExternalURL(r.Context(), req.RoomURL, s.Cfg.AllowPrivateNetworkURLs)
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeSSRFBlocked, err.Error())
		return
	}
	// Platform must exist, be enabled, and the room URL host must match
	// that platform's domains — otherwise a mismatched room could get
	// the platform's cookies sent to a third-party host.
	var platEnabled bool
	var platDomains []string
	if err := s.DB.Pool.QueryRow(r.Context(), `SELECT enabled, domains FROM platforms WHERE code = $1`, req.PlatformCode).Scan(&platEnabled, &platDomains); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "unknown platform_code")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify platform")
		return
	}
	if !platEnabled {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+req.PlatformCode+" is disabled by administrator")
		return
	}
	if !hostMatchesDomains(parsedURL.Hostname(), platDomains) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "room_url host does not match platform "+req.PlatformCode)
		return
	}
	req.RoomID = strings.TrimSpace(req.RoomID)
	if req.RoomID == "" {
		req.RoomID = extractLiveRoomID(req.PlatformCode, parsedURL)
		if req.RoomID == "" {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "room_id is required when room_url has no path")
			return
		}
	}
	if req.CheckIntervalSeconds < 15 {
		req.CheckIntervalSeconds = 60
	} else if req.CheckIntervalSeconds > 86400 {
		req.CheckIntervalSeconds = 86400
	}
	monitorEnabled := true
	if req.MonitorEnabled != nil {
		monitorEnabled = *req.MonitorEnabled
	}
	if utf8.RuneCountInString(req.RoomID) > 255 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "room_id must be at most 255 characters")
		return
	}
	if req.StreamerName != nil {
		trimmed := strings.TrimSpace(*req.StreamerName)
		if utf8.RuneCountInString(trimmed) > 255 {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "streamer_name must be at most 255 characters")
			return
		}
		if trimmed == "" {
			req.StreamerName = nil
		} else {
			req.StreamerName = &trimmed
		}
	}
	req.RecordRules = sanitizeRecordRules(req.RecordRules)
	rulesBytes, _ := json.Marshal(req.RecordRules)

	var rm models.LiveRoom
	err = s.DB.Pool.QueryRow(r.Context(), `
		INSERT INTO live_rooms (user_id, platform_code, room_id, room_url, streamer_name, monitor_enabled, auto_record, check_interval_seconds, record_rules, next_check_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, NOW())
		RETURNING id::text, platform_code, room_id, room_url, streamer_name, room_title, cover_url,
		          monitor_enabled, auto_record, check_interval_seconds, record_rules, live_status::text,
		          last_checked_at, next_check_at, last_live_at, last_error, created_at, updated_at
	`, uid, req.PlatformCode, req.RoomID, req.RoomURL, req.StreamerName, monitorEnabled, req.AutoRecord, req.CheckIntervalSeconds, string(rulesBytes)).Scan(
		&rm.ID, &rm.PlatformCode, &rm.RoomID, &rm.RoomURL, &rm.StreamerName, &rm.RoomTitle, &rm.CoverURL,
		&rm.MonitorEnabled, &rm.AutoRecord, &rm.CheckIntervalSeconds, &rm.RecordRules, &rm.LiveStatus,
		&rm.LastCheckedAt, &rm.NextCheckAt, &rm.LastLiveAt, &rm.LastError, &rm.CreatedAt, &rm.UpdatedAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// The room already exists for this user+platform (the unique key
			// is user_id+platform_code+room_id, and room_id is derived from
			// the URL path, so subdomain variants of the same room map to
			// one row). Treat a re-add as "reactivate": restore monitoring
			// with the requested settings instead of a dead-end 409 — the
			// room may be sitting in the list with monitoring paused (e.g.
			// the user stopped a recording, which pauses the monitor).
			var existing models.LiveRoom
			upsertErr := s.DB.Pool.QueryRow(r.Context(), `
				UPDATE live_rooms
				SET monitor_enabled = $4,
				    auto_record = $5,
				    check_interval_seconds = $6,
				    streamer_name = COALESCE($7, streamer_name),
				    next_check_at = NOW(),
				    updated_at = NOW()
				WHERE user_id = $1::uuid AND platform_code = $2 AND room_id = $3
				RETURNING id::text, platform_code, room_id, room_url, streamer_name, room_title, cover_url,
				          monitor_enabled, auto_record, check_interval_seconds, record_rules, live_status::text,
				          last_checked_at, next_check_at, last_live_at, last_error, created_at, updated_at
			`, uid, req.PlatformCode, req.RoomID, monitorEnabled, req.AutoRecord, req.CheckIntervalSeconds, req.StreamerName).Scan(
				&existing.ID, &existing.PlatformCode, &existing.RoomID, &existing.RoomURL, &existing.StreamerName, &existing.RoomTitle, &existing.CoverURL,
				&existing.MonitorEnabled, &existing.AutoRecord, &existing.CheckIntervalSeconds, &existing.RecordRules, &existing.LiveStatus,
				&existing.LastCheckedAt, &existing.NextCheckAt, &existing.LastLiveAt, &existing.LastError, &existing.CreatedAt, &existing.UpdatedAt,
			)
			if upsertErr != nil {
				s.Logger.Error("failed to reactivate existing live room", "error", upsertErr)
				response.Error(w, http.StatusConflict, response.CodeConflict, "live room already exists")
				return
			}
			if existing.MonitorEnabled {
				// Explicit user action (re-adding a room): bypass the dedupe
				// window so the check actually runs even if the scheduler
				// enqueued this room moments ago.
				_ = s.Queue.EnqueueForce(r.Context(), queue.QueueLiveMonitor, map[string]any{
					"live_room_id":  existing.ID,
					"user_id":       uid,
					"platform_code": existing.PlatformCode,
					"room_url":      existing.RoomURL,
					"auto_record":   existing.AutoRecord,
				})
			}
			_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
				UserID:    uid,
				TaskType:  "live_monitor",
				TaskID:    existing.ID,
				EventType: "room_updated",
				Status:    existing.LiveStatus,
			})
			response.OK(w, existing)
			return
		}
		s.Logger.Error("failed to create live room", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to create live room")
		return
	}
	if monitorEnabled {
		// Explicit user action (creating a room): bypass the dedupe window so
		// the first check runs immediately.
		_ = s.Queue.EnqueueForce(r.Context(), queue.QueueLiveMonitor, map[string]any{
			"live_room_id":  rm.ID,
			"user_id":       uid,
			"platform_code": rm.PlatformCode,
			"room_url":      rm.RoomURL,
			"auto_record":   rm.AutoRecord,
		})
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "live_monitor",
		TaskID:    rm.ID,
		EventType: "room_created",
		Status:    rm.LiveStatus,
	})
	response.Created(w, rm)
}

func clampCheckIntervalSeconds(v int) int {
	if v < 15 {
		return 15
	}
	if v > 86400 {
		return 86400
	}
	return v
}

func (s *Server) UpdateLiveRoom(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live room id")
		return
	}
	var req struct {
		StreamerName         *string        `json:"streamer_name"`
		MonitorEnabled       *bool          `json:"monitor_enabled"`
		AutoRecord           *bool          `json:"auto_record"`
		CheckIntervalSeconds *int           `json:"check_interval_seconds"`
		RecordRules          map[string]any `json:"record_rules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json")
		return
	}
	if req.CheckIntervalSeconds != nil {
		v := clampCheckIntervalSeconds(*req.CheckIntervalSeconds)
		req.CheckIntervalSeconds = &v
	}
	if req.StreamerName != nil {
		trimmed := strings.TrimSpace(*req.StreamerName)
		if utf8.RuneCountInString(trimmed) > 255 {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "streamer_name must be at most 255 characters")
			return
		}
		req.StreamerName = &trimmed
	}
	var rulesStr *string
	if req.RecordRules != nil {
		sanitized := sanitizeRecordRules(req.RecordRules)
		b, _ := json.Marshal(sanitized)
		str := string(b)
		rulesStr = &str
	}
	var platformCode, roomURL string
	var monitorEnabled, autoRecord bool
	var checkIntervalSeconds int
	err := s.DB.Pool.QueryRow(r.Context(), `
		UPDATE live_rooms
		SET streamer_name = COALESCE($3, streamer_name),
		    monitor_enabled = COALESCE($4, monitor_enabled),
		    auto_record = COALESCE($5, auto_record),
		    check_interval_seconds = COALESCE($6, check_interval_seconds),
		    record_rules = COALESCE($7::jsonb, record_rules),
		    next_check_at = CASE
		        WHEN COALESCE($4, FALSE) = TRUE THEN NOW()
		        WHEN $6 IS NOT NULL AND COALESCE($4, monitor_enabled) = TRUE THEN
		            GREATEST(NOW(), COALESCE(last_checked_at, NOW()) + make_interval(secs => GREATEST($6, 15)))
		        ELSE next_check_at
		    END
		WHERE id = $1::uuid AND user_id = $2::uuid
		RETURNING platform_code, room_url, monitor_enabled, auto_record, check_interval_seconds
	`, id, uid, req.StreamerName, req.MonitorEnabled, req.AutoRecord, req.CheckIntervalSeconds, rulesStr).Scan(
		&platformCode, &roomURL, &monitorEnabled, &autoRecord, &checkIntervalSeconds,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update live room")
		return
	}
	// When monitoring is turned ON, immediately enqueue a live check so auto-recording starts right away if live.
	if req.MonitorEnabled != nil && *req.MonitorEnabled && monitorEnabled {
		_, urlDisabled := s.isPlatformDisabledForURL(r.Context(), roomURL)
		if !s.isPlatformDisabledByCode(r.Context(), platformCode) && !urlDisabled {
			// Explicit user action (enabling monitoring): bypass the dedupe
			// window so the check runs right away.
			_ = s.Queue.EnqueueForce(r.Context(), queue.QueueLiveMonitor, map[string]any{
				"live_room_id":  id,
				"user_id":       uid,
				"platform_code": platformCode,
				"room_url":      roomURL,
				"auto_record":   autoRecord,
			})
		}
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "live_monitor",
		TaskID:    id,
		EventType: "room_updated",
	})
	response.OK(w, map[string]any{"updated": id, "check_interval_seconds": checkIntervalSeconds})
}

func (s *Server) DeleteLiveRoom(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live room id")
		return
	}

	tx, err := s.DB.Pool.Begin(r.Context())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to start transaction")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()

	var lockedID string
	if err := tx.QueryRow(r.Context(), `
		SELECT id::text FROM live_rooms WHERE id = $1::uuid AND user_id = $2::uuid FOR UPDATE
	`, id, uid).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to lock live room")
		return
	}

	var activeCount int
	if err := tx.QueryRow(r.Context(), `
		SELECT COUNT(*) FROM recording_sessions
		WHERE live_room_id = $1::uuid AND user_id = $2::uuid
		  AND (status IN ('pending', 'queued', 'running', 'retrying') OR ffmpeg_pid IS NOT NULL)
	`, id, uid).Scan(&activeCount); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to check active recordings")
		return
	}
	if activeCount > 0 {
		response.Error(w, http.StatusConflict, response.CodeConflict, "stop active recording before deleting live room")
		return
	}

	var tempDirs []string
	tempRows, err := tx.Query(r.Context(), `
		SELECT id::text, COALESCE(temp_dir, '') FROM recording_sessions WHERE live_room_id = $1::uuid AND user_id = $2::uuid
	`, id, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load recording sessions for live room")
		return
	}
	for tempRows.Next() {
		var sid, td string
		if err := tempRows.Scan(&sid, &td); err != nil {
			tempRows.Close()
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read recording sessions for live room")
			return
		}
		if td != "" {
			tempDirs = append(tempDirs, td)
		}
		tempDirs = append(tempDirs, "tmp/rec_"+sid)
	}
	if err := tempRows.Err(); err != nil {
		tempRows.Close()
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read recording sessions for live room")
		return
	}
	tempRows.Close()

	var segPaths []string
	rows, err := tx.Query(r.Context(), `
		SELECT ms.storage_path FROM media_segments ms
		JOIN recording_sessions rs ON rs.id = ms.recording_session_id
		WHERE rs.live_room_id = $1::uuid AND rs.user_id = $2::uuid
	`, id, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load recording segments for live room")
		return
	}
	for rows.Next() {
		var sp string
		if err := rows.Scan(&sp); err != nil {
			rows.Close()
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read recording segments for live room")
			return
		}
		if sp != "" {
			segPaths = append(segPaths, sp)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read recording segments for live room")
		return
	}
	rows.Close()

	cmd, err := tx.Exec(r.Context(), `DELETE FROM live_rooms WHERE id = $1::uuid AND user_id = $2::uuid`, id, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to delete live room")
		return
	}
	if cmd.RowsAffected() == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to commit live room deletion")
		return
	}

	for _, sp := range segPaths {
		if err := s.Storage.Delete(r.Context(), sp); err != nil {
			s.Logger.Warn("failed to delete segment file after live room deletion", "live_room_id", id, "path", sp, "error", err)
		}
	}
	for _, td := range tempDirs {
		if err := s.Storage.DeleteDir(r.Context(), td); err != nil {
			s.Logger.Warn("failed to delete temp dir after live room deletion", "live_room_id", id, "path", td, "error", err)
		}
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "live_monitor",
		TaskID:    id,
		EventType: "room_deleted",
		Status:    "deleted",
	})
	response.OK(w, map[string]string{"deleted": id})
}

func (s *Server) TriggerLiveCheck(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live room id")
		return
	}
	var platformCode, roomURL string
	var autoRecord bool
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT platform_code, room_url, auto_record FROM live_rooms WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&platformCode, &roomURL, &autoRecord)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load live room")
		return
	}
	if s.isPlatformDisabledByCode(r.Context(), platformCode) {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+platformCode+" is disabled by administrator")
		return
	}
	if pCode, disabled := s.isPlatformDisabledForURL(r.Context(), roomURL); disabled {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+pCode+" is disabled by administrator")
		return
	}
	// Manual "check now" is an explicit user action: bypass the dedupe
	// window. The periodic scheduler re-enqueues every monitored room on
	// its interval, so its dedupe marker is almost always present — with
	// the normal Enqueue this request was silently dropped while still
	// returning success, making the button look dead.
	if err := s.Queue.EnqueueForce(r.Context(), queue.QueueLiveMonitor, map[string]any{
		"live_room_id":  id,
		"user_id":       uid,
		"platform_code": platformCode,
		"room_url":      roomURL,
		"auto_record":   autoRecord,
		"force":         true,
	}); err != nil {
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "live monitor queue unavailable")
		return
	}
	response.OK(w, map[string]string{"queued_check": id})
}

func (s *Server) ServeLiveRoomAvatar(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live room id")
		return
	}
	var avatarURL, platformCode string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT COALESCE(avatar_url, ''), platform_code
		FROM live_rooms
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&avatarURL, &platformCode)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load live room avatar")
		return
	}
	s.serveProxiedAvatar(w, r, avatarURL, platformCode)
}

// InternalCheckLiveRoomRecordingActive reports whether a live room currently
// has an active recording session so the parser worker can skip queued live
// checks that became redundant once recording started.
func (s *Server) InternalCheckLiveRoomRecordingActive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live room id")
		return
	}
	var active bool
	if err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT EXISTS (
			SELECT 1 FROM recording_sessions
			WHERE live_room_id = $1::uuid
			  AND status IN ('pending', 'queued', 'running', 'retrying')
			  AND ended_at IS NULL
		)
	`, id).Scan(&active); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to check active recording status")
		return
	}
	response.OK(w, map[string]bool{"active": active})
}

// InternalUpdateLiveRoomStatus persists live room check results from the parser worker
// and triggers automatic recording when the room is live and auto_record is enabled.
func (s *Server) InternalUpdateLiveRoomStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid live room id")
		return
	}
	var req struct {
		LiveStatus   string  `json:"live_status"` // live, offline, check_failed, unknown
		Title        *string `json:"title"`
		StreamerName *string `json:"streamer_name"`
		AvatarURL    *string `json:"avatar_url"`
		ViewerCount  *int    `json:"viewer_count"`
		WorkerID     *string `json:"worker_id"`
		ErrorMessage *string `json:"error_message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json")
		return
	}
	switch req.LiveStatus {
	case "live", "offline", "check_failed", "unknown":
	default:
		req.LiveStatus = "unknown"
	}

	req.StreamerName = truncatePtrRunes(req.StreamerName, 255)
	req.AvatarURL = truncatePtrRunes(req.AvatarURL, 1024)
	req.WorkerID = truncatePtrRunes(req.WorkerID, 128)
	if req.ViewerCount != nil && *req.ViewerCount < 0 {
		req.ViewerCount = nil
	}

	var userID, platformCode, roomURL, prevLiveStatus string
	var streamerNameDB, roomTitleDB *string
	var autoRecord, monitorEnabled bool
	var recordRulesRaw json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		WITH prev AS (SELECT live_status::text AS st FROM live_rooms WHERE id = $1::uuid)
		UPDATE live_rooms
		SET live_status = $2::live_room_status,
		    room_title = COALESCE(NULLIF($3, ''), room_title),
		    streamer_name = COALESCE(NULLIF($4, ''), streamer_name),
		    avatar_url = COALESCE(NULLIF($6, ''), avatar_url),
		    last_checked_at = NOW(),
		    next_check_at = NOW() + make_interval(secs => GREATEST(check_interval_seconds, 15)),
		    last_live_at = CASE WHEN $2 = 'live' THEN NOW() ELSE last_live_at END,
		    last_error = $5
		WHERE id = $1::uuid
		RETURNING user_id::text, platform_code, room_url, auto_record, monitor_enabled, record_rules,
		          COALESCE((SELECT st FROM prev), 'unknown'), streamer_name, room_title
	`, id, req.LiveStatus, req.Title, req.StreamerName, req.ErrorMessage, req.AvatarURL).Scan(
		&userID, &platformCode, &roomURL, &autoRecord, &monitorEnabled, &recordRulesRaw,
		&prevLiveStatus, &streamerNameDB, &roomTitleDB,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update live room status")
		return
	}

	monitorTaskStatus := "completed"
	if req.LiveStatus == "check_failed" {
		monitorTaskStatus = "failed"
	}
	_, _ = s.DB.Pool.Exec(r.Context(), `
		INSERT INTO live_monitor_tasks (live_room_id, status, detected_live_status, stream_title, viewer_count, worker_id, error_message, checked_at)
		VALUES ($1::uuid, $2::task_status, $3::live_room_status, $4, $5, $6, $7, NOW())
	`, id, monitorTaskStatus, req.LiveStatus, req.Title, req.ViewerCount, req.WorkerID, req.ErrorMessage)

	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    userID,
		TaskType:  "live_monitor",
		TaskID:    id,
		EventType: "live_status",
		Status:    req.LiveStatus,
		Payload: map[string]any{
			"platform_code": platformCode,
			"title":         req.Title,
			"streamer_name": req.StreamerName,
			"viewer_count":  req.ViewerCount,
			"error":         req.ErrorMessage,
		},
	})

	autoSessionID := ""
	_, urlDisabled := s.isPlatformDisabledForURL(r.Context(), roomURL)
	diskOK := true
	if req.LiveStatus == "live" && monitorEnabled && autoRecord {
		if diskErr := s.checkDiskWatermark(); diskErr != nil {
			diskOK = false
			s.Logger.Warn("auto-recording skipped: disk watermark", "live_room_id", id, "error", diskErr)
			s.recordSystemLog(r.Context(), "api", "warn", &id, &platformCode, "auto-recording skipped: disk space low", map[string]any{
				"live_room_id": id,
				"error":        diskErr.Error(),
			})
		}
	}
	if diskOK && req.LiveStatus == "live" && monitorEnabled && autoRecord && !s.isPlatformDisabledByCode(r.Context(), platformCode) && !urlDisabled {
		quotaOK, usedBytes, quotaBytes, qErr := s.checkStorageQuota(r.Context(), userID)
		if qErr != nil {
			s.Logger.Warn("failed to verify storage quota before auto-record", "live_room_id", id, "user_id", userID, "error", qErr)
		} else if !quotaOK {
			s.recordSystemLog(r.Context(), "api", "warn", &id, &platformCode, "auto-recording skipped: storage quota exceeded", map[string]any{
				"live_room_id": id,
				"used_bytes":   usedBytes,
				"quota_bytes":  quotaBytes,
			})
		}
		if qErr == nil && quotaOK {
			defaultSegSec, splitSec, maxDurSec := s.loadRecordingDurationSettings(r.Context(), userID)
			tx, txErr := s.DB.Pool.Begin(r.Context())
			if txErr == nil {
				defer func() { _ = tx.Rollback(r.Context()) }()
				var lockedRoom string
				var lockedMonitor, lockedAuto bool
				_ = lockUserQuotaTx(r.Context(), tx, userID, "recording")
				if tx.QueryRow(r.Context(), `SELECT id::text, monitor_enabled, auto_record FROM live_rooms WHERE id = $1::uuid FOR UPDATE`, id).Scan(&lockedRoom, &lockedMonitor, &lockedAuto) == nil && lockedMonitor && lockedAuto {
					var activeCount, userActiveCount, maxConcurrentRec int
					maxConcurrentRec = 3
					canAutoRecord := true
					if err := tx.QueryRow(r.Context(), `
					SELECT COUNT(*) FROM recording_sessions
					WHERE live_room_id = $1::uuid AND status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL
				`, id).Scan(&activeCount); err != nil {
						s.Logger.Warn("failed to count active room recordings", "room_id", id, "error", err)
						canAutoRecord = false
					}
					if canAutoRecord {
						if err := tx.QueryRow(r.Context(), `
					SELECT COUNT(*) FROM recording_sessions
					WHERE user_id = $1::uuid AND status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL
				`, userID).Scan(&userActiveCount); err != nil {
							s.Logger.Warn("failed to count user active recordings", "user_id", userID, "error", err)
							canAutoRecord = false
						}
					}
					if canAutoRecord {
						if err := tx.QueryRow(r.Context(), `
					SELECT max_concurrent_recordings FROM user_settings WHERE user_id = $1::uuid
				`, userID).Scan(&maxConcurrentRec); err != nil && !errors.Is(err, pgx.ErrNoRows) {
							s.Logger.Warn("failed to load max_concurrent_recordings", "user_id", userID, "error", err)
							canAutoRecord = false
						}
					}
					if maxConcurrentRec < 0 {
						maxConcurrentRec = 0
					}

					if canAutoRecord && activeCount == 0 && (maxConcurrentRec == 0 || userActiveCount < maxConcurrentRec) {
						quality := "best"
						outFmt := "mp4"
						segSec := defaultSegSec
						var rules map[string]any
						if len(recordRulesRaw) > 0 && json.Unmarshal(recordRulesRaw, &rules) == nil {
							if q, ok := rules["quality"].(string); ok {
								q = strings.TrimSpace(q)
								if q != "" && utf8.RuneCountInString(q) <= 128 && !strings.ContainsAny(q, "\r\n") {
									quality = q
								}
							}
							if f, ok := rules["format"].(string); ok {
								f = strings.ToLower(strings.TrimSpace(f))
								if autoRemux, ok2 := rules["auto_remux_mp4"].(bool); ok2 && autoRemux {
									outFmt = "mp4"
								} else if f == "mp4" || f == "mkv" || f == "ts" {
									outFmt = f
								}
							}
							if sVal, ok := rules["segment_seconds"].(float64); ok && int(sVal) >= 60 && int(sVal) != 1800 {
								segSec = int(sVal)
								if segSec > 86400 {
									segSec = 86400
								}
							}
						}

						var sessionID string
						if err := tx.QueryRow(r.Context(), `
						INSERT INTO recording_sessions (user_id, live_room_id, trigger_mode, status, stream_title, stream_quality, output_format, segment_seconds)
						VALUES ($1::uuid, $2::uuid, 'auto', 'queued', $3, $4, $5, $6)
						RETURNING id::text
					`, userID, id, req.Title, quality, outFmt, segSec).Scan(&sessionID); err == nil {
							if err := tx.Commit(r.Context()); err == nil {
								if err := s.Queue.Enqueue(r.Context(), queue.QueueRecording, map[string]any{
									"session_id":           sessionID,
									"live_room_id":         id,
									"user_id":              userID,
									"platform_code":        platformCode,
									"room_url":             roomURL,
									"stream_quality":       quality,
									"output_format":        outFmt,
									"segment_seconds":      segSec,
									"split_seconds":        splitSec,
									"max_duration_seconds": maxDurSec,
								}); err != nil {
									_, _ = s.DB.Pool.Exec(r.Context(), `
									UPDATE recording_sessions SET status = 'failed', error_message = 'failed to enqueue recording job', ended_at = NOW() WHERE id = $1::uuid
								`, sessionID)
								} else {
									autoSessionID = sessionID
									_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
										UserID:    userID,
										TaskType:  "recording",
										TaskID:    sessionID,
										EventType: "status_change",
										Status:    "queued",
										Message:   "Auto-recording triggered",
									})
									s.recordSystemLog(r.Context(), "api", "info", &sessionID, &platformCode, "auto-recording triggered by live monitor", map[string]any{
										"live_room_id": id,
									})
								}
							}
						}
					}
				}
			}
		}
	}

	if s.Notifier != nil {
		if req.LiveStatus == "live" && prevLiveStatus != "live" {
			sName := ""
			if streamerNameDB != nil {
				sName = strings.TrimSpace(*streamerNameDB)
			}
			if sName == "" && req.StreamerName != nil {
				sName = strings.TrimSpace(*req.StreamerName)
			}
			sTitle := ""
			if roomTitleDB != nil {
				sTitle = strings.TrimSpace(*roomTitleDB)
			}
			if sTitle == "" && req.Title != nil {
				sTitle = strings.TrimSpace(*req.Title)
			}
			s.Notifier.NotifyLiveOnline(userID, notify.LiveOnlineEvent{
				StreamerName: sName,
				PlatformCode: platformCode,
				StreamTitle:  sTitle,
				AutoRecord:   autoSessionID != "",
			})
		} else if req.LiveStatus == "check_failed" && req.ErrorMessage != nil && notify.IsCookieErrorText(*req.ErrorMessage) {
			s.Notifier.NotifyCookieExpired(userID, notify.CookieExpiredEvent{
				PlatformCode: platformCode,
				Reason:       *req.ErrorMessage,
				Source:       "直播间状态巡检",
			})
		}
	}

	response.OK(w, map[string]any{
		"live_room_id":           id,
		"live_status":            req.LiveStatus,
		"auto_recording_session": autoSessionID,
	})
}

// normalizeRecordingCompletion enforces that a recording is only
// reported completed when a non-empty, verified media file was actually
// registered. Anything else becomes an explicit failure, never a silent
// zero-byte success.
func normalizeRecordingCompletion(status string, mediaID *string, size *int64, verified *bool, errMsg *string) (string, *bool, *string) {
	if status != "completed" {
		return status, verified, errMsg
	}
	hasMedia := mediaID != nil && strings.TrimSpace(*mediaID) != ""
	hasSize := size != nil && *size > 0
	isVerified := verified != nil && *verified
	if hasMedia && hasSize && isVerified {
		return status, verified, errMsg
	}
	f := false
	if errMsg == nil || strings.TrimSpace(*errMsg) == "" {
		msg := "recording postprocess produced no verified media file"
		errMsg = &msg
	}
	return "failed", &f, errMsg
}

// InternalUpdateRecording updates recording session metadata after media-worker postprocessing.
func (s *Server) InternalUpdateRecording(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid recording session id")
		return
	}
	var req struct {
		Status            string  `json:"status"`
		FinalMediaFileID  *string `json:"final_media_file_id"`
		IntegrityVerified *bool   `json:"integrity_verified"`
		FileSizeBytes     *int64  `json:"file_size_bytes"`
		DurationSeconds   *int    `json:"duration_seconds"`
		ErrorMessage      *string `json:"error_message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json")
		return
	}
	if req.Status != "" && !isValidTaskStatus(req.Status) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid task status")
		return
	}
	if req.FinalMediaFileID != nil {
		trimmed := strings.TrimSpace(*req.FinalMediaFileID)
		if trimmed == "" {
			req.FinalMediaFileID = nil
		} else if !isValidUUID(trimmed) {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid final_media_file_id")
			return
		} else {
			req.FinalMediaFileID = &trimmed
		}
	}
	if req.FileSizeBytes != nil && *req.FileSizeBytes < 0 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "file_size_bytes must be non-negative")
		return
	}
	if req.DurationSeconds != nil && *req.DurationSeconds < 0 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "duration_seconds must be non-negative")
		return
	}
	req.Status, req.IntegrityVerified, req.ErrorMessage = normalizeRecordingCompletion(
		req.Status, req.FinalMediaFileID, req.FileSizeBytes, req.IntegrityVerified, req.ErrorMessage)
	// Terminal states are sticky and the webhook fires only on the
	// transition into one (repeated worker writes neither resurrect
	// the session nor re-send the webhook).
	var userID, prevStatus, currentStatus string
	err := s.DB.Pool.QueryRow(r.Context(), `
		WITH prev AS (SELECT status::text AS st FROM recording_sessions WHERE id = $1::uuid)
		UPDATE recording_sessions
		SET status = COALESCE(NULLIF($2, '')::task_status, status),
		    final_media_file_id = COALESCE($3::uuid, final_media_file_id),
		    integrity_verified = COALESCE($4, integrity_verified),
		    file_size_bytes = COALESCE($5, file_size_bytes),
		    duration_seconds = COALESCE($6, duration_seconds),
		    error_message = COALESCE($7, error_message),
		    ended_at = CASE WHEN NULLIF($2, '') IN ('completed', 'failed', 'cancelled', 'interrupted') THEN COALESCE(ended_at, NOW()) ELSE ended_at END
		WHERE id = $1::uuid AND status NOT IN ('completed', 'failed', 'cancelled')
		  AND NOT (status = 'interrupted' AND NOT ($2 IN ('completed', 'failed') AND $3::uuid IS NOT NULL))
		RETURNING user_id::text, (SELECT st FROM prev), status::text
	`, id, req.Status, req.FinalMediaFileID, req.IntegrityVerified, req.FileSizeBytes, req.DurationSeconds, req.ErrorMessage).Scan(&userID, &prevStatus, &currentStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "recording session not found or already in terminal state")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update recording session")
		return
	}
	if currentStatus == "completed" || currentStatus == "failed" || currentStatus == "cancelled" || currentStatus == "interrupted" {
		s.Queue.ClearTaskControl(r.Context(), id)
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    userID,
		TaskType:  "recording",
		TaskID:    id,
		EventType: "status_change",
		Status:    currentStatus,
	})
	if (currentStatus == "completed" || currentStatus == "failed" || currentStatus == "interrupted") && prevStatus != currentStatus {
		s.dispatchUserWebhook(userID, "task."+currentStatus, "recording", id, currentStatus)
		if s.Notifier != nil {
			go func(uid, recID, st string, errPtr *string, durPtr *int, sizePtr *int64) {
				nCtx, nCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer nCancel()
				var streamerName, streamTitle, platCode, fileName, coverRel *string
				var dbDur *int
				var dbSize *int64
				var dbErr *string
				_ = s.DB.Pool.QueryRow(nCtx, `
					SELECT lr.streamer_name, rs.stream_title, lr.platform_code,
					       mf.file_name, mf.cover_path, rs.duration_seconds, rs.file_size_bytes, rs.error_message
					FROM recording_sessions rs
					LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
					LEFT JOIN media_files mf ON mf.id = rs.final_media_file_id
					WHERE rs.id = $1::uuid
				`, recID).Scan(&streamerName, &streamTitle, &platCode, &fileName, &coverRel, &dbDur, &dbSize, &dbErr)

				name := ""
				if streamerName != nil && strings.TrimSpace(*streamerName) != "" {
					name = strings.TrimSpace(*streamerName)
				} else if streamTitle != nil {
					name = strings.TrimSpace(*streamTitle)
				}
				platform := ""
				if platCode != nil {
					platform = *platCode
				}
				fName := ""
				if fileName != nil {
					fName = *fileName
				}
				coverAbs := ""
				if coverRel != nil && strings.TrimSpace(*coverRel) != "" && s.Storage != nil {
					if abs, rErr := s.Storage.ResolvePath(strings.TrimSpace(*coverRel)); rErr == nil {
						coverAbs = abs
					}
				}
				var dur int64
				if durPtr != nil && *durPtr > 0 {
					dur = int64(*durPtr)
				} else if dbDur != nil && *dbDur > 0 {
					dur = int64(*dbDur)
				}
				var size int64
				if sizePtr != nil && *sizePtr > 0 {
					size = *sizePtr
				} else if dbSize != nil && *dbSize > 0 {
					size = *dbSize
				}

				if st == "completed" {
					state, _ := s.loadUserStorageState(nCtx, uid)
					autoUploading := (state.Backend == "openlist" && state.OpenList.configured()) ||
						(state.Backend == "r2" && state.R2.configured()) ||
						(state.Backend == "s3" && state.S3.configured())
					s.Notifier.NotifyRecordingCompleted(uid, notify.RecordingCompletedEvent{
						StreamerName:    name,
						PlatformCode:    platform,
						DurationSeconds: dur,
						FileSizeBytes:   size,
						FileName:        fName,
						AutoUploading:   autoUploading,
						CoverPath:       coverAbs,
					})
				} else {
					reason := ""
					if errPtr != nil && strings.TrimSpace(*errPtr) != "" {
						reason = strings.TrimSpace(*errPtr)
					} else if dbErr != nil {
						reason = strings.TrimSpace(*dbErr)
					}
					stage := "直播录制"
					lowerReason := strings.ToLower(reason)
					if strings.Contains(lowerReason, "postprocess") ||
						strings.Contains(lowerReason, "merge") ||
						strings.Contains(lowerReason, "integrity") ||
						strings.Contains(lowerReason, "ts segments") ||
						strings.Contains(lowerReason, "temp_dir") ||
						strings.Contains(lowerReason, "ffmpeg") && strings.Contains(lowerReason, "finalize") {
						stage = "转码/合并"
					} else if st == "interrupted" {
						stage = "录制中断"
					}
					s.Notifier.NotifyTaskFailed(uid, notify.TaskFailedEvent{
						StreamerName: name,
						PlatformCode: platform,
						Stage:        stage,
						Reason:       reason,
						FileName:     fName,
						DedupeKey:    "rec:" + recID,
					})
				}
			}(userID, id, currentStatus, req.ErrorMessage, req.DurationSeconds, req.FileSizeBytes)
		}
	}
	response.OK(w, map[string]string{"updated": id})
}

func (s *Server) ListRecordings(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	rawStatus := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	var statuses []string
	if rawStatus != "" {
		seen := make(map[string]struct{}, 8)
		for _, part := range strings.Split(rawStatus, ",") {
			st := strings.TrimSpace(part)
			if st == "" {
				continue
			}
			if !isValidTaskStatus(st) {
				response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid status filter")
				return
			}
			if _, ok := seen[st]; !ok {
				seen[st] = struct{}{}
				statuses = append(statuses, st)
			}
		}
	}
	page, pageSize, offset := parsePagination(r)

	where := `WHERE rs.user_id = $1::uuid`
	args := []any{uid}
	idx := 2
	if len(statuses) == 1 {
		where += ` AND rs.status = $` + strconv.Itoa(idx) + `::task_status`
		args = append(args, statuses[0])
		idx++
	} else if len(statuses) > 1 {
		placeholders := make([]string, len(statuses))
		for i, st := range statuses {
			placeholders[i] = `$` + strconv.Itoa(idx) + `::task_status`
			args = append(args, st)
			idx++
		}
		where += ` AND rs.status IN (` + strings.Join(placeholders, ", ") + `)`
	}

	var total int64
	_ = s.DB.Pool.QueryRow(r.Context(), `SELECT COUNT(*) FROM recording_sessions rs `+where, args...).Scan(&total)

	query := `
		SELECT rs.id::text, rs.live_room_id::text, lr.platform_code, lr.room_id, lr.room_url, lr.streamer_name, lr.avatar_url,
		       rs.trigger_mode, rs.status::text, rs.stream_title,
		       COALESCE(rs.stream_quality, 'best'), COALESCE(rs.output_format, 'mp4'),
		       rs.segment_seconds, rs.duration_seconds, rs.file_size_bytes, rs.reconnect_count,
		       rs.retry_count, rs.worker_id, rs.final_media_file_id::text, rs.integrity_verified, rs.error_message,
		       rs.started_at, rs.ended_at, rs.created_at
		FROM recording_sessions rs
		JOIN live_rooms lr ON lr.id = rs.live_room_id
		` + where + `
		ORDER BY rs.created_at DESC
		LIMIT $` + strconv.Itoa(idx) + ` OFFSET $` + strconv.Itoa(idx+1)
	args = append(args, pageSize, offset)

	rows, err := s.DB.Pool.Query(r.Context(), query, args...)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to list recordings")
		return
	}
	defer rows.Close()

	items := make([]models.RecordingSession, 0)
	for rows.Next() {
		var rec models.RecordingSession
		if err := rows.Scan(
			&rec.ID, &rec.LiveRoomID, &rec.PlatformCode, &rec.RoomID, &rec.RoomURL, &rec.StreamerName, &rec.AvatarURL,
			&rec.TriggerMode, &rec.Status, &rec.StreamTitle, &rec.StreamQuality, &rec.OutputFormat,
			&rec.SegmentSeconds, &rec.DurationSeconds, &rec.FileSizeBytes, &rec.ReconnectCount,
			&rec.RetryCount, &rec.WorkerID, &rec.FinalMediaFileID, &rec.IntegrityVerified, &rec.ErrorMessage,
			&rec.StartedAt, &rec.EndedAt, &rec.CreatedAt,
		); err != nil {
			s.Logger.Error("failed to scan recording session row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read recordings")
			return
		}
		rec.Stage = s.computeRecordingStage(r.Context(), rec.ID, rec.Status, rec.EndedAt)
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating recording session rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read recordings")
		return
	}
	response.Paginated(w, items, page, pageSize, total)
}

func (s *Server) StartRecording(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		LiveRoomID     string `json:"live_room_id"`
		StreamQuality  string `json:"stream_quality"`
		OutputFormat   string `json:"output_format"`
		SegmentSeconds int    `json:"segment_seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !isValidUUID(req.LiveRoomID) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "valid UUID live_room_id is required")
		return
	}
	req.StreamQuality = strings.TrimSpace(req.StreamQuality)
	if req.StreamQuality == "" {
		req.StreamQuality = "best"
	} else if utf8.RuneCountInString(req.StreamQuality) > 64 || strings.ContainsAny(req.StreamQuality, "\r\n") {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid stream_quality")
		return
	}
	req.OutputFormat = strings.ToLower(strings.TrimSpace(req.OutputFormat))
	switch req.OutputFormat {
	case "", "mp4":
		req.OutputFormat = "mp4"
	case "mkv", "ts":
	default:
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "output_format must be mp4, mkv, or ts")
		return
	}
	if err := s.checkDiskWatermark(); err != nil {
		response.Error(w, http.StatusInsufficientStorage, response.CodeDiskFull, err.Error())
		return
	}
	defaultSegSec, splitSec, maxDurSec := s.loadRecordingDurationSettings(r.Context(), uid)
	if req.SegmentSeconds < 60 {
		req.SegmentSeconds = defaultSegSec
	} else if req.SegmentSeconds > 86400 {
		req.SegmentSeconds = 86400
	}

	if ok, usedBytes, quotaBytes, err := s.checkStorageQuota(r.Context(), uid); err != nil {
		s.Logger.Error("failed to check storage quota", "user_id", uid, "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify storage quota")
		return
	} else if !ok {
		response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
			fmt.Sprintf("storage quota exceeded (%d/%d bytes used)", usedBytes, quotaBytes))
		return
	}

	// Platform checks use the pool, so they run before the transaction
	// (borrowing a second connection inside a tx can self-deadlock the
	// pool under concurrency). The tx below re-locks the room row.
	var platformCode, roomURL string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT platform_code, room_url FROM live_rooms WHERE id = $1::uuid AND user_id = $2::uuid
	`, req.LiveRoomID, uid).Scan(&platformCode, &roomURL)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load live room")
		return
	}
	if s.isPlatformDisabledByCode(r.Context(), platformCode) {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+platformCode+" is disabled by administrator")
		return
	}
	if pCode, disabled := s.isPlatformDisabledForURL(r.Context(), roomURL); disabled {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "platform "+pCode+" is disabled by administrator")
		return
	}

	tx, err := s.DB.Pool.Begin(r.Context())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to start transaction")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if err := lockUserQuotaTx(r.Context(), tx, uid, "recording"); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify recording quota")
		return
	}
	if err := tx.QueryRow(r.Context(), `
		SELECT platform_code, room_url FROM live_rooms WHERE id = $1::uuid AND user_id = $2::uuid FOR UPDATE
	`, req.LiveRoomID, uid).Scan(&platformCode, &roomURL); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "live room not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load live room")
		return
	}

	var activeCount int
	if err := tx.QueryRow(r.Context(), `
		SELECT COUNT(*) FROM recording_sessions
		WHERE live_room_id = $1::uuid AND status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL
	`, req.LiveRoomID).Scan(&activeCount); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify active room recordings")
		return
	}
	if activeCount > 0 {
		response.Error(w, http.StatusConflict, response.CodeConflict, "an active recording session already exists for this live room")
		return
	}
	var userActiveCount int
	maxConcurrentRec := 3
	if err := tx.QueryRow(r.Context(), `
		SELECT COUNT(*) FROM recording_sessions
		WHERE user_id = $1::uuid AND status IN ('pending', 'queued', 'running', 'retrying') AND ended_at IS NULL
	`, uid).Scan(&userActiveCount); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to verify active user recordings")
		return
	}
	if err := tx.QueryRow(r.Context(), `
		SELECT max_concurrent_recordings FROM user_settings WHERE user_id = $1::uuid
	`, uid).Scan(&maxConcurrentRec); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load recording concurrency settings")
		return
	}
	if maxConcurrentRec < 0 {
		maxConcurrentRec = 0
	}
	if maxConcurrentRec > 0 && userActiveCount >= maxConcurrentRec {
		response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded,
			fmt.Sprintf("max concurrent recordings limit reached (%d/%d)", userActiveCount, maxConcurrentRec))
		return
	}

	var sessionID string
	err = tx.QueryRow(r.Context(), `
		INSERT INTO recording_sessions (user_id, live_room_id, trigger_mode, status, stream_quality, output_format, segment_seconds)
		VALUES ($1::uuid, $2::uuid, 'manual', 'queued', $3, $4, $5)
		RETURNING id::text
	`, uid, req.LiveRoomID, req.StreamQuality, req.OutputFormat, req.SegmentSeconds).Scan(&sessionID)
	if err != nil {
		response.Error(w, http.StatusConflict, response.CodeConflict, "failed to create recording session")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to commit recording session")
		return
	}

	if err := s.Queue.Enqueue(r.Context(), queue.QueueRecording, map[string]any{
		"session_id":           sessionID,
		"live_room_id":         req.LiveRoomID,
		"user_id":              uid,
		"platform_code":        platformCode,
		"room_url":             roomURL,
		"stream_quality":       req.StreamQuality,
		"output_format":        req.OutputFormat,
		"segment_seconds":      req.SegmentSeconds,
		"split_seconds":        splitSec,
		"max_duration_seconds": maxDurSec,
	}); err != nil {
		_, _ = s.DB.Pool.Exec(r.Context(), `
			UPDATE recording_sessions SET status = 'failed', error_message = 'failed to enqueue recording job', ended_at = NOW() WHERE id = $1::uuid
		`, sessionID)
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "recording queue unavailable; please retry")
		return
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "recording",
		TaskID:    sessionID,
		EventType: "status_change",
		Status:    "queued",
	})
	response.Created(w, map[string]string{"id": sessionID, "status": "queued"})
}

func (s *Server) computeRecordingStage(ctx context.Context, id, status string, endedAt *time.Time) string {
	if status != "running" {
		return ""
	}
	if endedAt != nil {
		return "finalizing"
	}
	if s.Queue != nil && s.Queue.GetTaskControl(ctx, id) == "stop" {
		return "stopping"
	}
	return "recording"
}

func (s *Server) StopRecording(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid recording session id")
		return
	}
	var currentStatus string
	var endedAt *time.Time
	err := s.DB.Pool.QueryRow(r.Context(), `
		UPDATE recording_sessions
		SET status = CASE
		        WHEN status IN ('pending', 'queued', 'retrying') THEN 'cancelled'::task_status
		        WHEN status = 'running' AND ffmpeg_pid IS NULL AND ended_at IS NULL AND updated_at < NOW() - INTERVAL '3 minutes' THEN 'cancelled'::task_status
		        ELSE status
		    END,
		    ended_at = CASE
		        WHEN status IN ('pending', 'queued', 'retrying') THEN COALESCE(ended_at, NOW())
		        WHEN status = 'running' AND ffmpeg_pid IS NULL AND ended_at IS NULL AND updated_at < NOW() - INTERVAL '3 minutes' THEN COALESCE(ended_at, NOW())
		        ELSE ended_at
		    END
		WHERE id = $1::uuid AND user_id = $2::uuid AND status IN ('pending', 'queued', 'running', 'retrying')
		RETURNING status::text, ended_at
	`, id, uid).Scan(&currentStatus, &endedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "active recording session not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to stop recording session")
		return
	}
	// Already captured and handed off to media-worker for merging; do not re-create a stale Redis stop key.
	if currentStatus == "running" && endedAt != nil {
		response.OK(w, map[string]string{"stopped": id, "stage": "finalizing"})
		return
	}
	if err := s.Queue.SetTaskControl(r.Context(), id, "stop"); err != nil {
		s.Logger.Error("failed to set recording stop control signal", "session_id", id, "status", currentStatus, "error", err)
		if currentStatus == "running" {
			response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "failed to signal running recording to stop; please retry")
			return
		}
	}
	eventStatus := currentStatus
	stage := currentStatus
	if currentStatus == "running" {
		eventStatus = "stopping"
		stage = "stopping"
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "recording",
		TaskID:    id,
		EventType: "control",
		Status:    eventStatus,
	})
	response.OK(w, map[string]string{"stopped": id, "stage": stage})
}

// InternalGetRecordingMeta returns streamer metadata and snapshot settings for media-worker postprocessing.
func (s *Server) InternalGetRecordingMeta(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid recording session id")
		return
	}
	var streamerName, streamTitle, roomURL, roomID, avatarURL, platformCode string
	var rawPrefs, rawRules json.RawMessage
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT COALESCE(lr.streamer_name, ''), COALESCE(rs.stream_title, ''),
		       COALESCE(lr.room_url, ''), COALESCE(lr.room_id, ''), COALESCE(lr.avatar_url, ''),
		       COALESCE(lr.platform_code, ''), COALESCE(lr.record_rules, '{}'::jsonb),
		       COALESCE(us.preferences, '{}'::jsonb)
		FROM recording_sessions rs
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		LEFT JOIN user_settings us ON us.user_id = rs.user_id
		WHERE rs.id = $1::uuid
	`, id).Scan(&streamerName, &streamTitle, &roomURL, &roomID, &avatarURL, &platformCode, &rawRules, &rawPrefs)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "recording session not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load recording metadata")
		return
	}
	snapshotCount := 6
	var prefs map[string]any
	if len(rawPrefs) > 0 {
		if json.Unmarshal(rawPrefs, &prefs) == nil {
			if v, ok := prefs["recording_snapshot_count"].(float64); ok && int(v) >= 0 {
				snapshotCount = int(v)
				if snapshotCount > 60 {
					snapshotCount = 60
				}
			}
		}
	}
	skipRoomAI := false
	if len(rawRules) > 0 {
		var rules map[string]any
		if json.Unmarshal(rawRules, &rules) == nil {
			if b, ok := rules["skip_ai_snapshot"].(bool); ok && b {
				skipRoomAI = true
			}
		}
	}
	aiCfg := parseAISnapshotConfig(prefs, s.Cfg.CredentialEncryptionKey)
	out := map[string]any{
		"streamer_name":    streamerName,
		"stream_title":     streamTitle,
		"room_url":         roomURL,
		"room_id":          roomID,
		"avatar_url":       avatarURL,
		"platform_code":    platformCode,
		"snapshot_count":   snapshotCount,
		"skip_ai_snapshot": skipRoomAI,
	}
	if !skipRoomAI && aiCfg.Enabled && aiCfg.APIKey != "" && aiCfg.APIBase != "" && aiCfg.Model != "" {
		aiMap := map[string]any{
			"enabled":            true,
			"api_base":           aiCfg.APIBase,
			"api_key":            aiCfg.APIKey,
			"model":              aiCfg.Model,
			"prompt":             aiCfg.Prompt,
		}
		if aiCfg.FallbackAPIBase != "" && aiCfg.FallbackModel != "" && aiCfg.FallbackAPIKey != "" {
			aiMap["fallback_api_base"] = aiCfg.FallbackAPIBase
			aiMap["fallback_model"] = aiCfg.FallbackModel
			aiMap["fallback_api_key"] = aiCfg.FallbackAPIKey
		}
		out["ai_snapshot"] = aiMap
	}
	response.OK(w, out)
}

// RetryRecordingMerge handles POST /api/v1/recordings/{id}/retry-merge:
// re-enqueues media_postprocess for a failed or interrupted recording whose
// captured .ts segment files still exist in temp_dir on disk.
func (s *Server) RetryRecordingMerge(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid recording session id")
		return
	}
	var status, platformCode, outputFormat string
	var tempDir, streamTitle *string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT rs.status::text, COALESCE(lr.platform_code, ''), COALESCE(rs.output_format, 'mp4'),
		       rs.temp_dir, rs.stream_title
		FROM recording_sessions rs
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE rs.id = $1::uuid AND rs.user_id = $2::uuid
	`, id, uid).Scan(&status, &platformCode, &outputFormat, &tempDir, &streamTitle)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "recording session not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load recording session")
		return
	}
	if status != "failed" && status != "interrupted" {
		response.Error(w, http.StatusConflict, response.CodeConflict, "仅失败或中断的录制支持重新合并")
		return
	}
	relDir := ""
	if tempDir != nil {
		relDir = strings.TrimSpace(*tempDir)
	}
	if relDir == "" {
		relDir = filepath.Join("tmp", "rec_"+id)
	}
	absDir, rErr := s.Storage.ResolvePath(relDir)
	if rErr != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "录制临时目录路径无效")
		return
	}
	entries, readErr := os.ReadDir(absDir)
	if readErr != nil {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "录制临时分片目录已不存在，无法重新合并")
		return
	}
	tsCount := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".ts") {
			if info, sErr := e.Info(); sErr == nil && info.Size() > 0 {
				tsCount++
			}
		}
	}
	if tsCount == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "未找到可用的 .ts 录播分片文件")
		return
	}

	tag, err := s.DB.Pool.Exec(r.Context(), `
		UPDATE recording_sessions
		SET status = 'running', error_message = NULL, ended_at = COALESCE(ended_at, NOW()), updated_at = NOW(), ffmpeg_pid = NULL
		WHERE id = $1::uuid AND user_id = $2::uuid AND status IN ('failed', 'interrupted')
	`, id, uid)
	if err != nil || tag.RowsAffected() == 0 {
		response.Error(w, http.StatusConflict, response.CodeConflict, "无法切换录制状态，请刷新后重试")
		return
	}
	title := ""
	if streamTitle != nil {
		title = strings.TrimSpace(*streamTitle)
	}
	if err := s.Queue.Enqueue(r.Context(), queue.QueueMediaPostprocess, map[string]any{
		"job_type":      "recording_finalize",
		"session_id":    id,
		"user_id":       uid,
		"platform_code": platformCode,
		"stream_title":  title,
		"temp_dir":      absDir,
		"output_format": outputFormat,
		"final_status":  "completed",
	}); err != nil {
		_, _ = s.DB.Pool.Exec(r.Context(), `
			UPDATE recording_sessions SET status = 'failed', error_message = '重新加入合并队列失败' WHERE id = $1::uuid
		`, id)
		response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "后处理队列不可用，请稍后重试")
		return
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "recording",
		TaskID:    id,
		EventType: "status_change",
		Status:    "finalizing",
		Message:   "重新提交录播分片合并",
	})
	response.OK(w, map[string]any{
		"session_id": id,
		"ts_count":   tsCount,
		"stage":      "finalizing",
		"message":    fmt.Sprintf("已重新提交合并（检测到 %d 个分片）", tsCount),
	})
}

// quickAddLiveRoom auto-detects the platform from rawURL, normalizes the URL/room ID,
// and creates or re-enables the live room for userID. Shared by Shortcuts and Telegram bot.
func (s *Server) quickAddLiveRoom(ctx context.Context, userID, rawInput, platformHint string, monitorEnabled, autoRecord bool) (roomID, platformCode, cleanURL string, created bool, errMsg string) {
	platformCode = strings.ToLower(strings.TrimSpace(platformHint))
	cleanURL = normalizeLiveRoomInput(platformCode, rawInput)
	if cleanURL == "" {
		return "", "", "", false, "请提供有效的直播间链接"
	}
	parsedURL, err := security.ValidateExternalURL(ctx, cleanURL, s.Cfg.AllowPrivateNetworkURLs)
	if err != nil {
		return "", "", "", false, "直播间链接未通过安全校验：" + err.Error()
	}
	host := strings.TrimRight(strings.ToLower(parsedURL.Hostname()), ".")
	if platformCode == "" {
		rows, qErr := s.DB.Pool.Query(ctx, `SELECT code, enabled, domains FROM platforms WHERE category IN ('live', 'multi') AND code <> 'generic'`)
		if qErr == nil {
			for rows.Next() {
				var c string
				var en bool
				var doms []string
				if rows.Scan(&c, &en, &doms) == nil && hostMatchesDomains(host, doms) {
					if !en {
						rows.Close()
						return "", c, cleanURL, false, "平台 " + c + " 已被管理员禁用"
					}
					platformCode = c
					break
				}
			}
			rows.Close()
		}
	}
	if platformCode == "" {
		return "", "", "", false, "无法从链接自动识别支持的直播平台"
	}
	cleanURL = normalizeLiveRoomInput(platformCode, cleanURL)
	if p2, pErr := url.Parse(cleanURL); pErr == nil {
		parsedURL = p2
	}
	roomID = extractLiveRoomID(platformCode, parsedURL)
	if roomID == "" {
		return "", platformCode, cleanURL, false, "无法从链接提取房间号"
	}
	roomID = truncateRunes(roomID, 128)

	var existingID string
	if err := s.DB.Pool.QueryRow(ctx, `
		SELECT id::text FROM live_rooms WHERE user_id = $1::uuid AND platform_code = $2 AND room_id = $3
	`, userID, platformCode, roomID).Scan(&existingID); err == nil {
		_, _ = s.DB.Pool.Exec(ctx, `
			UPDATE live_rooms
			SET monitor_enabled = $2, auto_record = $3, next_check_at = NOW(), updated_at = NOW()
			WHERE id = $1::uuid
		`, existingID, monitorEnabled, autoRecord)
		return roomID, platformCode, cleanURL, false, ""
	}

	rulesJSON, _ := json.Marshal(sanitizeRecordRules(map[string]any{}))
	if _, err := s.DB.Pool.Exec(ctx, `
		INSERT INTO live_rooms (user_id, platform_code, room_id, room_url, monitor_enabled, auto_record, check_interval_seconds, record_rules, next_check_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, 60, $7::jsonb, NOW())
	`, userID, platformCode, roomID, cleanURL, monitorEnabled, autoRecord, string(rulesJSON)); err != nil {
		return "", platformCode, cleanURL, false, "保存直播间失败"
	}
	return roomID, platformCode, cleanURL, true, ""
}

// ShortcutAddLiveRoom handles POST /api/v1/shortcuts/add-room for iOS Shortcuts
// and automation scripts: auto-detects the live platform from any shared room URL
// and enables monitoring + auto-recording in one step.
func (s *Server) ShortcutAddLiveRoom(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		URL            string `json:"url"`
		PlatformCode   string `json:"platform_code"`
		MonitorEnabled *bool  `json:"monitor_enabled"`
		AutoRecord     *bool  `json:"auto_record"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}
	mon := true
	if req.MonitorEnabled != nil {
		mon = *req.MonitorEnabled
	}
	autoRec := true
	if req.AutoRecord != nil {
		autoRec = *req.AutoRecord
	}
	roomID, plat, cleanURL, created, errMsg := s.quickAddLiveRoom(r.Context(), uid, req.URL, req.PlatformCode, mon, autoRec)
	if errMsg != "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, errMsg)
		return
	}
	platName := notify.PlatformDisplayName(plat)
	var summary string
	switch {
	case !mon:
		if created {
			summary = fmt.Sprintf("已添加 %s 直播间（%s，暂未开启监控）", platName, roomID)
		} else {
			summary = fmt.Sprintf("已更新 %s 直播间（%s，暂未开启监控）", platName, roomID)
		}
	case created && autoRec:
		summary = fmt.Sprintf("已添加 %s 直播间（%s）并开启自动录制", platName, roomID)
	case created:
		summary = fmt.Sprintf("已添加 %s 直播间（%s）并开启监控", platName, roomID)
	case autoRec:
		summary = fmt.Sprintf("已启用 %s 直播间（%s）监控与自动录制", platName, roomID)
	default:
		summary = fmt.Sprintf("已启用 %s 直播间（%s）监控", platName, roomID)
	}
	response.OK(w, map[string]any{
		"created":         created,
		"platform_code":   plat,
		"platform_name":   notify.PlatformDisplayName(plat),
		"room_id":         roomID,
		"room_url":        cleanURL,
		"monitor_enabled": mon,
		"auto_record":     autoRec,
		"summary_text":    summary,
	})
}

// ClearFinishedRecordings deletes all non-active recording session history rows without touching saved media files on disk.
func (s *Server) ClearFinishedRecordings(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var orphanTempDirs []string
	if tRows, qErr := s.DB.Pool.Query(r.Context(), `
		SELECT COALESCE(temp_dir, '')
		FROM recording_sessions
		WHERE user_id = $1::uuid
		  AND status IN ('completed', 'failed', 'cancelled', 'interrupted')
		  AND temp_dir IS NOT NULL AND temp_dir <> ''
	`, uid); qErr == nil {
		for tRows.Next() {
			var td string
			if tRows.Scan(&td) == nil && td != "" {
				orphanTempDirs = append(orphanTempDirs, td)
			}
		}
		tRows.Close()
	}
	tag, err := s.DB.Pool.Exec(r.Context(), `
		DELETE FROM recording_sessions
		WHERE user_id = $1::uuid AND status IN ('completed', 'failed', 'cancelled', 'interrupted')
	`, uid)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to clear recording history")
		return
	}
	if s.Storage != nil {
		for _, td := range orphanTempDirs {
			if delErr := s.Storage.DeleteDir(r.Context(), td); delErr != nil {
				s.Logger.Warn("failed to clean temp_dir during clear recordings", "path", td, "error", delErr)
			}
		}
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "recording",
		EventType: "cleared",
		Status:    "deleted",
	})
	response.OK(w, map[string]int64{"deleted": tag.RowsAffected()})
}

// DeleteRecording removes a non-active recording session history row only (preserves saved media files on server disk).
func (s *Server) DeleteRecording(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	id := r.PathValue("id")
	if !isValidUUID(id) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid recording session id")
		return
	}

	var status string
	var ffmpegPID *int
	var tempDir *string
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT status::text, ffmpeg_pid, temp_dir
		FROM recording_sessions
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, uid).Scan(&status, &ffmpegPID, &tempDir)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "recording session not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load recording session")
		return
	}
	if status == "pending" || status == "queued" || status == "running" || status == "retrying" {
		response.Error(w, http.StatusConflict, response.CodeConflict, "stop active recording before deleting")
		return
	}
	if ffmpegPID != nil {
		response.Error(w, http.StatusConflict, response.CodeConflict, "recording process is still finalizing; retry in a few seconds")
		return
	}

	if _, err := s.DB.Pool.Exec(r.Context(), `DELETE FROM recording_sessions WHERE id = $1::uuid AND user_id = $2::uuid`, id, uid); err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to delete recording session")
		return
	}
	if s.Storage != nil && tempDir != nil && strings.TrimSpace(*tempDir) != "" {
		if delErr := s.Storage.DeleteDir(r.Context(), *tempDir); delErr != nil {
			s.Logger.Warn("failed to clean temp_dir after recording deletion", "session_id", id, "path", *tempDir, "error", delErr)
		}
	}
	_ = s.Queue.PublishEvent(r.Context(), queue.TaskEvent{
		UserID:    uid,
		TaskType:  "recording",
		TaskID:    id,
		EventType: "deleted",
		Status:    "deleted",
	})
	response.OK(w, map[string]any{"deleted": id})
}
