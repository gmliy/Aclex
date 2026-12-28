package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gmliy/aclex/apps/api/pkg/security"
)

var htmlTagRe = regexp.MustCompile(`<[^>]+>`)

// PlainTextFromHTML strips Telegram HTML formatting into clean plain text
// suitable for Bark, Discord, Feishu, WeCom, DingTalk, and ntfy messages.
func PlainTextFromHTML(htmlMsg string) (title, body string) {
	s := strings.ReplaceAll(htmlMsg, "<blockquote>", "")
	s = strings.ReplaceAll(s, "</blockquote>", "")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(strings.TrimSpace(s), "\n")
	clean := make([]string, 0, len(lines))
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return "Aclex 通知", ""
	}
	if len(clean) == 1 {
		return "Aclex 通知", clean[0]
	}
	return clean[0], strings.Join(clean[1:], "\n")
}

// ValidateBarkServerURL validates a Bark push server URL (defaults to https://api.day.app).
func ValidateBarkServerURL(ctx context.Context, raw string, allowPrivate bool) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return DefaultBarkServerURL, nil
	}
	if utf8.RuneCountInString(s) > 512 {
		return "", errors.New("Bark 服务地址过长")
	}
	parsed, err := url.Parse(s)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("Bark 服务地址无效，需为 http:// 或 https:// 开头的完整地址")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("Bark 服务地址不能包含认证信息或查询参数")
	}
	if !strings.EqualFold(s, DefaultBarkServerURL) {
		if _, err := security.ValidateExternalURL(ctx, s, allowPrivate); err != nil {
			return "", errors.New("Bark 服务地址未通过安全校验：" + err.Error())
		}
	}
	return s, nil
}

// ValidateBarkDeviceKey checks that a Bark device key is non-empty and safe.
func ValidateBarkDeviceKey(key string) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return errors.New("Bark Device Key 不能为空")
	}
	if utf8.RuneCountInString(k) > 256 || strings.ContainsAny(k, " \t\r\n/?#") {
		return errors.New("Bark Device Key 格式无效")
	}
	return nil
}

// ValidateWebhookFormat normalizes and validates a user's webhook format setting.
func ValidateWebhookFormat(raw string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(raw))
	if f == "" {
		return "generic", nil
	}
	switch f {
	case "generic", "discord", "feishu", "wecom", "dingtalk", "ntfy":
		return f, nil
	default:
		return "", errors.New("webhook_format 仅支持 generic / discord / feishu / wecom / dingtalk / ntfy")
	}
}

// SendBarkNotification delivers a push notification to Bark (iOS / macOS).
func SendBarkNotification(ctx context.Context, client *http.Client, cfg Config, allowPrivate bool, title, body, group string, silent bool) error {
	if err := ValidateBarkDeviceKey(cfg.BarkDeviceKey); err != nil {
		return err
	}
	serverURL, err := ValidateBarkServerURL(ctx, cfg.BarkServerURL, allowPrivate)
	if err != nil {
		return err
	}
	if client == nil {
		client = NewTelegramHTTPClient(allowPrivate)
	}
	if strings.TrimSpace(title) == "" {
		title = "Aclex"
	}
	if strings.TrimSpace(group) == "" {
		group = "Aclex"
	}
	if utf8.RuneCountInString(body) > 2000 {
		body = string([]rune(body)[:2000]) + "…"
	}

	payload := map[string]any{
		"device_key": strings.TrimSpace(cfg.BarkDeviceKey),
		"title":      strings.TrimSpace(title),
		"body":       strings.TrimSpace(body),
		"group":      group,
	}
	if silent {
		payload["level"] = "passive"
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := strings.TrimRight(serverURL, "/") + "/push"
	cleanKey := strings.TrimSpace(cfg.BarkDeviceKey)
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if err != nil {
			return errors.New(sanitizeTokenErr(err, cleanKey))
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("User-Agent", "Aclex-Bark-Notifier")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = errors.New("Bark 请求失败：" + sanitizeTokenErr(err, cleanKey))
			if attempt < 2 && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return lastErr
				case <-time.After(time.Second):
					continue
				}
			}
			return lastErr
		}
		respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		_ = resp.Body.Close()
		var barkResp struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(respBytes, &barkResp)
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && (barkResp.Code == 0 || barkResp.Code == 200) {
			return nil
		}
		desc := strings.TrimSpace(barkResp.Message)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		lastErr = fmt.Errorf("Bark 推送失败：%s", sanitizeTokenErr(errors.New(desc), cleanKey))
		if resp.StatusCode >= 500 && attempt < 2 && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return lastErr
			case <-time.After(time.Second):
				continue
			}
		}
		return lastErr
	}
	return lastErr
}

// BuildFormattedWebhookPayload serializes a notification payload for the target webhook platform.
func BuildFormattedWebhookPayload(format, title, plainBody string, genericPayload map[string]any) (contentType string, body []byte, extraHeaders map[string]string, err error) {
	norm, err := ValidateWebhookFormat(format)
	if err != nil {
		norm = "generic"
	}
	fullText := strings.TrimSpace(title)
	if strings.TrimSpace(plainBody) != "" {
		if fullText != "" {
			fullText += "\n" + strings.TrimSpace(plainBody)
		} else {
			fullText = strings.TrimSpace(plainBody)
		}
	}
	switch norm {
	case "discord":
		msg := fullText
		if title != "" && plainBody != "" {
			msg = "**" + strings.TrimSpace(title) + "**\n" + strings.TrimSpace(plainBody)
		}
		if utf8.RuneCountInString(msg) > 1950 {
			msg = string([]rune(msg)[:1950]) + "…"
		}
		b, e := json.Marshal(map[string]any{"content": msg})
		return "application/json", b, nil, e
	case "feishu":
		b, e := json.Marshal(map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": fullText},
		})
		return "application/json", b, nil, e
	case "wecom":
		b, e := json.Marshal(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": fullText},
		})
		return "application/json", b, nil, e
	case "dingtalk":
		b, e := json.Marshal(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": fullText},
		})
		return "application/json", b, nil, e
	case "ntfy":
		hdrs := map[string]string{}
		if t := strings.TrimSpace(title); t != "" {
			// ntfy Title header is HTTP header safe; strip CR/LF and keep ASCII-safe or fallback.
			cleanTitle := strings.ReplaceAll(strings.ReplaceAll(t, "\r", " "), "\n", " ")
			isASCII := true
			for _, r := range cleanTitle {
				if r < 0x20 || r > 0x7e {
					isASCII = false
					break
				}
			}
			if isASCII {
				hdrs["Title"] = cleanTitle
			}
		}
		return "text/plain; charset=utf-8", []byte(fullText), hdrs, nil
	default:
		if genericPayload == nil {
			genericPayload = map[string]any{
				"event":     "notification",
				"title":     title,
				"message":   plainBody,
				"timestamp": time.Now().UTC().Format(time.RFC3339),
			}
		}
		b, e := json.Marshal(genericPayload)
		return "application/json", b, nil, e
	}
}

// SendFormattedWebhook delivers a formatted notification to a user-configured Webhook URL.
func SendFormattedWebhook(ctx context.Context, client *http.Client, targetURL, format, signingSecret, appVersion, title, plainBody string, genericPayload map[string]any, allowPrivate bool) error {
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		return errors.New("Webhook 地址不能为空")
	}
	if _, err := security.ValidateExternalURL(ctx, targetURL, allowPrivate); err != nil {
		return errors.New("Webhook 地址未通过安全校验：" + err.Error())
	}
	if client == nil {
		client = NewTelegramHTTPClient(allowPrivate)
	}
	contentType, body, extraHeaders, err := BuildFormattedWebhookPayload(format, title, plainBody, genericPayload)
	if err != nil {
		return err
	}
	var sig string
	if secret := strings.TrimSpace(signingSecret); secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		sig = hex.EncodeToString(mac.Sum(nil))
	}
	ua := "Aclex-Webhook"
	if strings.TrimSpace(appVersion) != "" {
		ua = "Aclex-Webhook/" + strings.TrimSpace(appVersion)
	}
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("User-Agent", ua)
		if sig != "" {
			req.Header.Set("X-Aclex-Signature-256", sig)
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = errors.New("Webhook 请求失败：" + security.RedactText(err.Error()))
			if attempt < 2 && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return lastErr
				case <-time.After(time.Second):
					continue
				}
			}
			return lastErr
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		detail := strings.TrimSpace(string(respBody))
		if utf8.RuneCountInString(detail) > 160 {
			detail = string([]rune(detail)[:160]) + "…"
		}
		if detail != "" {
			lastErr = fmt.Errorf("Webhook 返回 HTTP %d：%s", resp.StatusCode, security.RedactText(detail))
		} else {
			lastErr = fmt.Errorf("Webhook 返回 HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode >= 500 && attempt < 2 && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return lastErr
			case <-time.After(time.Second):
				continue
			}
		}
		return lastErr
	}
	return lastErr
}
