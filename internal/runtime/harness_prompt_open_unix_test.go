// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestHarnessPromptFileRejectsFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "fifo.md")
	require.NoError(t, unix.Mkfifo(path, 0o600))
	done := make(chan error, 1)
	go func() {
		_, err := readHarnessPromptFile(dir, path, maxHarnessPromptBytes)
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "not a regular file")
	case <-time.After(3 * time.Second):
		t.Fatal("opening prompt FIFO blocked")
	}
}

func TestHarnessPromptFileRejectsEscapingSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	require.NoError(t, os.WriteFile(outside, []byte("outside content"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link.md")))
	_, err := readHarnessPromptFile(dir, filepath.Join(dir, "link.md"), maxHarnessPromptBytes)
	require.Error(t, err)
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(dir, "linked-dir")))
	_, err = readHarnessPromptFile(dir, filepath.Join(dir, "linked-dir", "outside.md"), maxHarnessPromptBytes)
	require.Error(t, err)
}
