// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testLimits are the limits of a host that bound nothing that a test does.
var testLimits = Limits{MaxRunning: 1, MaxMemory: 1 << 30, MaxDisk: 1 << 30, KeepUnused: time.Hour}

// testSettings are the settings of a sandbox that a test makes.
func testSettings() Settings {
	return Settings{Image: "test", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came")
		panic("unreachable")
	}
}

// tempDir returns a new folder with no symbolic link in its path, as /tmp
// is one on macOS.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
