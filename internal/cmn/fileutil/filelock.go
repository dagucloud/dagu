// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

// ErrLocked is the error of TryLockFile on a file that another holder has
// locked.
var ErrLocked = errors.New("the file is locked by another process")

const (
	// holderOffset is where a lock file records the process ID of its
	// holder: past the first byte, which the lock covers and which Windows
	// keeps every other handle from reading.
	holderOffset = 1
	// holderWidth is the width of the recorded process ID, so a record
	// overwrites any earlier one.
	holderWidth = 20
)

// FileLock is an exclusive lock on a file. The operating system keeps it
// while the process lives, also while the process is paused, and releases it
// when the process exits.
type FileLock struct {
	file *os.File
}

// TryLockFile creates path with perm when it is missing and locks it without
// waiting for another holder. It returns ErrLocked while another holder, in
// this process or another, has the lock. On Windows it retries an open that
// another process briefly refuses, until ctx ends.
func TryLockFile(ctx context.Context, path string, perm os.FileMode) (*FileLock, error) {
	var file *os.File
	err := retryWindowsFileOpContext(ctx, func() error {
		// #nosec G304 -- path is chosen by the caller.
		opened, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, perm)
		file = opened
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &FileLock{file: file}, nil
}

// Unlock releases the lock.
func (l *FileLock) Unlock() error {
	return errors.Join(unlockFile(l.file), l.file.Close())
}

// Contents returns the content of the locked file. On Windows, only the
// holder of the lock reads the first byte.
func (l *FileLock) Contents() ([]byte, error) {
	return io.ReadAll(io.NewSectionReader(l.file, 0, math.MaxInt64))
}

// Append writes data at the end of the locked file.
func (l *FileLock) Append(data []byte) error {
	if _, err := l.file.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	_, err := l.file.Write(data)
	return err
}

// Sync commits the content of the locked file to stable storage.
func (l *FileLock) Sync() error {
	return Sync(l.file)
}

// RecordHolder records the process ID of this process in the locked file,
// where LockHolder reads it.
func (l *FileLock) RecordHolder() error {
	_, err := fmt.Fprintf(io.NewOffsetWriter(l.file, 0), "\n%-*d\n", holderWidth, os.Getpid())
	return err
}

// LockHolder returns the process ID that the holder of the lock file at path
// recorded with RecordHolder.
func LockHolder(path string) (int, error) {
	file, err := Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.NewSectionReader(file, holderOffset, holderWidth))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}
