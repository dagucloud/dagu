// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A copy that cannot be made stops the migration before it changes
// anything, and the error names the store.
func TestRunStopsWhenRestorePointFails(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	cfg := v2Install(t.TempDir())
	addRun(t, cfg)
	views := cfg.Paths.ViewsDir
	writeFile(t, filepath.Join(views, "runs.json"))
	require.NoError(t, os.Chmod(filepath.Join(views, "runs.json"), 0))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(views, "runs.json"), 0o600) })
	logs := v2Dir(t, cfg.Paths.DataDir, "logs", "etl", "run.log")
	m := New(cfg, &fakeServices{}, noLiveRuns)
	m.planMoves = lastPlan([]move{{From: logs, To: filepath.Join(cfg.Paths.DataDir, "namespaces", "default", "logs", "etl")}})

	err := m.Run(context.Background())

	require.ErrorIs(t, err, os.ErrPermission)
	assert.Contains(t, err.Error(), "save a copy of "+views)
	assert.DirExists(t, logs)
	_, planned, err := m.journal.readPlan()
	require.NoError(t, err)
	assert.False(t, planned)
	assert.NoDirExists(t, m.journal.path(restorePointDirName))
}
