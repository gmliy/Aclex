//go:build !windows

package notify

import (
	"syscall"
)

type DiskStats struct {
	TotalBytes int64
	FreeBytes  int64
	UsedBytes  int64
	UsedPct    float64
}

// CheckDiskSpace returns filesystem capacity and free space for path.
func CheckDiskSpace(path string) (DiskStats, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskStats{}, err
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bavail * bsize
	if free > total {
		free = total
	}
	used := total - free
	var pct float64
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return DiskStats{
		TotalBytes: int64(total),
		FreeBytes:  int64(free),
		UsedBytes:  int64(used),
		UsedPct:    pct,
	}, nil
}
