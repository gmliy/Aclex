package handler

import (
	"math"
	"net/http"
	"strings"
	"testing"
)

func TestMediaTrimRouteRegistrationNoConflict(t *testing.T) {
	mux := http.NewServeMux()
	noop := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	routes := []string{
		"GET /api/v1/media",
		"GET /api/v1/media/image-groups",
		"POST /api/v1/media/image-groups/delete",
		"GET /api/v1/media/{id}/stream",
		"GET /api/v1/media/{id}/download",
		"GET /api/v1/media/{id}/cover",
		"GET /api/v1/media/{id}/avatar",
		"DELETE /api/v1/media/{id}",
		"POST /api/v1/media/batch-delete",
		"POST /api/v1/media/{id}/re-curate-snapshots",
		"POST /api/v1/media/{id}/trim",
		"GET /api/v1/media/trim-jobs/{job_id}/status",
		"PATCH /api/v1/internal/media/{id}/cover",
		"PATCH /api/v1/internal/trim-jobs/{job_id}",
	}
	for _, pat := range routes {
		mux.Handle(pat, noop)
	}
}

func TestValidateTrimRange(t *testing.T) {
	dur120 := 120.0
	cases := []struct {
		name    string
		start   float64
		end     float64
		dur     *float64
		wantErr bool
	}{
		{"valid normal range", 10, 30, &dur120, false},
		{"valid from zero", 0, 120, &dur120, false},
		{"valid without db duration", 5.5, 15.5, nil, false},
		{"negative start", -1, 10, &dur120, true},
		{"end equals start", 10, 10, &dur120, true},
		{"end less than start", 20, 10, &dur120, true},
		{"too short clip", 10, 10.2, &dur120, true},
		{"end exceeds duration", 10, 120.5, &dur120, true},
		{"nan start", math.NaN(), 20, &dur120, true},
		{"inf end", 0, math.Inf(1), &dur120, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTrimRange(tc.start, tc.end, tc.dur)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestFormatTrimTimestampAndDefaultTitle(t *testing.T) {
	if got := formatTrimTimestamp(0); got != "00:00" {
		t.Fatalf("0s -> %q", got)
	}
	if got := formatTrimTimestamp(75.9); got != "01:15" {
		t.Fatalf("75.9s -> %q", got)
	}
	if got := formatTrimTimestamp(3661); got != "01:01:01" {
		t.Fatalf("3661s -> %q", got)
	}
	title := defaultTrimTitle("测试主播", 10, 30)
	if !strings.Contains(title, "测试主播") || !strings.Contains(title, "00:10-00:30") {
		t.Fatalf("unexpected default trim title: %q", title)
	}
	long := defaultTrimTitle(strings.Repeat("播", 250), 0, 10)
	if len([]rune(long)) > 200 {
		t.Fatalf("default trim title exceeded 200 runes: %d", len([]rune(long)))
	}
}
