package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/security"
	"github.com/redis/go-redis/v9"
)

type RecordingJob struct {
	SessionID          string `json:"session_id"`
	LiveRoomID         string `json:"live_room_id"`
	UserID             string `json:"user_id"`
	PlatformCode       string `json:"platform_code"`
	RoomURL            string `json:"room_url"`
	StreamQuality      string `json:"stream_quality"`
	OutputFormat       string `json:"output_format"`
	SegmentSeconds     int    `json:"segment_seconds"`
	SplitSeconds       int    `json:"split_seconds"`
	MaxDurationSeconds int    `json:"max_duration_seconds"`
}

type StreamInfoResponse struct {
	IsLive       bool              `json:"is_live"`
	Title        string            `json:"title"`
	StreamerName string            `json:"streamer_name"`
	StreamURL    string            `json:"stream_url"`
	Headers      map[string]string `json:"headers"`
	Error        string            `json:"error,omitempty"`
	Detail       string            `json:"detail,omitempty"`
}

// boundedBuffer keeps only the tail bytes of FFmpeg stderr to prevent unbounded memory growth.
type boundedBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newBoundedBuffer(max int) *boundedBuffer {
	return &boundedBuffer{max: max}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = b.buf[len(b.buf)-b.max:]
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

type Manager struct {
	Cfg            *config.Config
	DB             *database.DB
	Queue          *queue.Client
	Logger         *slog.Logger
	HTTPClient     *http.Client
	WorkerID       string
	activeCount    atomic.Int32
	runningCount   atomic.Int32
	maxConcurrency atomic.Int32
	wg             sync.WaitGroup
}

func NewManager(cfg *config.Config, db *database.DB, q *queue.Client, logger *slog.Logger) *Manager {
	host, _ := os.Hostname()
	concurrency := cfg.RecorderConcurrency
	if concurrency < 0 {
		concurrency = 3
	}
	m := &Manager{
		Cfg:        cfg,
		DB:         db,
		Queue:      q,
		Logger:     logger,
		HTTPClient: &http.Client{Timeout: 95 * time.Second},
		WorkerID:   "recorder-" + host,
	}
	if concurrency >= 0 && concurrency <= 1024 {
		m.maxConcurrency.Store(int32(concurrency))
	} else {
		m.maxConcurrency.Store(1024)
	}
	return m
}

func (m *Manager) Start(ctx context.Context) {
	m.Logger.Info("Aclex Recorder Worker started", "worker_id", m.WorkerID, "max_concurrency", m.maxConcurrency.Load())
	go m.heartbeatLoop(ctx)

	for {
		if ctx.Err() != nil {
			m.Logger.Info("waiting for active recording sessions to finalize")
			m.wg.Wait()
			return
		}
		// Reserve a concurrency slot atomically BEFORE dequeuing. The old
		// check-then-spawn flow let this loop dequeue unbounded jobs while
		// spawned goroutines had not yet incremented activeCount.
		if !m.tryAcquireSlot() {
			select {
			case <-ctx.Done():
				m.Logger.Info("waiting for active recording sessions to finalize")
				m.wg.Wait()
				return
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		raw, err := m.Queue.Dequeue(ctx, queue.QueueRecording, 5*time.Second)
		if err != nil {
			m.releaseSlot()
			if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
				m.Logger.Warn("recording queue dequeue error, backing off", "error", err)
				select {
				case <-ctx.Done():
				case <-time.After(1 * time.Second):
				}
			}
			continue
		}
		var job RecordingJob
		if err := json.Unmarshal(raw, &job); err != nil {
			m.releaseSlot()
			m.Logger.Error("invalid recording job payload", "error", err)
			continue
		}
		m.wg.Add(1)
		m.runningCount.Add(1)
		go func(j RecordingJob) {
			defer m.wg.Done()
			defer m.runningCount.Add(-1)
			defer m.releaseSlot()
			m.handleRecording(ctx, j)
		}(job)
	}
}

// tryAcquireSlot atomically reserves one recording slot. A limit of 0
// means unlimited (existing configuration semantics). The slot must be
// returned with releaseSlot exactly once.
func (m *Manager) tryAcquireSlot() bool {
	for {
		limit := m.maxConcurrency.Load()
		active := m.activeCount.Load()
		if limit > 0 && active >= limit {
			return false
		}
		if m.activeCount.CompareAndSwap(active, active+1) {
			return true
		}
	}
}

func (m *Manager) releaseSlot() {
	m.activeCount.Add(-1)
}

func (m *Manager) heartbeatLoop(ctx context.Context) {
	host, _ := os.Hostname()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	send := func() {
		var dbLimit int
		if err := m.DB.Pool.QueryRow(ctx, `
			SELECT us.max_concurrent_recordings
			FROM user_settings us
			JOIN users u ON u.id = us.user_id
			ORDER BY (u.role = 'admin') DESC, us.updated_at DESC
			LIMIT 1
		`).Scan(&dbLimit); err == nil && dbLimit >= 0 {
			if dbLimit > 1024 {
				dbLimit = 1024
			}
			m.maxConcurrency.Store(int32(dbLimit))
		}
		_, _ = m.DB.Pool.Exec(ctx, `
			INSERT INTO workers (id, worker_type, hostname, version, status, active_tasks, max_concurrency, capabilities, last_heartbeat_at)
			VALUES ($1, 'recorder', $2, $3, 'online', $4, $5, '{"ffmpeg":true,"segmented":true,"auto_reconnect":true}'::jsonb, NOW())
			ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, status = 'online', active_tasks = EXCLUDED.active_tasks, max_concurrency = EXCLUDED.max_concurrency, last_heartbeat_at = NOW()
		`, m.WorkerID, host, m.Cfg.AppVersion, int(m.runningCount.Load()), int(m.maxConcurrency.Load()))
	}
	send()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

func (m *Manager) fetchLiveStream(ctx context.Context, job RecordingJob) (*StreamInfoResponse, error) {
	body, _ := json.Marshal(map[string]any{
		"platform_code": job.PlatformCode,
		"room_url":      job.RoomURL,
		"quality":       job.StreamQuality,
		"user_id":       job.UserID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Cfg.ParserServiceURL+"/internal/live/stream", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", m.Cfg.InternalServiceToken)

	resp, err := m.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	var out StreamInfoResponse
	if err := json.Unmarshal(rawBody, &out); err != nil {
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("parser HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))
		}
		return nil, fmt.Errorf("invalid parser JSON response: %w", err)
	}
	if resp.StatusCode >= 400 {
		msg := out.Error
		if msg == "" {
			msg = out.Detail
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("parser error: %s", msg)
	}
	return &out, nil
}

func formatFFmpegHeaders(headers map[string]string) string {
	if len(headers) == 0 {
		return ""
	}
	var sb strings.Builder
	for k, v := range headers {
		kClean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(k), "\r", ""), "\n", "")
		vClean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(v), "\r", ""), "\n", "")
		if kClean == "" || vClean == "" || strings.Contains(kClean, ":") {
			continue
		}
		sb.WriteString(kClean)
		sb.WriteString(": ")
		sb.WriteString(vClean)
		sb.WriteString("\r\n")
	}
	return sb.String()
}

// ffmpegReconnectArgs returns HTTP reconnect options for a stream URL.
//
// -reconnect_streamed is only for streamed HTTP bodies (e.g. Douyin FLV):
// it tells ffmpeg the connection may drop mid-stream and to resume with a
// Range request. For HLS (.m3u8) each segment is a complete file, so the
// normal EOF at a segment's end is misread as a dropped stream; ffmpeg
// then loops "Will reconnect at <offset>, error=End of file" forever and
// records 0 bytes (observed with Twitch on ffmpeg 9.1). HLS keeps plain
// -reconnect, which still retries genuinely failed segment requests.
func ffmpegReconnectArgs(streamURL string) []string {
	lower := strings.ToLower(strings.TrimSpace(streamURL))
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return nil
	}
	path := lower
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if strings.HasSuffix(path, ".m3u8") {
		// -extension_picky 0: some LLHLS playlists use segment extensions
		// ffmpeg rejects by default (.pts).
		// -http_persistent 0: avoids FFmpeg 9.1 libavformat/hls.c
		// assertion crash (v->input == NULL) when a persistent keepalive
		// connection fails mid-reload or hits a 404 segment/init section.
		return []string{
			"-reconnect", "1",
			"-reconnect_on_network_error", "1",
			"-reconnect_on_http_error", "5xx,429",
			"-reconnect_delay_max", "5",
			"-http_persistent", "0",
			"-extension_picky", "0",
		}
	}
	return []string{
		"-reconnect", "1",
		"-reconnect_streamed", "1",
		"-reconnect_on_network_error", "1",
		"-reconnect_on_http_error", "5xx,429",
		"-reconnect_delay_max", "5",
	}
}

// sleepOrStop waits for d while polling stop control every second so user stop
// requests during backoff/reconnect sleeps take effect immediately.
func (m *Manager) sleepOrStop(ctx context.Context, sessionID string, d time.Duration) (stoppedByUser, stoppedByShutdown bool) {
	deadline := time.Now().Add(d)
	for {
		if ctx.Err() != nil {
			return false, true
		}
		if m.Queue.GetTaskControl(ctx, sessionID) == "stop" {
			return true, false
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return false, false
		}
		step := time.Second
		if rem < step {
			step = rem
		}
		select {
		case <-ctx.Done():
			return false, true
		case <-time.After(step):
		}
	}
}

func (m *Manager) handleRecording(ctx context.Context, job RecordingJob) {
	if _, err := uuid.Parse(job.SessionID); err != nil {
		m.Logger.Error("ignoring recording job with invalid session_id", "session_id", job.SessionID, "error", err)
		return
	}
	// The concurrency slot is reserved by Start before dequeue and
	// released when this function returns; do not count again here.
	defer m.Queue.ClearTaskControl(context.Background(), job.SessionID)

	// Check if already stopped while waiting in queue before touching DB or disk
	if m.Queue.GetTaskControl(ctx, job.SessionID) == "stop" {
		m.Queue.ClearTaskControl(ctx, job.SessionID)
		m.Logger.Info("recording session cancelled before start", "session_id", job.SessionID)
		return
	}

	tempDir := filepath.Join(m.Cfg.StorageRoot, "tmp", "rec_"+job.SessionID)

	// Atomically claim the session BEFORE touching the temp directory.
	// Only a not-yet-started session can be claimed, so a duplicate
	// delivery of the same job loses here and returns without running a
	// second ffmpeg into (or deleting) the winner's temp directory.
	cmdTag, err := m.DB.Pool.Exec(ctx, `
		UPDATE recording_sessions SET status = 'running', worker_id = $2, temp_dir = $3, started_at = NOW()
		WHERE id = $1::uuid AND status IN ('pending', 'queued', 'retrying')
	`, job.SessionID, m.WorkerID, tempDir)
	if err != nil || cmdTag.RowsAffected() == 0 {
		m.Logger.Warn("aborting recording start because session could not be claimed (duplicate delivery or already finished)", "session_id", job.SessionID, "error", err)
		return
	}

	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		m.failSession(context.Background(), job.SessionID, job.UserID, "failed to create temp recording directory: "+err.Error())
		return
	}
	if free := diskFreeBytes(tempDir); free >= 0 && free < minRecordingFreeBytes {
		m.failSession(context.Background(), job.SessionID, job.UserID,
			fmt.Sprintf("insufficient disk space to start recording: free %d MB", free/(1024*1024)))
		return
	}
	m.Logger.Info("recording session started", "session_id", job.SessionID, "platform", job.PlatformCode)
	handedOff := false
	defer func() {
		if !handedOff {
			_ = os.RemoveAll(tempDir)
		}
	}()

	const maxConsecutiveFailures = 5
	const maxTotalParts = 50
	consecutiveFailures := 0
	offlineConfirmations := 0
	partIndex := 0
	totalReconnects := 0
	startedAt := time.Now()
	chunkStartedAt := startedAt
	var rolledBytes int64
	rolledChunks := 0
	stoppedByUser := false
	stoppedByShutdown := false
	notifiedStart := false
	lastStreamTitle := ""
	lastFFmpegErr := ""
	lastParserErr := ""
	if job.SegmentSeconds < 60 {
		job.SegmentSeconds = 1800
	}
	if job.SplitSeconds < 0 {
		job.SplitSeconds = 0
	} else if job.SplitSeconds > 86400 {
		job.SplitSeconds = 86400
	}
	ffmpegSegSec, segmentsPerSplit := computeSegmentPlan(job.SegmentSeconds, job.SplitSeconds)

	for consecutiveFailures <= maxConsecutiveFailures && partIndex < maxTotalParts {
		if ctx.Err() != nil {
			stoppedByShutdown = true
			break
		}
		if m.Queue.GetTaskControl(ctx, job.SessionID) == "stop" {
			stoppedByUser = true
			break
		}

		capturedSoFar := rolledBytes + calcDirSize(tempDir)
		streamInfo, err := m.fetchLiveStream(ctx, job)
		if err != nil {
			if ctx.Err() != nil {
				stoppedByShutdown = true
				break
			}
			lastParserErr = err.Error()
			// Retry transient parser errors even before the first segment (up to 3 times)
			// so a single TLS/read hiccup does not fail recording immediately.
			maxBeforeData := 2
			if capturedSoFar == 0 && consecutiveFailures >= maxBeforeData {
				m.failSession(context.Background(), job.SessionID, job.UserID, err.Error())
				return
			}
			m.Logger.Warn("transient live stream fetch error, retrying", "session_id", job.SessionID, "consecutive_failures", consecutiveFailures, "error", security.RedactText(err.Error()))
			consecutiveFailures++
			backoff := time.Duration(3+consecutiveFailures*2) * time.Second
			if backoff > 12*time.Second {
				backoff = 12 * time.Second
			}
			stoppedByUser, stoppedByShutdown = m.sleepOrStop(ctx, job.SessionID, backoff)
			if stoppedByUser || stoppedByShutdown {
				break
			}
			continue
		}
		// Parser HTTP 200 with a transient error (e.g. upstream timeout or
		// playlist fetch failure where is_live=true but stream_url is empty)
		// must be retried instead of misclassifying the streamer as offline.
		if (!streamInfo.IsLive || streamInfo.StreamURL == "") && strings.TrimSpace(streamInfo.Error) != "" {
			lastParserErr = strings.TrimSpace(streamInfo.Error)
			isNonTransient := strings.Contains(lastParserErr, "收费直播") ||
				strings.Contains(lastParserErr, "非公开状态") ||
				strings.Contains(lastParserErr, "私人秀") ||
				strings.Contains(lastParserErr, "不存在") ||
				strings.Contains(lastParserErr, "安全策略拦截") ||
				strings.Contains(lastParserErr, "Spy") ||
				strings.Contains(lastParserErr, "spyOn")
			if isNonTransient {
				if capturedSoFar == 0 {
					m.failSession(context.Background(), job.SessionID, job.UserID, lastParserErr)
					return
				}
				m.Logger.Info("stream entered non-public state mid-recording, finalizing captured segments", "session_id", job.SessionID, "reason", lastParserErr)
				break
			}
			maxBeforeData := 2
			if capturedSoFar == 0 && consecutiveFailures >= maxBeforeData {
				m.failSession(context.Background(), job.SessionID, job.UserID, lastParserErr)
				return
			}
			m.Logger.Warn("transient parser error during live fetch, retrying", "session_id", job.SessionID, "consecutive_failures", consecutiveFailures, "error", security.RedactText(lastParserErr))
			consecutiveFailures++
			backoff := time.Duration(3+consecutiveFailures*2) * time.Second
			if backoff > 12*time.Second {
				backoff = 12 * time.Second
			}
			stoppedByUser, stoppedByShutdown = m.sleepOrStop(ctx, job.SessionID, backoff)
			if stoppedByUser || stoppedByShutdown {
				break
			}
			continue
		}
		if !streamInfo.IsLive || streamInfo.StreamURL == "" {
			// When we have already captured media data, require 2 consecutive offline checks
			// separated by 8 seconds before declaring the stream ended. This prevents brief
			// platform API/CDN glitches from interrupting live recordings prematurely.
			if capturedSoFar > 0 && offlineConfirmations == 0 {
				offlineConfirmations++
				m.Logger.Info("stream reported offline mid-recording, rechecking once in 8s to confirm", "session_id", job.SessionID)
				stoppedByUser, stoppedByShutdown = m.sleepOrStop(ctx, job.SessionID, 8*time.Second)
				if stoppedByUser || stoppedByShutdown {
					break
				}
				continue
			}
			if !streamInfo.IsLive && streamInfo.Error == "" && job.LiveRoomID != "" {
				_, _ = m.DB.Pool.Exec(context.Background(), `
					UPDATE live_rooms
					SET live_status = 'offline',
					    last_checked_at = NOW(),
					    next_check_at = GREATEST(
					        COALESCE(next_check_at, NOW()),
					        NOW() + make_interval(secs => GREATEST(check_interval_seconds, 15))
					    ),
					    updated_at = NOW()
					WHERE id = $1::uuid
				`, job.LiveRoomID)
				_ = m.Queue.PublishEvent(context.Background(), queue.TaskEvent{
					UserID:    job.UserID,
					TaskType:  "live_monitor",
					TaskID:    job.LiveRoomID,
					EventType: "status_change",
					Status:    "offline",
				})
			}
			if capturedSoFar == 0 {
				reason := "stream is offline or stream URL unavailable"
				if lastParserErr != "" {
					reason = lastParserErr
				}
				m.failSession(context.Background(), job.SessionID, job.UserID, reason)
				return
			}
			// Stream ended naturally after recording started
			break
		}
		offlineConfirmations = 0

		if _, err := security.ValidateExternalURL(ctx, streamInfo.StreamURL, m.Cfg.AllowPrivateNetworkURLs); err != nil {
			if capturedSoFar == 0 {
				m.failSession(context.Background(), job.SessionID, job.UserID, "stream URL blocked by SSRF policy")
				return
			}
			m.Logger.Warn("reconnect stream URL blocked by SSRF policy, finalizing captured segments", "session_id", job.SessionID, "part_index", partIndex)
			break
		}

		// Check stop signal once more right after fetchLiveStream returns before spawning ffmpeg.
		if m.Queue.GetTaskControl(ctx, job.SessionID) == "stop" {
			stoppedByUser = true
			break
		}

		if streamInfo.Title != "" {
			lastStreamTitle = streamInfo.Title
		}

		_, _ = m.DB.Pool.Exec(ctx, `
			UPDATE recording_sessions SET stream_title = COALESCE(NULLIF($2, ''), stream_title), reconnect_count = $3
			WHERE id = $1::uuid
		`, job.SessionID, streamInfo.Title, totalReconnects)

		segmentPattern := filepath.Join(tempDir, fmt.Sprintf("part_%03d_%%04d.ts", partIndex))
		segmentListPath := ""
		args := []string{
			"-hide_banner", "-loglevel", "warning",
		}
		lowerStreamURL := strings.ToLower(strings.TrimSpace(streamInfo.StreamURL))
		isHTTPStream := strings.HasPrefix(lowerStreamURL, "http://") || strings.HasPrefix(lowerStreamURL, "https://")
		args = append(args, ffmpegReconnectArgs(streamInfo.StreamURL)...)
		args = append(args, "-rw_timeout", "30000000")
		if isHTTPStream {
			if hdrs := formatFFmpegHeaders(streamInfo.Headers); hdrs != "" {
				args = append(args, "-headers", hdrs)
			}
		}
		// Defense in depth: the stream URL is SSRF-validated before launch, but a
		// playlist/redirect could still point ffmpeg at file:// or other local
		// protocols. Whitelist only what HTTP(S)/HLS recording needs (crypto is
		// required for HLS AES-128 key fetching; tcp/tls underpin http/https).
		args = append(args, "-protocol_whitelist", "http,https,tcp,tls,crypto")
		args = append(args,
			"-i", streamInfo.StreamURL,
			"-c", "copy",
			"-f", "segment",
			"-segment_time", strconv.Itoa(ffmpegSegSec),
			"-reset_timestamps", "1",
		)
		if segmentsPerSplit > 0 {
			segmentListPath = filepath.Join(tempDir, fmt.Sprintf("part_%03d.list", partIndex))
			args = append(args,
				"-segment_list", segmentListPath,
				"-segment_list_type", "flat",
				"-segment_list_flags", "+live",
			)
		}
		args = append(args, segmentPattern)

		runStartedAt := time.Now()
		beforeRunSize := rolledBytes + calcDirSize(tempDir)
		recCtx, cancelRec := context.WithCancel(context.Background())
		cmd := exec.CommandContext(recCtx, "ffmpeg", args...)
		stderrBuf := newBoundedBuffer(4096)
		cmd.Stderr = stderrBuf
		if err := cmd.Start(); err != nil {
			cancelRec()
			if beforeRunSize == 0 {
				m.failSession(context.Background(), job.SessionID, job.UserID, "failed to launch ffmpeg: "+err.Error())
				return
			}
			m.Logger.Warn("failed to relaunch ffmpeg during reconnect, finalizing captured segments", "session_id", job.SessionID, "part_index", partIndex, "error", err)
			break
		}

		_, _ = m.DB.Pool.Exec(ctx, `UPDATE recording_sessions SET ffmpeg_pid = $2 WHERE id = $1::uuid`, job.SessionID, cmd.Process.Pid)

		if !notifiedStart {
			notifiedStart = true
			sName := strings.TrimSpace(streamInfo.StreamerName)
			sTitle := strings.TrimSpace(streamInfo.Title)
			triggerMode := "auto"
			var dbName, dbMode *string
			if m.DB != nil {
				_ = m.DB.Pool.QueryRow(ctx, `
					SELECT lr.streamer_name, rs.trigger_mode
					FROM recording_sessions rs
					LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
					WHERE rs.id = $1::uuid
				`, job.SessionID).Scan(&dbName, &dbMode)
				if sName == "" && dbName != nil {
					sName = strings.TrimSpace(*dbName)
				}
				if dbMode != nil && strings.TrimSpace(*dbMode) != "" {
					triggerMode = strings.TrimSpace(*dbMode)
				}
			}
			m.postRecorderNotification(map[string]any{
				"event_type":    "recording_started",
				"user_id":       job.UserID,
				"session_id":    job.SessionID,
				"streamer_name": sName,
				"platform_code": job.PlatformCode,
				"stream_title":  sTitle,
				"trigger_mode":  triggerMode,
			})
		}

		doneCh := make(chan error, 1)
		go func() { doneCh <- cmd.Wait() }()

		stopTicker := time.NewTicker(1 * time.Second)
		monitorTicker := time.NewTicker(5 * time.Second)
		lastDirSize := beforeRunSize
		stallTicks := 0
	waitLoop:
		for {
			select {
			case waitErr := <-doneCh:
				if waitErr != nil && !stoppedByUser && !stoppedByShutdown {
					stderrText := security.RedactText(stderrBuf.String())
					lastFFmpegErr = fmt.Sprintf("ffmpeg exited (%v): %s", waitErr, stderrText)
					m.Logger.Warn("ffmpeg exited unexpectedly", "session_id", job.SessionID, "part_index", partIndex, "error", waitErr, "stderr", stderrText)
				}
				break waitLoop
			case <-stopTicker.C:
				if m.Queue.GetTaskControl(ctx, job.SessionID) == "stop" {
					stoppedByUser = true
					_ = cmd.Process.Signal(syscall.SIGINT)
					select {
					case <-doneCh:
					case <-time.After(3 * time.Second):
						cancelRec()
						<-doneCh
					}
					break waitLoop
				}
			case <-monitorTicker.C:
				if m.Queue.GetTaskControl(ctx, job.SessionID) == "stop" {
					stoppedByUser = true
					_ = cmd.Process.Signal(syscall.SIGINT)
					select {
					case <-doneCh:
					case <-time.After(3 * time.Second):
						cancelRec()
						<-doneCh
					}
					break waitLoop
				}
				if segmentsPerSplit > 0 {
					closed := listClosedSegments(tempDir, partIndex, segmentListPath)
					if shouldFlushRolledChunk(len(closed), segmentsPerSplit, job.SplitSeconds, ffmpegSegSec, time.Since(chunkStartedAt)) {
						toFlush := closed
						if len(toFlush) > segmentsPerSplit && time.Since(chunkStartedAt) < time.Duration(job.SplitSeconds)*time.Second {
							toFlush = toFlush[:segmentsPerSplit]
						}
						if flushedBytes, ok := m.flushRolledChunk(job, toFlush, lastStreamTitle, chunkStartedAt); ok {
							rolledBytes += flushedBytes
							rolledChunks++
							chunkStartedAt = time.Now()
						}
					}
				}
				dirSize := rolledBytes + calcDirSize(tempDir)
				if dirSize > lastDirSize {
					lastDirSize = dirSize
					stallTicks = 0
				} else {
					stallTicks++
					if stallTicks >= 24 {
						m.Logger.Warn("recording stalled with no file growth for 120s, terminating ffmpeg to reconnect", "session_id", job.SessionID, "dir_size", dirSize)
						_ = cmd.Process.Signal(syscall.SIGINT)
						select {
						case <-doneCh:
						case <-time.After(3 * time.Second):
							cancelRec()
							<-doneCh
						}
						break waitLoop
					}
				}
				dur := int(time.Since(startedAt).Seconds())
				_, _ = m.DB.Pool.Exec(ctx, `
					UPDATE recording_sessions SET duration_seconds = $2, file_size_bytes = $3 WHERE id = $1::uuid
				`, job.SessionID, dur, dirSize)
				_ = m.Queue.PublishEvent(ctx, queue.TaskEvent{
					UserID:    job.UserID,
					TaskType:  "recording",
					TaskID:    job.SessionID,
					EventType: "progress",
					Status:    "running",
					Payload:   map[string]any{"duration_seconds": dur, "file_size_bytes": dirSize},
				})
				if job.MaxDurationSeconds > 0 && dur >= job.MaxDurationSeconds {
					m.Logger.Info("recording reached configured max duration, finalizing", "session_id", job.SessionID, "duration_seconds", dur, "max_duration_seconds", job.MaxDurationSeconds)
					stoppedByUser = true
					_ = cmd.Process.Signal(syscall.SIGINT)
					select {
					case <-doneCh:
					case <-time.After(3 * time.Second):
						cancelRec()
						<-doneCh
					}
					break waitLoop
				}
			case <-ctx.Done():
				stoppedByShutdown = true
				_ = cmd.Process.Signal(syscall.SIGINT)
				select {
				case <-doneCh:
				case <-time.After(5 * time.Second):
					cancelRec()
					<-doneCh
				}
				break waitLoop
			}
		}
		stopTicker.Stop()
		monitorTicker.Stop()
		cancelRec()
		clearPidCtx, clearPidCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = m.DB.Pool.Exec(clearPidCtx, `UPDATE recording_sessions SET ffmpeg_pid = NULL WHERE id = $1::uuid`, job.SessionID)
		clearPidCancel()

		if !stoppedByUser && m.Queue.GetTaskControl(ctx, job.SessionID) == "stop" {
			stoppedByUser = true
		}
		if stoppedByUser || stoppedByShutdown {
			break
		}
		if strings.Contains(lastFFmpegErr, "No space left on device") {
			m.Logger.Error("disk full during recording, finalizing captured segments without retry", "session_id", job.SessionID)
			break
		}
		if free := diskFreeBytes(tempDir); free >= 0 && free < minRecordingFreeBytes && (rolledBytes+calcDirSize(tempDir)) > 0 {
			m.Logger.Error("disk space low during recording, finalizing captured segments", "session_id", job.SessionID, "free_bytes", free)
			break
		}

		// Reset consecutive failure count whenever this run captured meaningful data
		// so long recordings survive intermittent CDN drops.
		afterRunSize := rolledBytes + calcDirSize(tempDir)
		if afterRunSize > beforeRunSize+32768 || time.Since(runStartedAt) >= 30*time.Second {
			consecutiveFailures = 0
		} else {
			consecutiveFailures++
		}
		partIndex++
		totalReconnects++

		stoppedByUser, stoppedByShutdown = m.sleepOrStop(ctx, job.SessionID, 5*time.Second)
		if stoppedByUser || stoppedByShutdown {
			break
		}
	}

	// Always use a fresh bounded context for finalization so SIGTERM never cancels DB/Redis handoff and deletes recorded segments!
	finalizeCtx, cancelFinalize := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelFinalize()

	// Advance next_check_at on the room so the scheduler does not immediately
	// re-poll the platform within seconds of this recording finishing.
	m.advanceRoomNextCheck(finalizeCtx, job.LiveRoomID)

	totalSize := calcDirSize(tempDir)
	totalDur := int(time.Since(startedAt).Seconds())
	if rolledChunks > 0 {
		if tailDur := int(time.Since(chunkStartedAt).Seconds()); tailDur >= 0 {
			totalDur = tailDur
		}
	}

	// If all captured media was already seamlessly rolled out to completed chunk
	// sessions and no trailing segment bytes remain, remove the empty parent
	// session row so Recording History has no phantom zero-byte entry.
	if totalSize == 0 && rolledChunks > 0 {
		if _, err := m.DB.Pool.Exec(finalizeCtx, `DELETE FROM recording_sessions WHERE id = $1::uuid`, job.SessionID); err != nil {
			m.Logger.Warn("failed to clean empty trailing parent session after seamless splits", "session_id", job.SessionID, "error", err)
		}
		_ = m.Queue.PublishEvent(finalizeCtx, queue.TaskEvent{
			UserID:    job.UserID,
			TaskType:  "recording",
			TaskID:    job.SessionID,
			EventType: "status_change",
			Status:    "completed",
		})
		m.Logger.Info("recording finished with all chunks seamlessly handed off", "session_id", job.SessionID, "rolled_chunks", rolledChunks, "rolled_bytes", rolledBytes)
		return
	}

	finalStatus := "completed"
	if stoppedByShutdown {
		finalStatus = "interrupted"
	} else if stoppedByUser && totalSize == 0 {
		finalStatus = "cancelled"
	} else if totalSize == 0 {
		reason := "recording ended with no captured media data"
		if lastFFmpegErr != "" {
			reason = reason + ": " + lastFFmpegErr
		}
		m.failSession(finalizeCtx, job.SessionID, job.UserID, reason)
		return
	}

	if totalSize > 0 {
		// Keep status as 'running' until media-worker finishes merging & integrity check
		// so UI doesn't show premature 'completed' and DeleteRecording cannot wipe tempDir mid-postprocess.
		// Set ended_at now to mark capture finished and distinguish finalizing/merging from active recording.
		if _, err := m.DB.Pool.Exec(finalizeCtx, `
			UPDATE recording_sessions
			SET status = 'running', duration_seconds = $2, file_size_bytes = $3, ffmpeg_pid = NULL, ended_at = COALESCE(ended_at, NOW()), updated_at = NOW()
			WHERE id = $1::uuid
		`, job.SessionID, totalDur, totalSize); err != nil {
			m.Logger.Error("failed to update recording session stats before postprocess", "session_id", job.SessionID, "error", err)
		}
		if err := m.Queue.Enqueue(finalizeCtx, queue.QueueMediaPostprocess, map[string]any{
			"job_type":      "recording_finalize",
			"session_id":    job.SessionID,
			"user_id":       job.UserID,
			"platform_code": job.PlatformCode,
			"stream_title":  lastStreamTitle,
			"temp_dir":      tempDir,
			"output_format": job.OutputFormat,
			"final_status":  finalStatus,
		}); err == nil {
			handedOff = true
			finalStatus = "finalizing"
			m.Logger.Info("recording captured, handed off to media-worker for merge", "session_id", job.SessionID, "total_bytes", totalSize, "duration_seconds", totalDur)
		} else {
			m.Logger.Error("failed to enqueue recording postprocess job", "session_id", job.SessionID, "error", err)
			// Keep tempDir on disk if postprocess enqueue failed during shutdown so segments aren't silently destroyed
			handedOff = true
			finalStatus = "failed"
			if _, dbErr := m.DB.Pool.Exec(finalizeCtx, `
				UPDATE recording_sessions
				SET status = 'failed', error_message = 'failed to enqueue postprocess job', ended_at = NOW(), ffmpeg_pid = NULL
				WHERE id = $1::uuid
			`, job.SessionID); dbErr != nil {
				m.Logger.Error("failed to mark recording session failed after enqueue error", "session_id", job.SessionID, "error", dbErr)
			}
			m.notifyRecordingFailed(finalizeCtx, job.SessionID, job.UserID, "转码/合并", "无法将录播片段加入后处理队列："+err.Error())
		}
	} else {
		if _, err := m.DB.Pool.Exec(finalizeCtx, `
			UPDATE recording_sessions
			SET status = $2::task_status, duration_seconds = $3, file_size_bytes = $4, ended_at = NOW(), ffmpeg_pid = NULL
			WHERE id = $1::uuid
		`, job.SessionID, finalStatus, totalDur, totalSize); err != nil {
			m.Logger.Error("failed to finalize recording session in DB", "session_id", job.SessionID, "error", err)
		}
	}

	_ = m.Queue.PublishEvent(finalizeCtx, queue.TaskEvent{
		UserID:    job.UserID,
		TaskType:  "recording",
		TaskID:    job.SessionID,
		EventType: "status_change",
		Status:    finalStatus,
	})
}

func (m *Manager) failSession(ctx context.Context, sessionID, userID, reason string) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline || ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	reason = security.RedactText(reason)
	if runes := []rune(reason); len(runes) > 500 {
		reason = string(runes[:500])
	}
	m.Logger.Error("recording session failed", "session_id", sessionID, "reason", reason)
	if _, err := m.DB.Pool.Exec(ctx, `
		UPDATE recording_sessions SET status = 'failed', error_message = $2, ended_at = NOW(), ffmpeg_pid = NULL
		WHERE id = $1::uuid
	`, sessionID, reason); err != nil {
		m.Logger.Error("failed to persist failed recording session in DB", "session_id", sessionID, "error", err)
	}
	_ = m.Queue.PublishEvent(ctx, queue.TaskEvent{
		UserID:    userID,
		TaskType:  "recording",
		TaskID:    sessionID,
		EventType: "status_change",
		Status:    "failed",
		Message:   reason,
	})
	m.notifyRecordingFailed(ctx, sessionID, userID, "直播录制", reason)
}

func (m *Manager) postRecorderNotification(payload map[string]any) {
	if m == nil || m.Cfg == nil || strings.TrimSpace(m.Cfg.APIInternalURL) == "" {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	go func() {
		nCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		endpoint := strings.TrimRight(m.Cfg.APIInternalURL, "/") + "/api/v1/internal/notifications/recorder"
		req, err := http.NewRequestWithContext(nCtx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Internal-Token", m.Cfg.InternalServiceToken)
		resp, err := m.HTTPClient.Do(req)
		if err != nil {
			if m.Logger != nil {
				m.Logger.Warn("failed to forward recorder notification to api", "error", err.Error())
			}
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
}

func (m *Manager) notifyRecordingFailed(ctx context.Context, sessionID, userID, stage, reason string) {
	if m.DB == nil {
		return
	}
	var streamerName, streamTitle, platCode *string
	_ = m.DB.Pool.QueryRow(ctx, `
		SELECT lr.streamer_name, rs.stream_title, lr.platform_code
		FROM recording_sessions rs
		LEFT JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE rs.id = $1::uuid
	`, sessionID).Scan(&streamerName, &streamTitle, &platCode)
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
	m.postRecorderNotification(map[string]any{
		"event_type":    "task_failed",
		"user_id":       userID,
		"session_id":    sessionID,
		"streamer_name": name,
		"platform_code": platform,
		"stage":         stage,
		"reason":        reason,
	})
	if platform != "" && notify.IsCookieErrorText(reason) {
		m.postRecorderNotification(map[string]any{
			"event_type":    "cookie_expired",
			"user_id":       userID,
			"platform_code": platform,
			"reason":        reason,
			"source":        "直播录制",
		})
	}
}

func calcDirSize(dir string) int64 {
	var total int64
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.HasSuffix(info.Name(), ".list") {
			total += info.Size()
		}
		return nil
	})
	return total
}

// computeSegmentPlan derives FFmpeg's -segment_time and the number of closed
// segments per rolling output file. When splitSeconds < 60, seamless rolling
// splits are disabled (segmentsPerSplit == 0) and recording preserves the
// original single-file-at-end behavior.
func computeSegmentPlan(segmentSeconds, splitSeconds int) (ffmpegSegSec int, segmentsPerSplit int) {
	if segmentSeconds < 60 {
		segmentSeconds = 1800
	}
	if splitSeconds < 60 {
		return segmentSeconds, 0
	}
	if splitSeconds > 86400 {
		splitSeconds = 86400
	}
	if splitSeconds <= segmentSeconds {
		return splitSeconds, 1
	}
	segmentsPerSplit = (splitSeconds + segmentSeconds - 1) / segmentSeconds
	ffmpegSegSec = splitSeconds / segmentsPerSplit
	if ffmpegSegSec < 60 {
		ffmpegSegSec = 60
	}
	return ffmpegSegSec, segmentsPerSplit
}

// shouldFlushRolledChunk reports whether the accumulated guaranteed-closed TS
// segments are ready to be handed off as a completed output video.
func shouldFlushRolledChunk(closedCount, segmentsPerSplit, splitSeconds, ffmpegSegSec int, chunkElapsed time.Duration) bool {
	if segmentsPerSplit <= 0 || splitSeconds < 60 || closedCount <= 0 {
		return false
	}
	minElapsedForCount := time.Duration(splitSeconds)*time.Second - time.Duration(ffmpegSegSec/2)*time.Second
	if minElapsedForCount < 30*time.Second {
		minElapsedForCount = 30 * time.Second
	}
	if closedCount >= segmentsPerSplit && chunkElapsed >= minElapsedForCount {
		return true
	}
	// Wall-clock fallback only applies well past splitSeconds (e.g. after long
	// reconnect gaps left fewer than segmentsPerSplit closed files), never
	// before FFmpeg has had a chance to finish the final in-progress segment.
	wallFallback := time.Duration(splitSeconds)*time.Second + time.Duration(ffmpegSegSec/2)*time.Second
	return chunkElapsed >= wallFallback
}

// listClosedSegments returns sorted absolute paths of non-empty .ts segments in
// tempDir that are guaranteed closed and no longer being written by FFmpeg.
func listClosedSegments(tempDir string, currentPartIndex int, currentListPath string) []string {
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return nil
	}
	currentPrefix := fmt.Sprintf("part_%03d_", currentPartIndex)
	var priorNames []string
	var currentNames []string
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "part_") || !strings.HasSuffix(name, ".ts") {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil || info.Size() <= 0 {
			continue
		}
		if strings.HasPrefix(name, currentPrefix) {
			currentNames = append(currentNames, name)
		} else {
			priorNames = append(priorNames, name)
		}
	}

	sort.Strings(priorNames)
	sort.Strings(currentNames)

	closedInList := make(map[string]struct{})
	if currentListPath != "" {
		if raw, readErr := os.ReadFile(currentListPath); readErr == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				item := strings.TrimSpace(line)
				if item == "" || strings.ContainsAny(item, `/\`) || strings.Contains(item, "..") || !strings.HasSuffix(item, ".ts") {
					continue
				}
				closedInList[item] = struct{}{}
			}
		}
	}

	result := make([]string, 0, len(priorNames)+len(currentNames))
	for _, name := range priorNames {
		result = append(result, filepath.Join(tempDir, name))
	}
	// Never include the lexicographically latest segment of the active FFmpeg
	// run: FFmpeg is still writing to it until a newer segment file appears.
	if len(currentNames) > 1 {
		for _, name := range currentNames[:len(currentNames)-1] {
			if _, ok := closedInList[name]; ok {
				result = append(result, filepath.Join(tempDir, name))
			}
		}
	}
	return result
}

func (m *Manager) advanceRoomNextCheck(ctx context.Context, liveRoomID string) {
	if liveRoomID == "" || m.DB == nil || m.DB.Pool == nil {
		return
	}
	_, _ = m.DB.Pool.Exec(ctx, `
		UPDATE live_rooms
		SET next_check_at = GREATEST(
			COALESCE(next_check_at, NOW()),
			NOW() + make_interval(secs => GREATEST(check_interval_seconds, 15))
		)
		WHERE id = $1::uuid
	`, liveRoomID)
}

// flushRolledChunk atomically moves a batch of guaranteed-closed .ts segments
// into a dedicated chunk temp_dir, creates a finalizing recording_sessions row,
// and hands it off to media-worker without interrupting the live FFmpeg run.
func (m *Manager) flushRolledChunk(
	job RecordingJob,
	closedPaths []string,
	streamTitle string,
	chunkStartedAt time.Time,
) (int64, bool) {
	if len(closedPaths) == 0 {
		return 0, false
	}
	var chunkBytes int64
	for _, p := range closedPaths {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() <= 0 {
			return 0, false
		}
		chunkBytes += info.Size()
	}
	if chunkBytes <= 0 {
		return 0, false
	}

	chunkSessionID := uuid.NewString()
	chunkTempDir := filepath.Join(m.Cfg.StorageRoot, "tmp", "rec_"+chunkSessionID)
	if err := os.MkdirAll(chunkTempDir, 0o755); err != nil {
		m.Logger.Warn("failed to create temp dir for seamless split chunk", "session_id", job.SessionID, "error", err)
		return 0, false
	}

	type movedPair struct{ src, dst string }
	moved := make([]movedPair, 0, len(closedPaths))
	rollbackFiles := func() {
		for i := len(moved) - 1; i >= 0; i-- {
			_ = os.Rename(moved[i].dst, moved[i].src)
		}
		_ = os.RemoveAll(chunkTempDir)
	}

	for _, src := range closedPaths {
		dst := filepath.Join(chunkTempDir, filepath.Base(src))
		if err := os.Rename(src, dst); err != nil {
			m.Logger.Warn("failed to move closed segment for seamless split, rolling back", "session_id", job.SessionID, "file", filepath.Base(src), "error", err)
			rollbackFiles()
			return 0, false
		}
		moved = append(moved, movedPair{src: src, dst: dst})
	}

	handoffCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	chunkDur := int(time.Since(chunkStartedAt).Seconds())
	if chunkDur < 1 {
		chunkDur = 1
	}

	tag, err := m.DB.Pool.Exec(handoffCtx, `
		INSERT INTO recording_sessions (
			id, user_id, live_room_id, trigger_mode, status,
			stream_title, stream_quality, output_format, segment_seconds,
			duration_seconds, file_size_bytes, worker_id, temp_dir,
			started_at, ended_at
		)
		SELECT
			$1::uuid, user_id, live_room_id, trigger_mode, 'running'::task_status,
			COALESCE(NULLIF($2, ''), stream_title), stream_quality, output_format, segment_seconds,
			$3, $4, $5, $6,
			$7, NOW()
		FROM recording_sessions
		WHERE id = $8::uuid
	`, chunkSessionID, streamTitle, chunkDur, chunkBytes, m.WorkerID, chunkTempDir, chunkStartedAt, job.SessionID)
	if err != nil || tag.RowsAffected() == 0 {
		m.Logger.Error("failed to insert seamless split recording session, rolling back files", "session_id", job.SessionID, "chunk_session_id", chunkSessionID, "error", err)
		rollbackFiles()
		return 0, false
	}

	if err := m.Queue.Enqueue(handoffCtx, queue.QueueMediaPostprocess, map[string]any{
		"job_type":      "recording_finalize",
		"session_id":    chunkSessionID,
		"user_id":       job.UserID,
		"platform_code": job.PlatformCode,
		"stream_title":  streamTitle,
		"temp_dir":      chunkTempDir,
		"output_format": job.OutputFormat,
		"final_status":  "completed",
	}); err != nil {
		m.Logger.Error("failed to enqueue seamless split postprocess job, rolling back", "session_id", job.SessionID, "chunk_session_id", chunkSessionID, "error", err)
		_, _ = m.DB.Pool.Exec(handoffCtx, `DELETE FROM recording_sessions WHERE id = $1::uuid`, chunkSessionID)
		rollbackFiles()
		return 0, false
	}

	_ = m.Queue.PublishEvent(handoffCtx, queue.TaskEvent{
		UserID:    job.UserID,
		TaskType:  "recording",
		TaskID:    chunkSessionID,
		EventType: "status_change",
		Status:    "finalizing",
	})
	m.Logger.Info("seamlessly rolled recording chunk to media-worker",
		"parent_session_id", job.SessionID,
		"chunk_session_id", chunkSessionID,
		"segments", len(moved),
		"bytes", chunkBytes,
		"duration_seconds", chunkDur,
	)
	return chunkBytes, true
}

// diskFreeBytes returns free bytes on the filesystem holding path, or -1
// when it cannot be determined (callers then skip the check).
func diskFreeBytes(path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

const minRecordingFreeBytes = 512 * 1024 * 1024
