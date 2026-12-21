//go:build windows

package notify

import "errors"

type DiskStats struct {
	TotalBytes int64
	FreeBytes  int64
	UsedBytes  int64
	UsedPct    float64
}

func CheckDiskSpace(_ string) (DiskStats, error) {
	return DiskStats{}, errors.New("disk space check unsupported on windows")
}
