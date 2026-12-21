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
