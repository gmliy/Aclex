package handler

import (
	"strings"
	"testing"
)

func TestValidateNewPassword(t *testing.T) {
	if err := validateNewPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
	if err := validateNewPassword(strings.Repeat("a", 11)); err == nil {
		t.Fatal("11-char password accepted")
	}
	if err := validateNewPassword(strings.Repeat("a", 12)); err != nil {
		t.Fatalf("12-char password rejected: %v", err)
	}
	if err := validateNewPassword(strings.Repeat("密", 12)); err != nil {
		t.Fatalf("12-rune password rejected: %v", err)
	}
	if err := validateNewPassword(strings.Repeat("a", 73)); err == nil {
		t.Fatal("over-72-byte password accepted")
	}
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func fullGlobalSettingsRequest() *updateUserSettingsRequest {
	return &updateUserSettingsRequest{
		MaxConcurrentRecordings: 7,
		ParserConcurrency:       intPtr(9),
		MediaWorkerConcurrency:  intPtr(4),
		S3Endpoint:              strPtr(" https://s3.example.com "),
		S3Region:                strPtr("auto"),
		S3Bucket:                strPtr("bucket1"),
		S3AccessKey:             strPtr("AKID"),
		S3SecretKey:             strPtr("secret1"),
		S3PublicURL:             strPtr("https://cdn.example.com"),
	}
}

func TestBuildGlobalSettingsUpdateAdmin(t *testing.T) {
	upd := buildGlobalSettingsUpdate("admin", testHexKey, fullGlobalSettingsRequest())
	if !upd.apply {
		t.Fatal("admin update not applied")
	}
	if upd.parserConcurrency != 9 || upd.mediaWorkerConcurrency != 4 || upd.recorderConcurrency != 7 {
		t.Fatalf("concurrency = parser %d media %d recorder %d, want 9/4/7",
			upd.parserConcurrency, upd.mediaWorkerConcurrency, upd.recorderConcurrency)
	}
	wantPrefs := map[string]any{
		"parser_concurrency":       9,
		"media_worker_concurrency": 4,
		"s3_endpoint":              "https://s3.example.com",
		"s3_region":                "auto",
		"s3_bucket":                "bucket1",
		"s3_access_key":            "AKID",
		"s3_secret_key":            "",
		"s3_public_url":            "https://cdn.example.com",
	}
	if len(upd.prefs) != len(wantPrefs)+1 {
		t.Fatalf("prefs = %v, want %v", upd.prefs, wantPrefs)
	}
	for k, want := range wantPrefs {
		if got := upd.prefs[k]; got != want {
			t.Errorf("prefs[%q] = %v, want %v", k, got, want)
		}
	}
	if enc, ok := upd.prefs["s3_secret_key_enc"].(string); !ok || enc == "" || enc == "secret1" {
		t.Errorf("s3 secret not stored encrypted: %v", upd.prefs["s3_secret_key_enc"])
	} else if dec, err := decryptOpenListPassword(testHexKey, enc); err != nil || dec != "secret1" {
		t.Errorf("s3 secret decrypt = %q, %v; want secret1", dec, err)
	}
	if upd.s3Endpoint == nil || *upd.s3Endpoint != "https://s3.example.com" {
		t.Errorf("s3Endpoint runtime value = %v, want trimmed endpoint", upd.s3Endpoint)
	}
	if upd.s3Region == nil || *upd.s3Region != "auto" || upd.s3Bucket == nil || *upd.s3Bucket != "bucket1" {
		t.Errorf("s3Region/s3Bucket runtime values = %v/%v", upd.s3Region, upd.s3Bucket)
	}
}

func TestBuildGlobalSettingsUpdateNonAdminIgnored(t *testing.T) {
	for _, role := range []string{"user", "member", ""} {
		upd := buildGlobalSettingsUpdate(role, testHexKey, fullGlobalSettingsRequest())
		if upd.apply {
			t.Errorf("role %q: global update applied, want ignored", role)
		}
		if len(upd.prefs) != 0 {
			t.Errorf("role %q: prefs = %v, want empty so stored values stay untouched", role, upd.prefs)
		}
		if upd.s3Endpoint != nil || upd.s3Region != nil || upd.s3Bucket != nil {
			t.Errorf("role %q: runtime S3 values set, want nil", role)
		}
	}
}

func TestBuildGlobalSettingsUpdateAdminDefaultsAndClamps(t *testing.T) {
	// Fields absent: historical defaults (parser 0, media-worker 2) and
	// no S3 keys, so an admin saving personal settings keeps prior S3.
	upd := buildGlobalSettingsUpdate("admin", testHexKey, &updateUserSettingsRequest{})
	if !upd.apply || upd.parserConcurrency != 0 || upd.mediaWorkerConcurrency != 2 {
		t.Fatalf("defaults = apply %v parser %d media %d, want true/0/2",
			upd.apply, upd.parserConcurrency, upd.mediaWorkerConcurrency)
	}
	for _, k := range []string{"s3_endpoint", "s3_region", "s3_bucket", "s3_access_key", "s3_secret_key", "s3_public_url"} {
		if _, ok := upd.prefs[k]; ok {
			t.Errorf("prefs contains %q for absent field", k)
		}
	}
	// Out-of-range values clamp like before; empty secret keeps stored one.
	upd = buildGlobalSettingsUpdate("admin", testHexKey, &updateUserSettingsRequest{
		ParserConcurrency:      intPtr(1000),
		MediaWorkerConcurrency: intPtr(-3),
		S3SecretKey:            strPtr("  "),
	})
	if upd.parserConcurrency != 100 || upd.mediaWorkerConcurrency != 0 {
		t.Fatalf("clamped = parser %d media %d, want 100/0", upd.parserConcurrency, upd.mediaWorkerConcurrency)
	}
	if _, ok := upd.prefs["s3_secret_key"]; ok {
		t.Error("empty s3_secret_key written to prefs, want omitted")
	}
}

func TestNormalizeAPIKeySaveBinding(t *testing.T) {
	cases := []struct {
		saveTo, saveDir string
		wantTo, wantDir string
		wantErr         bool
	}{
		{"", "", "", "", false},
		{"", "/ignored", "", "", false},
		{"none", "/ignored", "none", "", false},
		{"local", "/ignored", "local", "", false},
		{"openlist", "/115/视频", "openlist", "/115/视频", false},
		{"openlist", "", "openlist", "", false},
		{"openlist", "relative", "", "", true},
		{"openlist", "/a/../b", "", "", true},
		{"r2", "media/2026", "r2", "media/2026", false},
		{"s3", "/media/", "s3", "media", false},
		{"r2", "../escape", "", "", true},
		{"default", "/115", "default", "/115", false},
		{"default", "prefix", "default", "prefix", false},
		{"bogus", "", "", "", true},
	}
	for _, c := range cases {
		gotTo, gotDir, err := normalizeAPIKeySaveBinding(c.saveTo, c.saveDir)
		if c.wantErr {
			if err == nil {
				t.Errorf("normalizeAPIKeySaveBinding(%q, %q): want error, got %q/%q", c.saveTo, c.saveDir, gotTo, gotDir)
			}
			continue
		}
		if err != nil {
			t.Errorf("normalizeAPIKeySaveBinding(%q, %q): unexpected error %v", c.saveTo, c.saveDir, err)
			continue
		}
		if gotTo != c.wantTo || gotDir != c.wantDir {
			t.Errorf("normalizeAPIKeySaveBinding(%q, %q) = %q/%q, want %q/%q", c.saveTo, c.saveDir, gotTo, gotDir, c.wantTo, c.wantDir)
		}
	}
}
