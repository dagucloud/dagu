// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A launch record is <key>.<launch ID>.launch.json, owner-only, until it is
// removed; removing a missing record is no error.
func TestLaunchRecord(t *testing.T) {
	t.Parallel()
	folder := &RuntimeFolder{path: t.TempDir()}
	id := ProfileID(strings.Repeat("a", 64))

	path, err := folder.WriteLaunchRecord(id, LaunchRecord{LaunchID: "launch-1", PID: 4242})
	require.NoError(t, err)

	assert.Equal(t, filepath.Join(folder.Path(), id.Key()+".launch-1.launch.json"), path)
	data, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"launchId":"launch-1","pid":4242}`, string(data))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	require.NoError(t, RemoveLaunchRecord(path))
	assert.NoFileExists(t, path)
	require.NoError(t, RemoveLaunchRecord(path))

	_, err = folder.WriteLaunchRecord(id, LaunchRecord{LaunchID: "../escape", PID: 1})
	require.ErrorContains(t, err, "must be 1 to 64 letters, digits, and hyphens")
}
