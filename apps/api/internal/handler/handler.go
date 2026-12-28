package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/security"
	"github.com/gmliy/aclex/apps/api/pkg/storage"
)

var shareURLPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

// extractCleanURL extracts the first HTTP(S) URL from pasted share text (e.g. Douyin/Bilibili mobile share snippets).
func extractCleanURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if match := shareURLPattern.FindString(trimmed); match != "" {
		return strings.TrimRight(match, ".,;!?，。；！？)")
	}
	return trimmed
}

type Server struct {
	Cfg            *config.Config
	DB             *database.DB
	Queue          *queue.Client
	Storage        *storage.LocalStorage
	S3             *storage.S3Storage
	s3Mu           sync.RWMutex
	Logger         *slog.Logger
	DefaultAdminID string
	// BootstrapErr is set when admin bootstrap failed at startup;
	// /system/health then reports degraded instead of healthy.
	BootstrapErr      error
	HTTPClient        *http.Client
	WebhookClient     *http.Client
	StartedAt         time.Time
	diskUsageMu       sync.Mutex
	cachedDiskUsage   storage.DiskUsage
	diskUsageCachedAt time.Time
	uploadMetricsMu   sync.RWMutex
	uploadMetrics     map[string]uploadLiveMetric
	uploadCancels     map[string]context.CancelFunc
	uploadSemMu       sync.Mutex
	uploadSems        map[string]chan struct{}
	Notifier          *notify.Dispatcher
	// platformCacheMu guards platformCache, a short-TTL snapshot of the
	// platforms table for isPlatformDisabledForURL (see platformSnapshot).
	platformCacheMu sync.Mutex
	platformCache   *platformCacheEntry
}

// rowQuerier is satisfied by both *pgxpool.Pool and pgx.Tx, so quota
// checks can run inside the caller's transaction (under an advisory
// lock) instead of borrowing a second pool connection.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Server) pool() rowQuerier { return s.DB.Pool }

// lockUserQuotaTx serializes quota check-then-insert for one user and
// one quota kind inside tx. The lock is transaction-scoped.
func lockUserQuotaTx(ctx context.Context, tx pgx.Tx, userID, kind string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "aclex:quota:"+kind+":"+userID)
	return err
}

// truncateRunes caps s at max runes (DB VARCHAR limits count characters).
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func truncatePtrRunes(p *string, max int) *string {
	if p == nil {
		return nil
	}
	v := truncateRunes(strings.TrimSpace(*p), max)
	if v == "" {
		return nil
	}
	return &v
}

// isTerminalTaskStatus reports statuses a worker update must never move
// a task out of. "interrupted" is the paused state: only an explicit
// user resume/retry (which sets queued/retrying first) may leave it.
func isTerminalTaskStatus(status string) bool {
	switch status {
	case "completed", "failed", "cancelled", "interrupted":
		return true
	default:
		return false
	}
}

// workerStatusTransitionAllowed decides whether an internal worker
// status write may apply. Terminal/paused states are sticky; a write
// with no status (progress/metadata only) is allowed only while active.
func workerStatusTransitionAllowed(current, incoming string) bool {
	if isTerminalTaskStatus(current) {
		return false
	}
	if incoming == "" {
		return true
	}
	return isValidTaskStatus(incoming)
}

// hostMatchesDomains reports whether host equals or is a subdomain of
// any listed domain ("*" never matches here: callers that need a real
// platform match must not accept the generic wildcard).
func hostMatchesDomains(host string, domains []string) bool {
	host = strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}
	for _, d := range domains {
		d = strings.TrimRight(strings.ToLower(strings.TrimSpace(d)), ".")
		if d != "" && d != "*" && (host == d || strings.HasSuffix(host, "."+d)) {
			return true
		}
	}
	return false
}

// orderIPsIPv4First returns the addresses with IPv4 first (stable within
// each family): several deployment networks have no IPv6 route, so trying
// IPv6 first only burns the dial timeout.
func orderIPsIPv4First(ips []net.IPAddr) []net.IPAddr {
	ordered := make([]net.IPAddr, 0, len(ips))
	for _, ipAddr := range ips {
		if ipAddr.IP.To4() != nil {
			ordered = append(ordered, ipAddr)
		}
	}
	for _, ipAddr := range ips {
		if ipAddr.IP.To4() == nil {
			ordered = append(ordered, ipAddr)
		}
	}
	return ordered
}

// guardedDialContext returns a DialContext that closes the DNS-rebinding
// window between URL validation and connecting: it resolves the host
// itself, refuses the dial if ANY resolved address is blocked (private,
// loopback, metadata, ...), and then dials only those already-validated
// IPs, IPv4 first. The hostname is never handed back to the dialer for a
// second, unchecked resolution. TLS still verifies against the original
// hostname because the transport derives ServerName from the URL, not
// from the dial address.
//
// Two cases dial the address as given: allowPrivate deployments, and
// when a proxy is configured via environment — then the dial target is
// the proxy (often a private/local address) and the proxy resolves the
// real host, so pinning here would only break the proxy hop.
func guardedDialContext(allowPrivate bool, dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if dialer == nil {
		dialer = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	}
	useProxy := hasOutboundProxyEnv()
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if allowPrivate || useProxy {
			return dialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if strings.Contains(host, "%") {
			return nil, security.ErrSSRFBlocked
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, security.ErrSSRFBlocked
		}
		for _, ipAddr := range ips {
			if security.IsBlockedIP(ipAddr.IP) {
				return nil, security.ErrSSRFBlocked
			}
		}
		var lastErr error
		for _, ipAddr := range orderIPsIPv4First(ips) {
			netType := "tcp4"
			if ipAddr.IP.To4() == nil {
				netType = "tcp6"
			}
			if network == "tcp4" || network == "tcp6" {
				if network != netType {
					continue
				}
			}
			conn, dialErr := dialer.DialContext(ctx, netType, net.JoinHostPort(ipAddr.IP.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, security.ErrSSRFBlocked
	}
}

func newWebhookHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// User webhooks always dial directly, even when the container exports
	// HTTP(S)_PROXY/ALL_PROXY: routing through an outbound proxy would let
	// the proxy (not us) resolve the target host, bypassing the private/
	// loopback/metadata IP check in guardedDialContext. The client also
	// ignores Proxy-From-Request and any per-request ProxyURL.
	transport.Proxy = nil
	transport.DialContext = guardedDialContext(allowPrivate, dialer)
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// webhookDispatchSem bounds concurrent webhook deliveries: every terminal
// task event spawns one dispatch, so an unbounded fan-out (e.g. many live
// rooms finishing at once) could exhaust file descriptors and memory.
// Buffered channel + non-blocking acquire: when saturated the event is
// dropped and logged instead of piling up goroutines.
const webhookDispatchLimit = 8

var webhookDispatchSem = make(chan struct{}, webhookDispatchLimit)

func NewServer(cfg *config.Config, db *database.DB, q *queue.Client, store *storage.LocalStorage, logger *slog.Logger, adminID string) *Server {
	return &Server{
		Cfg:            cfg,
		DB:             db,
		Queue:          q,
		Storage:        store,
		S3:             &storage.S3Storage{Endpoint: cfg.S3Endpoint, Region: cfg.S3Region, Bucket: cfg.S3Bucket, AccessKeyID: cfg.S3AccessKeyID, SecretAccessKey: cfg.S3SecretAccessKey},
		Logger:         logger,
		DefaultAdminID: adminID,
		HTTPClient:     &http.Client{Timeout: 30 * time.Second},
		WebhookClient:  newWebhookHTTPClient(cfg.AllowPrivateNetworkURLs),
		StartedAt:      time.Now(),
		Notifier:       notify.NewDispatcher(cfg, db, q, logger),
	}
}

func (s *Server) getDiskUsageCached(ctx context.Context) storage.DiskUsage {
	s.diskUsageMu.Lock()
	if !s.diskUsageCachedAt.IsZero() && time.Since(s.diskUsageCachedAt) < 60*time.Second {
		cached := s.cachedDiskUsage
		s.diskUsageMu.Unlock()
		return cached
	}
	s.diskUsageMu.Unlock()

	totalBytes, fileCount, err := s.Storage.DiskUsage(ctx)
	if err != nil {
		s.Logger.Warn("failed to compute disk usage", "error", err)
		s.diskUsageMu.Lock()
		cached := s.cachedDiskUsage
		s.diskUsageMu.Unlock()
		return cached
	}

	usage := storage.DiskUsage{
		TotalBytes: totalBytes,
		FileCount:  fileCount,
	}
	s.diskUsageMu.Lock()
	s.cachedDiskUsage = usage
	s.diskUsageCachedAt = time.Now()
	s.diskUsageMu.Unlock()
	return usage
}

func (s *Server) checkDailyParseQuota(ctx context.Context, userID string, adding int) (bool, int, int, error) {
	return checkDailyParseQuotaQ(ctx, s.pool(), userID, adding, s.Cfg.QuotaTimezone)
}

// quotaTimezoneSQL sanitizes an IANA timezone name for interpolation into
// the quota SQL. Only a conservative identifier charset is accepted;
// anything else falls back to Asia/Shanghai so a typo or hostile value can
// never break out of the quoted literal.
func quotaTimezoneSQL(tz string) string {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return "Asia/Shanghai"
	}
	for _, r := range tz {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '/' || r == '-' || r == '+' {
			continue
		}
		return "Asia/Shanghai"
	}
	return tz
}

func checkDailyParseQuotaQ(ctx context.Context, q rowQuerier, userID string, adding int, timezone string) (bool, int, int, error) {
	var quota int
	if err := q.QueryRow(ctx, `SELECT daily_parse_quota FROM users WHERE id = $1::uuid`, userID).Scan(&quota); err != nil {
		return false, 0, 0, err
	}
	tz := quotaTimezoneSQL(timezone)
	var used int
	if err := q.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM parse_tasks WHERE user_id = $1::uuid AND created_at >= (date_trunc('day', now() AT TIME ZONE '%s') AT TIME ZONE '%s')`, tz, tz), userID).Scan(&used); err != nil {
		return false, 0, quota, err
	}
	if quota <= 0 {
		return true, used, quota, nil
	}
	return used+adding <= quota, used, quota, nil
}

func (s *Server) checkStorageQuota(ctx context.Context, userID string) (bool, int64, int64, error) {
	return checkStorageQuotaQ(ctx, s.pool(), userID)
}

func checkStorageQuotaQ(ctx context.Context, q rowQuerier, userID string) (bool, int64, int64, error) {
	var used, quota int64
	if err := q.QueryRow(ctx, `SELECT used_storage_bytes, storage_quota_bytes FROM users WHERE id = $1::uuid`, userID).Scan(&used, &quota); err != nil {
		return false, 0, 0, err
	}
	if quota <= 0 {
		return true, used, quota, nil
	}
	return used < quota, used, quota, nil
}

func parsePagination(r *http.Request) (page, pageSize, offset int) {
	page = 1
	pageSize = 20
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		if p > 10000 {
			p = 10000
		}
		page = p
	}
	if ps, err := strconv.Atoi(r.URL.Query().Get("page_size")); err == nil && ps > 0 {
		if ps > 100 {
			ps = 100
		}
		pageSize = ps
	}
	offset = (page - 1) * pageSize
	return page, pageSize, offset
}

func isValidTaskStatus(s string) bool {
	switch s {
	case "pending", "queued", "running", "retrying", "completed", "failed", "cancelled", "interrupted":
		return true
	default:
		return false
	}
}

func isValidLiveRoomStatus(s string) bool {
	switch s {
	case "unknown", "offline", "live", "check_failed":
		return true
	default:
		return false
	}
}

// platformCacheTTL bounds how long the in-memory platforms snapshot lives.
// isPlatformDisabledForURL runs on every parse/live-room request and used to
// re-query the whole platforms table each time; a short TTL keeps the admin
// toggle effective quickly while absorbing the request-rate query load.
const platformCacheTTL = 45 * time.Second

// platformCacheEntry is an immutable snapshot of the platforms table used
// for URL/host matching. Swapped atomically; readers never see partial state.
type platformCacheEntry struct {
	fetchedAt time.Time
	platforms []platformRow
}

type platformRow struct {
	code    string
	enabled bool
	domains []string
}

// platformDisabledForURL reports whether host matches a platform that is
// currently disabled, using the cached snapshot.
func platformDisabledForURLCached(entry platformCacheEntry, host string) (string, bool) {
	for _, p := range entry.platforms {
		for _, d := range p.domains {
			d = strings.TrimRight(strings.ToLower(strings.TrimSpace(d)), ".")
			if d != "" && d != "*" && (host == d || strings.HasSuffix(host, "."+d)) {
				return p.code, !p.enabled
			}
		}
	}
	return "", false
}

// isPlatformDisabledForURL checks whether the target URL matches a platform explicitly disabled by admin.
func (s *Server) isPlatformDisabledForURL(ctx context.Context, rawURL string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", false
	}
	host := strings.TrimRight(strings.ToLower(parsed.Hostname()), ".")
	if host == "" {
		return "", false
	}
	entry := s.platformSnapshot(ctx)
	if entry == nil {
		return "", false
	}
	return platformDisabledForURLCached(*entry, host)
}

// platformSnapshot returns the cached platforms snapshot, refreshing it when
// missing or older than platformCacheTTL. Concurrent callers share one
// refresh; a failed refresh keeps serving the stale snapshot (a temporary DB
// blip must not silently disable every platform check).
func (s *Server) platformSnapshot(ctx context.Context) *platformCacheEntry {
	s.platformCacheMu.Lock()
	defer s.platformCacheMu.Unlock()
	if s.platformCache != nil && time.Since(s.platformCache.fetchedAt) < platformCacheTTL {
		return s.platformCache
	}
	rows, err := s.DB.Pool.Query(ctx, `SELECT code, enabled, domains FROM platforms WHERE code <> 'generic'`)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("failed to load platforms cache; serving stale snapshot", "error", err)
		}
		return s.platformCache
	}
	defer rows.Close()
	platforms := make([]platformRow, 0, 16)
	for rows.Next() {
		var p platformRow
		if err := rows.Scan(&p.code, &p.enabled, &p.domains); err == nil {
			platforms = append(platforms, p)
		}
	}
	if err := rows.Err(); err != nil && s.Logger != nil {
		s.Logger.Warn("error iterating platforms in isPlatformDisabledForURL", "error", err)
	}
	s.platformCache = &platformCacheEntry{fetchedAt: time.Now(), platforms: platforms}
	return s.platformCache
}

// invalidatePlatformCache drops the cached platforms snapshot so the next
// isPlatformDisabledForURL call re-queries. Called after admin platform
// toggles and any other write that changes enabled state.
func (s *Server) invalidatePlatformCache() {
	s.platformCacheMu.Lock()
	s.platformCache = nil
	s.platformCacheMu.Unlock()
}

// isPlatformDisabledByCode checks whether a specific platform code is explicitly disabled.
func (s *Server) isPlatformDisabledByCode(ctx context.Context, code string) bool {
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return false
	}
	var enabled bool
	err := s.DB.Pool.QueryRow(ctx, `SELECT enabled FROM platforms WHERE code = $1`, code).Scan(&enabled)
	if err != nil {
		return false
	}
	return !enabled
}

func (s *Server) recordSystemLog(ctx context.Context, service, level string, taskID, platformCode *string, message string, extra map[string]any) {
	if s.DB == nil {
		return
	}
	if extra == nil {
		extra = map[string]any{}
	}
	ctxBytes, _ := json.Marshal(extra)
	_, _ = s.DB.Pool.Exec(ctx, `
		INSERT INTO system_logs (service, level, task_id, platform_code, message, context)
		VALUES ($1, $2, $3::uuid, $4, $5, $6::jsonb)
	`, service, level, taskID, platformCode, message, string(ctxBytes))
}

// StreamTaskEvents serves real-time Server-Sent Events (SSE) backed by Redis Pub/Sub,
// isolated per authenticated user so tenants never see each other's events.
func (s *Server) StreamTaskEvents(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	role := middleware.RoleFromContext(r.Context())

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	pubsub := s.Queue.SubscribeEvents(r.Context())
	defer pubsub.Close()

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"connected\",\"timestamp\":\"%s\"}\n\n", time.Now().UTC().Format(time.RFC3339))
	flusher.Flush()

	ch := pubsub.Channel()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, "event: heartbeat\ndata: {\"timestamp\":\"%s\"}\n\n", time.Now().UTC().Format(time.RFC3339))
			flusher.Flush()
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if strings.ContainsAny(msg.Payload, "\r\n") {
				s.Logger.Warn("dropping SSE event payload containing CR/LF")
				continue
			}
			var ev queue.TaskEvent
			if err := json.Unmarshal([]byte(msg.Payload), &ev); err != nil {
				s.Logger.Warn("dropping unparseable SSE event payload", "error", err)
				continue
			}
			if ev.UserID != "" && ev.UserID != uid && role != "admin" {
				continue
			}
			if ev.UserID == "" && role != "admin" {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: task_event\ndata: %s\n\n", msg.Payload)
			flusher.Flush()
		}
	}
}

func isValidUUID(s string) bool {
	_, err := uuid.Parse(strings.TrimSpace(s))
	return err == nil
}

func (s *Server) dispatchUserWebhook(userID, eventType, taskType, taskID, status string) {
	if !isValidUUID(userID) {
		return
	}
	select {
	case webhookDispatchSem <- struct{}{}:
	default:
		s.Logger.Warn("webhook dispatch queue saturated; dropping event", "user_id", userID, "task_id", taskID)
		return
	}
	go func() {
		defer func() { <-webhookDispatchSem }()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		var webhookURL *string
		var webhookFmt string
		if err := s.DB.Pool.QueryRow(ctx, `SELECT webhook_url, COALESCE(preferences->>'webhook_format', 'generic') FROM user_settings WHERE user_id = $1::uuid`, userID).Scan(&webhookURL, &webhookFmt); err != nil {
			return
		}
		if webhookURL == nil || strings.TrimSpace(*webhookURL) == "" {
			return
		}
		// Non-generic chat webhooks (discord/feishu/wecom/dingtalk/ntfy) receive
		// human-readable formatted alerts via notify.Dispatcher instead of raw JSON.
		if f := strings.ToLower(strings.TrimSpace(webhookFmt)); f != "" && f != "generic" {
			return
		}
		target := strings.TrimSpace(*webhookURL)
		if _, err := security.ValidateExternalURL(ctx, target, s.Cfg.AllowPrivateNetworkURLs); err != nil {
			s.Logger.Warn("skipped unsafe webhook_url", "user_id", userID, "error", err)
			return
		}
		body, err := json.Marshal(map[string]any{
			"event":     eventType,
			"task_type": taskType,
			"task_id":   taskID,
			"status":    status,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			return
		}
		client := s.WebhookClient
		if client == nil {
			client = newWebhookHTTPClient(s.Cfg.AllowPrivateNetworkURLs)
		}
		// HMAC-SHA256 signature over the exact request body so receivers
		// can verify authenticity (X-Aclex-Signature-256: <hex>). Keyed
		// by the dedicated WEBHOOK_SIGNING_SECRET; when it is unset the
		// header is omitted entirely — JWT_SECRET is deliberately NOT used
		// as a fallback so a webhook signature leak never compromises JWTs.
		var sig string
		if webhookSecret := strings.TrimSpace(s.Cfg.WebhookSigningSecret); webhookSecret != "" {
			sig = hmacSHA256Hex([]byte(webhookSecret), body)
		}
		// Bounded retry with exponential backoff: only transport errors and
		// 5xx responses are retried; 4xx (bad URL config on the receiver
		// side) is terminal and logged once.
		const maxAttempts = 3
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "Aclex-Webhook/"+s.Cfg.AppVersion)
			if sig != "" {
				req.Header.Set("X-Aclex-Signature-256", sig)
			}
			resp, err := client.Do(req)
			if err != nil {
				if attempt == maxAttempts || ctx.Err() != nil {
					s.Logger.Warn("webhook delivery failed", "user_id", userID, "task_id", taskID, "attempts", attempt, "error", security.RedactText(err.Error()))
					return
				}
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				if resp.StatusCode < 500 {
					if resp.StatusCode >= 400 {
						s.Logger.Warn("webhook endpoint returned error status", "user_id", userID, "task_id", taskID, "status_code", resp.StatusCode)
					}
					return
				}
				if attempt == maxAttempts || ctx.Err() != nil {
					s.Logger.Warn("webhook endpoint returned error status", "user_id", userID, "task_id", taskID, "attempts", attempt, "status_code", resp.StatusCode)
					return
				}
			}
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second // 1s, 2s
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
		}
	}()
}

// hmacSHA256Hex returns the hex-encoded HMAC-SHA256 of data under key.
func hmacSHA256Hex(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}
