package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/gmliy/aclex/apps/api/pkg/notify"
)

func TestParseAISnapshotConfigDefaultsAndDecrypt(t *testing.T) {
	def := parseAISnapshotConfig(nil, "")
	if def.Enabled {
		t.Fatalf("expected default ai snapshot disabled")
	}
	if def.APIBase != defaultAISnapshotAPIBase {
		t.Fatalf("unexpected default api base: %s", def.APIBase)
	}
	if def.Model != defaultAISnapshotModel {
		t.Fatalf("unexpected default model: %s", def.Model)
	}
	if def.configured() {
		t.Fatalf("expected unconfigured without api key")
	}

	encKey := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	enc, err := notify.EncryptSecret(encKey, "nvapi-secret-test-key")
	if err != nil {
		t.Fatalf("encrypt failed: %v", err)
	}
	prefs := map[string]any{
		"ai_snapshot_enabled":     true,
		"ai_snapshot_api_base":    "https://integrate.api.nvidia.com/v1/",
		"ai_snapshot_model":       "nvidia/nemotron-3.5-super-vl-120b-a12b",
		"ai_snapshot_prompt":      "  cute playful tongue-out blowing kiss  ",
		"ai_snapshot_api_key_enc": enc,
	}
	cfg := parseAISnapshotConfig(prefs, encKey)
	if !cfg.Enabled || !cfg.HasAPIKey || !cfg.configured() {
		t.Fatalf("expected configured enabled cfg, got %+v", cfg)
	}
	if cfg.APIKey != "nvapi-secret-test-key" {
		t.Fatalf("expected decrypted key, got %q", cfg.APIKey)
	}
	if cfg.APIBase != "https://integrate.api.nvidia.com/v1" {
		t.Fatalf("expected trimmed api base, got %q", cfg.APIBase)
	}
	if cfg.Prompt != "cute playful tongue-out blowing kiss" {
		t.Fatalf("expected trimmed prompt, got %q", cfg.Prompt)
	}
}

func TestSanitizePreferencesStripsAISnapshotKey(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"ai_snapshot_enabled":     true,
		"ai_snapshot_api_key":     "nvapi-plain",
		"ai_snapshot_api_key_enc": "enc-blob",
		"ai_snapshot_model":       defaultAISnapshotModel,
	})
	sanitized := string(sanitizePreferencesForResponse(raw))
	if strings.Contains(sanitized, "nvapi-plain") || strings.Contains(sanitized, "enc-blob") {
		t.Fatalf("sanitized preferences leaked ai snapshot key: %s", sanitized)
	}
	if !strings.Contains(sanitized, defaultAISnapshotModel) {
		t.Fatalf("expected model preserved in sanitized preferences: %s", sanitized)
	}
}

func TestBuildChatCompletionsURL(t *testing.T) {
	if got := buildChatCompletionsURL("https://integrate.api.nvidia.com/v1/"); got != "https://integrate.api.nvidia.com/v1/chat/completions" {
		t.Fatalf("unexpected endpoint: %s", got)
	}
	if got := buildChatCompletionsURL("https://example.com/v1/chat/completions"); got != "https://example.com/v1/chat/completions" {
		t.Fatalf("expected idempotent chat completions URL, got: %s", got)
	}
}

func TestBuildAISnapshotTestImageDataURL(t *testing.T) {
	dataURL := buildAISnapshotTestImageDataURL()
	const prefix = "data:image/jpeg;base64,"
	if !strings.HasPrefix(dataURL, prefix) {
		t.Fatalf("expected jpeg data url prefix, got: %.32s", dataURL)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(dataURL, prefix))
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("jpeg decode failed: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("expected 64x64 test image, got %dx%d", b.Dx(), b.Dy())
	}
}

func TestV040AISnapshotThinkingAndFallbackConfig(t *testing.T) {
	if !shouldDisableThinking("https://integrate.api.nvidia.com/v1", "qwen/qwen4-35b-a3b") {
		t.Fatalf("expected qwen thinking disabled")
	}
	if !shouldDisableThinking("https://integrate.api.nvidia.com/v1", "z-ai/glm-5.3-flash") {
		t.Fatalf("expected glm thinking disabled")
	}
	if shouldDisableThinking("https://integrate.api.nvidia.com/v1", "google/gemma-3-12b-it") {
		t.Fatalf("gemma must not send chat_template_kwargs")
	}
	if !isGeminiOpenAICompat("https://generativelanguage.googleapis.com/v1beta/openai", "gemini-3.5-flash") {
		t.Fatalf("expected gemini openai compat detected")
	}

	raw, _ := json.Marshal(map[string]any{
		"ai_snapshot_fallback_api_key":     "fb-plain-secret",
		"ai_snapshot_fallback_api_key_enc": "fb-enc-blob",
		"bark_device_key":                  "bark-plain",
		"bark_device_key_enc":              "bark-enc",
	})
	sanitized := string(sanitizePreferencesForResponse(raw))
	for _, secret := range []string{"fb-plain-secret", "fb-enc-blob", "bark-plain", "bark-enc"} {
		if strings.Contains(sanitized, secret) {
			t.Fatalf("secret %q leaked in sanitized preferences: %s", secret, sanitized)
		}
	}
}
