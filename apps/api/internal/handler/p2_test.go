package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gmliy/aclex/apps/api/pkg/config"
)

func TestSanitizeRecordRulesWhitelist(t *testing.T) {
	out := sanitizeRecordRules(map[string]any{
		"quality":         "720p",
		"format":          "mp4",
		"segment_seconds": float64(600),
		"auto_remux_mp4":  false,
		"output_dir":      "/etc",
		"ffmpeg_args":     []any{"-i", "x"},
	})
	if len(out) != 4 {
		t.Fatalf("expected exactly 4 whitelisted keys, got %v", out)
	}
	if out["quality"] != "720p" || out["format"] != "mp4" || out["segment_seconds"] != 600 || out["auto_remux_mp4"] != false {
		t.Fatalf("valid rules mangled: %v", out)
	}
	def := sanitizeRecordRules(nil)
	if def["quality"] != "best" || def["format"] != "ts" || def["segment_seconds"] != 1800 || def["auto_remux_mp4"] != true {
		t.Fatalf("defaults wrong: %v", def)
	}
	long := sanitizeRecordRules(map[string]any{"quality": strings.Repeat("q", 65)})
	if long["quality"] != "best" {
		t.Fatalf("overlong quality should fall back to best: %v", long)
	}
}

func TestWorkerStatusTransitionAllowed(t *testing.T) {
	cases := []struct {
		current, incoming string
		want              bool
	}{
		{"queued", "running", true},
		{"running", "completed", true},
		{"running", "", true},
		{"completed", "running", false},
		{"completed", "completed", false},
		{"failed", "completed", false},
		{"cancelled", "running", false},
		{"interrupted", "completed", false}, // paused download stays paused
		{"interrupted", "", false},
		{"running", "bogus", false},
	}
	for _, c := range cases {
		if got := workerStatusTransitionAllowed(c.current, c.incoming); got != c.want {
			t.Errorf("%s -> %q: got %v, want %v", c.current, c.incoming, got, c.want)
		}
	}
}

func TestHostMatchesDomains(t *testing.T) {
	domains := []string{"bilibili.com", "b23.tv"}
	for host, want := range map[string]bool{
		"bilibili.com":          true,
		"live.bilibili.com":     true,
		"b23.tv":                true,
		"evilbilibili.com":      false,
		"bilibili.com.evil.com": false,
		"example.com":           false,
		"":                      false,
	} {
		if got := hostMatchesDomains(host, domains); got != want {
			t.Errorf("host %q: got %v, want %v", host, got, want)
		}
	}
	if hostMatchesDomains("anything.example", []string{"*"}) {
		t.Error("wildcard domain must not count as a platform match")
	}
}

func TestCoverContentType(t *testing.T) {
	if ct, inline := coverContentType("/x/cover.jpg"); ct != "image/jpeg" || !inline {
		t.Fatalf("jpg: %s %v", ct, inline)
	}
	for _, p := range []string{"/x/cover.svg", "/x/cover.html", "/x/cover", "/x/cover.js"} {
		if ct, inline := coverContentType(p); ct != "application/octet-stream" || inline {
			t.Fatalf("%s should be attachment octet-stream, got %s %v", p, ct, inline)
		}
	}
}

func TestSafeProxyContentType(t *testing.T) {
	if ct, ok := safeProxyContentType("video/mp4; codecs=avc1"); ct != "video/mp4" || !ok {
		t.Fatalf("mp4: %s %v", ct, ok)
	}
	for _, bad := range []string{"text/html", "image/svg+xml", "application/javascript", ""} {
		if ct, ok := safeProxyContentType(bad); ok || ct != "application/octet-stream" {
			t.Fatalf("%q should be downgraded, got %s %v", bad, ct, ok)
		}
	}
}

func TestSanitizeExt(t *testing.T) {
	if sanitizeExt("MP4", "jpg") != "mp4" {
		t.Fatal("case normalization failed")
	}
	for _, bad := range []string{"", "html/../x", "a b", strings.Repeat("a", 11)} {
		if sanitizeExt(bad, "jpg") != "jpg" {
			t.Fatalf("ext %q should fall back", bad)
		}
	}
}

func TestRequestBaseURLForwardedTrust(t *testing.T) {
	s := &Server{Cfg: &config.Config{}}
	// Public direct peer: forwarded headers are ignored.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/parser/auto", nil)
	req.Host = "media.example.com"
	req.RemoteAddr = "203.0.113.7:5555"
	req.Header.Set("X-Forwarded-Host", "evil.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	if got := s.requestBaseURL(req); got != "http://media.example.com" {
		t.Fatalf("untrusted forwarded headers believed: %s", got)
	}
	// Private peer (reverse proxy / container network): believed.
	req.RemoteAddr = "172.18.0.5:5555"
	if got := s.requestBaseURL(req); got != "https://evil.example.com" {
		t.Fatalf("private-proxy forwarded headers ignored: %s", got)
	}
	// Malformed forwarded host falls back to r.Host even from a proxy.
	req.Header.Set("X-Forwarded-Host", "evil.example.com@attacker.test")
	if got := s.requestBaseURL(req); got != "https://media.example.com" {
		t.Fatalf("malformed forwarded host accepted: %s", got)
	}
	// Bad scheme is ignored.
	req.Header.Set("X-Forwarded-Host", "media.example.com")
	req.Header.Set("X-Forwarded-Proto", "javascript")
	if got := s.requestBaseURL(req); got != "http://media.example.com" {
		t.Fatalf("bad forwarded proto accepted: %s", got)
	}
}

func TestTruncateRunes(t *testing.T) {
	if truncateRunes("abcdef", 3) != "abc" {
		t.Fatal("ascii truncate failed")
	}
	if truncateRunes("你好世界", 2) != "你好" {
		t.Fatal("rune truncate failed")
	}
	if truncatePtrRunes(nil, 5) != nil {
		t.Fatal("nil ptr should stay nil")
	}
	blank := "   "
	if truncatePtrRunes(&blank, 5) != nil {
		t.Fatal("blank ptr should become nil")
	}
}
