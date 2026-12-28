package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gmliy/aclex/apps/api/internal/middleware"
	"github.com/gmliy/aclex/apps/api/pkg/notify"
	"github.com/gmliy/aclex/apps/api/pkg/response"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

const (
	defaultAISnapshotAPIBase = "https://integrate.api.nvidia.com/v1"
	defaultAISnapshotModel   = "nvidia/nemotron-3.5-super-vl-120b-a12b"
)

var (
	aiSnapshotTestImageOnce sync.Once
	aiSnapshotTestImageURL  string
)

// buildAISnapshotTestImageDataURL generates a valid 64x64 4-quadrant RGB JPEG
// data URL (cached once) so every vision provider accepts its format and size.
func buildAISnapshotTestImageDataURL() string {
	aiSnapshotTestImageOnce.Do(func() {
		const size = 64
		img := image.NewRGBA(image.Rect(0, 0, size, size))
		quads := [4]color.RGBA{
			{R: 220, G: 60, B: 60, A: 255},
			{R: 60, G: 180, B: 90, A: 255},
			{R: 60, G: 110, B: 220, A: 255},
			{R: 235, G: 195, B: 50, A: 255},
		}
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				q := 0
				if x >= size/2 {
					q |= 1
				}
				if y >= size/2 {
					q |= 2
				}
				img.SetRGBA(x, y, quads[q])
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err == nil {
			aiSnapshotTestImageURL = "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
		}
	})
	return aiSnapshotTestImageURL
}

type aiSnapshotConfig struct {
	Enabled           bool
	APIBase           string
	Model             string
	APIKey            string
	HasAPIKey         bool
	Prompt            string
	FallbackAPIBase   string
	FallbackModel     string
	FallbackAPIKey    string
	FallbackHasAPIKey bool
}

func (c aiSnapshotConfig) configured() bool {
	return strings.TrimSpace(c.APIBase) != "" && strings.TrimSpace(c.Model) != "" && c.HasAPIKey
}

func parseAISnapshotConfig(prefs map[string]any, encKey string) aiSnapshotConfig {
	cfg := aiSnapshotConfig{
		APIBase: defaultAISnapshotAPIBase,
		Model:   defaultAISnapshotModel,
	}
	if prefs == nil {
		return cfg
	}
	cfg.Enabled = readPrefBool(prefs, "ai_snapshot_enabled")
	if v := strings.TrimRight(strings.TrimSpace(readPrefString(prefs, "ai_snapshot_api_base")), "/"); v != "" {
		cfg.APIBase = v
	}
	if v := strings.TrimSpace(readPrefString(prefs, "ai_snapshot_model")); v != "" {
		cfg.Model = v
	}
	if v := strings.TrimSpace(readPrefString(prefs, "ai_snapshot_prompt")); v != "" {
		cfg.Prompt = truncateRunes(v, 1000)
	}
	if enc := strings.TrimSpace(readPrefString(prefs, "ai_snapshot_api_key_enc")); enc != "" {
		cfg.HasAPIKey = true
		if encKey != "" {
			if plain, err := notify.DecryptSecret(encKey, enc); err == nil && strings.TrimSpace(plain) != "" {
				cfg.APIKey = strings.TrimSpace(plain)
			}
		}
	}
	if v := strings.TrimRight(strings.TrimSpace(readPrefString(prefs, "ai_snapshot_fallback_api_base")), "/"); v != "" {
		cfg.FallbackAPIBase = v
	}
	if v := strings.TrimSpace(readPrefString(prefs, "ai_snapshot_fallback_model")); v != "" {
		cfg.FallbackModel = v
	}
	if enc := strings.TrimSpace(readPrefString(prefs, "ai_snapshot_fallback_api_key_enc")); enc != "" {
		cfg.FallbackHasAPIKey = true
		if encKey != "" {
			if plain, err := notify.DecryptSecret(encKey, enc); err == nil && strings.TrimSpace(plain) != "" {
				cfg.FallbackAPIKey = strings.TrimSpace(plain)
			}
		}
	}
	return cfg
}

func validateAISnapshotAPIBase(ctx context.Context, raw string, allowPrivate bool) (string, error) {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	if cleaned == "" {
		return defaultAISnapshotAPIBase, nil
	}
	if utf8.RuneCountInString(cleaned) > 512 {
		return "", errors.New("API 地址长度不能超过 512 字符")
	}
	if _, err := security.ValidateExternalURL(ctx, cleaned, allowPrivate); err != nil {
		return "", fmt.Errorf("AI 视觉模型 API 地址无效：%w", err)
	}
	return cleaned, nil
}

func buildChatCompletionsURL(apiBase string) string {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if strings.HasSuffix(strings.ToLower(base), "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func shouldDisableThinking(apiBase, model string) bool {
	lb := strings.ToLower(apiBase)
	lm := strings.ToLower(model)
	// Non-thinking vision models (Gemma, LLaVA, Llama-Vision, Pixtral) may reject
	// chat_template_kwargs on some OpenAI-compatible gateways.
	for _, nonThinking := range []string{"gemma", "llava", "pixtral", "llama-3.2"} {
		if strings.Contains(lm, nonThinking) {
			return false
		}
	}
	for _, thinking := range []string{"nemotron", "qwen", "glm", "deepseek", "kimi", "minimax"} {
		if strings.Contains(lm, thinking) {
			return true
		}
	}
	return strings.Contains(lb, "nvidia.com")
}

func isGeminiOpenAICompat(apiBase, model string) bool {
	lb := strings.ToLower(apiBase)
	lm := strings.ToLower(model)
	return strings.Contains(lb, "generativelanguage.googleapis.com") || strings.HasPrefix(lm, "gemini-")
}

// TestAISnapshotConfig handles POST /api/v1/settings/ai-snapshot/test to verify
// the configured OpenAI-compatible vision API endpoint, key, and image support.
func (s *Server) TestAISnapshotConfig(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserIDFromContext(r.Context())
	var req struct {
		APIBase string `json:"api_base"`
		APIKey  string `json:"api_key"`
		Model   string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && err != io.EOF {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "invalid json payload")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()

	var rawPrefs json.RawMessage
	_ = s.DB.Pool.QueryRow(ctx, `SELECT COALESCE(preferences, '{}'::jsonb) FROM user_settings WHERE user_id = $1::uuid`, uid).Scan(&rawPrefs)
	var prefs map[string]any
	if len(rawPrefs) > 0 {
		_ = json.Unmarshal(rawPrefs, &prefs)
	}
	stored := parseAISnapshotConfig(prefs, s.Cfg.CredentialEncryptionKey)

	rawBase := strings.TrimSpace(req.APIBase)
	if rawBase == "" {
		rawBase = stored.APIBase
	}
	apiBase, err := validateAISnapshotAPIBase(ctx, rawBase, s.Cfg.AllowPrivateNetworkURLs)
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, err.Error())
		return
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = stored.Model
	}
	if model == "" || utf8.RuneCountInString(model) > 200 {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "请填写有效的视觉模型名称")
		return
	}

	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		apiKey = stored.APIKey
	}
	if apiKey == "" {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "请先填写 API Key")
		return
	}

	payload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": "Reply with OK if you can see this test image."},
					{"type": "image_url", "image_url": map[string]string{"url": buildAISnapshotTestImageDataURL()}},
				},
			},
		},
		"temperature": 0,
		"max_tokens":  96,
	}
	if isGeminiOpenAICompat(apiBase, model) {
		payload["reasoning_effort"] = "none"
	} else if shouldDisableThinking(apiBase, model) {
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, response.CodeInternalError, "构建请求失败")
		return
	}

	endpoint := buildChatCompletionsURL(apiBase)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		response.Error(w, http.StatusBadRequest, response.CodeInvalidArgument, "请求地址无效")
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = guardedDialContext(s.Cfg.AllowPrivateNetworkURLs, nil)
	client := &http.Client{
		Timeout:   35 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	start := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		safeErr := sanitizeOpenListError(err, apiKey)
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "连接视觉模型接口失败："+safeErr)
		return
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	elapsedMs := time.Since(start).Milliseconds()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(respBody))
		var errObj struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Detail  string `json:"detail"`
			Message string `json:"message"`
		}
		if json.Unmarshal(respBody, &errObj) == nil {
			if strings.TrimSpace(errObj.Error.Message) != "" {
				detail = strings.TrimSpace(errObj.Error.Message)
			} else if strings.TrimSpace(errObj.Detail) != "" {
				detail = strings.TrimSpace(errObj.Detail)
			} else if strings.TrimSpace(errObj.Message) != "" {
				detail = strings.TrimSpace(errObj.Message)
			}
		}
		detail = strings.ReplaceAll(detail, apiKey, "***")
		if utf8.RuneCountInString(detail) > 260 {
			detail = truncateRunes(detail, 260) + "…"
		}
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, fmt.Sprintf("视觉模型返回错误（HTTP %d）：%s", resp.StatusCode, detail))
		return
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil || len(out.Choices) == 0 {
		response.Error(w, http.StatusBadGateway, response.CodeInternalError, "视觉模型返回格式异常（缺少 choices）")
		return
	}

	response.OK(w, map[string]any{
		"ok":         true,
		"model":      model,
		"elapsed_ms": elapsedMs,
		"message":    fmt.Sprintf("视觉模型连接成功（%s，耗时 %.1fs），已验证支持图片识别。", model, float64(elapsedMs)/1000.0),
	})
}
