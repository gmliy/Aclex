package handler

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizePreferencesStripsTelegramAndStorageSecrets(t *testing.T) {
	raw := json.RawMessage(`{
		"openlist_url": "http://openlist:5244",
		"openlist_password": "plain-ol-password",
		"openlist_password_enc": "enc-ol-password",
		"s3_secret_key": "plain-s3",
		"s3_secret_key_enc": "enc-s3",
		"r2_secret_key": "plain-r2",
		"r2_secret_key_enc": "enc-r2",
		"telegram_bot_token": "123:plain-tg",
		"telegram_bot_token_enc": "enc-tg",
		"telegram_chat_id": "-100123456"
	}`)
	sanitized := string(sanitizePreferencesForResponse(raw))
	for _, secret := range []string{
		"plain-ol-password", "enc-ol-password",
		"plain-s3", "enc-s3",
		"plain-r2", "enc-r2",
		"plain-tg", "enc-tg",
		"telegram_bot_token",
	} {
		if strings.Contains(sanitized, secret) {
			t.Fatalf("secret %q leaked in sanitized preferences: %s", secret, sanitized)
		}
	}
	if !strings.Contains(sanitized, "-100123456") {
		t.Fatalf("non-secret telegram_chat_id missing: %s", sanitized)
	}
}

func TestUploadMetaJSONPreservesRetryMetadata(t *testing.T) {
	olRaw := openListMetaJSON("upload_failed", "/录播/test.mp4", "/录播", true, false, "timeout", 0, "2026-12-18T08:00:00Z")
	var ol map[string]any
	if err := json.Unmarshal([]byte(olRaw), &ol); err != nil {
		t.Fatalf("unmarshal openListMetaJSON: %v", err)
	}
	if ol["target_dir"] != "/录播" || ol["delete_local"] != true || ol["canceled"] != false {
		t.Fatalf("unexpected openListMetaJSON: %+v", ol)
	}

	r2Raw := uploadMetaJSON("r2", "mybucket", "rec/test.mp4", "https://cdn.example.com/rec/test.mp4", "rec", true, true, "upload_failed", "已手动取消上传", 0, "2026-12-18T08:00:00Z")
	var r2 map[string]any
	if err := json.Unmarshal([]byte(r2Raw), &r2); err != nil {
		t.Fatalf("unmarshal uploadMetaJSON: %v", err)
	}
	if r2["prefix"] != "rec" || r2["delete_local"] != true || r2["canceled"] != true || r2["provider"] != "r2" {
		t.Fatalf("unexpected uploadMetaJSON: %+v", r2)
	}
}
