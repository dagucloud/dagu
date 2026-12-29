// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	err := retryWindowsFileOp(func() error {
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
	err := retryWindowsFileOp(func() error {
		opened, err := os.Open(path) //nolint:gosec // caller controls internal path
		file = opened
		return err
	})
	return file, err
}

// OpenInRoot opens a confined file for reading, retrying transient Windows
// sharing violations without giving up the root's path confinement.
func OpenInRoot(root *os.Root, name string) (*os.File, error) {
	var file *os.File
	err := retryWindowsFileOp(func() error {
		opened, err := root.Open(name)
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
	return retryWindowsFileOp(func() error {
		return os.MkdirAll(path, perm)
	})
}

// ReadDir reads a directory, retrying transient Windows sharing violations.
func ReadDir(path string) ([]os.DirEntry, error) {
	var entries []os.DirEntry
	err := retryWindowsFileOp(func() error {
		readEntries, err := os.ReadDir(path)
		entries = readEntries
		return err
	})
	return entries, err
}

// Stat returns file information, retrying transient Windows sharing violations.
func Stat(path string) (os.FileInfo, error) {
	var info os.FileInfo
	err := retryWindowsFileOp(func() error {
		fileInfo, err := os.Stat(path)
		info = fileInfo
		return err
	})
	return info, err
}

// RemoveInRoot removes name inside root. It refuses a name that leaves
// root, also through a symbolic link, and retries transient Windows sharing
// violations.
func RemoveInRoot(root *os.Root, name string) error {
	return retryWindowsFileOp(func() error { return root.Remove(name) })
}

// RemoveAllInRoot removes name and everything below it inside root. It
// refuses a name that leaves root, also through a symbolic link, and
// retries transient Windows sharing violations.
func RemoveAllInRoot(root *os.Root, name string) error {
	return retryWindowsFileOp(func() error { return root.RemoveAll(name) })
}

// RenameInRoot renames oldname to newname inside root, replacing a file at
// newname. It refuses a name that leaves root, also through a symbolic
// link, and retries transient Windows sharing violations.
func RenameInRoot(root *os.Root, oldname, newname string) error {
	return retryWindowsFileOp(func() error { return root.Rename(oldname, newname) })
}

// Remove retries transient Windows sharing violations while deleting a file.
func Remove(path string) error {
	return retryWindowsFileOp(func() error {
		err := os.Remove(path)
		if err != nil && clearReadOnlyDir(path) {
			return os.Remove(path)
		}
		return err
	})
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
	return retryWindowsFileOp(func() error {
		return os.Rename(oldPath, newPath)
	})
}

// RenameDirNoReplace atomically moves a completed directory without replacing
// an existing destination. Unsupported filesystems fail closed.
func RenameDirNoReplace(ctx context.Context, source, target string) error {
	return retryWindowsFileOpContext(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return renameNoReplace(source, target)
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
	return retryWindowsFileOp(func() error {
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
	return retryWindowsFileOpContext(context.Background(), op)
}

// retryWindowsFileOpContext is retryWindowsFileOp that stops retrying when
// ctx ends, and then returns the last error of op.
func retryWindowsFileOpContext(ctx context.Context, op func() error) error {
	err := op()
	if err == nil || !IsTransientFileError(err) {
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
		if err == nil || !IsTransientFileError(err) {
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

	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "used by another process") ||
		strings.Contains(msg, "cannot access the file") ||
		strings.Contains(msg, "access is denied") ||
		strings.Contains(msg, "sharing violation")
}
