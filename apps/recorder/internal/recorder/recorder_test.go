package recorder

import (
	"sync"
	"sync/atomic"
	"testing"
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
