package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebStaticHandlerRoutingAndHeaders(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	mustWrite("index.html", "<html>home</html>")
	mustWrite("parser.html", "<html>parser</html>")
	mustWrite("live/rooms.html", "<html>rooms</html>")
	mustWrite("404.html", "<html>custom404</html>")
	mustWrite("_next/static/chunks/app.js", "console.log('ok');")

	h := NewWebStaticHandler(dir)

	// Root serves index.html with no-store and security headers.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "home") {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected no-store on HTML, got %q", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing X-Frame-Options header")
	}

	// Clean URL resolves to .html (both with and without trailing slash).
	for _, p := range []string{"/parser", "/parser/", "/live/rooms"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", p, rec.Code)
		}
	}

	// Next static chunk gets immutable caching.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_next/static/chunks/app.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("GET static chunk = %d cache=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	// Unknown /api/* returns JSON 404 (never HTML).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/does-not-exist", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("GET /api/v1/does-not-exist = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// Unknown page returns 404.html with 404 status.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing-page", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "custom404") {
		t.Fatalf("GET /missing-page = %d %q", rec.Code, rec.Body.String())
	}

	// Non-GET/HEAD rejected with 405.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/parser", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /parser = %d, want 405", rec.Code)
	}
}
