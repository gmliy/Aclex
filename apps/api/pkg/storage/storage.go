package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gmliy/aclex/apps/api/pkg/s3client"
	"github.com/gmliy/aclex/apps/api/pkg/security"
)

// Provider abstracts local disk storage and reserved S3/Cloudflare R2 object storage.
type Provider interface {
	BackendName() string
	ResolvePath(relPath string) (string, error)
	PromoteFromTemp(ctx context.Context, tempPath, targetRelPath string) (finalPath string, size int64, sha256Hex string, err error)
	Delete(ctx context.Context, relPath string) error
	DeleteDir(ctx context.Context, pathOrRel string) error
	DiskUsage(ctx context.Context) (totalBytes int64, fileCount int64, err error)
}

type DiskUsage struct {
	TotalBytes int64
	FileCount  int64
}

type LocalStorage struct {
	Root string
}

func NewLocalStorage(root string) (*LocalStorage, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{"tmp", "videos", "images", "audio", "recordings", "covers", "subtitles"} {
		if err := os.MkdirAll(filepath.Join(absRoot, sub), 0o755); err != nil {
			return nil, fmt.Errorf("create storage subdir %s: %w", sub, err)
		}
	}
	if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = realRoot
	}
	return &LocalStorage{Root: absRoot}, nil
}

func (l *LocalStorage) BackendName() string { return "local" }

func (l *LocalStorage) ResolvePath(relPath string) (string, error) {
	if strings.ContainsRune(relPath, 0) {
		return "", security.ErrPathTraversal
	}
	var candidate string
	if filepath.IsAbs(relPath) {
		rel, err := filepath.Rel(l.Root, filepath.Clean(relPath))
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("path escapes storage root")
		}
		candidate = filepath.Join(l.Root, rel)
	} else {
		var err error
		candidate, err = security.SafeJoin(l.Root, relPath)
		if err != nil {
			return "", err
		}
	}
	// Resolve symlinks on existing files or parent directories to block symlink escapes.
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		rel, relErr := filepath.Rel(l.Root, resolved)
		if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("resolved symlink escapes storage root")
		}
		return resolved, nil
	} else if os.IsNotExist(err) {
		resolvedParent, pErr := filepath.EvalSymlinks(filepath.Dir(candidate))
		if pErr == nil {
			rel, relErr := filepath.Rel(l.Root, resolvedParent)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return "", fmt.Errorf("resolved parent symlink escapes storage root")
			}
		} else if !os.IsNotExist(pErr) {
			return "", fmt.Errorf("failed to resolve parent symlink: %w", pErr)
		}
	} else {
		return "", fmt.Errorf("failed to resolve symlink: %w", err)
	}
	return candidate, nil
}

func (l *LocalStorage) PromoteFromTemp(ctx context.Context, tempPath, targetRelPath string) (string, int64, string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", 0, "", ctx.Err()
	}
	if info, lErr := os.Lstat(tempPath); lErr != nil {
		return "", 0, "", lErr
	} else if info.Mode()&os.ModeSymlink != 0 {
		return "", 0, "", security.ErrPathTraversal
	}
	dest, err := l.ResolvePath(targetRelPath)
	if err != nil {
		return "", 0, "", err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", 0, "", err
	}
	if err := os.Rename(tempPath, dest); err != nil {
		in, errOpen := os.Open(tempPath)
		if errOpen != nil {
			return "", 0, "", errOpen
		}
		defer in.Close()
		partPath := dest + ".part"
		out, errCreate := os.Create(partPath)
		if errCreate != nil {
			return "", 0, "", errCreate
		}
		if _, errCopy := io.Copy(out, in); errCopy != nil {
			_ = out.Close()
			_ = os.Remove(partPath)
			return "", 0, "", errCopy
		}
		if errClose := out.Close(); errClose != nil {
			_ = os.Remove(partPath)
			return "", 0, "", errClose
		}
		if errRename := os.Rename(partPath, dest); errRename != nil {
			_ = os.Remove(partPath)
			return "", 0, "", errRename
		}
		_ = os.Remove(tempPath)
	}

	f, err := os.Open(dest)
	if err != nil {
		return "", 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return "", 0, "", err
	}
	return targetRelPath, size, hex.EncodeToString(h.Sum(nil)), nil
}

func (l *LocalStorage) Delete(_ context.Context, relPath string) error {
	if strings.TrimSpace(relPath) == "" {
		return nil
	}
	full, err := l.ResolvePath(relPath)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// DeleteDir safely removes a temporary subdirectory strictly inside <Root>/tmp.
func (l *LocalStorage) DeleteDir(_ context.Context, pathOrRel string) error {
	trimmed := strings.TrimSpace(pathOrRel)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsRune(trimmed, 0) {
		return security.ErrPathTraversal
	}
	tmpRoot := filepath.Join(l.Root, "tmp")
	var target string
	if filepath.IsAbs(trimmed) {
		target = filepath.Clean(trimmed)
	} else {
		var err error
		target, err = security.SafeJoin(l.Root, trimmed)
		if err != nil {
			return err
		}
	}
	rel, err := filepath.Rel(tmpRoot, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("refusing to remove directory outside tmp root")
	}
	// Verify symlinks on parent directory and target before calling os.RemoveAll.
	resolvedParent, pErr := filepath.EvalSymlinks(filepath.Dir(target))
	if pErr == nil {
		pRel, relErr := filepath.Rel(l.Root, resolvedParent)
		if relErr != nil || pRel == ".." || strings.HasPrefix(pRel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("refusing to remove directory under symlinked parent outside storage root")
		}
	} else if !os.IsNotExist(pErr) {
		return fmt.Errorf("failed to verify parent directory symlink: %w", pErr)
	}
	if info, lErr := os.Lstat(target); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to remove symlink target")
		}
		resolved, rErr := filepath.EvalSymlinks(target)
		if rErr != nil {
			return fmt.Errorf("failed to verify target directory symlink: %w", rErr)
		}
		resRel, relErr := filepath.Rel(tmpRoot, resolved)
		if relErr != nil || resRel == "." || resRel == ".." || strings.HasPrefix(resRel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("refusing to remove resolved directory outside tmp root")
		}
		target = resolved
	} else if !os.IsNotExist(lErr) {
		return fmt.Errorf("failed to stat target directory: %w", lErr)
	} else {
		return nil
	}

	if err := os.RemoveAll(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (l *LocalStorage) DiskUsage(ctx context.Context) (int64, int64, error) {
	var totalBytes, fileCount int64
	err := filepath.Walk(l.Root, func(_ string, info os.FileInfo, err error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if info.Mode().IsRegular() && info.Name() != ".gitkeep" {
			totalBytes += info.Size()
			fileCount++
		}
		return nil
	})
	return totalBytes, fileCount, err
}

// S3Storage is the S3 / Cloudflare R2 compatible object storage adapter.
type S3Storage struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
}

func (s *S3Storage) BackendName() string { return "s3" }

func (s *S3Storage) Configured() bool {
	return strings.TrimSpace(s.Endpoint) != "" && strings.TrimSpace(s.Bucket) != ""
}

func (s *S3Storage) UploadWithRetry(ctx context.Context, localPath string, objectKey string, _ int) error {
	if !s.Configured() {
		return errors.New("S3/R2 storage backend is not configured; set S3_ENDPOINT, S3_BUCKET, and credentials")
	}
	client, err := s3client.New(s3client.Config{
		Endpoint:        s.Endpoint,
		Region:          s.Region,
		Bucket:          s.Bucket,
		AccessKeyID:     s.AccessKeyID,
		SecretAccessKey: s.SecretAccessKey,
	})
	if err != nil {
		return err
	}
	return client.UploadFile(ctx, localPath, objectKey, "", nil)
}
