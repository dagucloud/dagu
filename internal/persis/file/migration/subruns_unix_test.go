// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sub-DAG run that cannot be read stops the migration, which the next
// start plans again once the disk reads, so the run's logs still follow
// its record. A status that cannot be decoded is skipped.
func TestRunRetriesUnreadableSubRun(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory without permissions")
	}
	in := newWorkspaceInstall(t)
	runs := filepath.Join(in.root, "data", "dag-runs")
	logs := in.cfg.Paths.LogDir
	in.writeSubRun(t, runs, "invoices", "root_b", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_c", Status: ir.Succeeded,
		Log: filepath.Join(logs, "cleanup", "dag-run_sub_c", "run.log"),
	})
	writeFile(t, filepath.Join(logs, "cleanup", "dag-run_sub_c", "run.log"))
	in.writeSubRun(t, runs, "invoices", "root_x", ir.DAGRunStatus{Name: "cleanup", DAGRunID: "sub_x"})
	corrupt, err := filepath.Glob(filepath.Join(runs, "invoices", "dag-runs", "*", "*", "*", "*root_x", "sub", "sub_x", "*", "status.jsonl"))
	require.NoError(t, err)
	require.Len(t, corrupt, 1)
	require.NoError(t, os.WriteFile(corrupt[0], []byte("not json\n"), 0o600))

	subs, err := filepath.Glob(filepath.Join(runs, "invoices", "dag-runs", "*", "*", "*", "*root_b", "sub", "sub_c"))
	require.NoError(t, err)
	require.Len(t, subs, 1)
	require.NoError(t, os.Chmod(subs[0], 0))
	errRun := newStateMigrator(t, in.cfg).Run(context.Background())
	// The run directory moved into billing with its root run.
	moved, err := filepath.Glob(filepath.Join(in.cfg.Paths.DataDir, "projects", "billing", "runs", "invoices", "dag-runs", "*", "*", "*", "*root_b", "sub", "sub_c"))
	require.NoError(t, err)
	require.Len(t, moved, 1)
	require.NoError(t, os.Chmod(moved[0], 0o750))
	require.Error(t, errRun)

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "projects", "billing", "logs", "cleanup", "dag-run_sub_c", "run.log"))
}
