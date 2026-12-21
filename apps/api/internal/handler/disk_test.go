package handler

import (
	"strings"
	"testing"

	"github.com/gmliy/aclex/apps/api/pkg/config"
)

func gb(n float64) uint64 { return uint64(n * bytesPerGB) }

func TestDiskWatermarkError(t *testing.T) {
	cases := []struct {
		name           string
		total, free    uint64
		minFreeGB      float64
		maxUsedPercent float64
		wantErr        bool
	}{
		{"plenty free", gb(100), gb(50), 5, 90, false},
		{"free below threshold", gb(100), gb(4.9), 5, 90, true},
		{"free exactly at threshold", gb(100), gb(5), 5, 0, false},
		{"used above percent but free ok", gb(1000), gb(50), 5, 90, true}, // 95% used
		{"used exactly at percent", gb(100), gb(10), 5, 90, false},
		{"both disabled", gb(100), gb(0.1), 0, 0, false},
		{"free check disabled, percent ok", gb(100), gb(20), 0, 90, false},
		{"percent check disabled, free ok", gb(1000), gb(50), 5, 0, false},
		{"negative thresholds disabled", gb(100), gb(0.1), -1, -1, false},
		{"zero total skips percent", 0, gb(50), 5, 90, false},
		{"zero total still checks free", 0, gb(1), 5, 90, true},
		{"completely full", gb(100), 0, 5, 90, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := diskWatermarkError(tc.total, tc.free, tc.minFreeGB, tc.maxUsedPercent)
			if tc.wantErr && err == nil {
				t.Fatalf("diskWatermarkError(%d, %d, %v, %v) = nil, want error",
					tc.total, tc.free, tc.minFreeGB, tc.maxUsedPercent)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("diskWatermarkError(%d, %d, %v, %v) = %v, want nil",
					tc.total, tc.free, tc.minFreeGB, tc.maxUsedPercent, err)
			}
		})
	}
}

func TestDiskWatermarkErrorMessage(t *testing.T) {
	err := diskWatermarkError(gb(100), gb(3.25), 5, 90)
	if err == nil {
		t.Fatal("expected watermark error")
	}
	for _, want := range []string{"磁盘空间不足", "剩余 3.2 GB", "清理录制文件"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q missing %q", err.Error(), want)
		}
	}
}

func TestCheckDiskWatermarkStatfsFailureDoesNotBlock(t *testing.T) {
	s := &Server{Cfg: &config.Config{
		StorageRoot:        "/nonexistent-aclex-storage-root",
		DiskMinFreeGB:      5,
		DiskMaxUsedPercent: 90,
	}}
	if err := s.checkDiskWatermark(); err != nil {
		t.Fatalf("statfs failure blocked new tasks: %v", err)
	}
}

func TestCheckDiskWatermarkDisabled(t *testing.T) {
	s := &Server{Cfg: &config.Config{
		StorageRoot:        "/nonexistent-aclex-storage-root",
		DiskMinFreeGB:      0,
		DiskMaxUsedPercent: 0,
	}}
	if err := s.checkDiskWatermark(); err != nil {
		t.Fatalf("disabled watermark returned error: %v", err)
	}
	if err := (&Server{}).checkDiskWatermark(); err != nil {
		t.Fatalf("nil config returned error: %v", err)
	}
}
