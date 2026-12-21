package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/models"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

func isPlatformCookieRequired(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "bilibili", "douyin", "kuaishou", "instagram", "twitter":
		return true
	default:
		return false
	}
}

func (s *Server) ListPlatforms(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	category := r.URL.Query().Get("category")
	query := `
		SELECT p.id::text, p.code, p.name, p.category, p.engine, p.enabled,
		       p.capabilities, p.version, p.health_status, p.last_health_check_at,
		       p.last_error, p.domains,
		       EXISTS (SELECT 1 FROM platform_credentials pc WHERE pc.platform_id = p.id AND pc.user_id = $1::uuid AND pc.is_active = TRUE) AS has_credentials,
		       p.cookie_account,
		       p.updated_at
		FROM platforms p
	`
	args := []any{uid}
	if category != "" {
		query += ` WHERE p.category = $2`
		args = append(args, category)
	}
	query += ` ORDER BY p.code ASC`

	rows, err := s.DB.Pool.Query(r.Context(), query, args...)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to query platforms")
		return
	}
	defer rows.Close()

	items := make([]models.Platform, 0)
	for rows.Next() {
		var p models.Platform
		if err := rows.Scan(
			&p.ID, &p.Code, &p.Name, &p.Category, &p.Engine, &p.Enabled,
			&p.Capabilities, &p.Version, &p.HealthStatus, &p.LastHealthCheckAt,
			&p.LastError, &p.Domains, &p.HasCredentials, &p.CookieAccount, &p.UpdatedAt,
		); err != nil {
			s.Logger.Error("failed to scan platform row", "error", err)
			response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read platforms")
			return
		}
		p.CookieRequired = isPlatformCookieRequired(p.Code)
		items = append(items, p)
	}
	if err := rows.Err(); err != nil {
		s.Logger.Error("failed iterating platform rows", "error", err)
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to read platforms")
		return
	}
	response.OK(w, items)
}

func (s *Server) TogglePlatform(w http.ResponseWriter, r *http.Request) {
	if middleware.RoleFromContext(r.Context()) != "admin" {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "admin role required to toggle global platforms")
		return
	}
	code := strings.ToLower(strings.TrimSpace(r.PathValue("code")))
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json")
		return
	}
	cmd, err := s.DB.Pool.Exec(r.Context(), `UPDATE platforms SET enabled = $2 WHERE code = $1`, code, req.Enabled)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to update platform")
		return
	}
	if cmd.RowsAffected() == 0 {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "platform not found")
		return
	}
	// Admin toggled a platform: drop the cached snapshot so URL-based
	// platform checks see the new state immediately instead of after the
	// next TTL expiry.
	s.invalidatePlatformCache()
	s.recordSystemLog(r.Context(), "api", "info", nil, &code, "platform toggle updated", map[string]any{"enabled": req.Enabled})
	response.OK(w, map[string]any{"code": code, "enabled": req.Enabled})
}

func (s *Server) SavePlatformCredentials(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	code := strings.ToLower(strings.TrimSpace(r.PathValue("code")))
	var req struct {
		Label          string `json:"label"`
		CredentialType string `json:"credential_type"`
		Payload        string `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "credential payload is required")
		return
	}
	req.Payload = strings.TrimSpace(req.Payload)
	req.Label = strings.TrimSpace(req.Label)
	req.CredentialType = strings.ToLower(strings.TrimSpace(req.CredentialType))
	if req.Payload == "" || len(req.Payload) > 256<<10 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "credential payload is required and must be at most 256KB")
		return
	}
	if req.Label == "" {
		req.Label = "default"
	} else if utf8.RuneCountInString(req.Label) > 120 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "label must be at most 120 characters")
		return
	}
	if req.CredentialType == "" {
		req.CredentialType = "cookie"
	} else {
		switch req.CredentialType {
		case "cookie", "token", "header", "api_key":
		default:
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "credential_type must be cookie, token, header, or api_key")
			return
		}
	}

	var platformID string
	if err := s.DB.Pool.QueryRow(r.Context(), `SELECT id::text FROM platforms WHERE code = $1`, code).Scan(&platformID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "platform not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load platform")
		return
	}

	ciphertext, nonce, err := security.EncryptAESGCM(s.Cfg.CredentialEncryptionKey, []byte(req.Payload))
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "credential encryption failed; verify CREDENTIAL_ENCRYPTION_KEY")
		return
	}

	_, err = s.DB.Pool.Exec(r.Context(), `
		INSERT INTO platform_credentials (user_id, platform_id, label, credential_type, encrypted_payload, nonce, is_active)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, TRUE)
		ON CONFLICT (user_id, platform_id, label)
		DO UPDATE SET encrypted_payload = EXCLUDED.encrypted_payload, nonce = EXCLUDED.nonce, credential_type = EXCLUDED.credential_type, is_active = TRUE, updated_at = NOW()
	`, uid, platformID, req.Label, req.CredentialType, ciphertext, nonce)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to save credentials")
		return
	}

	if s.Notifier != nil {
		s.Notifier.ClearCookieExpiredCooldown(r.Context(), uid, code)
	}
	s.recordSystemLog(r.Context(), "api", "info", nil, &code, "platform credentials updated (encrypted AES-256-GCM)", map[string]any{"label": req.Label, "type": req.CredentialType})
	response.OK(w, map[string]any{"platform_code": code, "label": req.Label, "encrypted": true})
}

// InternalGetPlatformCredential decrypts active platform credentials for internal workers (parser/downloader/recorder).
func (s *Server) InternalGetPlatformCredential(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	platformCode := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("platform_code")))
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))

	if !isValidUUID(userID) {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "valid user_id is required")
		return
	}

	if platformCode == "" && rawURL != "" {
		if parsed, err := url.Parse(rawURL); err == nil {
			host := strings.TrimRight(strings.ToLower(parsed.Hostname()), ".")
			if host != "" {
				rows, err := s.DB.Pool.Query(r.Context(), `SELECT code, domains FROM platforms WHERE enabled = TRUE AND code <> 'generic'`)
				if err == nil {
					defer rows.Close()
					for rows.Next() {
						var code string
						var domains []string
						if err := rows.Scan(&code, &domains); err == nil {
							for _, d := range domains {
								d = strings.TrimRight(strings.ToLower(strings.TrimSpace(d)), ".")
								if d != "" && d != "*" && (host == d || strings.HasSuffix(host, "."+d)) {
									platformCode = code
									break
								}
							}
						}
						if platformCode != "" {
							break
						}
					}
					if err := rows.Err(); err != nil && s.Logger != nil {
						s.Logger.Warn("error iterating platforms in InternalGetPlatformCredential", "error", err)
					}
				}
			}
		}
	}

	if platformCode == "" || platformCode == "generic" {
		response.Error(w, http.StatusNotFound, response.CodeNotFound, "no matching platform credential")
		return
	}
	// When the caller names both a platform and a URL, the URL host
	// must belong to that platform; otherwise its cookie could be
	// handed out for use against a third-party host.
	if rawURL != "" {
		parsed, perr := url.Parse(rawURL)
		if perr != nil || parsed.Hostname() == "" {
			response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid url")
			return
		}
		var domains []string
		if err := s.DB.Pool.QueryRow(r.Context(), `SELECT domains FROM platforms WHERE code = $1`, platformCode).Scan(&domains); err != nil {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "no matching platform credential")
			return
		}
		if !hostMatchesDomains(parsed.Hostname(), domains) {
			response.Error(w, http.StatusForbidden, response.CodeForbidden, "url host does not match platform")
			return
		}
	}

	var credType string
	var ciphertext, nonce []byte
	err := s.DB.Pool.QueryRow(r.Context(), `
		SELECT pc.credential_type, pc.encrypted_payload, pc.nonce
		FROM platform_credentials pc
		JOIN platforms p ON p.id = pc.platform_id
		WHERE pc.user_id = $1::uuid
		  AND p.code = $2
		  AND p.enabled = TRUE
		  AND pc.is_active = TRUE
		  AND (pc.expires_at IS NULL OR pc.expires_at > NOW())
		ORDER BY pc.updated_at DESC
		LIMIT 1
	`, userID, platformCode).Scan(&credType, &ciphertext, &nonce)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "no active credentials found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load platform credentials")
		return
	}

	plaintext, err := security.DecryptAESGCM(s.Cfg.CredentialEncryptionKey, ciphertext, nonce)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to decrypt platform credentials")
		return
	}

	response.OK(w, map[string]any{
		"platform_code":   platformCode,
		"credential_type": credType,
		"payload":         string(plaintext),
	})
}

func (s *Server) CheckPlatformHealth(w http.ResponseWriter, r *http.Request) {
	if middleware.RoleFromContext(r.Context()) != "admin" {
		response.Error(w, http.StatusForbidden, response.CodeForbidden, "admin role required to run platform health check")
		return
	}
	code := strings.ToLower(strings.TrimSpace(r.PathValue("code")))
	var exists int
	if err := s.DB.Pool.QueryRow(r.Context(), `SELECT 1 FROM platforms WHERE code = $1`, code).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "platform not found")
			return
		}
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to load platform")
		return
	}
	uid := middleware.UserIDFromContext(r.Context())
	healthURL := s.Cfg.ParserServiceURL + "/internal/platforms/" + url.PathEscape(code) + "/health?user_id=" + url.QueryEscape(uid)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, healthURL, nil)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "failed to construct health check request")
		return
	}
	req.Header.Set("X-Internal-Token", s.Cfg.InternalServiceToken)
	resp, err := s.HTTPClient.Do(req)
	status := "healthy"
	var errMsg *string
	var cookieAccount *string
	var checkMsg string
	var cookieStatus string
	if err != nil {
		status = "degraded"
		msg := security.RedactText(err.Error())
		errMsg = &msg
	} else {
		defer resp.Body.Close()
		var healthResp struct {
			Healthy      bool   `json:"healthy"`
			CookieStatus string `json:"cookie_status"`
			Account      string `json:"account"`
			Message      string `json:"message"`
			Error        string `json:"error"`
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&healthResp)
		checkMsg = strings.TrimSpace(healthResp.Message)
		cookieStatus = strings.ToLower(strings.TrimSpace(healthResp.CookieStatus))
		if acc := strings.TrimSpace(healthResp.Account); acc != "" {
			cookieAccount = &acc
		}
		if resp.StatusCode >= 400 || decodeErr != nil || !healthResp.Healthy {
			status = "degraded"
			msg := strings.TrimSpace(healthResp.Error)
			if msg == "" {
				msg = "parser service adapter reported unhealthy"
			}
			errMsg = &msg
		}
	}
	_, _ = s.DB.Pool.Exec(r.Context(), `
		UPDATE platforms SET health_status = $2, last_health_check_at = NOW(), last_error = $3, cookie_account = $4 WHERE code = $1
	`, code, status, errMsg, cookieAccount)
	if s.Notifier != nil {
		if status == "healthy" {
			s.Notifier.ClearCookieExpiredCooldown(r.Context(), uid, code)
		} else if cookieStatus == "expired" || cookieStatus == "invalid_format" || (cookieStatus == "missing" && isPlatformCookieRequired(code)) || (errMsg != nil && notify.IsCookieErrorText(*errMsg)) {
			acc := ""
			if cookieAccount != nil {
				acc = *cookieAccount
			}
			reason := ""
			if errMsg != nil {
				reason = *errMsg
			}
			s.Notifier.NotifyCookieExpired(uid, notify.CookieExpiredEvent{
				PlatformCode: code,
				Account:      acc,
				Reason:       reason,
				Source:       "平台健康检查",
			})
		}
	}
	response.OK(w, map[string]any{"code": code, "health_status": status, "last_error": errMsg, "cookie_account": cookieAccount, "message": checkMsg, "cookie_status": cookieStatus})
}
