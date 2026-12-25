// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package sock

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Whoever connects can stop the run or retry its steps.
func TestListenPrivate(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	addr := filepath.Join(dir, "run.sock")

	listener, err := listenPrivate(addr)
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	info, err := os.Stat(addr)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
