package middleware

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

type ctxKey string

const (
	ContextUserIDKey      ctxKey = "user_id"
	ContextRoleKey        ctxKey = "user_role"
	ContextAuthMethodKey  ctxKey = "auth_method"
	ContextScopesKey      ctxKey = "api_key_scopes"
	ContextSaveToKey      ctxKey = "api_key_save_to"
	ContextSaveDirKey     ctxKey = "api_key_save_dir"
	TokenTypeStreamTicket        = "stream_ticket"

	// ScopeParse is the least-privilege scope for Apple Shortcuts: the key
	// may only run the synchronous parse endpoint and download that parse
	// result. It grants no library, recording, room or settings access.
	ScopeParse = "parse"

	AuthMethodJWT          = "jwt"
	AuthMethodAPIKey       = "api_key"
	AuthMethodStreamTicket = "stream_ticket"
	AuthMethodFallback     = "fallback"
)

// Claims defines the JWT claims for both master access tokens and short-lived scoped stream tickets.
type Claims struct {
	Role       string `json:"role,omitempty"`
	TokenType  string `json:"typ,omitempty"`
	Purpose    string `json:"purpose,omitempty"`
	ResourceID string `json:"rid,omitempty"`
	jwt.RegisteredClaims
}

func UserIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ContextUserIDKey).(string)
	return v
}

func RoleFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ContextRoleKey).(string)
	return v
}

// AuthMethodFromContext reports how the request authenticated
// (jwt / api_key / stream_ticket / fallback).
func AuthMethodFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ContextAuthMethodKey).(string)
	return v
}

// ScopesFromContext returns the API key scopes (nil for JWT sessions,
// which are unrestricted by scope).
func ScopesFromContext(ctx context.Context) []string {
	v, _ := ctx.Value(ContextScopesKey).([]string)
	return v
}

// CanRead reports whether the current authentication may read media:
// JWT sessions always may; API keys need an explicit read (or admin)
// scope — a write-only key must not mint stream tickets or read media.
func CanRead(ctx context.Context) bool {
	if AuthMethodFromContext(ctx) != AuthMethodAPIKey {
		return true
	}
	return hasScope(ScopesFromContext(ctx), "read")
}

// HasParseScope reports whether the API key carries the parse scope.
func HasParseScope(ctx context.Context) bool {
	if AuthMethodFromContext(ctx) != AuthMethodAPIKey {
		return false
	}
	return hasExplicitScope(ScopesFromContext(ctx), ScopeParse)
}

// IsParseOnlyKey reports whether the API key is restricted to the parse
// allowlist: it holds the parse scope but no read/write/admin scope that
// would widen it.
func IsParseOnlyKey(ctx context.Context) bool {
	if !HasParseScope(ctx) {
		return false
	}
	scopes := ScopesFromContext(ctx)
	return !hasScope(scopes, "read") && !hasScope(scopes, "write")
}

// APIKeySaveBindingFromContext returns the save destination bound to the
// API key at creation time. saveTo is "" when the key follows the owner's
// global Shortcuts auto-save setting, "none" for phone-only, or one of
// local/openlist/r2/s3/default. saveDir is the bound OpenList directory or
// object-storage prefix ("" = the configured default).
func APIKeySaveBindingFromContext(ctx context.Context) (saveTo, saveDir string) {
	saveTo, _ = ctx.Value(ContextSaveToKey).(string)
	saveDir, _ = ctx.Value(ContextSaveDirKey).(string)
	return saveTo, saveDir
}

// parseOnlyRouteAllowed is the complete allowlist for parse-only keys:
// run a synchronous parse, and download a parse task's media (the same
// file the signed ticket in the parse response already grants).
func parseOnlyRouteAllowed(method, path string) bool {
	if method == http.MethodPost && path == "/api/v1/parser/auto" {
		return true
	}
	if method == http.MethodGet || method == http.MethodHead {
		if strings.HasPrefix(path, "/api/v1/parser/tasks/") && strings.HasSuffix(path, "/media") {
			rest := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/parser/tasks/"), "/media")
			return rest != "" && !strings.Contains(rest, "/")
		}
	}
	return false
}

type rateWindow struct {
	mu        sync.Mutex
	buckets   map[string]*keyBucket
	lastSweep time.Time
}

type keyBucket struct {
	count   int
	resetAt time.Time
}

func newRateWindow() *rateWindow {
	return &rateWindow{
		buckets:   make(map[string]*keyBucket),
		lastSweep: time.Now(),
	}
}

func (rw *rateWindow) pruneLocked(now time.Time) {
	if len(rw.buckets) <= 1000 && now.Sub(rw.lastSweep) < 5*time.Minute {
		return
	}
	for k, b := range rw.buckets {
		if now.After(b.resetAt) {
			delete(rw.buckets, k)
		}
	}
	rw.lastSweep = now
}

func (rw *rateWindow) allow(key string, limit int) bool {
	if limit <= 0 {
		return true
	}
	now := time.Now()
	rw.mu.Lock()
	defer rw.mu.Unlock()
	rw.pruneLocked(now)
	b, ok := rw.buckets[key]
	if !ok || now.After(b.resetAt) {
		rw.buckets[key] = &keyBucket{count: 1, resetAt: now.Add(time.Minute)}
		return true
	}
	if b.count >= limit {
		return false
	}
	b.count++
	return true
}

func parseTrustedProxyNets(cidrs []string) []*net.IPNet {
	var nets []*net.IPNet
	for _, raw := range cidrs {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.Contains(s, "/") {
			if _, ipNet, err := net.ParseCIDR(s); err == nil {
				nets = append(nets, ipNet)
			}
			continue
		}
		if ip := net.ParseIP(s); ip != nil {
			maskBits := 128
			if v4 := ip.To4(); v4 != nil {
				ip = v4
				maskBits = 32
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(maskBits, maskBits)})
		}
	}
	return nets
}

func isTrustedProxy(ip net.IP, trustedNets []*net.IPNet) bool {
	if ip == nil || len(trustedNets) == 0 {
		return false
	}
	for _, n := range trustedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// IsTrustedProxyRequest reports whether the direct peer is a configured
// trusted proxy; only then may X-Forwarded-* headers be believed.
func IsTrustedProxyRequest(cfg *config.Config, r *http.Request) bool {
	if cfg == nil || r == nil {
		return false
	}
	remoteHost := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = h
	}
	return isTrustedProxy(net.ParseIP(remoteHost), parseTrustedProxyNets(cfg.TrustedProxyCIDRs))
}

// ClientIP returns the caller's IP address, consulting proxy forwarding headers
// ONLY when the direct peer belongs to cfg.TrustedProxyCIDRs.
func ClientIP(cfg *config.Config, r *http.Request) string {
	if r == nil {
		return ""
	}
	var trustedNets []*net.IPNet
	trustCF := false
	if cfg != nil {
		trustedNets = parseTrustedProxyNets(cfg.TrustedProxyCIDRs)
		trustCF = cfg.TrustCloudflareHeaders
	}
	return clientIP(r, trustedNets, trustCF)
}

func clientIP(r *http.Request, trustedNets []*net.IPNet, trustCloudflare bool) string {
	remoteHost := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = h
	}
	remoteIP := net.ParseIP(remoteHost)
	if isTrustedProxy(remoteIP, trustedNets) {
		if trustCloudflare {
			if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
				if parsed := net.ParseIP(cf); parsed != nil {
					return parsed.String()
				}
			}
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			// Walk from right to left to find the first untrusted hop appended by our proxy.
			var fallback string
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				parsed := net.ParseIP(candidate)
				if parsed == nil {
					continue
				}
				if fallback == "" {
					fallback = parsed.String()
				}
				if !isTrustedProxy(parsed, trustedNets) {
					return parsed.String()
				}
			}
			if fallback != "" {
				return fallback
			}
		}
	}
	return remoteHost
}

// loginAccountKey extracts the account identifier from a login JSON body
// without consuming it (the body is restored for the handler). It returns
// "" when no account can be determined.
func loginAccountKey(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return ""
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var payload struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(payload.Email))
}

// LoginRateLimit applies per-minute rate limits to authentication
// endpoints: per client IP and per account, so credential stuffing
// against one account is throttled even when spread across IPs.
func LoginRateLimit(cfg *config.Config, limitPerMin int) func(http.Handler) http.Handler {
	if limitPerMin <= 0 {
		limitPerMin = 20
	}
	accountLimit := limitPerMin / 2
	if accountLimit < 5 {
		accountLimit = 5
	}
	var trustedNets []*net.IPNet
	trustCF := false
	if cfg != nil {
		trustedNets = parseTrustedProxyNets(cfg.TrustedProxyCIDRs)
		trustCF = cfg.TrustCloudflareHeaders
	}
	limiter := newRateWindow()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !limiter.allow("ip:"+clientIP(r, trustedNets, trustCF), limitPerMin) {
				response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded, "too many login attempts; please try again later")
				return
			}
			if account := loginAccountKey(r); account != "" {
				if !limiter.allow("acct:"+account, accountLimit) {
					response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded, "too many login attempts for this account; please try again later")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MetricsAccess restricts /metrics to requests with a valid X-Internal-Token
// or direct private/loopback connections without proxy forwarding headers.
func MetricsAccess(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := r.Header.Get("X-Internal-Token")
			if tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(cfg.InternalServiceToken)) == 1 {
				next.ServeHTTP(w, r)
				return
			}
			if r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("CF-Connecting-IP") == "" &&
				r.Header.Get("X-Real-IP") == "" && r.Header.Get("Forwarded") == "" {
				remoteHost := r.RemoteAddr
				if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
					remoteHost = h
				}
				if ip := net.ParseIP(remoteHost); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
					next.ServeHTTP(w, r)
					return
				}
			}
			response.Error(w, http.StatusForbidden, response.CodeForbidden, "metrics access denied")
		})
	}
}

func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	allowAll := false
	originSet := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		normalized := strings.TrimRight(strings.TrimSpace(o), "/")
		if normalized == "" {
			continue
		}
		if normalized == "*" {
			allowAll = true
		}
		originSet[normalized] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Origin")
			origin := r.Header.Get("Origin")
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if _, ok := originSet[origin]; ok && origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Key, X-Internal-Token")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MaxBodySize guards JSON/API endpoints against unbounded request body OOMs.
func MaxBodySize(limitBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, limitBytes)
			}
			next.ServeHTTP(w, r)
		})
	}
}

func RequestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			next.ServeHTTP(w, r)
			logger.Info("http_request",
				"method", r.Method,
				"path", r.URL.Path,
				"remote", r.RemoteAddr,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		})
	}
}

func hasScope(scopes []string, target string) bool {
	for _, s := range scopes {
		if s == target || s == "*" || s == "admin" {
			return true
		}
	}
	return false
}

func hasExplicitScope(scopes []string, target string) bool {
	for _, s := range scopes {
		if s == target {
			return true
		}
	}
	return false
}

func extractMediaIDFromPath(path string) string {
	if strings.HasPrefix(path, "/api/v1/parser/tasks/") && strings.HasSuffix(path, "/media") {
		rest := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/parser/tasks/"), "/media")
		if rest != "" && !strings.Contains(rest, "/") {
			return rest
		}
		return ""
	}
	if !strings.HasPrefix(path, "/api/v1/media/") {
		return ""
	}
	rest := strings.TrimPrefix(path, "/api/v1/media/")
	switch {
	case strings.HasSuffix(rest, "/stream"):
		rest = strings.TrimSuffix(rest, "/stream")
	case strings.HasSuffix(rest, "/download"):
		rest = strings.TrimSuffix(rest, "/download")
	case strings.HasSuffix(rest, "/cover"):
		rest = strings.TrimSuffix(rest, "/cover")
	default:
		return ""
	}
	if rest == "" || strings.Contains(rest, "/") {
		return ""
	}
	return rest
}

func allowsQueryToken(path string) bool {
	if path == "/api/v1/tasks/stream" {
		return true
	}
	return extractMediaIDFromPath(path) != ""
}

// validateStreamTicket checks a ?token= scoped stream ticket for SSE/media
// paths. It returns the user id and DB role when the ticket is valid and
// scoped to this exact resource.
func validateStreamTicket(cfg *config.Config, db *database.DB, r *http.Request) (string, string, bool) {
	if !allowsQueryToken(r.URL.Path) {
		return "", "", false
	}
	tokenStr := strings.TrimSpace(r.URL.Query().Get("token"))
	if tokenStr == "" {
		return "", "", false
	}
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, jwt.ErrSignatureInvalid
		}
		return []byte(cfg.JWTSecret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !token.Valid || claims.TokenType != TokenTypeStreamTicket {
		return "", "", false
	}
	if r.URL.Path == "/api/v1/tasks/stream" {
		if claims.Purpose != "sse" {
			return "", "", false
		}
	} else {
		mediaID := r.PathValue("id")
		if mediaID == "" {
			mediaID = extractMediaIDFromPath(r.URL.Path)
		}
		if claims.Purpose != "media" || mediaID == "" || claims.ResourceID != mediaID {
			return "", "", false
		}
	}
	uid := strings.TrimSpace(claims.Subject)
	if _, err := uuid.Parse(uid); err != nil {
		return "", "", false
	}
	var dbRole string
	var isActive bool
	if err := db.Pool.QueryRow(r.Context(), `SELECT role, is_active FROM users WHERE id = $1::uuid`, uid).Scan(&dbRole, &isActive); err != nil || !isActive {
		return "", "", false
	}
	return uid, dbRole, true
}

// Auth supports Bearer JWT, X-API-Key (for API/commercial integrations),
// or default personal admin fallback ONLY when ALLOW_UNAUTHENTICATED_ADMIN=true.
func Auth(cfg *config.Config, db *database.DB, defaultAdminID string) func(http.Handler) http.Handler {
	limiter := newRateWindow()

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 0. A valid scoped stream ticket on a media/SSE path wins over
			// any X-API-Key header. Download URLs handed to Shortcuts/apps are
			// signed with such a ticket; a stale/wrong API key header on the
			// download step must not 401 an otherwise authorized request.
			if uid, role, ok := validateStreamTicket(cfg, db, r); ok {
				ctx := context.WithValue(r.Context(), ContextUserIDKey, uid)
				ctx = context.WithValue(ctx, ContextRoleKey, role)
				ctx = context.WithValue(ctx, ContextAuthMethodKey, AuthMethodStreamTicket)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			// 1. Check X-API-Key header
			if apiKey := strings.TrimSpace(r.Header.Get("X-API-Key")); apiKey != "" {
				hash := security.HashAPIKey(apiKey)
				var userID, role string
				var scopes []string
				var rateLimit int
				var saveTo, saveDir string
				err := db.Pool.QueryRow(r.Context(), `
					SELECT ak.user_id::text, u.role, ak.scopes, ak.rate_limit_per_min,
					       COALESCE(ak.save_to, ''), COALESCE(ak.save_dir, '')
					FROM api_keys ak
					JOIN users u ON u.id = ak.user_id
					WHERE ak.key_hash = $1 AND ak.is_active = TRUE AND u.is_active = TRUE
					  AND (ak.expires_at IS NULL OR ak.expires_at > NOW())
				`, hash).Scan(&userID, &role, &scopes, &rateLimit, &saveTo, &saveDir)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid or expired API key")
						return
					}
					response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "authentication service temporarily unavailable")
					return
				}
				effectiveLimit := rateLimit
				if r.Method == http.MethodGet && extractMediaIDFromPath(r.URL.Path) != "" && effectiveLimit > 0 {
					// Media proxy fetches 1 request per gallery image; allow generous burst so multi-image Shortcuts don't hit 429.
					if boosted := effectiveLimit * 5; boosted > effectiveLimit {
						effectiveLimit = boosted
					}
					if effectiveLimit < 300 {
						effectiveLimit = 300
					}
				}
				if !limiter.allow(hash, effectiveLimit) {
					response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded, "API key rate limit exceeded")
					return
				}
				// Credential management is session-only: an API key must
				// never mint/revoke other keys (self-renewal) or change
				// the account password.
				if strings.HasPrefix(r.URL.Path, "/api/v1/auth/api-keys") || r.URL.Path == "/api/v1/auth/change-password" {
					response.Error(w, http.StatusForbidden, response.CodeForbidden, "API keys cannot manage credentials; sign in with a session token")
					return
				}
				// Parse-only keys (the Shortcuts default) are confined to
				// the parse allowlist regardless of HTTP method: no media
				// library, recordings, rooms, settings or uploads.
				parseOnly := hasExplicitScope(scopes, ScopeParse) && !hasScope(scopes, "read") && !hasScope(scopes, "write")
				if parseOnly && !parseOnlyRouteAllowed(r.Method, r.URL.Path) {
					response.Error(w, http.StatusForbidden, response.CodeForbidden, "API key is parse-only; it can only call POST /api/v1/parser/auto and download the result")
					return
				}
				isReadMethod := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
				// Minting a stream ticket grants media read access, so it
				// requires read scope even though it is a POST.
				if r.URL.Path == "/api/v1/auth/stream-token" {
					isReadMethod = true
				}
				if parseOnly {
					// Allowlisted above; neither read nor write scope applies.
				} else if isReadMethod {
					if !hasScope(scopes, "read") {
						response.Error(w, http.StatusForbidden, response.CodeForbidden, "API key missing read scope")
						return
					}
				} else if !hasScope(scopes, "write") {
					response.Error(w, http.StatusForbidden, response.CodeForbidden, "API key missing write scope")
					return
				}
				// Downgrade role unless key explicitly holds admin scope
				effectiveRole := role
				if role == "admin" && !hasExplicitScope(scopes, "admin") {
					effectiveRole = "user"
				}
				_, _ = db.Pool.Exec(r.Context(), `UPDATE api_keys SET last_used_at = NOW() WHERE key_hash = $1`, hash)
				ctx := context.WithValue(r.Context(), ContextUserIDKey, userID)
				ctx = context.WithValue(ctx, ContextRoleKey, effectiveRole)
				ctx = context.WithValue(ctx, ContextAuthMethodKey, AuthMethodAPIKey)
				ctx = context.WithValue(ctx, ContextScopesKey, scopes)
				ctx = context.WithValue(ctx, ContextSaveToKey, saveTo)
				ctx = context.WithValue(ctx, ContextSaveDirKey, saveDir)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			// 2. Check Authorization: Bearer <token> or query ?token= (restricted to SSE & media stream/download)
			tokenStr := ""
			fromQuery := false
			authHeader := r.Header.Get("Authorization")
			if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
				tokenStr = strings.TrimSpace(authHeader[7:])
			} else if allowsQueryToken(r.URL.Path) {
				if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
					tokenStr = q
					fromQuery = true
				}
			}

			if tokenStr != "" {
				claims := &Claims{}
				token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
					if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
						return nil, jwt.ErrSignatureInvalid
					}
					return []byte(cfg.JWTSecret), nil
				}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
				if err != nil || !token.Valid {
					response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid or expired bearer token")
					return
				}
				if fromQuery {
					if claims.TokenType != TokenTypeStreamTicket {
						response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "query token must be a scoped stream ticket")
						return
					}
					if r.URL.Path == "/api/v1/tasks/stream" {
						if claims.Purpose != "sse" {
							response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid stream ticket purpose for SSE")
							return
						}
					} else {
						mediaID := r.PathValue("id")
						if mediaID == "" {
							mediaID = extractMediaIDFromPath(r.URL.Path)
						}
						if claims.Purpose != "media" || mediaID == "" || claims.ResourceID != mediaID {
							response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid stream ticket scope for media resource")
							return
						}
					}
				} else if claims.TokenType == TokenTypeStreamTicket {
					response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "stream ticket cannot be used for general API access")
					return
				}
				uid := strings.TrimSpace(claims.Subject)
				if _, err := uuid.Parse(uid); err != nil {
					response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid subject in token")
					return
				}
				var dbRole string
				var isActive bool
				if err := db.Pool.QueryRow(r.Context(), `SELECT role, is_active FROM users WHERE id = $1::uuid`, uid).Scan(&dbRole, &isActive); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "user account is inactive or not found")
						return
					}
					response.Error(w, http.StatusServiceUnavailable, response.CodeInternalError, "authentication service temporarily unavailable")
					return
				} else if !isActive {
					response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "user account is inactive or not found")
					return
				}
				// Generous per-user ceiling so a leaked session token
				// cannot hammer the API unbounded; media proxy bursts
				// (one request per gallery image) stay well under it.
				if !fromQuery && !limiter.allow("jwt:"+uid, 1200) {
					response.Error(w, http.StatusTooManyRequests, response.CodeQuotaExceeded, "rate limit exceeded; please try again later")
					return
				}
				ctx := context.WithValue(r.Context(), ContextUserIDKey, uid)
				ctx = context.WithValue(ctx, ContextRoleKey, dbRole)
				ctx = context.WithValue(ctx, ContextAuthMethodKey, AuthMethodJWT)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			// 3. Explicit opt-in single-user LAN fallback only when ALLOW_UNAUTHENTICATED_ADMIN=true
			if cfg.AllowUnauthenticatedAdmin && defaultAdminID != "" {
				ctx := context.WithValue(r.Context(), ContextUserIDKey, defaultAdminID)
				ctx = context.WithValue(ctx, ContextRoleKey, "admin")
				ctx = context.WithValue(ctx, ContextAuthMethodKey, AuthMethodFallback)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "authentication required")
		})
	}
}

func InternalAuth(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := r.Header.Get("X-Internal-Token")
			if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(cfg.InternalServiceToken)) != 1 {
				response.Error(w, http.StatusUnauthorized, response.CodeUnauthorized, "invalid internal service token")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
