// Package openlist is a minimal client for the OpenList (AList-compatible)
// HTTP API: login, directory listing and streaming file upload (fs/put).
package openlist

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// Dir is one directory entry returned by ListDirs.
type Dir struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// OpenList background upload task states (matches AList / OpenList task.State).
const (
	TaskStatePending      = 0
	TaskStateRunning      = 1
	TaskStateSucceeded    = 2
	TaskStateCanceling    = 3
	TaskStateCanceled     = 4
	TaskStateErrored      = 5
	TaskStateFailing      = 6
	TaskStateWaitingRetry = 7
	TaskStateBeforeRetry  = 8
)

// UploadTaskInfo describes an OpenList asynchronous upload task tracked via
// PUT /api/fs/put (As-Task: true) + POST /api/admin/task/upload/info.
type UploadTaskInfo struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	State    int     `json:"state"`
	Status   string  `json:"status"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error"`
}

// Client talks to a single OpenList instance with one account.
// The password is only ever sent in the login request body; it is never
// logged or included in error strings by this package.
type Client struct {
	BaseURL  string
	Username string
	Password string

	// shortClient bounds login/list calls; uploadClient has no total
	// timeout so multi-GB uploads are not cut off (the caller's context
	// still bounds them).
	shortClient  *http.Client
	uploadClient *http.Client
}

// New validates baseURL and returns a client. baseURL may carry a path
// prefix (reverse-proxied OpenList) and/or a trailing slash.
func New(baseURL, username, password string) (*Client, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("OpenList 地址无效：%q（需为 http:// 或 https:// 开头的完整地址）", baseURL)
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("OpenList 地址不能包含用户名/密码，请在设置中单独填写账号")
	}
	if isCloudMetadataHost(parsed.Hostname()) {
		return nil, fmt.Errorf("OpenList 地址不允许指向云元数据或链路本地地址")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 5 * time.Second,
		// No ResponseHeaderTimeout: fs/put only responds after the whole
		// file has been received.
	}
	noRedirect := func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Client{
		BaseURL:      baseURL,
		Username:     strings.TrimSpace(username),
		Password:     password,
		shortClient:  &http.Client{Timeout: 15 * time.Second, Transport: transport, CheckRedirect: noRedirect},
		uploadClient: &http.Client{Transport: transport, CheckRedirect: noRedirect},
	}, nil
}

func isCloudMetadataHost(host string) bool {
	h := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	switch h {
	case "metadata.google.internal", "metadata.goog", "metadata", "instance-data":
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return true
		}
		if ip.Equal(net.ParseIP("fd00:ec2::254")) {
			return true
		}
	}
	return false
}

// apiResponse is the OpenList envelope: {code, message, data}.
type apiResponse struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// doJSON performs a JSON request with the short-timeout client and unwraps
// the envelope. action is a Chinese verb phrase used in error messages.
func (c *Client) doJSON(ctx context.Context, action, method, apiPath, token string, payload any) (json.RawMessage, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("%s失败：%w", action, err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+apiPath, body)
	if err != nil {
		return nil, fmt.Errorf("%s失败：%w", action, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	resp, err := c.shortClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s失败：无法连接 OpenList（%s）：%w", action, c.BaseURL, unwrapURLError(err))
	}
	defer resp.Body.Close()
	return decodeEnvelope(action, resp)
}

func decodeEnvelope(action string, resp *http.Response) (json.RawMessage, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("%s失败：读取 OpenList 响应失败：%w", action, err)
	}
	var env apiResponse
	if jsonErr := json.Unmarshal(raw, &env); jsonErr != nil {
		return nil, fmt.Errorf("%s失败：OpenList 返回了无法识别的响应（HTTP %d）", action, resp.StatusCode)
	}
	if env.Code != 200 {
		msg := strings.TrimSpace(env.Message)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("%s失败：%s", action, msg)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s失败：OpenList 返回 HTTP %d", action, resp.StatusCode)
	}
	return env.Data, nil
}

// unwrapURLError strips the *url.Error wrapper (which repeats the full URL)
// down to the underlying cause, keeping error text short.
func unwrapURLError(err error) error {
	if urlErr, ok := err.(*url.Error); ok && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

// Login authenticates and returns the session token.
func (c *Client) Login(ctx context.Context) (string, error) {
	data, err := c.doJSON(ctx, "OpenList 登录", http.MethodPost, "/api/auth/login", "", map[string]string{
		"username": c.Username,
		"password": c.Password,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &out); err != nil || strings.TrimSpace(out.Token) == "" {
		return "", fmt.Errorf("OpenList 登录失败：响应中没有 token")
	}
	return out.Token, nil
}

// ListDirs lists only the sub-directories of dirPath (which must start
// with "/"). The returned slice is never nil.
func (c *Client) ListDirs(ctx context.Context, token, dirPath string) ([]Dir, error) {
	data, err := c.doJSON(ctx, "列出 OpenList 目录", http.MethodPost, "/api/fs/list", token, map[string]any{
		"path":     dirPath,
		"page":     1,
		"per_page": 0,
		"refresh":  false,
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Content []struct {
			Name  string `json:"name"`
			IsDir bool   `json:"is_dir"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("列出 OpenList 目录失败：响应格式无法识别")
	}
	dirs := make([]Dir, 0, len(out.Content))
	for _, entry := range out.Content {
		if !entry.IsDir || entry.Name == "" {
			continue
		}
		dirs = append(dirs, Dir{Name: entry.Name, Path: path.Join(dirPath, entry.Name)})
	}
	return dirs, nil
}

// Mkdir ensures dirPath (and any missing parent segments) exists on OpenList.
// "Already exists" responses from OpenList/upstream drivers are treated as nil.
func (c *Client) Mkdir(ctx context.Context, token, dirPath string) error {
	cleaned := path.Clean("/" + strings.TrimSpace(dirPath))
	if cleaned == "/" || cleaned == "." || cleaned == "" {
		return nil
	}
	parts := strings.Split(strings.Trim(cleaned, "/"), "/")
	cur := ""
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		cur += "/" + seg
		_, err := c.doJSON(ctx, "创建 OpenList 目录", http.MethodPost, "/api/fs/mkdir", token, map[string]string{
			"path": cur,
		})
		if err != nil {
			lower := strings.ToLower(err.Error())
			if strings.Contains(lower, "exist") || strings.Contains(lower, "已存在") || strings.Contains(lower, "重复") || strings.Contains(lower, "duplicate") {
				continue
			}
			// Best-effort for intermediate parent segments (may already exist on
			// some storage drivers with non-standard error messages); return the
			// error only if the final directory creation fails.
			if cur == cleaned {
				return err
			}
		}
	}
	return nil
}

// PutFile streams r (exactly size bytes) to remotePath via PUT /api/fs/put.
// The body is never buffered in memory. No total HTTP timeout is applied;
// ctx bounds the upload.
func (c *Client) PutFile(ctx context.Context, token, remotePath string, size int64, r io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL+"/api/fs/put", r)
	if err != nil {
		return fmt.Errorf("上传到 OpenList 失败：%w", err)
	}
	req.Header.Set("Authorization", token)
	req.Header.Set("File-Path", encodeFilePathHeader(remotePath))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = size
	resp, err := c.uploadClient.Do(req)
	if err != nil {
		return fmt.Errorf("上传到 OpenList 失败：%w", unwrapURLError(err))
	}
	defer resp.Body.Close()
	_, err = decodeEnvelope("上传到 OpenList", resp)
	return err
}

// SupportsUploadTaskAPI probes whether this OpenList token has permission to
// inspect background upload tasks (typically admin accounts on OpenList/AList).
func (c *Client) SupportsUploadTaskAPI(ctx context.Context, token string) bool {
	_, err := c.doJSON(ctx, "检查 OpenList 任务接口", http.MethodGet, "/api/admin/task/upload/undone", token, nil)
	return err == nil
}

// PutFileAsTask streams r to OpenList with As-Task: true so OpenList receives
// the local stream quickly and transfers it to the upstream cloud drive
// asynchronously, returning the OpenList task ID for real-time progress polling.
// Returns ("", nil) if OpenList completed synchronously without a task ID.
func (c *Client) PutFileAsTask(ctx context.Context, token, remotePath string, size int64, r io.Reader) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL+"/api/fs/put", r)
	if err != nil {
		return "", fmt.Errorf("上传到 OpenList 失败：%w", err)
	}
	req.Header.Set("Authorization", token)
	req.Header.Set("File-Path", encodeFilePathHeader(remotePath))
	req.Header.Set("As-Task", "true")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = size
	resp, err := c.uploadClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("上传到 OpenList 失败：%w", unwrapURLError(err))
	}
	defer resp.Body.Close()
	data, err := decodeEnvelope("上传到 OpenList", resp)
	if err != nil {
		return "", err
	}
	var out struct {
		Task *UploadTaskInfo `json:"task"`
	}
	if len(data) > 0 && json.Unmarshal(data, &out) == nil && out.Task != nil && strings.TrimSpace(out.Task.ID) != "" {
		return strings.TrimSpace(out.Task.ID), nil
	}
	return "", nil
}

// GetUploadTaskInfo queries OpenList for the current state and cloud-drive
// upload progress (0..100) of an asynchronous upload task.
func (c *Client) GetUploadTaskInfo(ctx context.Context, token, tid string) (*UploadTaskInfo, error) {
	q := url.Values{"tid": {tid}}.Encode()
	data, err := c.doJSON(ctx, "查询 OpenList 上传进度", http.MethodPost, "/api/admin/task/upload/info?"+q, token, nil)
	if err != nil {
		return nil, err
	}
	var info UploadTaskInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("查询 OpenList 上传进度失败：响应格式无法识别")
	}
	return &info, nil
}

// FindDoneUploadTask searches completed OpenList upload tasks for tid as a
// fallback if info returns not-found right after completion.
func (c *Client) FindDoneUploadTask(ctx context.Context, token, tid string) (*UploadTaskInfo, error) {
	data, err := c.doJSON(ctx, "查询 OpenList 已完成任务", http.MethodGet, "/api/admin/task/upload/done", token, nil)
	if err != nil {
		return nil, err
	}
	var list []UploadTaskInfo
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, nil
	}
	for i := range list {
		if list[i].ID == tid {
			return &list[i], nil
		}
	}
	return nil, nil
}

// CancelUploadTask requests OpenList to cancel a running upload task.
func (c *Client) CancelUploadTask(ctx context.Context, token, tid string) error {
	if strings.TrimSpace(tid) == "" {
		return nil
	}
	q := url.Values{"tid": {tid}}.Encode()
	_, err := c.doJSON(ctx, "取消 OpenList 上传任务", http.MethodPost, "/api/admin/task/upload/cancel?"+q, token, nil)
	return err
}

// encodeFilePathHeader percent-encodes the full remote path the way the
// OpenList web UI does (encodeURIComponent): every byte outside the
// unreserved set — including "/" and non-ASCII UTF-8 bytes — is escaped,
// so Chinese file names survive in an HTTP header.
func encodeFilePathHeader(p string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}
