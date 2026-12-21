package handler

import (
	"context"
	"strings"
	"sync"
	"time"
)

type uploadLiveMetric struct {
	UploadedBytes int64
	TotalBytes    int64
	SpeedBps      float64
	Progress      float64
	Provider      string
	Stage         string
	UpdatedAt     time.Time
}

func (s *Server) setUploadMetric(mediaID string, m uploadLiveMetric) {
	if s == nil || mediaID == "" {
		return
	}
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = time.Now()
	}
	s.uploadMetricsMu.Lock()
	if s.uploadMetrics == nil {
		s.uploadMetrics = make(map[string]uploadLiveMetric)
	}
	s.uploadMetrics[mediaID] = m
	s.uploadMetricsMu.Unlock()
}

func (s *Server) getUploadMetric(mediaID string) (uploadLiveMetric, bool) {
	if s == nil || mediaID == "" {
		return uploadLiveMetric{}, false
	}
	s.uploadMetricsMu.RLock()
	m, ok := s.uploadMetrics[mediaID]
	s.uploadMetricsMu.RUnlock()
	if !ok {
		return uploadLiveMetric{}, false
	}
	// If no bytes have been reported for a long time, decay speed to 0 so
	// stalled uploads don't display a stale high rate indefinitely.
	// Use 45s so chunked cloud-drive uploads (e.g. 115 Open 10 MB parts)
	// don't flicker speed to 0 between normal chunks.
	if time.Since(m.UpdatedAt) > 45*time.Second {
		m.SpeedBps = 0
	}
	return m, true
}

func (s *Server) clearUploadMetric(mediaID string) {
	if s == nil || mediaID == "" {
		return
	}
	s.uploadMetricsMu.Lock()
	delete(s.uploadMetrics, mediaID)
	s.uploadMetricsMu.Unlock()
}

func (s *Server) registerUploadCancel(mediaID string, cancel context.CancelFunc) {
	if s == nil || mediaID == "" || cancel == nil {
		return
	}
	s.uploadMetricsMu.Lock()
	if s.uploadCancels == nil {
		s.uploadCancels = make(map[string]context.CancelFunc)
	}
	s.uploadCancels[mediaID] = cancel
	s.uploadMetricsMu.Unlock()
}

func (s *Server) cancelActiveUpload(mediaID string) bool {
	if s == nil || mediaID == "" {
		return false
	}
	s.uploadMetricsMu.Lock()
	cancel, ok := s.uploadCancels[mediaID]
	if ok {
		delete(s.uploadCancels, mediaID)
	}
	s.uploadMetricsMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

func (s *Server) clearUploadCancel(mediaID string) {
	if s == nil || mediaID == "" {
		return
	}
	s.uploadMetricsMu.Lock()
	delete(s.uploadCancels, mediaID)
	s.uploadMetricsMu.Unlock()
}

// maxConcurrentUploadsForProvider caps simultaneous uploads per remote storage
// provider. OpenList forwards files to cloud drives (115, Quark, Aliyun, etc.)
// that aggressively throttle or stall concurrent large uploads from one account,
// and buffers full files in its temp directory; serializing OpenList uploads
// prevents rate-limit stalls and temp disk exhaustion.
func maxConcurrentUploadsForProvider(provider string) int {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "r2", "s3":
		return 2
	default:
		return 1
	}
}

func (s *Server) uploadSemaphore(provider string) chan struct{} {
	key := strings.ToLower(strings.TrimSpace(provider))
	if key == "" {
		key = "openlist"
	}
	s.uploadSemMu.Lock()
	defer s.uploadSemMu.Unlock()
	if s.uploadSems == nil {
		s.uploadSems = make(map[string]chan struct{})
	}
	sem, ok := s.uploadSems[key]
	if !ok {
		sem = make(chan struct{}, maxConcurrentUploadsForProvider(key))
		s.uploadSems[key] = sem
	}
	return sem
}

// acquireUploadSlot obtains a concurrency slot for provider, invoking onQueued
// if the upload has to wait for an earlier upload to finish. Respects ctx
// cancellation while queued and returns an idempotent release function.
func (s *Server) acquireUploadSlot(ctx context.Context, provider string, onQueued func()) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	sem := s.uploadSemaphore(provider)
	select {
	case sem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-sem }) }, nil
	default:
	}
	if onQueued != nil {
		onQueued()
	}
	select {
	case sem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-sem }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
