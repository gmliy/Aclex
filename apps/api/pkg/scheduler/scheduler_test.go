package scheduler

import (
	"testing"
	"time"
)

func TestMergeGraceMinutesDefault(t *testing.T) {
	t.Setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "")
	// Default merge timeout 7200s = 120m, plus 30m buffer.
	if got := mergeGraceMinutes(30); got != 150 {
		t.Fatalf("mergeGraceMinutes(30) = %d, want 150", got)
	}
}

func TestMergeGraceMinutesFromEnv(t *testing.T) {
	t.Setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "3600")
	if got := mergeGraceMinutes(30); got != 90 {
		t.Fatalf("mergeGraceMinutes(30) with 3600s merge = %d, want 90", got)
	}
}

func TestMergeGraceMinutesNeverBelowStuckTimeout(t *testing.T) {
	t.Setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "60")
	// 60s merge = 1m + 30m buffer = 31, still above the 30m stuck timeout.
	if got := mergeGraceMinutes(30); got != 31 {
		t.Fatalf("mergeGraceMinutes(30) with tiny merge timeout = %d, want 31", got)
	}
	if got := mergeGraceMinutes(300); got != 300 {
		t.Fatalf("mergeGraceMinutes(300) = %d, want 300", got)
	}
}

func TestMergeGraceMinutesInvalidEnvFallsBack(t *testing.T) {
	t.Setenv("FFMPEG_MERGE_TIMEOUT_SECONDS", "not-a-number")
	if got := mergeGraceMinutes(30); got != 150 {
		t.Fatalf("mergeGraceMinutes(30) with invalid env = %d, want 150", got)
	}
}

func TestDecideQueuedAction(t *testing.T) {
	cases := []struct {
		name    string
		inQueue bool
		age     time.Duration
		want    queuedAction
	}{
		{"waiting in queue gets grace", true, 40 * time.Minute, queuedGrace},
		{"missing from queue is re-enqueued", false, 40 * time.Minute, queuedRequeue},
		{"in queue past max age fails", true, 25 * time.Hour, queuedFail},
		{"missing past max age fails", false, 25 * time.Hour, queuedFail},
		{"exactly max age fails", true, queuedMaxAge, queuedFail},
		{"just under max age in queue graces", true, queuedMaxAge - time.Minute, queuedGrace},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideQueuedAction(tc.inQueue, tc.age, queuedMaxAge); got != tc.want {
				t.Fatalf("decideQueuedAction(%v, %v) = %v, want %v", tc.inQueue, tc.age, got, tc.want)
			}
		})
	}
}

func TestRoomWithinScheduleWindow(t *testing.T) {
	// No schedule configured -> always allowed.
	if !roomWithinScheduleWindow(nil, "UTC", time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)) {
		t.Fatal("nil rules should always allow")
	}
	// Overnight 20:00 -> 02:00
	overnight := []byte(`{"schedule_start":"20:00","schedule_end":"02:00"}`)
	if !roomWithinScheduleWindow(overnight, "UTC", time.Date(2026, 12, 27, 22, 30, 0, 0, time.UTC)) {
		t.Fatal("22:30 should be inside 20:00-02:00")
	}
	if !roomWithinScheduleWindow(overnight, "UTC", time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)) {
		t.Fatal("01:00 should be inside 20:00-02:00")
	}
	if roomWithinScheduleWindow(overnight, "UTC", time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("12:00 should be outside 20:00-02:00")
	}
}
