package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gmliy/aclex/apps/api/pkg/openlist"
)

const testHexKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestOpenListPasswordEncryptRoundTrip(t *testing.T) {
	enc, err := encryptOpenListPassword(testHexKey, "p@ss 密码")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if strings.Contains(enc, "p@ss") {
		t.Fatalf("ciphertext leaks plaintext: %q", enc)
	}
	dec, err := decryptOpenListPassword(testHexKey, enc)
	if err != nil || dec != "p@ss 密码" {
		t.Fatalf("decrypt = %q, err = %v", dec, err)
	}
	// Random nonce: encrypting twice must not produce the same blob.
	enc2, _ := encryptOpenListPassword(testHexKey, "p@ss 密码")
	if enc == enc2 {
		t.Fatal("two encryptions produced identical blobs (nonce reuse?)")
	}
	if _, err := decryptOpenListPassword(testHexKey, "not-base64!!"); err == nil {
		t.Fatal("decrypt of garbage succeeded")
	}
}

func TestSanitizePreferencesStripsSecrets(t *testing.T) {
	raw := json.RawMessage(`{"s3_secret_key":"s3secret","openlist_password":"plain","openlist_password_enc":"blob","openlist_username":"admin","recording_segment_minutes":30}`)
	out := sanitizePreferencesForResponse(raw)
	for _, leaked := range []string{"s3secret", "plain", "blob", "s3_secret_key", "openlist_password"} {
		if strings.Contains(string(out), leaked) {
			t.Fatalf("sanitized preferences leak %q: %s", leaked, out)
		}
	}
	if !strings.Contains(string(out), `"openlist_username":"admin"`) {
		t.Fatalf("non-secret prefs dropped: %s", out)
	}
	if got := sanitizePreferencesForResponse(nil); string(got) != "{}" {
		t.Fatalf("nil prefs = %s, want {}", got)
	}
	if got := sanitizePreferencesForResponse(json.RawMessage(`not json`)); string(got) != "{}" {
		t.Fatalf("invalid prefs = %s, want {}", got)
	}
}

func TestValidateOpenListDir(t *testing.T) {
	valid := map[string]string{
		"":            "/",
		"/":           "/",
		"/录制/":        "/录制",
		"/a//b/./c":   "/a/b/c",
		" /aclex ": "/aclex",
	}
	for in, want := range valid {
		got, err := validateOpenListDir(in)
		if err != nil || got != want {
			t.Errorf("validateOpenListDir(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"relative/path", "/a/../b", "..", "/a\\b", "/a\x00b"} {
		if _, err := validateOpenListDir(in); err == nil {
			t.Errorf("validateOpenListDir(%q) succeeded, want error", in)
		}
	}
}

func TestValidateOpenListURL(t *testing.T) {
	if got, err := validateOpenListURL("http://host.docker.internal:5244/"); err != nil || got != "http://host.docker.internal:5244" {
		t.Fatalf("default URL = %q, %v", got, err)
	}
	if got, err := validateOpenListURL(""); err != nil || got != "" {
		t.Fatalf("empty URL = %q, %v", got, err)
	}
	for _, in := range []string{"host:5244", "ftp://x", "http://u:p@x", "http://x/?a=b"} {
		if _, err := validateOpenListURL(in); err == nil {
			t.Errorf("validateOpenListURL(%q) succeeded, want error", in)
		}
	}
}

func TestLocalFileMissingMessage(t *testing.T) {
	meta := json.RawMessage(`{"openlist":{"status":"synced","path":"/录制/a.mp4","error":"","updated_at":"2026-12-16T00:00:00Z"}}`)
	msg := localFileMissingMessage("synced", meta)
	if !strings.Contains(msg, "OpenList") || !strings.Contains(msg, "/录制/a.mp4") {
		t.Fatalf("synced message = %q", msg)
	}
	if msg := localFileMissingMessage("local_only", meta); msg != "file not present on storage volume" {
		t.Fatalf("local_only message = %q", msg)
	}
}

func writeTestOpenListEnvelope(w http.ResponseWriter, code int, message string, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message, "data": data})
}

func TestPollOpenListUploadTaskDetectsStallAndCancelsRemote(t *testing.T) {
	var canceled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/admin/task/upload/info":
			writeTestOpenListEnvelope(w, 200, "success", map[string]any{
				"id": "tid-stall", "state": openlist.TaskStateRunning, "progress": 61.0, "status": "uploading",
			})
		case "/api/admin/task/upload/cancel":
			if r.URL.Query().Get("tid") == "tid-stall" {
				canceled.Store(true)
			}
			writeTestOpenListEnvelope(w, 200, "success", nil)
		default:
			writeTestOpenListEnvelope(w, 404, "not found", nil)
		}
	}))
	defer srv.Close()

	client, err := openlist.New(srv.URL, "admin", "secret")
	if err != nil {
		t.Fatalf("openlist.New: %v", err)
	}
	err = pollOpenListUploadTask(context.Background(), client, "tok", "tid-stall", 100*1024*1024, openListPollOptions{
		PollInterval:     20 * time.Millisecond,
		StallTimeout:     100 * time.Millisecond,
		SpeedDecayWindow: 50 * time.Millisecond,
	})
	if !errors.Is(err, errOpenListUploadStalled) {
		t.Fatalf("pollOpenListUploadTask err = %v, want errOpenListUploadStalled", err)
	}
	if !canceled.Load() {
		t.Fatal("expected stalled OpenList task to be canceled remotely")
	}
}

func TestPollOpenListUploadTaskRefreshesExpiredToken(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			logins.Add(1)
			writeTestOpenListEnvelope(w, 200, "success", map[string]string{"token": "fresh-tok"})
		case "/api/admin/task/upload/info":
			if r.Header.Get("Authorization") != "fresh-tok" {
				writeTestOpenListEnvelope(w, 401, "token is expired", nil)
				return
			}
			writeTestOpenListEnvelope(w, 200, "success", map[string]any{
				"id": "tid-ok", "state": openlist.TaskStateSucceeded, "progress": 100,
			})
		case "/api/admin/task/upload/done":
			writeTestOpenListEnvelope(w, 401, "token is expired", nil)
		default:
			writeTestOpenListEnvelope(w, 404, "not found", nil)
		}
	}))
	defer srv.Close()

	client, _ := openlist.New(srv.URL, "admin", "secret")
	err := pollOpenListUploadTask(context.Background(), client, "expired-tok", "tid-ok", 1024, openListPollOptions{
		PollInterval: 15 * time.Millisecond,
		StallTimeout: time.Second,
	})
	if err != nil {
		t.Fatalf("expected token refresh to recover polling, got err = %v", err)
	}
	if logins.Load() != 1 {
		t.Fatalf("expected 1 re-login, got %d", logins.Load())
	}
}

type blockingReader struct{ ch chan struct{} }

func (b *blockingReader) Read(p []byte) (int, error) {
	<-b.ch
	return 0, io.EOF
}

func TestStallWatchReaderCancelsOnInactivity(t *testing.T) {
	br := &blockingReader{ch: make(chan struct{})}
	defer close(br.ch)
	ctx, wr := newStallWatchReader(context.Background(), br, 100*time.Millisecond)
	defer wr.Stop()

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("stallWatchReader did not cancel context on inactivity")
	}
	if !wr.Stalled() {
		t.Fatal("expected wr.Stalled() == true")
	}
}
