package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestUploadLiveMetricsLifecycle(t *testing.T) {
	srv := &Server{}
	const id = "media-1"

	if _, ok := srv.getUploadMetric(id); ok {
		t.Fatal("expected no metric initially")
	}

	srv.setUploadMetric(id, uploadLiveMetric{
		UploadedBytes: 1024 * 1024,
		TotalBytes:    4 * 1024 * 1024,
		SpeedBps:      512 * 1024,
		Progress:      25,
		Provider:      "openlist",
		UpdatedAt:     time.Now(),
	})

	m, ok := srv.getUploadMetric(id)
	if !ok {
		t.Fatal("expected metric to exist")
	}
	if m.SpeedBps != 512*1024 || m.Progress != 25 || m.Provider != "openlist" {
		t.Fatalf("unexpected metric: %+v", m)
	}

	// Stale metrics should decay speed to 0 (beyond 45s decay window)
	srv.setUploadMetric(id, uploadLiveMetric{
		UploadedBytes: 1024 * 1024,
		TotalBytes:    4 * 1024 * 1024,
		SpeedBps:      512 * 1024,
		Progress:      25,
		UpdatedAt:     time.Now().Add(-60 * time.Second),
	})
	stale, ok := srv.getUploadMetric(id)
	if !ok {
		t.Fatal("expected stale metric to remain present")
	}
	if stale.SpeedBps != 0 {
		t.Fatalf("expected stale metric speed to decay to 0, got %v", stale.SpeedBps)
	}

	srv.clearUploadMetric(id)
	if _, ok := srv.getUploadMetric(id); ok {
		t.Fatal("expected metric to be cleared")
	}
}

func TestUploadProgressReaderReportsSpeed(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 256*1024)
	var reported int
	var lastPct float64
	var lastSpeed float64
	var lastUploaded int64

	r := &uploadProgressReader{
		r:          bytes.NewReader(data),
		total:      int64(len(data)),
		startedAt:  time.Now().Add(-1 * time.Second),
		lastSample: time.Now().Add(-1 * time.Second),
		reportStats: func(uploaded, total int64, pct, speedBps float64) {
			reported++
			lastUploaded = uploaded
			lastPct = pct
			lastSpeed = speedBps
		},
	}

	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatalf("io.Copy failed: %v", err)
	}
	if reported == 0 {
		t.Fatal("expected at least one stats report")
	}
	if lastUploaded != int64(len(data)) || lastPct < 99.9 {
		t.Fatalf("expected full upload reported, got uploaded=%d pct=%v", lastUploaded, lastPct)
	}
	if lastSpeed <= 0 {
		t.Fatalf("expected positive upload speed, got %v", lastSpeed)
	}
}

func TestAcquireUploadSlotSerializesOpenListAndHonorsCancel(t *testing.T) {
	srv := &Server{}
	release1, err := srv.acquireUploadSlot(context.Background(), "openlist", func() {
		t.Error("first openlist upload should not be queued")
	})
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}

	// Second upload must queue until first releases.
	var queued atomic.Bool
	acquired2 := make(chan func(), 1)
	go func() {
		rel, err := srv.acquireUploadSlot(context.Background(), "openlist", func() {
			queued.Store(true)
		})
		if err != nil {
			t.Errorf("acquire 2: %v", err)
			return
		}
		acquired2 <- rel
	}()

	deadline := time.After(time.Second)
	for !queued.Load() {
		select {
		case <-deadline:
			t.Fatal("second openlist upload did not enter queued state")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	// A third upload that gets canceled while queued must exit immediately.
	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if _, err := srv.acquireUploadSlot(cCtx, "openlist", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled queued acquire err = %v, want context.Canceled", err)
	}

	release1()
	select {
	case release2 := <-acquired2:
		release2()
	case <-time.After(time.Second):
		t.Fatal("second openlist upload was not unblocked after first released")
	}

	// R2 allows 2 concurrent uploads.
	r1, err := srv.acquireUploadSlot(context.Background(), "r2", func() { t.Error("r2 #1 queued") })
	if err != nil {
		t.Fatalf("r2 #1: %v", err)
	}
	r2, err := srv.acquireUploadSlot(context.Background(), "r2", func() { t.Error("r2 #2 queued") })
	if err != nil {
		t.Fatalf("r2 #2: %v", err)
	}
	r1()
	r2()
}
