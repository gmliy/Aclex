package queue

import "testing"

func TestPayloadTaskID(t *testing.T) {
	if got := payloadTaskID(map[string]any{"task_id": "abc"}); got != "abc" {
		t.Fatalf("task_id: %q", got)
	}
	if got := payloadTaskID(map[string]any{"session_id": "s1"}); got != "s1" {
		t.Fatalf("session_id: %q", got)
	}
	if got := payloadTaskID(map[string]any{"live_room_id": "r1"}); got != "r1" {
		t.Fatalf("live_room_id: %q", got)
	}
	if got := payloadTaskID(map[string]any{"url": "https://example.com"}); got != "" {
		t.Fatalf("no id should be empty, got %q", got)
	}
	if got := payloadTaskID("not-a-map"); got != "" {
		t.Fatalf("non-map should be empty, got %q", got)
	}
}
