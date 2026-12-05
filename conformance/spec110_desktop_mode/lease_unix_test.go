// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package spec110_desktop_mode

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// holdLease holds a lease on the copy at path, a shared lock, until the
// test ends.
func holdLease(t *testing.T, path string) {
	t.Helper()
	file, err := os.Open(path) //nolint:gosec // test-owned file
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	require.NoError(t, unix.Flock(int(file.Fd()), unix.LOCK_SH)) //nolint:gosec // A file descriptor fits in an int.
}
