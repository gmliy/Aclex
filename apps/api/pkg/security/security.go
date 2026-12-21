package security

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidURL       = errors.New("invalid or unsupported URL scheme")
	ErrSSRFBlocked      = errors.New("target URL resolves to a restricted private, loopback, or metadata address")
	ErrPathTraversal    = errors.New("path escapes allowed storage root")
	ErrInvalidKeySize   = errors.New("encryption key must be 32 bytes (64 hex characters)")
	ErrInvalidNonceSize = errors.New("invalid AES-GCM nonce length")
)

var blockedCIDRs []*net.IPNet

func init() {
	cidrs := []string{
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",  // CGNAT
		"127.0.0.0/8",    // Loopback
		"169.254.0.0/16", // Link-local & AWS/GCP/Azure metadata (169.254.169.254)
		"172.16.0.0/12",  // Private RFC1918
		"192.0.0.0/24",   // IETF protocol
		"192.168.0.0/16", // Private RFC1918
		"198.18.0.0/15",  // Benchmark
		"224.0.0.0/4",    // Multicast
		"240.0.0.0/4",    // Reserved
		"::1/128",        // IPv6 loopback
		"::/128",         // Unspecified
		"fc00::/7",       // IPv6 unique local
		"fe80::/10",      // IPv6 link-local
		"ff00::/8",       // IPv6 multicast
	}
	for _, cidr := range cidrs {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil {
			blockedCIDRs = append(blockedCIDRs, network)
		}
	}
}

func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, network := range blockedCIDRs {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateExternalURL performs strict SSRF protection including DNS resolution check
// against loopback, private RFC1918, link-local, and cloud metadata endpoints.
func ValidateExternalURL(ctx context.Context, rawURL string, allowPrivate bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || len(trimmed) > 4096 {
		return nil, ErrInvalidURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, ErrInvalidURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, ErrInvalidURL
	}
	if parsed.User != nil {
		return nil, ErrInvalidURL
	}
	if portStr := parsed.Port(); portStr != "" {
		portNum, convErr := strconv.Atoi(portStr)
		if convErr != nil || portNum < 1 || portNum > 65535 {
			return nil, ErrInvalidURL
		}
	}
	host := strings.TrimRight(strings.ToLower(parsed.Hostname()), ".")
	if host == "" || strings.Contains(host, "%") {
		return nil, ErrInvalidURL
	}
	if !allowPrivate {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".local") || host == "metadata.google.internal" || host == "metadata.goog" {
			return nil, ErrSSRFBlocked
		}
		if ip := net.ParseIP(host); ip != nil {
			if IsBlockedIP(ip) {
				return nil, ErrSSRFBlocked
			}
			return parsed, nil
		}
		resolveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
		if err != nil {
			return nil, fmt.Errorf("dns resolution failed for %s: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, ErrSSRFBlocked
		}
		for _, ipAddr := range ips {
			if IsBlockedIP(ipAddr.IP) {
				return nil, ErrSSRFBlocked
			}
		}
	}
	return parsed, nil
}

// EncryptAESGCM encrypts sensitive payloads (e.g., platform cookies/tokens) using AES-256-GCM.
func EncryptAESGCM(hexKey string, plaintext []byte) (ciphertext []byte, nonce []byte, err error) {
	key, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(key) != 32 {
		return nil, nil, ErrInvalidKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, err
	}
	ciphertext = gcm.Seal(nil, nonce, plaintext, nil)
	return ciphertext, nonce, nil
}

// DecryptAESGCM decrypts AES-256-GCM encrypted credentials.
func DecryptAESGCM(hexKey string, ciphertext, nonce []byte) ([]byte, error) {
	key, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(key) != 32 {
		return nil, ErrInvalidKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, ErrInvalidNonceSize
	}
	return gcm.Open(nil, nonce, ciphertext, nil)
}

// SafeJoin ensures targetPath remains strictly inside baseDir, preventing path traversal.
func SafeJoin(baseDir, relPath string) (string, error) {
	if strings.ContainsRune(relPath, 0) {
		return "", ErrPathTraversal
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	cleaned := filepath.Clean(relPath)
	joined := filepath.Join(absBase, cleaned)
	absJoined, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absBase, absJoined)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", ErrPathTraversal
	}
	return absJoined, nil
}

var sensitiveQueryParams = map[string]struct{}{
	"token": {}, "access_token": {}, "auth": {}, "auth_key": {}, "key": {}, "api_key": {}, "apikey": {},
	"sig": {}, "signature": {}, "sign": {}, "cookie": {}, "cookies": {}, "session": {}, "sessionid": {},
	"password": {}, "passwd": {}, "secret": {}, "sessdata": {}, "bili_jct": {},
	"x-amz-signature": {}, "x-amz-security-token": {}, "x-amz-credential": {},
	"x-goog-signature": {}, "x-goog-credential": {}, "policy": {},
}

var (
	urlInTextRe     = regexp.MustCompile(`https?://[^\s'"<>]+`)
	bearerInTextRe  = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s,;'"\r\n]+`)
	headerSecretRe  = regexp.MustCompile(`(?i)((?:x-internal-token|cookie|set-cookie)\s*[:=]\s*)[^\r\n]+`)
)

// RedactURL removes credentials and sensitive query parameters before logging.
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "[invalid-url]"
	}
	u.User = nil
	q := u.Query()
	for k := range q {
		if _, sensitive := sensitiveQueryParams[strings.ToLower(k)]; sensitive {
			q.Set(k, "[REDACTED]")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// RedactText redacts credentials, sensitive query parameters, and auth/cookie headers from log/error text.
func RedactText(text string) string {
	if text == "" {
		return ""
	}
	s := urlInTextRe.ReplaceAllStringFunc(text, RedactURL)
	s = bearerInTextRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = headerSecretRe.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

// HashAPIKey produces a SHA-256 hex digest for API key verification.
// API keys are 192-bit random values (see GenerateAPIKey), not user-chosen
// passwords, so a fast unsalted hash is appropriate here: it enables
// lookup-by-hash and brute force is infeasible at this entropy. Passwords
// are hashed with bcrypt elsewhere.
func HashAPIKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GenerateAPIKey generates a random prefixed API key (aclex_live_...).
func GenerateAPIKey() (rawKey, prefix, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = io.ReadFull(rand.Reader, buf); err != nil {
		return "", "", "", err
	}
	rawKey = "aclex_live_" + hex.EncodeToString(buf)
	prefix = rawKey[:14]
	hash = HashAPIKey(rawKey)
	return rawKey, prefix, hash, nil
}
