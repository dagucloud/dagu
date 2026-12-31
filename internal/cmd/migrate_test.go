// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The preview lists the runs on workers without removing a stale corrupt
// record of one, as a listing of their store otherwise does.
func TestPreviewRunsKeepCorruptRecord(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = data
	cfg.Paths.DAGRunsDir = filepath.Join(data, "dag-runs")
	cfg.Paths.ProcDir = filepath.Join(data, "proc")
	record := writeStaleCorruptRunOnWorker(t, data)

	_, live, err := listingRunStopper(cfg).running(context.Background())

	require.NoError(t, err)
	assert.Empty(t, live)
	assert.FileExists(t, record)
}

// writeStaleCorruptRunOnWorker writes, in the store of the runs on workers
// under dataDir, a corrupt record that is a day old, and returns its path.
func writeStaleCorruptRunOnWorker(t *testing.T, dataDir string) string {
	t.Helper()
	record := filepath.Join(dataDir, "distributed", "active-runs", "attempt.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(record), 0o750))
	require.NoError(t, os.WriteFile(record, []byte("{not json"), 0o600))
	old := time.Now().Add(-24 * time.Hour)
	require.NoError(t, os.Chtimes(record, old, old))
	return record
}
