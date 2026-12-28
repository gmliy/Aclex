package scheduler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/storage"
)

type Runner struct {
	Cfg        *config.Config
	DB         *database.DB
	Queue      *queue.Client
	Logger     *slog.Logger
	Notifier   *notify.Dispatcher
	HTTPClient *http.Client
	WorkerID   string
}

func NewRunner(cfg *config.Config, db *database.DB, q *queue.Client, logger *slog.Logger) *Runner {
	host, _ := os.Hostname()
	return &Runner{
		Cfg:        cfg,
		DB:         db,
		Queue:      q,
		Logger:     logger,
		Notifier:   notify.NewDispatcher(cfg, db, q, logger),
		HTTPClient: &http.Client{Timeout: 20 * time.Second},
		WorkerID:   "scheduler-" + host,
	}
}

func (r *Runner) Start(ctx context.Context) {
	tick := time.Duration(r.Cfg.SchedulerTickSeconds) * time.Second
	if tick < 5*time.Second {
		tick = 15 * time.Second
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	r.Logger.Info("Aclex Scheduler started", "worker_id", r.WorkerID, "tick_seconds", int(tick/time.Second))
	r.runCycle(ctx)

	for {
		select {
		case <-ctx.Done():
			r.Logger.Info("Aclex Scheduler stopping")
			return
		case <-ticker.C:
			r.runCycle(ctx)
		}
	}
}

func (r *Runner) runCycle(ctx context.Context) {
	cycleCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r.heartbeat(cycleCtx)
	r.dispatchLiveRoomChecks(cycleCtx)
	r.recoverStuckTasks(cycleCtx)
	r.monitorWorkersAndDisk(cycleCtx)
	r.pruneLiveMonitorTasks(cycleCtx)
	r.cleanupOldSyncedLocalFiles(cycleCtx)
	if r.Notifier != nil {
		r.Notifier.CheckAndSendScheduledDailySummaries(cycleCtx, r.Cfg.StorageRoot)
		go r.checkScheduledCookies(ctx)
	}
}

func (r *Runner) heartbeat(ctx context.Context) {
	host, _ := os.Hostname()
	_, _ = r.DB.Pool.Exec(ctx, `
		INSERT INTO workers (id, worker_type, hostname, version, status, active_tasks, max_concurrency, last_heartbeat_at)
		VALUES ($1, 'scheduler', $2, $3, 'online', 0, 1, NOW())
		ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, status = 'online', last_heartbeat_at = NOW()
	`, r.WorkerID, host, r.Cfg.AppVersion)
}

func (r *Runner) dispatchLiveRoomChecks(ctx context.Context) {
	tx, err := r.DB.Pool.Begin(ctx)
	if err != nil {
		r.Logger.Error("begin tx for live room dispatch failed", "error", err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT lr.id::text, lr.user_id::text, lr.platform_code, lr.room_url, lr.auto_record,
		       lr.check_interval_seconds, COALESCE(lr.record_rules, '{}'::jsonb),
		       COALESCE(us.preferences->>'tg_timezone', '')
		FROM live_rooms lr
		JOIN platforms p ON p.code = lr.platform_code AND p.enabled = TRUE
		LEFT JOIN user_settings us ON us.user_id = lr.user_id
		WHERE lr.monitor_enabled = TRUE
		  AND (lr.next_check_at IS NULL OR lr.next_check_at <= NOW())
		  AND NOT EXISTS (
		      SELECT 1 FROM recording_sessions rs
		      WHERE rs.live_room_id = lr.id
		        AND rs.status IN ('pending', 'queued', 'running', 'retrying')
		        AND rs.ended_at IS NULL
		  )
		ORDER BY lr.next_check_at ASC NULLS FIRST
		LIMIT 50
		FOR UPDATE OF lr SKIP LOCKED
	`)
	if err != nil {
		r.Logger.Error("query due live rooms failed", "error", err)
		return
	}
	type dueRoom struct {
		roomID       string
		userID       string
		platformCode string
		roomURL      string
		autoRecord   bool
		intervalSec  int
		inWindow     bool
	}
	now := time.Now()
	var rooms []dueRoom
	for rows.Next() {
		var rm dueRoom
		var rulesRaw json.RawMessage
		var tz string
		if err := rows.Scan(&rm.roomID, &rm.userID, &rm.platformCode, &rm.roomURL, &rm.autoRecord, &rm.intervalSec, &rulesRaw, &tz); err != nil {
			continue
		}
		if rm.intervalSec < 15 {
			rm.intervalSec = 60
		}
		rm.inWindow = roomWithinScheduleWindow(rulesRaw, tz, now)
		rooms = append(rooms, rm)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		r.Logger.Error("iterating due live rooms failed", "error", err)
		return
	}
	rows.Close()

	if len(rooms) == 0 {
		return
	}

	for _, rm := range rooms {
		if _, err := tx.Exec(ctx, `
			UPDATE live_rooms
			SET next_check_at = NOW() + ($2 * INTERVAL '1 second')
			WHERE id = $1::uuid
		`, rm.roomID, rm.intervalSec); err != nil {
			r.Logger.Error("failed to update live room next_check_at", "room_id", rm.roomID, "error", err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		r.Logger.Error("commit live room dispatch tx failed", "error", err)
		return
	}

	dispatched := 0
	for _, rm := range rooms {
		if !rm.inWindow {
			continue
		}
		if err := r.Queue.Enqueue(ctx, queue.QueueLiveMonitor, map[string]any{
			"live_room_id":  rm.roomID,
			"user_id":       rm.userID,
			"platform_code": rm.platformCode,
			"room_url":      rm.roomURL,
			"auto_record":   rm.autoRecord,
		}); err != nil {
			r.Logger.Error("failed to enqueue live monitor check", "room_id", rm.roomID, "error", err)
			resetCtx, resetCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = r.DB.Pool.Exec(resetCtx, `UPDATE live_rooms SET next_check_at = NOW() WHERE id = $1::uuid`, rm.roomID)
			resetCancel()
			continue
		}
		dispatched++
	}
	if dispatched > 0 {
		r.Logger.Info("dispatched live room checks", "count", dispatched)
	}
}

// recoverStuckTasks marks tasks left in 'running' state beyond timeout as 'interrupted'
// so worker restarts never leave orphaned active tasks.
func (r *Runner) recoverStuckTasks(ctx context.Context) {
	timeoutMins := r.Cfg.StuckTaskTimeoutMinutes
	if timeoutMins < 5 {
		timeoutMins = 30
	}

	recoverTable := func(taskType, sql string, args ...any) int {
		rows, err := r.DB.Pool.Query(ctx, sql, args...)
		if err != nil {
			r.Logger.Error("recoverStuckTasks query failed", "task_type", taskType, "error", err)
			return 0
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var taskID, userID string
			if err := rows.Scan(&taskID, &userID); err == nil {
				count++
				_ = r.Queue.PublishEvent(ctx, queue.TaskEvent{
					UserID:    userID,
					TaskType:  taskType,
					TaskID:    taskID,
					EventType: "status_change",
					Status:    "interrupted",
					Message:   "worker timeout or restart detected by scheduler",
				})
				if taskType == "recording" && r.Notifier != nil {
					var sName, sTitle, pCode *string
					_ = r.DB.Pool.QueryRow(ctx, `
						SELECT lr.streamer_name, rs.stream_title, lr.platform_code
						FROM recording_sessions rs
						LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
						WHERE rs.id = $1::uuid
					`, taskID).Scan(&sName, &sTitle, &pCode)
					name := ""
					if sName != nil && strings.TrimSpace(*sName) != "" {
						name = strings.TrimSpace(*sName)
					} else if sTitle != nil {
						name = strings.TrimSpace(*sTitle)
					}
					plat := ""
					if pCode != nil {
						plat = *pCode
					}
					r.Notifier.NotifyTaskFailed(userID, notify.TaskFailedEvent{
						StreamerName: name,
						PlatformCode: plat,
						Stage:        "录制中断（工作节点超时）",
						Reason:       "录制器或后处理节点超时无响应，任务已标记为中断",
						DedupeKey:    "rec:" + taskID,
					})
				}
			}
		}
		if err := rows.Err(); err != nil {
			r.Logger.Warn("error iterating stuck running tasks", "task_type", taskType, "error", err)
		}
		return count
	}

	pCount := recoverTable("parse", `
		UPDATE parse_tasks
		SET status = 'interrupted', error_message = 'worker timeout or restart detected by scheduler'
		WHERE status = 'running' AND updated_at < NOW() - ($1 * INTERVAL '1 minute')
		RETURNING id::text, user_id::text
	`, timeoutMins)
	// A recording session stays 'running' while media-worker merges its
	// segments, but nothing touches updated_at during the merge and
	// ffmpeg_pid is NULL then. Merging a large recording may legitimately
	// take up to FFMPEG_MERGE_TIMEOUT_SECONDS (default 7200s), far beyond
	// the stuck timeout, so the merge phase gets its own longer grace
	// instead of being misjudged as a zombie mid-merge.
	rCount := recoverTable("recording", `
		UPDATE recording_sessions
		SET status = 'interrupted', error_message = 'recorder worker timeout or restart detected by scheduler', ended_at = NOW(), ffmpeg_pid = NULL
		WHERE status = 'running'
		  AND updated_at < NOW() - make_interval(mins => CASE WHEN ffmpeg_pid IS NULL THEN $2::int ELSE $1::int END)
		RETURNING id::text, user_id::text
	`, timeoutMins, mergeGraceMinutes(timeoutMins))
	// Queued tasks are no longer failed just for waiting: a task still
	// present in its Redis queue is genuinely waiting (worker busy or
	// briefly down for maintenance) and gets grace; a task missing from
	// the queue had its job lost and is re-enqueued. Only tasks queued
	// for over queuedMaxAge are failed. See recoverQueuedTasks.
	pRequeued, pGraced, pQueuedFailed := r.recoverQueuedParseTasks(ctx)
	rRequeued, rGraced, rQueuedFailed := r.recoverQueuedRecordingTasks(ctx)

	cleanedRecDirs := r.cleanupOrphanRecordingTempDirs(ctx)

	if pCount > 0 || rCount > 0 || pRequeued > 0 || rRequeued > 0 || pQueuedFailed > 0 || rQueuedFailed > 0 || cleanedRecDirs > 0 {
		r.Logger.Warn("recovered stuck tasks",
			"parse_interrupted", pCount,
			"recording_interrupted", rCount,
			"parse_queued_requeued", pRequeued,
			"recording_queued_requeued", rRequeued,
			"parse_queued_graced", pGraced,
			"recording_queued_graced", rGraced,
			"parse_queued_failed", pQueuedFailed,
			"recording_queued_failed", rQueuedFailed,
			"orphan_recording_temp_dirs_cleaned", cleanedRecDirs,
		)
	}
}

// mergeGraceMinutes returns how long a recording session in the merge
// phase (ffmpeg_pid IS NULL) may stay 'running' without an updated_at
// touch before it is considered stuck: the configured merge timeout
// plus a buffer, but never less than the regular stuck timeout.
func mergeGraceMinutes(timeoutMins int) int {
	mergeSecs := 7200
	if v := os.Getenv("FFMPEG_MERGE_TIMEOUT_SECONDS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			mergeSecs = parsed
		}
	}
	grace := (mergeSecs+59)/60 + 30
	if grace < timeoutMins {
		grace = timeoutMins
	}
	return grace
}

// queuedMaxAge bounds queue grace: a task still queued after this long
// is failed even if its job is present, so a permanently dead worker
// does not leave tasks 'queued' forever.
const queuedMaxAge = 24 * time.Hour

type queuedAction int

const (
	queuedGrace queuedAction = iota
	queuedRequeue
	queuedFail
)

// decideQueuedAction: present in queue = genuinely waiting, keep
// waiting (grace); missing from queue = job lost, re-enqueue it;
// older than maxAge either way = fail.
func decideQueuedAction(inQueue bool, age, maxAge time.Duration) queuedAction {
	if age >= maxAge {
		return queuedFail
	}
	if inQueue {
		return queuedGrace
	}
	return queuedRequeue
}

type staleQueuedTask struct {
	id        string
	userID    string
	createdAt time.Time
	payload   map[string]any
}

// queuePayloadIndex returns the set of task IDs currently present in a
// Redis queue plus one raw payload per ID (for removal when failing).
// truncated is true when the queue is longer than the scan cap; callers
// must then treat "not found" as unknown instead of lost, to avoid
// enqueueing duplicates.
func (r *Runner) queuePayloadIndex(ctx context.Context, queueName, idKey string) (map[string]string, bool, error) {
	const scanCap = 10000
	length, err := r.Queue.RDB.LLen(ctx, queueName).Result()
	if err != nil {
		return nil, false, err
	}
	raws, err := r.Queue.RDB.LRange(ctx, queueName, 0, scanCap-1).Result()
	if err != nil {
		return nil, false, err
	}
	index := make(map[string]string, len(raws))
	for _, raw := range raws {
		var payload map[string]any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			continue
		}
		if id, ok := payload[idKey].(string); ok && id != "" {
			if _, exists := index[id]; !exists {
				index[id] = raw
			}
		}
	}
	return index, length > scanCap, nil
}

// recoverQueuedTasks applies grace/requeue/fail to stale queued tasks
// of one type. failSQL must update one row by $1=id and only while it is
// still queued/retrying; table is used to touch updated_at after a
// successful requeue so the next cycle does not immediately re-check it.
func (r *Runner) recoverQueuedTasks(ctx context.Context, taskType, table, queueName, idKey, failStatus, failMsg, failSQL string, tasks []staleQueuedTask) (requeued, graced, failed int) {
	if len(tasks) == 0 {
		return 0, 0, 0
	}
	index, truncated, err := r.queuePayloadIndex(ctx, queueName, idKey)
	if err != nil {
		// Cannot verify queue contents: fail nothing this cycle.
		r.Logger.Warn("cannot inspect queue for stale queued tasks, skipping", "task_type", taskType, "error", err)
		return 0, 0, 0
	}
	for _, task := range tasks {
		raw, inQueue := index[task.id]
		action := decideQueuedAction(inQueue, time.Since(task.createdAt), queuedMaxAge)
		if action == queuedRequeue && truncated {
			action = queuedGrace
		}
		switch action {
		case queuedGrace:
			graced++
		case queuedRequeue:
			if err := r.Queue.Enqueue(ctx, queueName, task.payload); err != nil {
				r.Logger.Warn("failed to re-enqueue lost queued task", "task_type", taskType, "task_id", task.id, "error", err)
				continue
			}
			_, _ = r.DB.Pool.Exec(ctx, `UPDATE `+table+` SET updated_at = NOW() WHERE id = $1::uuid AND status IN ('queued', 'retrying')`, task.id)
			_ = r.Queue.PublishEvent(ctx, queue.TaskEvent{
				UserID:    task.userID,
				TaskType:  taskType,
				TaskID:    task.id,
				EventType: "status_change",
				Status:    "queued",
				Message:   "task job was missing from queue and has been re-enqueued by scheduler",
			})
			requeued++
		case queuedFail:
			tag, err := r.DB.Pool.Exec(ctx, failSQL, task.id)
			if err != nil || tag.RowsAffected() == 0 {
				continue
			}
			if inQueue {
				// Remove the stale job so a revived worker does not
				// execute a task already marked failed.
				_ = r.Queue.RDB.LRem(ctx, queueName, 1, raw).Err()
			}
			_ = r.Queue.PublishEvent(ctx, queue.TaskEvent{
				UserID:    task.userID,
				TaskType:  taskType,
				TaskID:    task.id,
				EventType: "status_change",
				Status:    failStatus,
				Message:   failMsg,
			})
			failed++
		}
	}
	return requeued, graced, failed
}

func (r *Runner) recoverQueuedParseTasks(ctx context.Context) (int, int, int) {
	rows, err := r.DB.Pool.Query(ctx, `
		SELECT id::text, user_id::text, source_url, media_kind, created_at
		FROM parse_tasks
		WHERE status IN ('queued', 'retrying') AND updated_at < NOW() - INTERVAL '30 minutes'
		ORDER BY updated_at ASC
		LIMIT 50
	`)
	if err != nil {
		return 0, 0, 0
	}
	defer rows.Close()
	var tasks []staleQueuedTask
	for rows.Next() {
		var id, userID, sourceURL, mediaKind string
		var createdAt time.Time
		if err := rows.Scan(&id, &userID, &sourceURL, &mediaKind, &createdAt); err != nil {
			continue
		}
		tasks = append(tasks, staleQueuedTask{
			id: id, userID: userID, createdAt: createdAt,
			payload: map[string]any{
				"task_id":    id,
				"user_id":    userID,
				"url":        sourceURL,
				"media_kind": mediaKind,
			},
		})
	}
	if err := rows.Err(); err != nil {
		r.Logger.Warn("error iterating stale queued parse tasks", "error", err)
		return 0, 0, 0
	}
	rows.Close()
	return r.recoverQueuedTasks(ctx, "parse", "parse_tasks", queue.QueueParse, "task_id",
		"failed", "parse task timed out in queue",
		`UPDATE parse_tasks SET status = 'failed', error_message = 'parse task timed out in queue', completed_at = NOW()
		 WHERE id = $1::uuid AND status IN ('queued', 'retrying')`,
		tasks)
}


func (r *Runner) recoverQueuedRecordingTasks(ctx context.Context) (int, int, int) {
	rows, err := r.DB.Pool.Query(ctx, `
		SELECT rs.id::text, rs.user_id::text, rs.live_room_id::text,
		       lr.platform_code, lr.room_url,
		       COALESCE(rs.stream_quality, 'best'), COALESCE(rs.output_format, 'mp4'),
		       rs.segment_seconds,
		       CASE WHEN us.preferences->>'recording_split_minutes' ~ '^[0-9]{1,4}$'
		            THEN LEAST(GREATEST((us.preferences->>'recording_split_minutes')::int, 0), 1440) * 60
		            ELSE 0 END,
		       CASE WHEN us.preferences->>'max_recording_minutes' ~ '^[0-9]{1,4}$'
		            THEN LEAST(GREATEST((us.preferences->>'max_recording_minutes')::int, 0), 1440) * 60
		            ELSE 0 END,
		       rs.created_at
		FROM recording_sessions rs
		JOIN live_rooms lr ON lr.id = rs.live_room_id
		LEFT JOIN user_settings us ON us.user_id = rs.user_id
		WHERE rs.status IN ('queued', 'retrying') AND rs.updated_at < NOW() - INTERVAL '30 minutes'
		ORDER BY rs.updated_at ASC
		LIMIT 50
	`)
	if err != nil {
		return 0, 0, 0
	}
	defer rows.Close()
	var tasks []staleQueuedTask
	for rows.Next() {
		var id, userID, liveRoomID, platformCode, roomURL, quality, format string
		var segmentSeconds, splitSeconds, maxDurationSeconds int
		var createdAt time.Time
		if err := rows.Scan(&id, &userID, &liveRoomID, &platformCode, &roomURL, &quality, &format, &segmentSeconds, &splitSeconds, &maxDurationSeconds, &createdAt); err != nil {
			continue
		}
		tasks = append(tasks, staleQueuedTask{
			id: id, userID: userID, createdAt: createdAt,
			payload: map[string]any{
				"session_id":           id,
				"live_room_id":         liveRoomID,
				"user_id":              userID,
				"platform_code":        platformCode,
				"room_url":             roomURL,
				"stream_quality":       quality,
				"output_format":        format,
				"segment_seconds":      segmentSeconds,
				"split_seconds":        splitSeconds,
				"max_duration_seconds": maxDurationSeconds,
			},
		})
	}
	if err := rows.Err(); err != nil {
		r.Logger.Warn("error iterating stale queued recording tasks", "error", err)
		return 0, 0, 0
	}
	rows.Close()
	return r.recoverQueuedTasks(ctx, "recording", "recording_sessions", queue.QueueRecording, "session_id",
		"failed", "recording session timed out in queue",
		`UPDATE recording_sessions SET status = 'failed', error_message = 'recording session timed out in queue', ended_at = NOW(), ffmpeg_pid = NULL
		 WHERE id = $1::uuid AND status IN ('queued', 'retrying')`,
		tasks)
}

func (r *Runner) cleanupOrphanRecordingTempDirs(ctx context.Context) int {
	store, err := storage.NewLocalStorage(r.Cfg.StorageRoot)
	if err != nil {
		r.Logger.Warn("failed to initialize storage for orphan temp_dir cleanup", "error", err)
		return 0
	}

	cleaned := 0
	rows, err := r.DB.Pool.Query(ctx, `
		SELECT id::text, temp_dir
		FROM recording_sessions
		WHERE status IN ('interrupted', 'failed', 'cancelled')
		  AND updated_at < NOW() - INTERVAL '24 hours'
		  AND temp_dir IS NOT NULL
		  AND temp_dir <> ''
		  AND final_media_file_id IS NULL
		LIMIT 50
	`)
	if err == nil {
		type orphanRec struct {
			id      string
			tempDir string
		}
		var orphans []orphanRec
		for rows.Next() {
			var o orphanRec
			if err := rows.Scan(&o.id, &o.tempDir); err == nil {
				orphans = append(orphans, o)
			}
		}
		if err := rows.Err(); err != nil {
			r.Logger.Warn("iterating orphan recording temp_dirs failed", "error", err)
		}
		rows.Close()

		for _, o := range orphans {
			if err := store.DeleteDir(ctx, o.tempDir); err != nil {
				r.Logger.Warn("failed to clean orphan recording temp_dir", "session_id", o.id, "temp_dir", o.tempDir, "error", err)
				continue
			}
			if _, err := r.DB.Pool.Exec(ctx, `UPDATE recording_sessions SET temp_dir = NULL WHERE id = $1::uuid`, o.id); err != nil {
				r.Logger.Warn("failed to clear orphan recording temp_dir in db", "session_id", o.id, "error", err)
				continue
			}
			cleaned++
		}
	}

	// Also scan disk for unreferenced tmp/rec_<uuid> directories whose DB row was
	// already deleted (e.g. via ClearFinishedRecordings / DeleteRecording) and
	// whose mtime is older than 24 hours.
	tmpRoot := filepath.Join(store.Root, "tmp")
	if entries, readErr := os.ReadDir(tmpRoot); readErr == nil {
		cutoff := time.Now().Add(-24 * time.Hour)
		scanned := 0
		for _, entry := range entries {
			if scanned >= 50 || ctx.Err() != nil {
				break
			}
			name := entry.Name()
			if !entry.IsDir() || !strings.HasPrefix(name, "rec_") {
				continue
			}
			sessionID := strings.TrimPrefix(name, "rec_")
			if _, parseErr := uuid.Parse(sessionID); parseErr != nil {
				continue
			}
			info, statErr := entry.Info()
			if statErr != nil || info.ModTime().After(cutoff) {
				continue
			}
			scanned++
			var activeCount int
			if qErr := r.DB.Pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM recording_sessions
				WHERE id = $1::uuid
				  AND (status IN ('pending', 'queued', 'running', 'retrying') OR updated_at >= NOW() - INTERVAL '24 hours')
			`, sessionID).Scan(&activeCount); qErr != nil || activeCount > 0 {
				continue
			}
			if delErr := store.DeleteDir(ctx, filepath.Join("tmp", name)); delErr == nil {
				cleaned++
			}
		}
	}

	// Clean stale *_concat_*.txt files left behind in recordings/ if media-worker
	// was killed mid-merge before its finally block could remove them.
	recRoot := filepath.Join(store.Root, "recordings")
	if entries, readErr := os.ReadDir(recRoot); readErr == nil {
		concatCutoff := time.Now().Add(-6 * time.Hour)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.Contains(name, "_concat_") || !strings.HasSuffix(name, ".txt") {
				continue
			}
			info, statErr := entry.Info()
			if statErr != nil || info.ModTime().After(concatCutoff) {
				continue
			}
			if remErr := os.Remove(filepath.Join(recRoot, name)); remErr == nil {
				cleaned++
			}
		}
	}

	return cleaned
}

// monitorWorkersAndDisk detects offline recorder/parser/media-worker nodes
// and low local storage disk space, dispatching Telegram system alerts with
// Redis-backed deduplication and recovery tracking.
func (r *Runner) monitorWorkersAndDisk(ctx context.Context) {
	if r.Notifier == nil || r.DB == nil || r.DB.Pool == nil {
		return
	}
	// Run at most once per minute across cycles.
	if r.Queue != nil && r.Queue.RDB != nil {
		ok, err := r.Queue.RDB.SetNX(ctx, "aclex:notify:sys_monitor_tick", "1", 55*time.Second).Result()
		if err == nil && !ok {
			return
		}
	}

	// 1) Worker heartbeat health monitor (recorder, parser, media-worker)
	staleRows, err := r.DB.Pool.Query(ctx, `
		SELECT id, worker_type, COALESCE(hostname, ''), status, last_heartbeat_at
		FROM workers
		WHERE worker_type IN ('recorder', 'parser', 'media-worker')
	`)
	if err == nil {
		type workerRow struct {
			id         string
			workerType string
			hostname   string
			status     string
			lastSeen   time.Time
		}
		var workers []workerRow
		for staleRows.Next() {
			var w workerRow
			if staleRows.Scan(&w.id, &w.workerType, &w.hostname, &w.status, &w.lastSeen) == nil {
				workers = append(workers, w)
			}
		}
		staleRows.Close()

		now := time.Now()
		for _, w := range workers {
			downKey := "aclex:notify:worker_down:" + w.id
			staleAge := now.Sub(w.lastSeen)
			if staleAge > 2*time.Minute && staleAge < 24*time.Hour {
				if w.status != "offline" {
					_, _ = r.DB.Pool.Exec(ctx, `UPDATE workers SET status = 'offline' WHERE id = $1`, w.id)
				}
				shouldAlert := true
				if r.Queue != nil && r.Queue.RDB != nil {
					if ok, sErr := r.Queue.RDB.SetNX(ctx, downKey, "1", 6*time.Hour).Result(); sErr == nil && !ok {
						shouldAlert = false
					}
				}
				if shouldAlert {
					ev := notify.WorkerAlertEvent{
						WorkerID:   w.id,
						WorkerType: w.workerType,
						Hostname:   w.hostname,
						Recovered:  false,
						LastSeen:   w.lastSeen,
					}
					r.Notifier.NotifySystemAlertAdmins(ctx, "", 0, func(c notify.Config) string {
						return notify.FormatWorkerAlert(ev, c.Timezone)
					})
				}
			} else if staleAge <= 2*time.Minute && r.Queue != nil && r.Queue.RDB != nil {
				if removed, dErr := r.Queue.RDB.Del(ctx, downKey).Result(); dErr == nil && removed > 0 {
					ev := notify.WorkerAlertEvent{
						WorkerID:   w.id,
						WorkerType: w.workerType,
						Hostname:   w.hostname,
						Recovered:  true,
						LastSeen:   w.lastSeen,
					}
					r.Notifier.NotifySystemAlertAdmins(ctx, "", 0, func(c notify.Config) string {
						return notify.FormatWorkerAlert(ev, c.Timezone)
					})
				}
			}
		}
	}

	// 2) Local storage disk space monitor
	if strings.TrimSpace(r.Cfg.StorageRoot) == "" {
		return
	}
	stats, err := notify.CheckDiskSpace(r.Cfg.StorageRoot)
	if err != nil || stats.TotalBytes <= 0 {
		return
	}
	users, err := r.Notifier.ListTelegramEnabledUsers(ctx)
	if err != nil || len(users) == 0 {
		return
	}
	for _, u := range users {
		if u.Role != "admin" || !u.Config.NotifySystemAlert {
			continue
		}
		gbThreshold := u.Config.DiskAlertThresholdGB
		pctThreshold := u.Config.DiskAlertThresholdPct
		lowGB := gbThreshold > 0 && stats.FreeBytes < int64(gbThreshold)*1024*1024*1024
		highPct := pctThreshold > 0 && stats.UsedPct >= float64(pctThreshold)
		if !lowGB && !highPct {
			continue
		}
		dedupeKey := "disk_low"
		ev := notify.DiskAlertEvent{
			StoragePath: r.Cfg.StorageRoot,
			Stats:       stats,
			ThresholdGB: gbThreshold,
			ThresholdPc: pctThreshold,
		}
		r.Notifier.NotifySystemAlertAdmins(ctx, dedupeKey, 6*time.Hour, func(c notify.Config) string {
			return notify.FormatDiskAlert(ev, c.Timezone)
		})
		break
	}
}

// checkScheduledCookies periodically validates active platform cookies via the
// parser service and pushes Telegram alerts when a platform cookie expires.
func (r *Runner) checkScheduledCookies(parentCtx context.Context) {
	if r.Notifier == nil || r.DB == nil || r.DB.Pool == nil || strings.TrimSpace(r.Cfg.ParserServiceURL) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parentCtx, 90*time.Second)
	defer cancel()

	users, err := r.Notifier.ListTelegramEnabledUsers(ctx)
	if err != nil || len(users) == 0 {
		return
	}
	for _, u := range users {
		if !u.Config.NotifyCookieExpired || u.Config.CookieCheckIntervalHrs <= 0 {
			continue
		}
		if r.Queue != nil && r.Queue.RDB != nil {
			lockKey := "aclex:notify:cookie_sweep:" + u.UserID
			ttl := time.Duration(u.Config.CookieCheckIntervalHrs) * time.Hour
			ok, lErr := r.Queue.RDB.SetNX(ctx, lockKey, "1", ttl).Result()
			if lErr == nil && !ok {
				continue
			}
		}

		rows, qErr := r.DB.Pool.Query(ctx, `
			SELECT DISTINCT p.code
			FROM platforms p
			JOIN platform_credentials pc ON pc.platform_id = p.id
			WHERE pc.user_id = $1::uuid AND pc.is_active = TRUE AND p.enabled = TRUE
			ORDER BY p.code ASC
		`, u.UserID)
		if qErr != nil {
			continue
		}
		var codes []string
		for rows.Next() {
			var code string
			if rows.Scan(&code) == nil && code != "" {
				codes = append(codes, code)
			}
		}
		rows.Close()

		for _, code := range codes {
			if ctx.Err() != nil {
				return
			}
			healthURL := strings.TrimRight(r.Cfg.ParserServiceURL, "/") + "/internal/platforms/" + url.PathEscape(code) + "/health?user_id=" + url.QueryEscape(u.UserID)
			req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
			if rErr != nil {
				continue
			}
			req.Header.Set("X-Internal-Token", r.Cfg.InternalServiceToken)
			resp, dErr := r.HTTPClient.Do(req)
			if dErr != nil {
				continue
			}
			var h struct {
				Healthy      bool   `json:"healthy"`
				CookieStatus string `json:"cookie_status"`
				Account      string `json:"account"`
				Error        string `json:"error"`
			}
			decErr := json.NewDecoder(resp.Body).Decode(&h)
			_ = resp.Body.Close()
			if decErr != nil || resp.StatusCode >= 500 {
				continue
			}

			cs := strings.ToLower(strings.TrimSpace(h.CookieStatus))
			status := "healthy"
			var errPtr, accPtr *string
			if acc := strings.TrimSpace(h.Account); acc != "" {
				accPtr = &acc
			}
			if !h.Healthy {
				status = "degraded"
				if em := strings.TrimSpace(h.Error); em != "" {
					errPtr = &em
				}
			}
			_, _ = r.DB.Pool.Exec(ctx, `
				UPDATE platforms SET health_status = $2, last_health_check_at = NOW(), last_error = $3, cookie_account = COALESCE($4, cookie_account) WHERE code = $1
			`, code, status, errPtr, accPtr)

			if h.Healthy {
				r.Notifier.ClearCookieExpiredCooldown(ctx, u.UserID, code)
			} else if cs == "expired" || cs == "invalid_format" || (cs == "missing" && notify.IsPlatformCookieRequired(code)) || notify.IsCookieErrorText(h.Error) {
				r.Notifier.NotifyCookieExpired(u.UserID, notify.CookieExpiredEvent{
					PlatformCode: code,
					Account:      strings.TrimSpace(h.Account),
					Reason:       strings.TrimSpace(h.Error),
					Source:       "定时 Cookie 巡检",
					ForceAlert:   cs == "expired" || cs == "invalid_format",
				})
			}
		}
	}
}

// roomWithinScheduleWindow checks optional record_rules.schedule_start / schedule_end (HH:MM).
// When unset or invalid, monitoring runs 24/7 (returns true).
func roomWithinScheduleWindow(rulesRaw json.RawMessage, tz string, now time.Time) bool {
	if len(rulesRaw) == 0 {
		return true
	}
	var rules map[string]any
	if json.Unmarshal(rulesRaw, &rules) != nil || rules == nil {
		return true
	}
	startStr, _ := rules["schedule_start"].(string)
	endStr, _ := rules["schedule_end"].(string)
	startStr = strings.TrimSpace(startStr)
	endStr = strings.TrimSpace(endStr)
	if startStr == "" || endStr == "" {
		return true
	}
	parseHM := func(s string) (int, bool) {
		parts := strings.Split(s, ":")
		if len(parts) != 2 {
			return 0, false
		}
		h, e1 := strconv.Atoi(parts[0])
		m, e2 := strconv.Atoi(parts[1])
		if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			return 0, false
		}
		return h*60 + m, true
	}
	sMins, ok1 := parseHM(startStr)
	eMins, ok2 := parseHM(endStr)
	if !ok1 || !ok2 || sMins == eMins {
		return true
	}
	if strings.TrimSpace(tz) == "" {
		tz = notify.DefaultTimezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	localNow := now.In(loc)
	curMins := localNow.Hour()*60 + localNow.Minute()
	if sMins < eMins {
		return curMins >= sMins && curMins < eMins
	}
	return curMins >= sMins || curMins < eMins
}

// pruneLiveMonitorTasks deletes historical live_monitor_tasks rows older than
// 3 days in bounded batches so the table cannot grow without bound.
func (r *Runner) pruneLiveMonitorTasks(ctx context.Context) {
	if r.DB == nil || r.DB.Pool == nil {
		return
	}
	if r.Queue != nil && r.Queue.RDB != nil {
		ok, err := r.Queue.RDB.SetNX(ctx, "aclex:scheduler:prune_monitor_tasks", "1", time.Hour).Result()
		if err == nil && !ok {
			return
		}
	}
	tag, err := r.DB.Pool.Exec(ctx, `
		DELETE FROM live_monitor_tasks
		WHERE id IN (
			SELECT id FROM live_monitor_tasks
			WHERE checked_at < NOW() - INTERVAL '3 days'
			ORDER BY checked_at ASC
			LIMIT 5000
		)
	`)
	if err != nil {
		r.Logger.Warn("failed to prune old live_monitor_tasks", "error", err)
		return
	}
	if tag.RowsAffected() > 0 {
		r.Logger.Info("pruned old live_monitor_tasks", "deleted", tag.RowsAffected())
	}
}

// cleanupOldSyncedLocalFiles removes local copies of media files that have been
// successfully synced to remote storage for longer than the user's configured
// auto_clean_synced_days (> 0). Disabled by default (0).
func (r *Runner) cleanupOldSyncedLocalFiles(ctx context.Context) {
	if r.DB == nil || r.DB.Pool == nil || strings.TrimSpace(r.Cfg.StorageRoot) == "" {
		return
	}
	if r.Queue != nil && r.Queue.RDB != nil {
		ok, err := r.Queue.RDB.SetNX(ctx, "aclex:scheduler:cleanup_synced_local", "1", 6*time.Hour).Result()
		if err == nil && !ok {
			return
		}
	}
	store, err := storage.NewLocalStorage(r.Cfg.StorageRoot)
	if err != nil {
		return
	}
	uRows, err := r.DB.Pool.Query(ctx, `
		SELECT user_id::text, (preferences->>'auto_clean_synced_days')::int
		FROM user_settings
		WHERE preferences->>'auto_clean_synced_days' ~ '^[0-9]{1,4}$'
		  AND (preferences->>'auto_clean_synced_days')::int > 0
	`)
	if err != nil {
		return
	}
	type cleanPolicy struct {
		userID string
		days   int
	}
	var policies []cleanPolicy
	for uRows.Next() {
		var p cleanPolicy
		if uRows.Scan(&p.userID, &p.days) == nil && p.days > 0 {
			policies = append(policies, p)
		}
	}
	uRows.Close()

	cleaned := 0
	for _, pol := range policies {
		rows, qErr := r.DB.Pool.Query(ctx, `
			SELECT id::text, storage_path, file_size_bytes, COALESCE(metadata->'upload'->>'provider', 'openlist')
			FROM media_files
			WHERE user_id = $1::uuid
			  AND upload_status = 'synced'
			  AND storage_backend = 'local'
			  AND updated_at < NOW() - make_interval(days => $2::int)
			LIMIT 50
		`, pol.userID, pol.days)
		if qErr != nil {
			continue
		}
		type item struct {
			id, path, provider string
			size               int64
		}
		var items []item
		for rows.Next() {
			var it item
			if rows.Scan(&it.id, &it.path, &it.size, &it.provider) == nil {
				items = append(items, it)
			}
		}
		rows.Close()

		for _, it := range items {
			if it.path == "" {
				continue
			}
			var refs int
			if r.DB.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM media_files WHERE id <> $1::uuid AND (storage_path = $2 OR cover_path = $2)`, it.id, it.path).Scan(&refs) == nil && refs == 0 {
				_ = store.Delete(ctx, it.path)
			}
			backend := strings.ToLower(strings.TrimSpace(it.provider))
			if backend != "openlist" && backend != "r2" && backend != "s3" {
				backend = "openlist"
			}
			if _, updErr := r.DB.Pool.Exec(ctx, `
				UPDATE media_files SET storage_backend = $2, updated_at = NOW() WHERE id = $1::uuid AND storage_backend = 'local'
			`, it.id, backend); updErr == nil {
				if it.size > 0 {
					_, _ = r.DB.Pool.Exec(ctx, `UPDATE users SET used_storage_bytes = GREATEST(0, used_storage_bytes - $2) WHERE id = $1::uuid`, pol.userID, it.size)
				}
				cleaned++
			}
		}
	}
	if cleaned > 0 {
		r.Logger.Info("cleaned expired synced local media copies", "count", cleaned)
	}
}

