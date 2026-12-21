package openlist

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func writeEnvelope(w http.ResponseWriter, code int, message string, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message, "data": data})
}

func TestLoginSuccessAndFailure(t *testing.T) {
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/login" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		if gotBody["password"] == "wrong" {
			writeEnvelope(w, 400, "invalid password", nil)
			return
		}
		writeEnvelope(w, 200, "success", map[string]string{"token": "tok-123"})
	}))
	defer srv.Close()

	client, err := New(srv.URL+"/", "admin", "secret")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	token, err := client.Login(context.Background())
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if token != "tok-123" {
		t.Fatalf("token = %q, want tok-123", token)
	}
	if gotBody["username"] != "admin" || gotBody["password"] != "secret" {
		t.Fatalf("login body = %v", gotBody)
	}

	bad, _ := New(srv.URL, "admin", "wrong")
	if _, err := bad.Login(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid password") {
		t.Fatalf("Login with wrong password err = %v, want message from server", err)
	}
}

func TestListDirsFiltersFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fs/list" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "tok-123" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["path"] != "/录制" || req["page"] != float64(1) || req["per_page"] != float64(0) || req["refresh"] != false {
			t.Errorf("list body = %v", req)
		}
		writeEnvelope(w, 200, "success", map[string]any{
			"content": []map[string]any{
				{"name": "2026", "is_dir": true},
				{"name": "a.mp4", "is_dir": false},
				{"name": "主播甲", "is_dir": true},
			},
			"total": 3,
		})
	}))
	defer srv.Close()

	client, _ := New(srv.URL, "admin", "secret")
	dirs, err := client.ListDirs(context.Background(), "tok-123", "/录制")
	if err != nil {
		t.Fatalf("ListDirs: %v", err)
	}
	want := []Dir{{Name: "2026", Path: "/录制/2026"}, {Name: "主播甲", Path: "/录制/主播甲"}}
	if len(dirs) != len(want) {
		t.Fatalf("dirs = %+v, want %+v", dirs, want)
	}
	for i := range want {
		if dirs[i] != want[i] {
			t.Fatalf("dirs[%d] = %+v, want %+v", i, dirs[i], want[i])
		}
	}
}

func TestListDirsRootAndEmptyAndFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req["path"] {
		case "/":
			writeEnvelope(w, 200, "success", map[string]any{
				"content": []map[string]any{{"name": "media", "is_dir": true}},
			})
		case "/empty":
			writeEnvelope(w, 200, "success", map[string]any{"content": nil, "total": 0})
		default:
			writeEnvelope(w, 500, "path not found", nil)
		}
	}))
	defer srv.Close()

	client, _ := New(srv.URL, "admin", "secret")
	dirs, err := client.ListDirs(context.Background(), "tok", "/")
	if err != nil || len(dirs) != 1 || dirs[0].Path != "/media" {
		t.Fatalf("root dirs = %+v, err = %v", dirs, err)
	}
	dirs, err = client.ListDirs(context.Background(), "tok", "/empty")
	if err != nil || dirs == nil || len(dirs) != 0 {
		t.Fatalf("empty dirs = %+v, err = %v (want non-nil empty)", dirs, err)
	}
	if _, err := client.ListDirs(context.Background(), "tok", "/nope"); err == nil || !strings.Contains(err.Error(), "path not found") {
		t.Fatalf("missing dir err = %v", err)
	}
}

func TestPutFileStreamsAndEncodesChinesePath(t *testing.T) {
	payload := strings.Repeat("x", 1<<20)
	var gotFilePath, gotAuth string
	var gotLength int64
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fs/put" || r.Method != http.MethodPut {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotFilePath = r.Header.Get("File-Path")
		gotAuth = r.Header.Get("Authorization")
		gotLength = r.ContentLength
		gotBody, _ = io.ReadAll(r.Body)
		writeEnvelope(w, 200, "success", nil)
	}))
	defer srv.Close()

	client, _ := New(srv.URL, "admin", "secret")
	remotePath := "/录制/主播 甲 2026-12-16.mp4"
	err := client.PutFile(context.Background(), "tok-123", remotePath, int64(len(payload)), strings.NewReader(payload))
	if err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	decoded, err := url.PathUnescape(gotFilePath)
	if err != nil || decoded != remotePath {
		t.Fatalf("File-Path header %q decodes to %q, want %q", gotFilePath, decoded, remotePath)
	}
	if strings.ContainsAny(gotFilePath, "录制 ") {
		t.Fatalf("File-Path header not fully encoded: %q", gotFilePath)
	}
	if gotAuth != "tok-123" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotLength != int64(len(payload)) || string(gotBody) != payload {
		t.Fatalf("body mismatch: length=%d bodyLen=%d", gotLength, len(gotBody))
	}
}

func TestPutFileFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		writeEnvelope(w, 403, "permission denied", nil)
	}))
	defer srv.Close()

	client, _ := New(srv.URL, "admin", "secret")
	err := client.PutFile(context.Background(), "tok", "/a.mp4", 3, strings.NewReader("abc"))
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("PutFile err = %v, want server message", err)
	}
}

func TestNewRejectsInvalidURL(t *testing.T) {
	for _, raw := range []string{"", "host.docker.internal:5244", "ftp://example.com", "http://user:pass@example.com"} {
		if _, err := New(raw, "admin", "secret"); err == nil {
			t.Errorf("New(%q) succeeded, want error", raw)
		}
	}
	if _, err := New("http://host.docker.internal:5244/", "admin", "secret"); err != nil {
		t.Errorf("New(default URL) err = %v", err)
	}
}

func TestAsyncUploadTaskLifecycle(t *testing.T) {
	var gotAsTask string
	var canceledTID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/admin/task/upload/undone":
			writeEnvelope(w, 200, "success", []any{})
		case "/api/fs/put":
			gotAsTask = r.Header.Get("As-Task")
			_, _ = io.Copy(io.Discard, r.Body)
			writeEnvelope(w, 200, "success", map[string]any{
				"task": map[string]any{"id": "tid-42", "state": TaskStateRunning, "progress": 0},
			})
		case "/api/admin/task/upload/info":
			if r.URL.Query().Get("tid") != "tid-42" {
				writeEnvelope(w, 404, "not found", nil)
				return
			}
			writeEnvelope(w, 200, "success", map[string]any{
				"id": "tid-42", "state": TaskStateRunning, "progress": 64.5, "status": "uploading",
			})
		case "/api/admin/task/upload/cancel":
			canceledTID = r.URL.Query().Get("tid")
			writeEnvelope(w, 200, "success", nil)
		default:
			writeEnvelope(w, 404, "not found", nil)
		}
	}))
	defer srv.Close()

	client, _ := New(srv.URL, "admin", "secret")
	if !client.SupportsUploadTaskAPI(context.Background(), "tok") {
		t.Fatalf("expected SupportsUploadTaskAPI=true")
	}
	tid, err := client.PutFileAsTask(context.Background(), "tok", "/115b/test.mp4", 4, strings.NewReader("data"))
	if err != nil || tid != "tid-42" || gotAsTask != "true" {
		t.Fatalf("PutFileAsTask tid=%q asTask=%q err=%v", tid, gotAsTask, err)
	}
	info, err := client.GetUploadTaskInfo(context.Background(), "tok", tid)
	if err != nil || info.State != TaskStateRunning || info.Progress != 64.5 {
		t.Fatalf("GetUploadTaskInfo info=%+v err=%v", info, err)
	}
	if err := client.CancelUploadTask(context.Background(), "tok", tid); err != nil || canceledTID != "tid-42" {
		t.Fatalf("CancelUploadTask canceledTID=%q err=%v", canceledTID, err)
	}
}
