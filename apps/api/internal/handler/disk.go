package handler

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

const bytesPerGB = 1024 * 1024 * 1024

// diskWatermarkError is the pure watermark decision: it returns a
// user-facing Chinese error when free space is below minFreeGB or usage
// is above maxUsedPercent. A threshold of 0 (or less) disables that
// check, and a total of 0 skips the percentage check. Sitting exactly on
// a threshold is still allowed.
func diskWatermarkError(totalBytes, freeBytes uint64, minFreeGB, maxUsedPercent float64) error {
	freeGB := float64(freeBytes) / bytesPerGB
	belowFree := minFreeGB > 0 && freeGB < minFreeGB
	aboveUsed := false
	if maxUsedPercent > 0 && totalBytes > 0 && freeBytes < totalBytes {
		usedPercent := float64(totalBytes-freeBytes) / float64(totalBytes) * 100
		aboveUsed = usedPercent > maxUsedPercent
	}
	if !belowFree && !aboveUsed {
		return nil
	}
	return fmt.Errorf("磁盘空间不足：剩余 %.1f GB，请清理录制文件或扩容后再试", freeGB)
}

// checkDiskWatermark refuses new download/recording work when the disk
// holding StorageRoot is nearly full, so a runaway recording cannot fill
// the disk and take the whole instance (database included) down with it.
// It never deletes files. If the filesystem cannot be stat'ed the check
// is skipped (logged) rather than blocking all new tasks.
func (s *Server) checkDiskWatermark() error {
	if s.Cfg == nil {
		return nil
	}
	minFreeGB := s.Cfg.DiskMinFreeGB
	maxUsedPercent := s.Cfg.DiskMaxUsedPercent
	if minFreeGB <= 0 && maxUsedPercent <= 0 {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.Cfg.StorageRoot, &st); err != nil {
		if s.Logger != nil {
			s.Logger.Warn("disk watermark check skipped: statfs failed",
				"storage_root", s.Cfg.StorageRoot, "error", err)
		}
		return nil
	}
	bsize := uint64(st.Bsize)
	if err := diskWatermarkError(st.Blocks*bsize, st.Bavail*bsize, minFreeGB, maxUsedPercent); err != nil {
		return err
	}
	// Recordings may live on a separate disk (bind mount); its space
	// matters just as much. Skip when it is the same filesystem.
	var rst syscall.Statfs_t
	if err := syscall.Statfs(filepath.Join(s.Cfg.StorageRoot, "recordings"), &rst); err == nil && sameDevice(s.Cfg.StorageRoot, filepath.Join(s.Cfg.StorageRoot, "recordings")) == false {
		rbsize := uint64(rst.Bsize)
		return diskWatermarkError(rst.Blocks*rbsize, rst.Bavail*rbsize, minFreeGB, maxUsedPercent)
	}
	return nil
}

// sameDevice reports whether two paths live on the same filesystem.
func sameDevice(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return true
	}
	bi, err := os.Stat(b)
	if err != nil {
		return true
	}
	as, aok := ai.Sys().(*syscall.Stat_t)
	bs, bok := bi.Sys().(*syscall.Stat_t)
	if !aok || !bok {
		return true
	}
	return as.Dev == bs.Dev
}
