package recorder

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTryAcquireSlotRespectsLimit(t *testing.T) {
	m := &Manager{}
	m.maxConcurrency.Store(2)

	if !m.tryAcquireSlot() {
		t.Fatal("first slot should be acquired")
	}
	if !m.tryAcquireSlot() {
		t.Fatal("second slot should be acquired")
	}
	if m.tryAcquireSlot() {
		t.Fatal("third slot must be refused at limit 2")
	}
	m.releaseSlot()
	if !m.tryAcquireSlot() {
		t.Fatal("slot should be available after release")
	}
	if got := m.activeCount.Load(); got != 2 {
		t.Fatalf("activeCount = %d, want 2", got)
	}
}

func TestTryAcquireSlotUnlimitedWhenZero(t *testing.T) {
	m := &Manager{}
	m.maxConcurrency.Store(0)
	for i := 0; i < 100; i++ {
		if !m.tryAcquireSlot() {
			t.Fatalf("slot %d refused with unlimited (0) limit", i)
		}
	}
}

func TestTryAcquireSlotConcurrentNeverExceedsLimit(t *testing.T) {
	const limit = 3
	const workers = 64
	m := &Manager{}
	m.maxConcurrency.Store(limit)

	var acquired atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if m.tryAcquireSlot() {
				acquired.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := acquired.Load(); got != limit {
		t.Fatalf("acquired = %d, want exactly %d", got, limit)
	}
	if got := m.activeCount.Load(); got != limit {
		t.Fatalf("activeCount = %d, want %d", got, limit)
	}
}

func TestFFmpegReconnectArgsHLSOmitsReconnectStreamed(t *testing.T) {
	// Twitch HLS: -reconnect_streamed makes ffmpeg loop on segment EOF
	// and record 0 bytes; it must not be passed for .m3u8 URLs.
	hls := ffmpegReconnectArgs("https://aps12.playlist.ttvnw.net/v1/playlist/abc.m3u8?token=x")
	hasHTTPPersistentOff := false
	for i, a := range hls {
		if a == "-reconnect_streamed" {
			t.Fatalf("HLS args must not contain -reconnect_streamed: %v", hls)
		}
		if a == "-http_persistent" && i+1 < len(hls) && hls[i+1] == "0" {
			hasHTTPPersistentOff = true
		}
	}
	if len(hls) == 0 {
		t.Fatal("HLS args should still enable -reconnect")
	}
	if !hasHTTPPersistentOff {
		t.Fatalf("HLS args should disable -http_persistent to avoid FFmpeg 9.1 hls.c reload crash: %v", hls)
	}
	// Streamed FLV (Douyin) keeps -reconnect_streamed.
	flv := ffmpegReconnectArgs("http://pull-flv.douyincdn.com/stage/stream.flv?sign=x")
	found := false
	for _, a := range flv {
		if a == "-reconnect_streamed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("FLV args should contain -reconnect_streamed: %v", flv)
	}
	if got := ffmpegReconnectArgs("rtmp://example.com/live"); got != nil {
		t.Fatalf("non-HTTP args = %v, want nil", got)
	}
}

func TestComputeSegmentPlan(t *testing.T) {
	cases := []struct {
		name         string
		seg, split   int
		wantSeg      int
		wantPerSplit int
	}{
		{"split disabled zero", 1800, 0, 1800, 0},
		{"split disabled under 60s", 1800, 30, 1800, 0},
		{"split 120m with 30m seg", 1800, 7200, 1800, 4},
		{"split 60m with 30m seg", 1800, 3600, 1800, 2},
		{"split 50m with 30m seg divides evenly", 1800, 3000, 1500, 2},
		{"split 15m under 30m seg uses single seg", 1800, 900, 900, 1},
		{"split equals seg", 1800, 1800, 1800, 1},
		{"split clamped to 24h", 1800, 200000, 1800, 48},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSeg, gotPer := computeSegmentPlan(tc.seg, tc.split)
			if gotSeg != tc.wantSeg || gotPer != tc.wantPerSplit {
				t.Fatalf("computeSegmentPlan(%d, %d) = (%d, %d), want (%d, %d)",
					tc.seg, tc.split, gotSeg, gotPer, tc.wantSeg, tc.wantPerSplit)
			}
		})
	}
}

func TestShouldFlushRolledChunk(t *testing.T) {
	// 120m split with 30m seg (4 segments per split).
	if shouldFlushRolledChunk(3, 4, 7200, 1800, 90*time.Minute) {
		t.Fatal("should not flush before 4 segments and before 120m")
	}
	// Regression: at 119m45s the 4th 30m segment is still being written by FFmpeg
	// (only 3 segments closed = 90m). Must wait for segment #4 to close at 120m.
	if shouldFlushRolledChunk(3, 4, 7200, 1800, 119*time.Minute+50*time.Second) {
		t.Fatal("must not prematurely flush 3 segments (90m) right before 4th segment closes at 120m")
	}
	if !shouldFlushRolledChunk(4, 4, 7200, 1800, 120*time.Minute) {
		t.Fatal("should flush when 4 segments closed at 120m")
	}
	if !shouldFlushRolledChunk(4, 4, 7200, 1800, 118*time.Minute) {
		t.Fatal("should flush when 4 segments closed slightly early due to keyframe alignment")
	}
	// Long reconnect gap fallback: if wall time exceeds split + seg/2 (135m), flush closed segments.
	if !shouldFlushRolledChunk(3, 4, 7200, 1800, 136*time.Minute) {
		t.Fatal("should flush closed segments after long reconnect gap exceeds wall fallback")
	}
	// Rapid CDN flapping (5 short reconnect segments in 10 minutes) must NOT flush early.
	if shouldFlushRolledChunk(5, 4, 7200, 1800, 10*time.Minute) {
		t.Fatal("should not flush tiny reconnect segments before target duration")
	}
	// Short 2m split (1 segment per split).
	if !shouldFlushRolledChunk(1, 1, 120, 120, 120*time.Second) {
		t.Fatal("should flush 2m single-segment split at 120s")
	}
	// Disabled split.
	if shouldFlushRolledChunk(4, 0, 0, 1800, 120*time.Minute) {
		t.Fatal("should never flush when rolling split is disabled")
	}
}

func TestListClosedSegmentsAndCalcDirSize(t *testing.T) {
	dir := t.TempDir()
	writeFile := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	// Prior completed FFmpeg run (part_000) + active run (part_001).
	writeFile("part_000_0000.ts", "prior-data")
	writeFile("part_001_0000.ts", "closed-0")
	writeFile("part_001_0001.ts", "closed-1")
	writeFile("part_001_0002.ts", "active-writing")
	writeFile("part_001_0003.ts", "") // empty file must be ignored
	// Segment list includes finished segments plus a malicious traversal entry.
	listPath := filepath.Join(dir, "part_001.list")
	writeFile("part_001.list", "part_001_0000.ts\npart_001_0001.ts\n../escape.ts\npart_001_0002.ts\n")
	// Symlink must be ignored.
	_ = os.Symlink(filepath.Join(dir, "part_000_0000.ts"), filepath.Join(dir, "part_000_9999.ts"))

	closed := listClosedSegments(dir, 1, listPath)
	want := []string{
		filepath.Join(dir, "part_000_0000.ts"),
		filepath.Join(dir, "part_001_0000.ts"),
		filepath.Join(dir, "part_001_0001.ts"),
	}
	if len(closed) != len(want) {
		t.Fatalf("listClosedSegments = %v, want %v", closed, want)
	}
	for i := range want {
		if closed[i] != want[i] {
			t.Fatalf("closed[%d] = %q, want %q", i, closed[i], want[i])
		}
	}

	// calcDirSize must ignore .list files so metadata writes never spoof progress.
	onlyListDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(onlyListDir, "part_000.list"), []byte("part_000_0000.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sz := calcDirSize(onlyListDir); sz != 0 {
		t.Fatalf("calcDirSize on dir with only .list = %d, want 0", sz)
	}
}
