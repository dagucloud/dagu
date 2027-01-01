// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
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
	moved, err := filepath.Glob(filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "runs", "invoices", "dag-runs", "*", "*", "*", "*root_b", "sub", "sub_c"))
	require.NoError(t, err)
	require.Len(t, moved, 1)
	require.NoError(t, os.Chmod(moved[0], 0o750))
	require.Error(t, errRun)

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "logs", "cleanup", "dag-run_sub_c", "run.log"))
}

// An attempt of a run that moves by its labels that the disk fails to read
// stops the migration before it records the plan, so the next start plans
// again once the disk reads, and the run takes the logs of every attempt.
func TestRunRetriesUnreadableRunAttempt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	in := newWorkspaceInstall(t)
	run := in.writeRun(t, in.cfg.Paths.DAGRunsDir, "retired", "run_b", []string{"workspace=billing"}, 2)
	statusOf := func(runs string) string {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(runs, "retired", "dag-runs", "2026", "01", "02", run, "*_a1", "status.jsonl"))
		require.NoError(t, err)
		require.Len(t, found, 1)
		return found[0]
	}
	require.NoError(t, os.Chmod(statusOf(in.cfg.Paths.DAGRunsDir), 0))

	require.Error(t, newStateMigrator(t, in.cfg).Run(context.Background()))
	from, err := in.cfg.NamespacePaths(namespace.DefaultName)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(statusOf(from.DAGRunsDir), 0o600))
	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	for _, attempt := range []string{"a1", "a2"} {
		assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "logs", "retired", run, attempt, "run.log"))
	}
}

// A run whose status the disk fails to read stops the first start while it
// builds the report, before anything moves, so the next start, once the disk
// reads, records the report of the install as v2 left it.
func TestRunRetriesReportOfUnreadableRun(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	in := newWorkspaceInstall(t)
	runs := in.cfg.Paths.DAGRunsDir
	run := in.writeRun(t, runs, "retired", "run_g", []string{"workspace=gone"}, 1)
	status, err := filepath.Glob(filepath.Join(runs, "retired", "dag-runs", "2026", "01", "02", run, "*_a1", "status.jsonl"))
	require.NoError(t, err)
	require.Len(t, status, 1)
	require.NoError(t, os.Chmod(status[0], 0))

	require.Error(t, newStateMigrator(t, in.cfg).Run(context.Background()))
	require.NoError(t, os.Chmod(status[0], 0o600))
	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	assert.Equal(t, []string{"retired (1 run)"}, readAttention(t, in, attentionUnsettledRun))
}

// A secret record the disk fails to read stops the migration, so the
// namespace never gets the global secret of the ref in its place; the next
// start moves the workspace's own.
func TestRunRetriesUnreadableSecret(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)
	v2.putSecret(t, "", "db/pass", "global-pass")
	own := v2.putSecret(t, "billing", "db/pass", "billing-pass")
	record := filepath.Join(in.cfg.Paths.DataDir, "secrets", own+".json")
	require.FileExists(t, record)
	require.NoError(t, os.Chmod(record, 0))

	errRun := newStateMigrator(t, in.cfg).Run(ctx)
	moved := filepath.Join(in.cfg.Paths.DataDir, "namespaces", "default", "settings", "secrets", own+".json")
	require.NoError(t, os.Chmod(moved, 0o600))
	require.Error(t, errRun)
	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	settings, err := persisfile.NewNamespaceSettings(in.cfg, persisfile.NewServerStores(in.cfg), "billing")
	require.NoError(t, err)
	secrets := settings.SecretStore(ctx)
	require.NotNil(t, secrets)
	sec, err := secrets.GetByRef(ctx, "", "db/pass")
	require.NoError(t, err)
	value, _, err := secrets.ResolveValue(ctx, sec.ID)
	require.NoError(t, err)
	assert.Equal(t, "billing-pass", value)
}

// A DAG's run directory that is a link, as for history kept on another
// disk, is read through the link, so its sub-DAG runs' logs still follow
// their records.
func TestRunMovesSubRunLogsThroughLink(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	runs := filepath.Join(in.root, "data", "dag-runs")
	logs := in.cfg.Paths.LogDir
	in.writeSubRun(t, runs, "invoices", "root_l", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_l", Status: ir.Succeeded,
		Log: filepath.Join(logs, "cleanup", "dag-run_sub_l", "run.log"),
	})
	writeFile(t, filepath.Join(logs, "cleanup", "dag-run_sub_l", "run.log"))
	elsewhere := filepath.Join(t.TempDir(), "invoices")
	require.NoError(t, os.Rename(filepath.Join(runs, "invoices"), elsewhere))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(runs, "invoices")))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "logs", "cleanup", "dag-run_sub_l", "run.log"))
}
