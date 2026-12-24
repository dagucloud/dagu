// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// TestPin checks that the programs that Pin checked stay at their paths for
// this process, while an upgrade replaces each file of the folder outside
// it.
func TestPin(t *testing.T) {
	programs := map[string]string{
		runscFile:                            "runsc",
		"gvisor-bin/gvisor_sentry":           "sentry",
		"gvisor-bin/gvisor-sentry-prewarmer": "prewarmer",
		initFile:                             "init",
	}
	dir := t.TempDir()
	pinPrograms(t, dir, programs)
	// The test thread gets a mount namespace of its own, as an owner has,
	// which ends with the thread at the end of the test.
	runtime.LockOSThread()
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		t.Skipf("the test mounts folders, which this process may not: %v", err)
	}
	require.NoError(t, unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""))
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })

	require.NoError(t, Programs{Dir: dir}.Pin())

	// A goroutine runs on another thread than the locked one, in the mount
	// namespace of the process, as an upgrade does.
	upgraded := make(chan error)
	go func() {
		for path := range programs {
			next := filepath.Join(dir, "next")
			if err := os.WriteFile(next, []byte("upgraded"), 0o700); err != nil { //nolint:gosec // a test program
				upgraded <- err
				return
			}
			if err := os.Rename(next, filepath.Join(dir, filepath.FromSlash(path))); err != nil {
				upgraded <- err
				return
			}
		}
		upgraded <- nil
	}()
	require.NoError(t, <-upgraded)

	for path, content := range programs {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
		require.NoError(t, err)
		assert.Equal(t, content, string(got), path)
	}
}
