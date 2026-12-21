package s3client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewNormalizesR2Endpoint(t *testing.T) {
	c, err := New(Config{
		Endpoint:        "https://abc123.r2.cloudflarestorage.com/gitxx/",
		Bucket:          "gitxx",
		AccessKeyID:     "ak",
		SecretAccessKey: "sk",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.region != "auto" {
		t.Fatalf("region = %q, want auto", c.region)
	}
	if c.useVirtualHost {
		t.Fatal("R2 must use path-style addressing")
	}
	reqURL, host, uri := c.targetURL("recordings/测试 视频.mp4", nil)
	if host != "abc123.r2.cloudflarestorage.com" {
		t.Fatalf("host = %q", host)
	}
	if strings.Contains(uri, "/gitxx/gitxx/") {
		t.Fatalf("bucket doubled in URI: %q", uri)
	}
	if !strings.HasPrefix(reqURL, "https://abc123.r2.cloudflarestorage.com/gitxx/recordings/") {
		t.Fatalf("reqURL = %q", reqURL)
	}
}

func TestSingleAndPresignedRequests(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c, err := New(Config{
		Endpoint:        srv.URL,
		Region:          "auto",
		Bucket:          "mybucket",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "SECRETEXAMPLE",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := c.TestConnection(context.Background()); err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if gotMethod != http.MethodHead || gotPath != "/mybucket" {
		t.Fatalf("head = %s %s", gotMethod, gotPath)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}

	tmp := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(tmp, []byte("hello-r2-video"), 0o600); err != nil {
		t.Fatal(err)
	}
	var lastPct float64
	if err := c.UploadFile(context.Background(), tmp, "recordings/中文.mp4", "video/mp4", func(pct float64) {
		lastPct = pct
	}); err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if gotMethod != http.MethodPut || string(gotBody) != "hello-r2-video" || gotCT != "video/mp4" || lastPct != 100 {
		t.Fatalf("upload mismatch: method=%s body=%q ct=%q pct=%v", gotMethod, string(gotBody), gotCT, lastPct)
	}

	signed := c.PresignGetURL("recordings/中文.mp4", time.Hour, `attachment; filename="test.mp4"`, "video/mp4")
	for _, want := range []string{"X-Amz-Algorithm=AWS4-HMAC-SHA256", "X-Amz-Signature=", "response-content-disposition="} {
		if !strings.Contains(signed, want) {
			t.Fatalf("presigned URL missing %q: %s", want, signed)
		}
	}
}

func TestBuildObjectKey(t *testing.T) {
	if got := BuildObjectKey("", "foo.mp4"); got != "foo.mp4" {
		t.Fatalf("got %q", got)
	}
	if got := BuildObjectKey("/recordings/2026/", "foo.mp4"); got != "recordings/2026/foo.mp4" {
		t.Fatalf("got %q", got)
	}
}
