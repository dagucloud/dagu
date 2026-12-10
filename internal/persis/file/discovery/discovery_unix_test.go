// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package discovery_test

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only regular files are records: a pipe named like one would block a
// reader that opened it.
func TestRunningSkipsSpecialFiles(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	folder := discovery.Shared(dataDir)
	live := liveRecord(t, "live", testProfile)
	require.NoError(t, folder.Write(live))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dataDir, "web-servers", "pipe.json"), 0o600))

	running, err := folder.Running(testProfile)

	require.NoError(t, err)
	assert.Equal(t, []discovery.Record{live}, running)
}
