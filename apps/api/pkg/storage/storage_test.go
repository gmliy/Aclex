package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalStorageDeleteAndDeleteDir(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalStorage(root)
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}

	// 1. Delete recording file by relative path
	recPath := filepath.Join(root, "recordings", "sample.mp4")
	if err := os.WriteFile(recPath, []byte("video-bytes"), 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}
	if err := store.Delete(context.Background(), "recordings/sample.mp4"); err != nil {
		t.Fatalf("Delete relative path: %v", err)
	}
	if _, err := os.Stat(recPath); !os.IsNotExist(err) {
		t.Fatalf("expected sample.mp4 to be deleted, stat err=%v", err)
	}

	// 2. Delete temp recording dir by absolute path
	tmpDir := filepath.Join(root, "tmp", "rec_test_session")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir tmpDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "part_00_0001.ts"), []byte("ts-data"), 0o644); err != nil {
		t.Fatalf("write ts: %v", err)
	}
	if err := store.DeleteDir(context.Background(), tmpDir); err != nil {
		t.Fatalf("DeleteDir: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir to be removed, stat err=%v", err)
	}

	// 3. Reject deleting directories outside tmp/
	if err := store.DeleteDir(context.Background(), filepath.Join(root, "recordings")); err == nil {
		t.Fatalf("expected DeleteDir outside tmp to fail")
	}
	if err := store.DeleteDir(context.Background(), filepath.Join(root, "tmp")); err == nil {
		t.Fatalf("expected DeleteDir on tmp root itself to fail")
	}
}
