package s3client

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	multipartThreshold = 32 * 1024 * 1024 // 32 MiB
	defaultPartSize    = 16 * 1024 * 1024 // 16 MiB
	maxPartCount       = 9500
	emptyPayloadSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// Config holds normalized settings for an S3-compatible or Cloudflare R2 bucket.
type Config struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	PublicURL       string
	Prefix          string
}

// Client is a lightweight, zero-dependency AWS Signature V4 S3/R2 client.
type Client struct {
	endpoint        *url.URL
	region          string
	bucket          string
	accessKeyID     string
	secretAccessKey string
	publicURL       string
	useVirtualHost  bool
	httpClient      *http.Client
	now             func() time.Time
}

// New validates cfg and builds a Client ready for S3 / Cloudflare R2 requests.
func New(cfg Config) (*Client, error) {
	rawEndpoint := strings.TrimSpace(cfg.Endpoint)
	bucket := strings.Trim(strings.TrimSpace(cfg.Bucket), "/")
	accessKey := strings.TrimSpace(cfg.AccessKeyID)
	secretKey := strings.TrimSpace(cfg.SecretAccessKey)
	region := strings.TrimSpace(cfg.Region)

	if rawEndpoint == "" {
		return nil, errors.New("服务地址（Endpoint）不能为空")
	}
	if bucket == "" {
		return nil, errors.New("存储桶（Bucket）不能为空")
	}
	if accessKey == "" || secretKey == "" {
		return nil, errors.New("Access Key ID 和 Secret Access Key 不能为空")
	}
	if strings.ContainsAny(bucket, "/\\ \t\r\n") {
		return nil, errors.New("存储桶名称无效")
	}

	parsed, err := url.Parse(strings.TrimRight(rawEndpoint, "/"))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("服务地址无效，需以 http:// 或 https:// 开头")
	}
	if parsed.User != nil {
		return nil, errors.New("服务地址不能包含用户名或密码")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("服务地址不能包含查询参数")
	}

	// Users sometimes paste https://<account>.r2.cloudflarestorage.com/<bucket>
	// as the endpoint; strip a trailing /<bucket> path segment so requests do not
	// double-prefix the bucket name.
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if cleanPath == "/"+bucket {
		parsed.Path = ""
	} else {
		parsed.Path = cleanPath
	}

	lowerHost := strings.ToLower(parsed.Hostname())
	if isCloudMetadataHost(lowerHost) {
		return nil, errors.New("服务地址不允许指向云元数据或链路本地地址")
	}
	publicURL := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if publicURL != "" {
		pubParsed, perr := url.Parse(publicURL)
		if perr != nil || (pubParsed.Scheme != "http" && pubParsed.Scheme != "https") || pubParsed.Host == "" || pubParsed.User != nil {
			return nil, errors.New("公开访问域名无效，需以 http:// 或 https:// 开头")
		}
	}
	isR2 := strings.HasSuffix(lowerHost, ".r2.cloudflarestorage.com")
	if region == "" {
		if isR2 {
			region = "auto"
		} else {
			region = "us-east-1"
		}
	}

	// AWS S3 requires regional hostnames for buckets outside us-east-1.
	if lowerHost == "s3.amazonaws.com" && region != "us-east-1" && region != "auto" {
		parsed.Host = "s3." + region + ".amazonaws.com"
		lowerHost = strings.ToLower(parsed.Hostname())
	}

	useVirtualHost := false
	if (lowerHost == "s3.amazonaws.com" || (strings.HasPrefix(lowerHost, "s3.") && strings.HasSuffix(lowerHost, ".amazonaws.com"))) &&
		isVirtualHostSafeBucket(bucket) {
		useVirtualHost = true
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 60 * time.Second
	transport.ExpectContinueTimeout = 2 * time.Second

	return &Client{
		endpoint:        parsed,
		region:          region,
		bucket:          bucket,
		accessKeyID:     accessKey,
		secretAccessKey: secretKey,
		publicURL:       publicURL,
		useVirtualHost:  useVirtualHost,
		httpClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: func() time.Time { return time.Now().UTC() },
	}, nil
}

// Close releases any idle connections held by this client's HTTP transport.
func (c *Client) Close() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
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

func isVirtualHostSafeBucket(bucket string) bool {
	if len(bucket) < 3 || len(bucket) > 63 || strings.Contains(bucket, ".") {
		return false
	}
	for i := 0; i < len(bucket); i++ {
		c := bucket[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' {
			return false
		}
	}
	return bucket[0] != '-' && bucket[len(bucket)-1] != '-'
}

// BuildObjectKey combines an optional user prefix and object filename into a clean S3 key.
func BuildObjectKey(prefix, filename string) string {
	cleanPrefix := strings.Trim(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
	cleanName := path.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if cleanName == "" || cleanName == "." || cleanName == "/" || cleanName == ".." {
		cleanName = "file"
	}
	if cleanPrefix == "" {
		return cleanName
	}
	return cleanPrefix + "/" + cleanName
}

// PublicObjectURL returns the public CDN/custom domain URL for objectKey if configured.
func (c *Client) PublicObjectURL(objectKey string) string {
	if c.publicURL == "" {
		return ""
	}
	return c.publicURL + encodePathSegments("/"+strings.TrimLeft(objectKey, "/"))
}

func (c *Client) targetURL(objectKey string, query url.Values) (reqURL string, hostHeader string, canonicalURI string) {
	key := strings.TrimLeft(objectKey, "/")
	basePath := strings.TrimRight(c.endpoint.Path, "/")
	if c.useVirtualHost {
		hostHeader = c.bucket + "." + c.endpoint.Host
		if key == "" {
			canonicalURI = "/"
		} else {
			canonicalURI = encodePathSegments("/" + key)
		}
	} else {
		hostHeader = c.endpoint.Host
		if key == "" {
			canonicalURI = encodePathSegments(basePath + "/" + c.bucket)
		} else {
			canonicalURI = encodePathSegments(basePath + "/" + c.bucket + "/" + key)
		}
	}
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	qs := encodeCanonicalQuery(query)
	reqURL = c.endpoint.Scheme + "://" + hostHeader + canonicalURI
	if qs != "" {
		reqURL += "?" + qs
	}
	return reqURL, hostHeader, canonicalURI
}

// TestConnection verifies credentials and bucket accessibility via HeadBucket (falling back to ListObjectsV2).
func (c *Client) TestConnection(ctx context.Context) error {
	resp, err := c.doSigned(ctx, http.MethodHead, "", nil, nil, emptyPayloadSHA256, "")
	if err != nil {
		return fmt.Errorf("连接存储服务失败：%w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	// Some S3-compatible providers or scoped tokens allow ListObjectsV2 even if HeadBucket returns 405.
	if resp.StatusCode == http.StatusMethodNotAllowed {
		q := url.Values{}
		q.Set("list-type", "2")
		q.Set("max-keys", "1")
		listResp, listErr := c.doSigned(ctx, http.MethodGet, "", q, nil, emptyPayloadSHA256, "")
		if listErr != nil {
			return fmt.Errorf("连接存储服务失败：%w", listErr)
		}
		body, _ := io.ReadAll(io.LimitReader(listResp.Body, 4096))
		_ = listResp.Body.Close()
		if listResp.StatusCode >= 200 && listResp.StatusCode < 300 {
			return nil
		}
		return formatS3Error("测试连接失败", listResp.StatusCode, body)
	}

	switch resp.StatusCode {
	case http.StatusNotFound:
		return fmt.Errorf("存储桶 %q 不存在（HTTP 404）", c.bucket)
	case http.StatusForbidden:
		return errors.New("访问被拒绝（HTTP 403）：请检查 Access Key、Secret Key、区域（R2 填 auto）及存储桶权限")
	case http.StatusMovedPermanently, http.StatusTemporaryRedirect:
		return errors.New("存储桶区域不匹配（HTTP 301/307）：请检查区域（Region）和服务地址（Endpoint）")
	default:
		return fmt.Errorf("存储服务返回错误状态码 HTTP %d", resp.StatusCode)
	}
}

// UploadProgress reports real-time upload transfer statistics.
type UploadProgress struct {
	UploadedBytes int64
	TotalBytes    int64
	Percent       float64
	SpeedBps      float64
}

// UploadFile uploads localPath to objectKey, automatically using multipart upload for large files.
// progressFn, if non-nil, receives whole/fractional progress percentages (0..100).
func (c *Client) UploadFile(
	ctx context.Context,
	localPath string,
	objectKey string,
	contentType string,
	progressFn func(pct float64),
) error {
	var statsFn func(UploadProgress)
	if progressFn != nil {
		statsFn = func(p UploadProgress) {
			progressFn(p.Percent)
		}
	}
	return c.UploadFileWithStats(ctx, localPath, objectKey, contentType, statsFn)
}

// UploadFileWithStats uploads localPath to objectKey and reports real-time progress and upload speed.
func (c *Client) UploadFileWithStats(
	ctx context.Context,
	localPath string,
	objectKey string,
	contentType string,
	progressFn func(UploadProgress),
) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("打开本地文件失败：%w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("读取本地文件信息失败：%w", err)
	}
	if info.IsDir() {
		return errors.New("目标路径是目录，无法上传")
	}
	size := info.Size()
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}

	if size <= multipartThreshold {
		return c.uploadSingle(ctx, f, size, objectKey, contentType, progressFn)
	}
	return c.uploadMultipart(ctx, f, size, objectKey, contentType, progressFn)
}

func (c *Client) uploadSingle(
	ctx context.Context,
	f *os.File,
	size int64,
	objectKey string,
	contentType string,
	progressFn func(UploadProgress),
) error {
	// Compute SHA-256 of the file (<= 32 MiB) so every S3/R2 provider accepts the signature.
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("读取本地文件校验和失败：%w", err)
	}
	payloadHash := hex.EncodeToString(h.Sum(nil))

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt*2) * time.Second):
			}
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		var body io.Reader = f
		if progressFn != nil && size > 0 {
			body = &progressReader{
				r:          f,
				total:      size,
				startedAt:  time.Now(),
				lastSample: time.Now(),
				report:     progressFn,
			}
		}
		resp, err := c.doSignedWithLength(ctx, http.MethodPut, objectKey, nil, body, size, payloadHash, contentType)
		if err != nil {
			lastErr = err
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if progressFn != nil {
				progressFn(UploadProgress{UploadedBytes: size, TotalBytes: size, Percent: 100})
			}
			return nil
		}
		lastErr = formatS3Error("上传文件失败", resp.StatusCode, respBody)
		if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return lastErr
		}
	}
	return lastErr
}

type initiateMultipartResult struct {
	UploadID string `xml:"UploadId"`
}

type completedPart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeMultipartUpload struct {
	XMLName xml.Name        `xml:"CompleteMultipartUpload"`
	Parts   []completedPart `xml:"Part"`
}

func (c *Client) uploadMultipart(
	ctx context.Context,
	f *os.File,
	size int64,
	objectKey string,
	contentType string,
	progressFn func(UploadProgress),
) error {
	// 1. Initiate multipart upload
	initQuery := url.Values{}
	initQuery.Set("uploads", "")
	initResp, err := c.doSigned(ctx, http.MethodPost, objectKey, initQuery, nil, emptyPayloadSHA256, contentType)
	if err != nil {
		return fmt.Errorf("初始化分片上传失败：%w", err)
	}
	initBody, _ := io.ReadAll(io.LimitReader(initResp.Body, 64<<10))
	_ = initResp.Body.Close()
	if initResp.StatusCode < 200 || initResp.StatusCode >= 300 {
		return formatS3Error("初始化分片上传失败", initResp.StatusCode, initBody)
	}
	var initRes initiateMultipartResult
	if err := xml.Unmarshal(initBody, &initRes); err != nil || strings.TrimSpace(initRes.UploadID) == "" {
		return errors.New("初始化分片上传失败：未返回 UploadId")
	}
	uploadID := strings.TrimSpace(initRes.UploadID)

	abort := func() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		q := url.Values{}
		q.Set("uploadId", uploadID)
		resp, abortErr := c.doSigned(abortCtx, http.MethodDelete, objectKey, q, nil, emptyPayloadSHA256, "")
		if abortErr == nil && resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
		}
	}

	partSize := int64(defaultPartSize)
	if size/partSize >= maxPartCount {
		partSize = (size / maxPartCount) + (1024 * 1024)
	}

	buf := make([]byte, partSize)
	var parts []completedPart
	var uploadedBytes int64
	lastReportedPct := -1.0
	lastReportTime := time.Now()
	lastSampleTime := lastReportTime
	var lastSampleBytes int64
	var smoothedBps float64

	partNum := 1
	for offset := int64(0); offset < size; {
		if ctx.Err() != nil {
			abort()
			return ctx.Err()
		}
		toRead := partSize
		if size-offset < toRead {
			toRead = size - offset
		}
		chunk := buf[:toRead]
		n, readErr := io.ReadFull(f, chunk)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			abort()
			return fmt.Errorf("读取分片 %d 失败：%w", partNum, readErr)
		}
		if n == 0 {
			abort()
			return fmt.Errorf("读取分片 %d 失败：本地文件意外截断", partNum)
		}
		chunk = chunk[:n]
		sum := sha256.Sum256(chunk)
		partHash := hex.EncodeToString(sum[:])

		q := url.Values{}
		q.Set("partNumber", strconv.Itoa(partNum))
		q.Set("uploadId", uploadID)

		var etag string
		var partErr error
		for attempt := 0; attempt < 3; attempt++ {
			if ctx.Err() != nil {
				abort()
				return ctx.Err()
			}
			if attempt > 0 {
				select {
				case <-ctx.Done():
					abort()
					return ctx.Err()
				case <-time.After(time.Duration(attempt*2) * time.Second):
				}
			}
			var partReader io.Reader = bytes.NewReader(chunk)
			if progressFn != nil {
				baseBytes := uploadedBytes
				partReader = &progressReader{
					r:          bytes.NewReader(chunk),
					total:      int64(len(chunk)),
					startedAt:  time.Now(),
					lastSample: time.Now(),
					report: func(partProg UploadProgress) {
						overallBytes := baseBytes + partProg.UploadedBytes
						if overallBytes > size {
							overallBytes = size
						}
						overall := float64(overallBytes) / float64(size) * 100.0
						if overall > 99.5 {
							overall = 99.5
						}
						now := time.Now()
						if overall-lastReportedPct >= 0.5 || now.Sub(lastReportTime) >= time.Second {
							dt := now.Sub(lastSampleTime).Seconds()
							if dt >= 0.25 && overallBytes >= lastSampleBytes {
								inst := float64(overallBytes-lastSampleBytes) / dt
								if smoothedBps <= 0 {
									smoothedBps = inst
								} else {
									smoothedBps = 0.45*inst + 0.55*smoothedBps
								}
								lastSampleTime = now
								lastSampleBytes = overallBytes
							}
							lastReportedPct = overall
							lastReportTime = now
							progressFn(UploadProgress{
								UploadedBytes: overallBytes,
								TotalBytes:    size,
								Percent:       overall,
								SpeedBps:      smoothedBps,
							})
						}
					},
				}
			}
			resp, err := c.doSignedWithLength(ctx, http.MethodPut, objectKey, q, partReader, int64(len(chunk)), partHash, "")
			if err != nil {
				partErr = err
				continue
			}
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				etag = strings.TrimSpace(resp.Header.Get("ETag"))
				partErr = nil
				break
			}
			partErr = formatS3Error(fmt.Sprintf("上传分片 %d 失败", partNum), resp.StatusCode, respBody)
			if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				break
			}
		}
		if partErr != nil {
			abort()
			return partErr
		}
		if etag == "" {
			abort()
			return fmt.Errorf("上传分片 %d 失败：响应缺少 ETag", partNum)
		}
		parts = append(parts, completedPart{PartNumber: partNum, ETag: etag})
		uploadedBytes += int64(len(chunk))
		offset += int64(len(chunk))
		partNum++
	}

	// 3. Complete multipart upload
	completePayload, err := xml.Marshal(completeMultipartUpload{Parts: parts})
	if err != nil {
		abort()
		return err
	}
	completeSum := sha256.Sum256(completePayload)
	completeHash := hex.EncodeToString(completeSum[:])
	compQuery := url.Values{}
	compQuery.Set("uploadId", uploadID)

	compResp, err := c.doSignedWithLength(
		ctx,
		http.MethodPost,
		objectKey,
		compQuery,
		bytes.NewReader(completePayload),
		int64(len(completePayload)),
		completeHash,
		"application/xml",
	)
	if err != nil {
		abort()
		return fmt.Errorf("合并分片失败：%w", err)
	}
	compBody, _ := io.ReadAll(io.LimitReader(compResp.Body, 64<<10))
	_ = compResp.Body.Close()
	if compResp.StatusCode < 200 || compResp.StatusCode >= 300 {
		abort()
		return formatS3Error("合并分片失败", compResp.StatusCode, compBody)
	}
	// S3/R2 can return HTTP 200 with an <Error> XML body during CompleteMultipartUpload.
	if bytes.Contains(compBody, []byte("<Error>")) {
		abort()
		return formatS3Error("合并分片失败", http.StatusBadGateway, compBody)
	}
	if progressFn != nil {
		progressFn(UploadProgress{UploadedBytes: size, TotalBytes: size, Percent: 100})
	}
	return nil
}

// PresignGetURL builds a SigV4 presigned GET URL valid for expires (clamped to 1m..7d).
func (c *Client) PresignGetURL(
	objectKey string,
	expires time.Duration,
	responseContentDisposition string,
	responseContentType string,
) string {
	if expires < time.Minute {
		expires = time.Minute
	}
	if expires > 7*24*time.Hour {
		expires = 7 * 24 * time.Hour
	}

	now := c.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, c.region)

	_, hostHeader, canonicalURI := c.targetURL(objectKey, nil)
	q := url.Values{}
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", c.accessKeyID+"/"+scope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.Itoa(int(expires.Seconds())))
	q.Set("X-Amz-SignedHeaders", "host")
	if responseContentDisposition != "" {
		q.Set("response-content-disposition", responseContentDisposition)
	}
	if responseContentType != "" {
		q.Set("response-content-type", responseContentType)
	}

	canonicalQuery := encodeCanonicalQuery(q)
	canonicalHeaders := "host:" + hostHeader + "\n"
	canonicalRequest := strings.Join([]string{
		http.MethodGet,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	crSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(crSum[:]),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA256(c.signingKey(dateStamp), stringToSign))
	return c.endpoint.Scheme + "://" + hostHeader + canonicalURI + "?" + canonicalQuery + "&X-Amz-Signature=" + sig
}

func (c *Client) doSigned(
	ctx context.Context,
	method string,
	objectKey string,
	query url.Values,
	body []byte,
	payloadHash string,
	contentType string,
) (*http.Response, error) {
	var r io.Reader
	var length int64
	if len(body) > 0 {
		r = bytes.NewReader(body)
		length = int64(len(body))
	}
	return c.doSignedWithLength(ctx, method, objectKey, query, r, length, payloadHash, contentType)
}

func (c *Client) doSignedWithLength(
	ctx context.Context,
	method string,
	objectKey string,
	query url.Values,
	body io.Reader,
	contentLength int64,
	payloadHash string,
	contentType string,
) (*http.Response, error) {
	reqURL, hostHeader, canonicalURI := c.targetURL(objectKey, query)
	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return nil, err
	}
	req.Host = hostHeader
	if contentLength > 0 {
		req.ContentLength = contentLength
	}

	now := c.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, c.region)

	headerMap := map[string]string{
		"host":                 hostHeader,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
		headerMap["content-type"] = contentType
	}

	keys := make([]string, 0, len(headerMap))
	for k := range headerMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.TrimSpace(headerMap[k]))
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		encodeCanonicalQuery(query),
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	crSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(c.signingKey(dateStamp), stringToSign))
	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		c.accessKeyID, scope, signedHeaders, sig,
	)
	req.Header.Set("Authorization", authHeader)

	return c.httpClient.Do(req)
}

func (c *Client) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+c.secretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, c.region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

// awsURIEncode encodes s per AWS SigV4 RFC 3986 rules.
func awsURIEncode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func encodePathSegments(p string) string {
	if p == "" || p == "/" {
		return "/"
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = awsURIEncode(part)
	}
	out := strings.Join(parts, "/")
	if !strings.HasPrefix(out, "/") {
		out = "/" + out
	}
	return out
}

func encodeCanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	pairs := make([]kv, 0, len(q))
	for k, vals := range q {
		ek := awsURIEncode(k)
		if len(vals) == 0 {
			pairs = append(pairs, kv{ek, ""})
			continue
		}
		for _, v := range vals {
			pairs = append(pairs, kv{ek, awsURIEncode(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

type s3ErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func formatS3Error(action string, statusCode int, body []byte) error {
	var parsed s3ErrorXML
	if xml.Unmarshal(body, &parsed) == nil && (parsed.Code != "" || parsed.Message != "") {
		detail := strings.TrimSpace(parsed.Code)
		if msg := strings.TrimSpace(parsed.Message); msg != "" {
			if detail != "" {
				detail += ": " + msg
			} else {
				detail = msg
			}
		}
		return fmt.Errorf("%s（HTTP %d，%s）", action, statusCode, detail)
	}
	return fmt.Errorf("%s（HTTP %d）", action, statusCode)
}

type progressReader struct {
	r               io.Reader
	total           int64
	read            int64
	lastPct         float64
	startedAt       time.Time
	lastSample      time.Time
	lastSampleBytes int64
	lastReport      time.Time
	speedBps        float64
	report          func(UploadProgress)
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 && p.total > 0 {
		now := time.Now()
		if p.startedAt.IsZero() {
			p.startedAt = now
			p.lastSample = now
		}
		p.read += int64(n)
		pct := float64(p.read) / float64(p.total) * 100
		if pct > 100 {
			pct = 100
		}
		if pct-p.lastPct >= 1 || now.Sub(p.lastReport) >= time.Second {
			dt := now.Sub(p.lastSample).Seconds()
			if dt >= 0.2 {
				inst := float64(p.read-p.lastSampleBytes) / dt
				if p.speedBps <= 0 {
					p.speedBps = inst
				} else {
					p.speedBps = 0.45*inst + 0.55*p.speedBps
				}
				p.lastSample = now
				p.lastSampleBytes = p.read
			} else if p.speedBps <= 0 {
				elapsed := now.Sub(p.startedAt).Seconds()
				if elapsed > 0.05 {
					p.speedBps = float64(p.read) / elapsed
				}
			}
			p.lastPct = pct
			p.lastReport = now
			p.report(UploadProgress{
				UploadedBytes: p.read,
				TotalBytes:    p.total,
				Percent:       pct,
				SpeedBps:      p.speedBps,
			})
		}
	}
	return n, err
}
