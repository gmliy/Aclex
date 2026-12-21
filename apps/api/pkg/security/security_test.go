package security

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestSSRFProtection(t *testing.T) {
	ctx := context.Background()
	blocked := []string{
		"http://127.0.0.1:8080/admin",
		"http://localhost/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://192.168.1.1/router",
		"http://[::1]/loopback",
		"file:///etc/passwd",
		"ftp://example.com/file",
	}
	for _, u := range blocked {
		if _, err := ValidateExternalURL(ctx, u, false); err == nil {
			t.Errorf("expected URL %q to be blocked, but it passed", u)
		}
	}

	if IsBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Errorf("public IP 8.8.8.8 should not be blocked")
	}
	if !IsBlockedIP(net.ParseIP("169.254.169.254")) {
		t.Errorf("cloud metadata IP should be blocked")
	}
}

func TestAESGCMRoundTrip(t *testing.T) {
	key := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	secret := "SESSDATA=super_secret_cookie_value; bili_jct=abc123"
	ct, nonce, err := EncryptAESGCM(key, []byte(secret))
	if err != nil {
		t.Fatalf("EncryptAESGCM failed: %v", err)
	}
	pt, err := DecryptAESGCM(key, ct, nonce)
	if err != nil {
		t.Fatalf("DecryptAESGCM failed: %v", err)
	}
	if string(pt) != secret {
		t.Fatalf("decrypted mismatch: got %q want %q", string(pt), secret)
	}
	if _, err := DecryptAESGCM(key, ct, []byte("short")); err != ErrInvalidNonceSize {
		t.Fatalf("expected ErrInvalidNonceSize for malformed nonce, got %v", err)
	}
}

func TestSafeJoinPreventsTraversal(t *testing.T) {
	base := "/data/storage"
	if _, err := SafeJoin(base, "../../etc/passwd"); err == nil {
		t.Errorf("expected path traversal to fail")
	}
	okPath, err := SafeJoin(base, "videos/sample.mp4")
	if err != nil {
		t.Fatalf("expected valid subpath to pass: %v", err)
	}
	if !strings.HasSuffix(okPath, "/data/storage/videos/sample.mp4") {
		t.Errorf("unexpected resolved path: %s", okPath)
	}
}

func TestRedactURL(t *testing.T) {
	raw := "https://user:pass@example.com/video?id=42&token=secret123&cookie=abc&X-Amz-Signature=deadbeef"
	redacted := RedactURL(raw)
	if strings.Contains(redacted, "secret123") || strings.Contains(redacted, "pass") || strings.Contains(redacted, "abc") || strings.Contains(redacted, "deadbeef") {
		t.Errorf("sensitive parameters leaked in redacted URL: %s", redacted)
	}
	text := RedactText("failed Authorization: Bearer jwt_secret_val X-Internal-Token: tok_123 " + raw)
	if strings.Contains(text, "jwt_secret_val") || strings.Contains(text, "tok_123") || strings.Contains(text, "deadbeef") {
		t.Errorf("sensitive headers/tokens leaked in redacted text: %s", text)
	}
}
