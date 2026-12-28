package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		MessageID       int64  `json:"message_id"`
		MessageThreadID int    `json:"message_thread_id"`
		Text            string `json:"text"`
		Caption         string `json:"caption"`
		Chat            struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"chat"`
	} `json:"message"`
}

// StartTelegramBotLoop polls Telegram getUpdates for users who explicitly
// enabled interactive bot commands (tg_bot_interactive_enabled=true).
// Only messages from the user's configured telegram_chat_id are honored.
func (s *Server) StartTelegramBotLoop(ctx context.Context) {
	if s == nil || s.DB == nil || s.Notifier == nil {
		return
	}
	pollClient := notify.NewTelegramHTTPClient(s.Cfg.AllowPrivateNetworkURLs)
	pollClient.Timeout = 35 * time.Second
	offsets := map[string]int64{}

	for {
		if ctx.Err() != nil {
			return
		}
		users, err := s.listInteractiveTelegramUsers(ctx)
		if err != nil || len(users) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
				continue
			}
		}

		pollTimeoutSec := 20
		if len(users) > 1 {
			pollTimeoutSec = 5
		}
		for _, u := range users {
			if ctx.Err() != nil {
				return
			}
			offset := offsets[u.UserID]
			if offset == 0 && s.Queue != nil && s.Queue.RDB != nil {
				if raw, rErr := s.Queue.RDB.Get(ctx, "aclex:tgbot:offset:"+u.UserID).Result(); rErr == nil {
					if parsed, pErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); pErr == nil && parsed > 0 {
						offset = parsed
					}
				}
			}
			updates, nextOffset, pErr := s.fetchTelegramUpdates(ctx, pollClient, u.Config, offset, pollTimeoutSec)
			if pErr != nil {
				if ctx.Err() == nil && s.Logger != nil {
					s.Logger.Debug("telegram bot getUpdates error", "user_id", u.UserID, "error", pErr.Error())
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}
			if nextOffset > offset {
				offsets[u.UserID] = nextOffset
				if s.Queue != nil && s.Queue.RDB != nil {
					_ = s.Queue.RDB.Set(ctx, "aclex:tgbot:offset:"+u.UserID, strconv.FormatInt(nextOffset, 10), 7*24*time.Hour).Err()
				}
			}
			for _, upd := range updates {
				s.handleTelegramUpdate(ctx, u, upd)
			}
		}
	}
}

func (s *Server) listInteractiveTelegramUsers(ctx context.Context) ([]notify.UserWithConfig, error) {
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT u.id::text, u.role, us.preferences
		FROM users u
		JOIN user_settings us ON us.user_id = u.id
		WHERE COALESCE((us.preferences->>'telegram_enabled')::boolean, false) = true
		  AND COALESCE((us.preferences->>'tg_bot_interactive_enabled')::boolean, false) = true
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []notify.UserWithConfig
	for rows.Next() {
		var uid, role string
		var raw json.RawMessage
		if err := rows.Scan(&uid, &role, &raw); err != nil {
			continue
		}
		var prefs map[string]any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &prefs)
		}
		cfg := notify.ParseConfig(prefs, s.Cfg.CredentialEncryptionKey)
		if cfg.Active() && cfg.BotInteractive {
			out = append(out, notify.UserWithConfig{UserID: uid, Role: role, Config: cfg})
		}
	}
	return out, rows.Err()
}

func (s *Server) fetchTelegramUpdates(ctx context.Context, client *http.Client, cfg notify.Config, offset int64, timeoutSec int) ([]tgUpdate, int64, error) {
	apiBase, err := notify.ValidateAPIBase(ctx, cfg.APIBase, s.Cfg.AllowPrivateNetworkURLs)
	if err != nil {
		return nil, offset, err
	}
	parsedBase, err := url.Parse(apiBase)
	if err != nil {
		return nil, offset, err
	}
	q := url.Values{}
	q.Set("timeout", strconv.Itoa(timeoutSec))
	q.Set("limit", "20")
	q.Set("allowed_updates", `["message"]`)
	if offset > 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	reqURL := &url.URL{
		Scheme:   parsedBase.Scheme,
		Host:     parsedBase.Host,
		Path:     strings.TrimRight(parsedBase.Path, "/") + "/bot" + url.PathEscape(strings.TrimSpace(cfg.BotToken)) + "/getUpdates",
		RawQuery: q.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return nil, offset, err
	}
	req.Header.Set("User-Agent", "Aclex-Telegram-Bot")
	resp, err := client.Do(req)
	if err != nil {
		return nil, offset, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		OK          bool       `json:"ok"`
		Result      []tgUpdate `json:"result"`
		Description string     `json:"description"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || !parsed.OK {
		return nil, offset, fmt.Errorf("getUpdates failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(parsed.Description))
	}
	nextOffset := offset
	for _, u := range parsed.Result {
		if u.UpdateID+1 > nextOffset {
			nextOffset = u.UpdateID + 1
		}
	}
	return parsed.Result, nextOffset, nil
}

func matchesConfiguredChat(cfg notify.Config, chatID int64, chatUsername string) bool {
	target := strings.TrimSpace(cfg.ChatID)
	if target == "" {
		return false
	}
	if strings.HasPrefix(target, "@") {
		return strings.EqualFold(strings.TrimPrefix(target, "@"), strings.TrimSpace(chatUsername))
	}
	return strconv.FormatInt(chatID, 10) == target
}

func (s *Server) handleTelegramUpdate(ctx context.Context, u notify.UserWithConfig, upd tgUpdate) {
	if upd.Message == nil {
		return
	}
	if !matchesConfiguredChat(u.Config, upd.Message.Chat.ID, upd.Message.Chat.Username) {
		return
	}
	if tid := strings.TrimSpace(u.Config.ThreadID); tid != "" {
		if wantTID, err := strconv.Atoi(tid); err == nil && wantTID > 0 && upd.Message.MessageThreadID != 0 && upd.Message.MessageThreadID != wantTID {
			return
		}
	}
	text := strings.TrimSpace(upd.Message.Text)
	if text == "" {
		text = strings.TrimSpace(upd.Message.Caption)
	}
	if text == "" {
		return
	}

	reply := func(msg string) {
		rCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = notify.SendTelegramMessage(rCtx, s.Notifier.HTTPClient, u.Config, s.Cfg.AllowPrivateNetworkURLs, msg)
	}

	fields := strings.Fields(text)
	cmd := strings.ToLower(fields[0])
	if idx := strings.IndexByte(cmd, '@'); idx > 0 {
		cmd = cmd[:idx]
	}
	arg := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))

	switch cmd {
	case "/start", "/help":
		reply(
			"🤖 <b>Aclex 交互机器人指令</b>\n<blockquote>" +
				"• <code>/status</code> — 系统状态、录制数与磁盘余量\n" +
				"• <code>/live</code> — 查看当前开播监控房间\n" +
				"• <code>/daily</code> — 立即推送今日汇总\n" +
				"• <code>/rec 主播名</code> — 手动启动该直播间录制\n" +
				"• <code>/stop 主播名</code> — 停止进行中的录制\n" +
				"• <code>/addroom 链接</code> — 添加并开启直播监控\n" +
				"• 直接发送视频/图集链接 — 自动解析并按设置保存</blockquote>",
		)
	case "/status":
		reply(s.botBuildStatusReply(ctx, u))
	case "/live":
		reply(s.botBuildLiveReply(ctx, u.UserID))
	case "/daily":
		dCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if _, err := s.Notifier.SendDailySummaryNow(dCtx, u.UserID, u.Role == "admin", s.Cfg.StorageRoot); err != nil {
			reply("❌ 生成每日汇总失败：" + html.EscapeString(err.Error()))
		}
	case "/rec":
		if arg == "" {
			reply("用法：<code>/rec 主播名或房间号</code>")
			return
		}
		reply(s.botStartRecording(ctx, u.UserID, arg))
	case "/stop":
		if arg == "" {
			reply("用法：<code>/stop 主播名或任务ID前缀</code>")
			return
		}
		reply(s.botStopRecording(ctx, u.UserID, arg))
	case "/addroom":
		if arg == "" {
			reply("用法：<code>/addroom 直播间链接</code>")
			return
		}
		reply(s.botAddLiveRoom(ctx, u.UserID, arg))
	case "/parse":
		if arg == "" {
			reply("用法：<code>/parse 视频或图集链接</code>")
			return
		}
		go s.botParseAndSaveURL(u, arg)
	default:
		// If user pasted a URL directly without slash command, parse & save it!
		if !strings.HasPrefix(text, "/") && (strings.Contains(text, "http://") || strings.Contains(text, "https://")) {
			go s.botParseAndSaveURL(u, text)
		}
	}
}

func (s *Server) botBuildStatusReply(ctx context.Context, u notify.UserWithConfig) string {
	var activeRecs, monitoredRooms, liveRooms, totalMedia int64
	_ = s.DB.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM recording_sessions WHERE user_id = $1::uuid AND status IN ('pending','queued','running','retrying') AND ended_at IS NULL`, u.UserID).Scan(&activeRecs)
	_ = s.DB.Pool.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE monitor_enabled), COUNT(*) FILTER (WHERE monitor_enabled AND live_status = 'live') FROM live_rooms WHERE user_id = $1::uuid`, u.UserID).Scan(&monitoredRooms, &liveRooms)
	_ = s.DB.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM media_files WHERE user_id = $1::uuid`, u.UserID).Scan(&totalMedia)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("📡 <b>Aclex 运行状态</b>  ·  <code>v%s</code>\n<blockquote>", html.EscapeString(s.Cfg.AppVersion)))
	b.WriteString(fmt.Sprintf("⏱ <b>运行</b>　%s\n", html.EscapeString(notify.FormatDuration(int64(time.Since(s.StartedAt).Seconds())))))
	b.WriteString(fmt.Sprintf("🔴 <b>录制中</b>　<b>%d</b> 场\n", activeRecs))
	b.WriteString(fmt.Sprintf("📺 <b>监控</b>　开播 <b>%d</b> / 共 <b>%d</b> 间\n", liveRooms, monitoredRooms))
	b.WriteString(fmt.Sprintf("🗂 <b>媒体库</b>　<b>%d</b> 个文件", totalMedia))
	if u.Role == "admin" && s.Cfg.StorageRoot != "" {
		if ds, err := notify.CheckDiskSpace(s.Cfg.StorageRoot); err == nil && ds.TotalBytes > 0 {
			b.WriteString(fmt.Sprintf("\n💾 <b>磁盘</b>　剩余 <b>%s</b>（已用 %.1f%%）", html.EscapeString(notify.FormatBytes(ds.FreeBytes)), ds.UsedPct))
		}
	}
	b.WriteString("</blockquote>")
	return b.String()
}

func (s *Server) botBuildLiveReply(ctx context.Context, userID string) string {
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT lr.platform_code, COALESCE(NULLIF(lr.streamer_name,''), lr.room_id), COALESCE(lr.room_title, ''),
		       EXISTS (SELECT 1 FROM recording_sessions rs WHERE rs.live_room_id = lr.id AND rs.status IN ('pending','queued','running','retrying') AND rs.ended_at IS NULL)
		FROM live_rooms lr
		WHERE lr.user_id = $1::uuid AND lr.live_status = 'live'
		ORDER BY lr.last_live_at DESC NULLS LAST
		LIMIT 20
	`, userID)
	if err != nil {
		return "❌ 查询直播间失败"
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var plat, name, title string
		var recording bool
		if rows.Scan(&plat, &name, &title, &recording) == nil {
			badge := "🟢"
			if recording {
				badge = "🔴 录制中"
			}
			line := fmt.Sprintf("%s <b>%s</b> · %s", badge, html.EscapeString(name), html.EscapeString(notify.PlatformDisplayName(plat)))
			if title != "" && title != name {
				line += " — " + html.EscapeString(truncateRunes(title, 40))
			}
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "📺 当前没有监控中的主播正在开播。"
	}
	return "📺 <b>当前开播房间</b>\n<blockquote>" + strings.Join(lines, "\n") + "</blockquote>"
}

func (s *Server) botStartRecording(ctx context.Context, userID, keyword string) string {
	kw := "%" + strings.TrimSpace(keyword) + "%"
	var roomID, plat, roomURL, name string
	err := s.DB.Pool.QueryRow(ctx, `
		SELECT id::text, platform_code, room_url, COALESCE(NULLIF(streamer_name,''), room_id)
		FROM live_rooms
		WHERE user_id = $1::uuid AND (streamer_name ILIKE $2 OR room_id ILIKE $2)
		ORDER BY (live_status = 'live') DESC, updated_at DESC
		LIMIT 1
	`, userID, kw).Scan(&roomID, &plat, &roomURL, &name)
	if err != nil {
		return "未找到匹配的直播间：<code>" + html.EscapeString(keyword) + "</code>"
	}
	var active int
	_ = s.DB.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM recording_sessions WHERE live_room_id = $1::uuid AND status IN ('pending','queued','running','retrying') AND ended_at IS NULL`, roomID).Scan(&active)
	if active > 0 {
		return "🔴 <b>" + html.EscapeString(name) + "</b> 正在录制中，无需重复启动。"
	}
	if err := s.checkDiskWatermark(); err != nil {
		return "💾 磁盘空间不足，无法启动录制：" + html.EscapeString(err.Error())
	}
	segSec, splitSec, maxDurSec := s.loadRecordingDurationSettings(ctx, userID)
	var sessionID string
	if err := s.DB.Pool.QueryRow(ctx, `
		INSERT INTO recording_sessions (user_id, live_room_id, trigger_mode, status, stream_quality, output_format, segment_seconds)
		VALUES ($1::uuid, $2::uuid, 'manual', 'queued', 'best', 'mp4', $3)
		RETURNING id::text
	`, userID, roomID, segSec).Scan(&sessionID); err != nil {
		return "❌ 创建录制任务失败（可能已有录制在进行中）"
	}
	if err := s.Queue.Enqueue(ctx, queue.QueueRecording, map[string]any{
		"session_id":           sessionID,
		"live_room_id":         roomID,
		"user_id":              userID,
		"platform_code":        plat,
		"room_url":             roomURL,
		"stream_quality":       "best",
		"output_format":        "mp4",
		"segment_seconds":      segSec,
		"split_seconds":        splitSec,
		"max_duration_seconds": maxDurSec,
	}); err != nil {
		_, _ = s.DB.Pool.Exec(ctx, `UPDATE recording_sessions SET status = 'failed', ended_at = NOW() WHERE id = $1::uuid`, sessionID)
		return "❌ 录制队列投递失败"
	}
	return fmt.Sprintf("✅ 已触发手动录制：<b>%s</b>（%s）", html.EscapeString(name), html.EscapeString(notify.PlatformDisplayName(plat)))
}

func (s *Server) botStopRecording(ctx context.Context, userID, keyword string) string {
	kw := "%" + strings.TrimSpace(keyword) + "%"
	var sessionID, name string
	err := s.DB.Pool.QueryRow(ctx, `
		SELECT rs.id::text, COALESCE(NULLIF(lr.streamer_name,''), lr.room_id)
		FROM recording_sessions rs
		JOIN live_rooms lr ON lr.id = rs.live_room_id
		WHERE rs.user_id = $1::uuid
		  AND rs.status IN ('pending','queued','running','retrying')
		  AND rs.ended_at IS NULL
		  AND (lr.streamer_name ILIKE $2 OR lr.room_id ILIKE $2 OR rs.id::text ILIKE $2)
		ORDER BY rs.created_at DESC
		LIMIT 1
	`, userID, kw).Scan(&sessionID, &name)
	if err != nil {
		return "未找到进行中的录制：<code>" + html.EscapeString(keyword) + "</code>"
	}
	_ = s.Queue.SetTaskControl(ctx, sessionID, "stop")
	_, _ = s.DB.Pool.Exec(ctx, `
		UPDATE recording_sessions
		SET status = CASE WHEN status IN ('pending','queued','retrying') THEN 'cancelled'::task_status ELSE status END,
		    ended_at = CASE WHEN status IN ('pending','queued','retrying') THEN NOW() ELSE ended_at END
		WHERE id = $1::uuid
	`, sessionID)
	return "⏹ 已发送停止信号：<b>" + html.EscapeString(name) + "</b>（即将合并已录制片段）"
}

func (s *Server) botAddLiveRoom(ctx context.Context, userID, rawInput string) string {
	roomID, plat, cleanURL, created, errMsg := s.quickAddLiveRoom(ctx, userID, rawInput, "", true, true)
	if errMsg != "" {
		return "❌ 添加直播间失败：" + html.EscapeString(errMsg)
	}
	action := "已启用监控"
	if created {
		action = "已新增并开启自动录制"
	}
	return fmt.Sprintf("✅ %s\n<blockquote>🌐 %s · <code>%s</code>\n🔗 %s</blockquote>",
		action, html.EscapeString(notify.PlatformDisplayName(plat)), html.EscapeString(roomID), html.EscapeString(cleanURL))
}

func (s *Server) botParseAndSaveURL(u notify.UserWithConfig, rawText string) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	reply := func(msg string) {
		rCtx, rCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rCancel()
		_ = notify.SendTelegramMessage(rCtx, s.Notifier.HTTPClient, u.Config, s.Cfg.AllowPrivateNetworkURLs, msg)
	}

	cleanURL := extractCleanURL(rawText)
	if cleanURL == "" {
		return
	}
	if _, err := security.ValidateExternalURL(ctx, cleanURL, s.Cfg.AllowPrivateNetworkURLs); err != nil {
		reply("❌ 链接未通过安全校验：" + html.EscapeString(err.Error()))
		return
	}

	bodyBytes, _ := json.Marshal(map[string]any{
		"url":        cleanURL,
		"media_kind": "auto",
		"user_id":    u.UserID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Cfg.ParserServiceURL+"/internal/parse", bytes.NewReader(bodyBytes))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)
	client := &http.Client{Timeout: 80 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		reply("❌ 解析失败：" + html.EscapeString(err.Error()))
		return
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		reply("❌ 解析失败（HTTP " + strconv.Itoa(resp.StatusCode) + "）")
		return
	}

	var parsed struct {
		PlatformCode string              `json:"platform_code"`
		MediaKind    string              `json:"media_kind"`
		Engine       string              `json:"engine"`
		Title        string              `json:"title"`
		Author       string              `json:"author"`
		Items        []parsedSummaryItem `json:"items"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		reply("❌ 解析返回格式异常")
		return
	}
	storedKind := strings.ToLower(strings.TrimSpace(parsed.MediaKind))
	if storedKind == "" || storedKind == "gallery" {
		if len(parsed.Items) > 0 {
			storedKind = "image"
		} else {
			storedKind = "video"
		}
	}
	var taskID string
	if err := s.DB.Pool.QueryRow(ctx, `
		INSERT INTO parse_tasks (user_id, source_url, media_kind, platform_code, engine, status, progress, result_summary, started_at, completed_at)
		VALUES ($1::uuid, $2, $3, $4, $5, 'completed', 100, $6::jsonb, NOW(), NOW())
		RETURNING id::text
	`, u.UserID, cleanURL, storedKind, truncateRunes(parsed.PlatformCode, 64), truncateRunes(parsed.Engine, 32), string(respBody)).Scan(&taskID); err != nil {
		reply("❌ 保存解析记录失败")
		return
	}

	// Determine save target: prefer user's shortcut_save_to, fallback to "default" (or "local").
	target := "default"
	var deleteLocal *bool
	var rawPrefs json.RawMessage
	if s.DB.Pool.QueryRow(ctx, `SELECT preferences FROM user_settings WHERE user_id = $1::uuid`, u.UserID).Scan(&rawPrefs) == nil && len(rawPrefs) > 0 {
		var prefs map[string]any
		if json.Unmarshal(rawPrefs, &prefs) == nil {
			if v, ok := prefs["shortcut_save_to"].(string); ok {
				if norm := normalizeStorageTarget(v); norm != "" && norm != "invalid" {
					target = norm
				}
			}
			if dl, ok := prefs["shortcut_delete_local"].(bool); ok {
				deleteLocal = &dl
			}
		}
	}
	resolved, cleanDir, cleanPrefix, delLocal, stCode, errMsg := s.resolveAndValidateSaveTarget(ctx, u.UserID, parseSaveOptions{
		StorageTarget: target,
		DeleteLocal:   deleteLocal,
		LivePhotoMode: "video",
	})
	saveHint := "已开始后台保存"
	if stCode == 0 && resolved != "" {
		pc := parsed.PlatformCode
		s.launchSaveParseTask(u.UserID, taskID, cleanURL, &pc, respBody, resolved, cleanDir, cleanPrefix, delLocal, nil, "video")
		saveHint = "已开始保存到 " + notify.ProviderDisplayName(resolved)
		if resolved == "local" {
			saveHint = "已开始保存到本地媒体库"
		}
	} else if errMsg != "" {
		saveHint = "解析成功，未自动保存（" + errMsg + "）"
	}

	title := truncateRunes(strings.TrimSpace(parsed.Title), 100)
	if title == "" {
		title = "未命名媒体"
	}
	itemInfo := "视频"
	if len(parsed.Items) > 0 {
		itemInfo = fmt.Sprintf("图集（%d 项）", len(parsed.Items))
	}
	reply(fmt.Sprintf(
		"✨ <b>解析成功</b>\n<blockquote>🌐 %s · %s\n👤 %s\n🏷 %s\n💾 %s</blockquote>",
		html.EscapeString(notify.PlatformDisplayName(parsed.PlatformCode)),
		itemInfo,
		html.EscapeString(firstNonEmpty(parsed.Author, "未知作者")),
		html.EscapeString(title),
		html.EscapeString(saveHint),
	))
}
