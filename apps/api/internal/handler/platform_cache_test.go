package handler

import (
	"testing"
	"time"

	"github.com/gmliy/aclex/apps/api/pkg/config"
)

func TestQuotaTimezoneSQLSanitizes(t *testing.T) {
	cases := map[string]string{
		"Asia/Shanghai":              "Asia/Shanghai",
		"America/New_York":           "America/New_York",
		"UTC":                        "UTC",
		"Etc/GMT+5":                  "Etc/GMT+5",
		"":                           "Asia/Shanghai", // empty -> default
		"   ":                        "Asia/Shanghai", // whitespace -> default
		"Asia' Shanghai":             "Asia/Shanghai", // space rejected -> default
		"Asia/Shanghai'; DROP TABLE": "Asia/Shanghai", // quote/semicolon rejected
		"../../etc/passwd":           "Asia/Shanghai", // dots rejected
		"Asia\nShanghai":             "Asia/Shanghai", // newline rejected
		"a-b_c/d+e":                  "a-b_c/d+e",     // allowed charset preserved
	}
	for in, want := range cases {
		if got := quotaTimezoneSQL(in); got != want {
			t.Errorf("quotaTimezoneSQL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadQuotaTimezoneAndWebhookSecret(t *testing.T) {
	t.Setenv("QUOTA_TIMEZONE", "")
	t.Setenv("WEBHOOK_SIGNING_SECRET", "")
	cfg := config.Load()
	if cfg.QuotaTimezone != "Asia/Shanghai" {
		t.Errorf("default QuotaTimezone = %q, want Asia/Shanghai", cfg.QuotaTimezone)
	}
	if cfg.WebhookSigningSecret != "" {
		t.Errorf("default WebhookSigningSecret = %q, want empty", cfg.WebhookSigningSecret)
	}

	t.Setenv("QUOTA_TIMEZONE", "Europe/Berlin")
	t.Setenv("WEBHOOK_SIGNING_SECRET", "  secret-value  ")
	cfg = config.Load()
	if cfg.QuotaTimezone != "Europe/Berlin" {
		t.Errorf("QuotaTimezone = %q, want Europe/Berlin", cfg.QuotaTimezone)
	}
	if cfg.WebhookSigningSecret != "secret-value" {
		t.Errorf("WebhookSigningSecret = %q, want trimmed secret-value", cfg.WebhookSigningSecret)
	}
}

func TestPlatformDisabledForURLCachedMatching(t *testing.T) {
	entry := platformCacheEntry{
		fetchedAt: time.Now(),
		platforms: []platformRow{
			{code: "bilibili", enabled: true, domains: []string{"bilibili.com", "m.bilibili.com"}},
			{code: "douyin", enabled: false, domains: []string{"douyin.com"}},
			{code: "generic", enabled: true, domains: []string{"*"}}, // never matches
		},
	}
	cases := []struct {
		host       string
		wantCode   string
		wantDisabl bool
	}{
		{"bilibili.com", "bilibili", false},
		{"m.bilibili.com", "bilibili", false},
		{"www.bilibili.com", "bilibili", false}, // subdomain
		{"douyin.com", "douyin", true},          // disabled platform
		{"evil.com", "", false},                 // no match
		{"notbilibili.com", "", false},          // suffix must be a real subdomain
	}
	for _, c := range cases {
		code, disabled := platformDisabledForURLCached(entry, c.host)
		if code != c.wantCode || disabled != c.wantDisabl {
			t.Errorf("host %s: got (%q,%v), want (%q,%v)", c.host, code, disabled, c.wantCode, c.wantDisabl)
		}
	}
}

func TestPlatformCacheTTLIsShort(t *testing.T) {
	// Guard against accidentally widening the TTL: admin toggles must
	// propagate quickly even without explicit invalidation.
	if platformCacheTTL > 2*time.Minute {
		t.Fatalf("platformCacheTTL = %v, want <= 2m", platformCacheTTL)
	}
}
