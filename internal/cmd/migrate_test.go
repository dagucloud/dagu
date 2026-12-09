// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The preview lists the runs on workers without removing a stale corrupt
// record of one, as a listing of their store otherwise does.
func TestPreviewRunsKeepCorruptRecord(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	cfg := &config.Config{ProjectsEnabled: true}
	cfg.Paths.DataDir = data
	cfg.Paths.DAGRunsDir = filepath.Join(data, "dag-runs")
	cfg.Paths.ProcDir = filepath.Join(data, "proc")
	record := filepath.Join(data, "distributed", "active-runs", "attempt.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(record), 0o750))
	require.NoError(t, os.WriteFile(record, []byte("{not json"), 0o600))
	old := time.Now().Add(-24 * time.Hour)
	require.NoError(t, os.Chtimes(record, old, old))

	_, live, err := previewRunStopper(cfg).running(context.Background())

	require.NoError(t, err)
	assert.Empty(t, live)
	assert.FileExists(t, record)
}
