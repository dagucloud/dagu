// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	windowsFileRetryAttempts    = 40
	windowsFileRetryInitialWait = 5 * time.Millisecond
	windowsFileRetryMaxWait     = 100 * time.Millisecond
)

// ReadFile retries transient Windows sharing violations while reading
// files that may be momentarily held by another process.
func ReadFile(path string) ([]byte, error) {
	var data []byte
	err := retryWindowsConcurrentOp(func() error {
		readData, err := os.ReadFile(path) //nolint:gosec // caller controls internal path
		if err != nil {
			return err
		}
		data = readData
		return nil
	})
	return data, err
}

// Open opens a file for reading, retrying transient Windows sharing
// violations while another process releases it.
func Open(path string) (*os.File, error) {
	var file *os.File
	err := retryWindowsConcurrentOp(func() error {
		opened, err := os.Open(path) //nolint:gosec // caller controls internal path
		file = opened
		return err
	})
	return file, err
}

// ReadFileWithRetry retries transient Windows sharing violations while reading
// files that may be momentarily held by another process.
//
// Deprecated: use ReadFile.
func ReadFileWithRetry(path string) ([]byte, error) {
	return ReadFile(path)
}

// MkdirAll creates a directory tree, retrying transient Windows sharing
// violations while another process releases a path.
func MkdirAll(path string, perm os.FileMode) error {
	return retryWindowsConcurrentOp(func() error {
		return os.MkdirAll(path, perm)
	})
}

// ReadDir reads a directory, retrying transient Windows sharing violations.
func ReadDir(path string) ([]os.DirEntry, error) {
	var entries []os.DirEntry
	err := retryWindowsConcurrentOp(func() error {
		readEntries, err := os.ReadDir(path)
		entries = readEntries
		return err
	})
	return entries, err
}

// Stat returns file information, retrying transient Windows sharing violations.
func Stat(path string) (os.FileInfo, error) {
	var info os.FileInfo
	err := retryWindowsConcurrentOp(func() error {
		fileInfo, err := os.Stat(path)
		info = fileInfo
		return err
	})
	return info, err
}

// Remove retries transient Windows sharing violations while deleting a file.
// On Windows, if removal fails with access denied because the entry is marked
// read-only, it clears the read-only attribute and retries once.
func Remove(path string) error {
	err := retryWindowsFileOp(func() error {
		return os.Remove(path)
	})
	if err != nil && isWindowsAccessDeniedError(err) && clearReadOnlyAttribute(path) {
		return retryWindowsFileOp(func() error {
			return os.Remove(path)
		})
	}
	return err
}

// RemoveWithRetry retries transient Windows sharing violations while deleting a file.
//
// Deprecated: use Remove.
func RemoveWithRetry(path string) error {
	return Remove(path)
}

// RemoveAll removes a tree without using os.RemoveAll's recursive
// open-at path, which fails on older Windows versions with openfdat errors.
func RemoveAll(path string) error {
	if path == "" {
		return nil
	}

	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return removeAllWithRetry(path, info)
}

// RemoveAllWithRetry removes a tree without using os.RemoveAll's recursive
// open-at path, which fails on older Windows versions with openfdat errors.
//
// Deprecated: use RemoveAll.
func RemoveAllWithRetry(path string) error {
	return RemoveAll(path)
}

// removeAllWithRetry recursively removes path's children before removing path.
func removeAllWithRetry(path string, info os.FileInfo) error {
	if !info.IsDir() {
		if err := Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	var firstErr error
	entries, err := os.ReadDir(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		firstErr = err
	}

	for _, entry := range entries {
		childPath := filepath.Join(path, entry.Name())
		childInfo, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := removeAllWithRetry(childPath, childInfo); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if err := Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Rename retries transient Windows sharing violations while renaming a file.
func Rename(oldPath, newPath string) error {
	return retryWindowsConcurrentOp(func() error {
		return os.Rename(oldPath, newPath)
	})
}

// RenameWithRetry retries transient Windows sharing violations while renaming a file.
//
// Deprecated: use Rename.
func RenameWithRetry(oldPath, newPath string) error {
	return Rename(oldPath, newPath)
}

// ReplaceFile replaces target with source, retrying transient Windows
// sharing violations that can happen while another process is still releasing
// the target file handle.
func ReplaceFile(source, target string) error {
	return retryWindowsConcurrentOp(func() error {
		return replaceFile(source, target)
	})
}

// ReplaceFileWithRetry replaces target with source, retrying transient Windows
// sharing violations that can happen while another process is still releasing
// the target file handle.
//
// Deprecated: use ReplaceFile.
func ReplaceFileWithRetry(source, target string) error {
	return ReplaceFile(source, target)
}

// retryWindowsFileOp retries transient Windows file operation failures.
func retryWindowsFileOp(op func() error) error {
	return retryWindowsFileOpWithFilter(context.Background(), op, false)
}

// retryWindowsConcurrentOp retries Windows sharing violations and concurrent
// access-denied errors (for example during concurrent delete-pending reads or
// atomic file replacements).
func retryWindowsConcurrentOp(op func() error) error {
	return retryWindowsFileOpWithFilter(context.Background(), op, true)
}

// retryWindowsFileOpContext is retryWindowsFileOp that stops retrying when
// ctx ends, and then returns the last error of op.
func retryWindowsFileOpContext(ctx context.Context, op func() error) error {
	return retryWindowsFileOpWithFilter(ctx, op, false)
}

func shouldRetryWindowsOp(err error, allowAccessDenied bool) bool {
	if IsTransientFileError(err) {
		return true
	}
	return allowAccessDenied &&
		runtime.GOOS == "windows" &&
		!errors.Is(err, os.ErrNotExist) &&
		isWindowsAccessDeniedError(err)
}

func retryWindowsFileOpWithFilter(ctx context.Context, op func() error, allowAccessDenied bool) error {
	err := op()
	if err == nil || !shouldRetryWindowsOp(err, allowAccessDenied) {
		return err
	}

	wait := windowsFileRetryInitialWait
	for range windowsFileRetryAttempts {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		err = op()
		if err == nil || !shouldRetryWindowsOp(err, allowAccessDenied) {
			return err
		}
		wait *= 2
		if wait > windowsFileRetryMaxWait {
			wait = windowsFileRetryMaxWait
		}
	}

	return err
}

// IsTransientFileError reports whether err is a retryable transient file error
// for the current platform.
func IsTransientFileError(err error) bool {
	if runtime.GOOS != "windows" || err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}

	return isWindowsTransientError(err)
}
