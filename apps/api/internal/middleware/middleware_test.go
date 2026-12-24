package middleware

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gmliy/aclex/apps/api/pkg/config"
)

func TestCanReadScopes(t *testing.T) {
	jwtCtx := context.WithValue(context.Background(), ContextAuthMethodKey, AuthMethodJWT)
	if !CanRead(jwtCtx) {
		t.Fatal("JWT session should be able to read")
	}
	writeOnly := context.WithValue(context.Background(), ContextAuthMethodKey, AuthMethodAPIKey)
	writeOnly = context.WithValue(writeOnly, ContextScopesKey, []string{"write"})
	if CanRead(writeOnly) {
		t.Fatal("write-only API key must not read / mint stream tickets")
	}
	readKey := context.WithValue(context.Background(), ContextAuthMethodKey, AuthMethodAPIKey)
	readKey = context.WithValue(readKey, ContextScopesKey, []string{"read"})
	if !CanRead(readKey) {
		t.Fatal("read API key should be able to read")
	}
	adminKey := context.WithValue(context.Background(), ContextAuthMethodKey, AuthMethodAPIKey)
	adminKey = context.WithValue(adminKey, ContextScopesKey, []string{"admin"})
	if !CanRead(adminKey) {
		t.Fatal("admin API key should be able to read")
	}
}

func TestLoginRateLimitAccountDimension(t *testing.T) {
	handler := LoginRateLimit(&config.Config{}, 20)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(strings.ToLower(string(body)), "example.com") {
			t.Errorf("login body not restored for handler: %q", body)
		}
		w.WriteHeader(http.StatusOK)
	}))
	// Account limit is 10/min regardless of source IP.
	for i := 0; i < 10; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(`{"email":"Victim@Example.com","password":"x"}`))
		req.RemoteAddr = "203.0.113." + string(rune('1'+i)) + ":1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: got %d, want 200", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"email":"victim@example.com","password":"x"}`))
	req.RemoteAddr = "198.51.100.9:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt from a fresh IP: got %d, want 429", rec.Code)
	}
	// A different account from the same fresh IP is unaffected.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"email":"other@example.com","password":"x"}`))
	req.RemoteAddr = "198.51.100.9:1234"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("different account: got %d, want 200", rec.Code)
	}
}

func TestIsTrustedProxyRequest(t *testing.T) {
	cfg := &config.Config{TrustedProxyCIDRs: []string{"10.0.0.0/8", "192.168.1.10"}}
	for remote, want := range map[string]bool{
		"10.1.2.3:80":     true,
		"192.168.1.10:80": true,
		"192.168.1.11:80": false,
		"203.0.113.5:80":  false,
		"not-an-ip":       false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		if got := IsTrustedProxyRequest(cfg, req); got != want {
			t.Errorf("remote %s: got %v, want %v", remote, got, want)
		}
	}
	if IsTrustedProxyRequest(nil, httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Error("nil config must not trust proxies")
	}
}

func TestParseOnlyKeyScope(t *testing.T) {
	mk := func(scopes ...string) context.Context {
		ctx := context.WithValue(context.Background(), ContextAuthMethodKey, AuthMethodAPIKey)
		return context.WithValue(ctx, ContextScopesKey, scopes)
	}
	parseOnly := mk(ScopeParse)
	if !HasParseScope(parseOnly) || !IsParseOnlyKey(parseOnly) {
		t.Fatal("parse scope alone should be a parse-only key")
	}
	if CanRead(parseOnly) {
		t.Fatal("parse-only key must not count as read")
	}
	if IsParseOnlyKey(mk(ScopeParse, "read")) {
		t.Fatal("parse+read is not parse-only")
	}
	if IsParseOnlyKey(mk("read", "write")) || HasParseScope(mk("read", "write")) {
		t.Fatal("read/write key must not gain parse scope")
	}
	if IsParseOnlyKey(mk("admin")) {
		t.Fatal("admin key is not parse-only")
	}

	allowed := []struct{ method, path string }{
		{http.MethodPost, "/api/v1/parser/auto"},
		{http.MethodGet, "/api/v1/parser/tasks/abc-123/media"},
		{http.MethodHead, "/api/v1/parser/tasks/abc-123/media"},
	}
	for _, c := range allowed {
		if !parseOnlyRouteAllowed(c.method, c.path) {
			t.Errorf("parse-only should allow %s %s", c.method, c.path)
		}
	}
	denied := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/media"},
		{http.MethodDelete, "/api/v1/media/abc"},
		{http.MethodPost, "/api/v1/media/abc/upload-openlist"},
		{http.MethodGet, "/api/v1/recordings"},
		{http.MethodDelete, "/api/v1/live/rooms/abc"},
		{http.MethodGet, "/api/v1/auth/settings"},
		{http.MethodPut, "/api/v1/auth/settings"},
		{http.MethodPost, "/api/v1/auth/stream-token"},
		{http.MethodPost, "/api/v1/parser/video"},
		{http.MethodGet, "/api/v1/parser/tasks"},
		{http.MethodGet, "/api/v1/parser/tasks/abc"},
		{http.MethodDelete, "/api/v1/parser/tasks/abc/media"},
		{http.MethodGet, "/api/v1/parser/tasks//media"},
		{http.MethodGet, "/api/v1/parser/tasks/a/b/media"},
		{http.MethodGet, "/api/v1/media/abc/stream"},
	}
	for _, c := range denied {
		if parseOnlyRouteAllowed(c.method, c.path) {
			t.Errorf("parse-only must deny %s %s", c.method, c.path)
		}
	}
}
