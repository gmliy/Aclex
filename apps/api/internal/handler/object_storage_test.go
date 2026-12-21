package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gmliy/aclex/apps/api/pkg/config"
)

func TestExtractObjectStorageLegacyR2Fallback(t *testing.T) {
	enc, err := encryptOpenListPassword(testHexKey, "my-r2-secret")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	srv := &Server{
		Cfg: &config.Config{
			CredentialEncryptionKey: testHexKey,
		},
	}
	// Simulates existing DB row where R2 was previously saved in s3_* keys.
	prefs := map[string]any{
		"s3_endpoint":       "https://409b0f32d01cbb14237646ecda9bf3e8.r2.cloudflarestorage.com/",
		"s3_bucket":         "gitxx",
		"s3_region":         "auto",
		"s3_access_key":     "ak123",
		"s3_secret_key_enc": enc,
	}

	r2, err := srv.extractObjectStorageFromPrefs(prefs, "r2", "r2")
	if err != nil {
		t.Fatalf("extract r2: %v", err)
	}
	if !r2.configured() || r2.Bucket != "gitxx" || r2.SecretKey != "my-r2-secret" {
		t.Fatalf("r2 config unexpected: configured=%v bucket=%q secret=%q", r2.configured(), r2.Bucket, r2.SecretKey)
	}

	s3, err := srv.extractObjectStorageFromPrefs(prefs, "r2", "s3")
	if err != nil {
		t.Fatalf("extract s3: %v", err)
	}
	if s3.configured() {
		t.Fatalf("legacy R2 endpoint must not falsely mark S3 as configured: %+v", s3)
	}
}

func TestValidateObjectPrefix(t *testing.T) {
	valid := map[string]string{
		"":              "",
		"/":             "",
		"/recordings/":  "recordings",
		"media/live":    "media/live",
		" /a/b/c/ ":     "a/b/c",
	}
	for in, want := range valid {
		got, err := validateObjectPrefix(in)
		if err != nil || got != want {
			t.Errorf("validateObjectPrefix(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"../etc", "a/../b", "a\\b", "a\x00b"} {
		if _, err := validateObjectPrefix(in); err == nil {
			t.Errorf("validateObjectPrefix(%q) succeeded, want error", in)
		}
	}
}

func TestLocalFileMissingMessageR2AndS3(t *testing.T) {
	meta := json.RawMessage(`{"upload":{"provider":"r2","path":"recordings/clip.mp4","status":"synced"}}`)
	msg := localFileMissingMessage("synced", meta)
	if !strings.Contains(msg, "Cloudflare R2") || !strings.Contains(msg, "recordings/clip.mp4") {
		t.Fatalf("msg = %q", msg)
	}
	raw := json.RawMessage(`{"r2_secret_key":"plain","r2_secret_key_enc":"enc","r2_bucket":"gitxx"}`)
	sanitized := string(sanitizePreferencesForResponse(raw))
	if strings.Contains(sanitized, "plain") || strings.Contains(sanitized, "r2_secret_key") {
		t.Fatalf("sanitized leaked r2 secret: %s", sanitized)
	}
}
