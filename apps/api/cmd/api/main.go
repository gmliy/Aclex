package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gmliy/aclex/apps/api/internal/handler"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/scheduler"
	"github.com/gmliy/aclex/apps/api/pkg/storage"
)

func main() {
	cfg := config.Load()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: config.ParseLogLevel(cfg.LogLevel)}))
	if err := cfg.ValidateProduction(); err != nil {
		logger.Error("invalid production configuration", "error", err)
		os.Exit(1)
	}
	if strings.TrimSpace(cfg.WebhookSigningSecret) == "" {
		logger.Warn("WEBHOOK_SIGNING_SECRET is not set; webhook deliveries will omit the X-Aclex-Signature-256 header and receivers cannot verify authenticity")
	}

	ctx := context.Background()
	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to PostgreSQL", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	if schemaErr := db.EnsureSchema(ctx); schemaErr != nil {
		logger.Warn("failed to ensure forward-compatible schema", "error", schemaErr)
	}
	adminID, bootstrapErr := db.EnsureAdminUser(ctx, cfg.AdminEmail, cfg.AdminUsername, cfg.AdminPassword)
	if bootstrapErr != nil {
		logger.Warn("failed to bootstrap admin user (run migrations first)", "error", bootstrapErr)
	}

	q, err := queue.Connect(ctx, cfg.RedisURL)
	if err != nil {
		logger.Error("failed to connect to Redis", "error", err)
		os.Exit(1)
	}
	defer q.Close()

	store, err := storage.NewLocalStorage(cfg.StorageRoot)
	if err != nil {
		logger.Error("failed to initialize local storage", "error", err)
		os.Exit(1)
	}

	srv := handler.NewServer(cfg, db, q, store, logger, adminID)
	srv.RecoverInterruptedUploads(ctx)
	if bootstrapErr != nil {
		// Keep serving (existing users may still sign in) but report
		// degraded on /system/health instead of healthy.
		srv.BootstrapErr = bootstrapErr
	}
	mux := http.NewServeMux()

	// Public & restricted-access routes
	mux.HandleFunc("GET /api/v1/system/health", srv.SystemHealth)
	mux.Handle("GET /metrics", middleware.MetricsAccess(cfg)(http.HandlerFunc(srv.PrometheusMetrics)))
	mux.Handle("POST /api/v1/auth/login", middleware.LoginRateLimit(cfg, 20)(http.HandlerFunc(srv.Login)))

	// Authenticated user routes
	authWrap := middleware.Auth(cfg, db, adminID)
	handleAuth := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, authWrap(fn))
	}

	// Auth & Settings
	handleAuth("GET /api/v1/auth/me", srv.GetMe)
	handleAuth("POST /api/v1/auth/change-password", srv.ChangePassword)
	handleAuth("POST /api/v1/auth/stream-token", srv.IssueStreamToken)
	handleAuth("GET /api/v1/auth/api-keys", srv.ListAPIKeys)
	handleAuth("POST /api/v1/auth/api-keys", srv.CreateAPIKey)
	handleAuth("DELETE /api/v1/auth/api-keys/{id}", srv.DeleteAPIKey)
	handleAuth("GET /api/v1/auth/settings", srv.GetUserSettings)
	handleAuth("PUT /api/v1/auth/settings", srv.UpdateUserSettings)

	// Platforms
	handleAuth("GET /api/v1/platforms", srv.ListPlatforms)
	handleAuth("PATCH /api/v1/platforms/{code}", srv.TogglePlatform)
	handleAuth("GET /api/v1/platforms/{code}/credentials", srv.ListPlatformCredentials)
	handleAuth("POST /api/v1/platforms/{code}/credentials", srv.SavePlatformCredentials)
	handleAuth("DELETE /api/v1/platforms/{code}/credentials/{label}", srv.DeletePlatformCredential)
	handleAuth("POST /api/v1/platforms/{code}/health-check", srv.CheckPlatformHealth)
	handleAuth("GET /api/v1/platforms/kuaishou/cookie-pool", srv.GetKuaishouCookiePoolStatus)

	// Shortcuts helper routes
	handleAuth("POST /api/v1/shortcuts/add-room", srv.ShortcutAddLiveRoom)

	// Video & Image Parser
	handleAuth("POST /api/v1/parser/auto", srv.SyncAutoParse)
	handleAuth("POST /api/v1/parser/video", srv.CreateParseTask)
	handleAuth("GET /api/v1/parser/tasks", srv.ListParseTasks)
	handleAuth("DELETE /api/v1/parser/tasks", srv.ClearParseTasks)
	handleAuth("GET /api/v1/parser/tasks/{id}", srv.GetParseTask)
	handleAuth("GET /api/v1/parser/tasks/{id}/media", srv.ProxyParseTaskMedia)
	handleAuth("POST /api/v1/parser/tasks/{id}/save", srv.SaveParseTaskToStorage)
	handleAuth("POST /api/v1/images/parse", srv.CreateImageParseTask)
	handleAuth("GET /api/v1/images/tasks", srv.ListImageParseTasks)

	// Downloads (Video & Image)

	// Live Rooms & Recordings
	handleAuth("GET /api/v1/live/rooms", srv.ListLiveRooms)
	handleAuth("POST /api/v1/live/rooms", srv.CreateLiveRoom)
	handleAuth("PATCH /api/v1/live/rooms/{id}", srv.UpdateLiveRoom)
	handleAuth("DELETE /api/v1/live/rooms/{id}", srv.DeleteLiveRoom)
	handleAuth("POST /api/v1/live/rooms/{id}/check", srv.TriggerLiveCheck)
	handleAuth("GET /api/v1/live/rooms/{id}/avatar", srv.ServeLiveRoomAvatar)
	handleAuth("GET /api/v1/recordings", srv.ListRecordings)
	handleAuth("DELETE /api/v1/recordings", srv.ClearFinishedRecordings)
	handleAuth("POST /api/v1/recordings", srv.StartRecording)
	handleAuth("POST /api/v1/recordings/{id}/stop", srv.StopRecording)
	handleAuth("POST /api/v1/recordings/{id}/retry-merge", srv.RetryRecordingMerge)
	handleAuth("DELETE /api/v1/recordings/{id}", srv.DeleteRecording)

	// Media Library
	handleAuth("GET /api/v1/media", srv.ListMediaFiles)
	handleAuth("GET /api/v1/media/image-groups", srv.ListMediaImageGroups)
	handleAuth("POST /api/v1/media/image-groups/delete", srv.DeleteMediaImageGroup)
	handleAuth("GET /api/v1/media/{id}/stream", srv.StreamMediaFile)
	handleAuth("GET /api/v1/media/{id}/download", srv.DownloadMediaFile)
	handleAuth("GET /api/v1/media/{id}/cover", srv.ServeMediaCover)
	handleAuth("GET /api/v1/media/{id}/avatar", srv.ServeMediaAvatar)
	handleAuth("DELETE /api/v1/media/{id}", srv.DeleteMediaFile)
	handleAuth("POST /api/v1/media/batch-delete", srv.BatchDeleteMediaFiles)
	handleAuth("POST /api/v1/media/{id}/upload-openlist", srv.UploadMediaToOpenList)
	handleAuth("POST /api/v1/media/{id}/upload-storage", srv.UploadMediaToObjectStorage)
	handleAuth("POST /api/v1/media/{id}/cancel-upload", srv.CancelMediaUpload)
	handleAuth("POST /api/v1/media/{id}/retry-upload", srv.RetryMediaUpload)
	handleAuth("POST /api/v1/media/{id}/re-curate-snapshots", srv.RecurateMediaSnapshots)
	handleAuth("POST /api/v1/media/{id}/trim", srv.TrimMediaFile)
	handleAuth("GET /api/v1/media/trim-jobs/{job_id}/status", srv.GetMediaTrimJob)

	// OpenList & Remote Storage
	handleAuth("GET /api/v1/openlist/dirs", srv.ListOpenListDirs)
	handleAuth("POST /api/v1/storage/test", srv.TestStorageConnection)
	handleAuth("POST /api/v1/settings/ai-snapshot/test", srv.TestAISnapshotConfig)

	// Notifications (Telegram, Bark, Webhook)
	handleAuth("POST /api/v1/notifications/telegram/test", srv.TestTelegramNotification)
	handleAuth("POST /api/v1/notifications/telegram/daily-summary", srv.SendTelegramDailySummary)
	handleAuth("POST /api/v1/notifications/bark/test", srv.TestBarkNotification)
	handleAuth("POST /api/v1/notifications/webhook/test", srv.TestWebhookNotification)

	// Unified Tasks, SSE, System, Workers
	handleAuth("GET /api/v1/tasks", srv.ListUnifiedTasks)
	handleAuth("DELETE /api/v1/tasks", srv.ClearFinishedTasks)
	handleAuth("GET /api/v1/tasks/stream", srv.StreamTaskEvents)
	handleAuth("GET /api/v1/system/overview", srv.SystemOverview)
	handleAuth("GET /api/v1/system/containers", srv.SystemContainers)
	handleAuth("GET /api/v1/system/logs", srv.ListSystemLogs)
	handleAuth("DELETE /api/v1/system/logs", srv.ClearSystemLogs)
	handleAuth("GET /api/v1/workers", srv.ListWorkers)

	// Internal Worker callbacks (protected by X-Internal-Token)
	internalWrap := middleware.InternalAuth(cfg)
	mux.Handle("POST /api/v1/internal/workers/heartbeat", internalWrap(http.HandlerFunc(srv.WorkerHeartbeat)))
	mux.Handle("PATCH /api/v1/internal/parse-tasks/{id}", internalWrap(http.HandlerFunc(srv.InternalUpdateParseTask)))
	mux.Handle("POST /api/v1/internal/media", internalWrap(http.HandlerFunc(srv.InternalRegisterMediaFile)))
	mux.Handle("PATCH /api/v1/internal/media/{id}/cover", internalWrap(http.HandlerFunc(srv.InternalUpdateMediaCover)))
	mux.Handle("PATCH /api/v1/internal/trim-jobs/{job_id}", internalWrap(http.HandlerFunc(srv.InternalUpdateMediaTrimJob)))
	mux.Handle("GET /api/v1/internal/credentials", internalWrap(http.HandlerFunc(srv.InternalGetPlatformCredential)))
	mux.Handle("GET /api/v1/internal/live-rooms/{id}/recording-active", internalWrap(http.HandlerFunc(srv.InternalCheckLiveRoomRecordingActive)))
	mux.Handle("PATCH /api/v1/internal/live-rooms/{id}/status", internalWrap(http.HandlerFunc(srv.InternalUpdateLiveRoomStatus)))
	mux.Handle("GET /api/v1/internal/recordings/{id}/meta", internalWrap(http.HandlerFunc(srv.InternalGetRecordingMeta)))
	mux.Handle("PATCH /api/v1/internal/recordings/{id}", internalWrap(http.HandlerFunc(srv.InternalUpdateRecording)))
	mux.Handle("POST /api/v1/internal/notifications/recorder", internalWrap(http.HandlerFunc(srv.InternalRecorderNotification)))

	// Serve built Next.js static Web UI directly from the Go API server when present
	// (eliminates the separate Node.js web container).
	webStaticDir := cfg.WebStaticDir
	if webStaticDir == "" {
		if info, statErr := os.Stat("/app/web/index.html"); statErr == nil && !info.IsDir() {
			webStaticDir = "/app/web"
		}
	}
	if webStaticDir != "" {
		mux.Handle("/", handler.NewWebStaticHandler(webStaticDir))
		logger.Info("serving static Web UI from API server", "dir", webStaticDir)
	}

	rootHandler := middleware.CORS(cfg.CORSAllowedOrigins)(
		middleware.MaxBodySize(2 << 20)(
			middleware.RequestLogger(logger)(mux),
		),
	)

	httpServer := &http.Server{
		Addr:              net.JoinHostPort(cfg.APIHost, cfg.APIPort),
		Handler:           rootHandler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	schedCtx, schedCancel := context.WithCancel(context.Background())
	var schedWG sync.WaitGroup
	embedScheduler := strings.TrimSpace(os.Getenv("EMBED_SCHEDULER"))
	if !strings.EqualFold(embedScheduler, "false") && embedScheduler != "0" {
		runner := scheduler.NewRunner(cfg, db, q, logger)
		schedWG.Add(1)
		go func() {
			defer schedWG.Done()
			runner.Start(schedCtx)
		}()
	}

	schedWG.Add(1)
	go func() {
		defer schedWG.Done()
		srv.StartTelegramBotLoop(schedCtx)
	}()

	go func() {
		logger.Info("Aclex API server listening", "addr", httpServer.Addr, "version", cfg.AppVersion)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("API server crashed", "error", err)
			os.Exit(1)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	logger.Info("shutting down Aclex API server")
	schedCancel()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	schedWG.Wait()
}
