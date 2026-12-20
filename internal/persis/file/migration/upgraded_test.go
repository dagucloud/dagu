// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A data directory with v2 state reads as upgraded once migration finishes,
// also when a killed attempt is resumed; a fresh one, and one whose only
// v2 trace is a user, read accordingly.
func TestUpgradedFromV2(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files []string
		dirs  []string
		// records adds a user, an API key, and a workspace through their
		// stores, as v2 kept them.
		records func(t *testing.T, cfg *config.Config)
		kill    bool
		want    bool
	}{
		{name: "Fresh", want: false},
		// An empty directory a release creates before migrating is no state.
		{name: "EmptyRunDirectory", dirs: []string{"data/dag-runs/etl"}, want: false},
		// A v2 workspace alone, which a later delete of its namespace
		// leaves no trace of, marks the upgrade.
		{name: "WorkspaceOnly", records: addWorkspace, want: true},
		{name: "V2State", records: addRun, want: true},
		{name: "EphemeralRunsOnly", records: addEphemeralRun, want: true},
		{name: "Resumed", files: []string{"logs/etl/run_1.log"}, records: addRun, kill: true, want: true},
		// The plan records the users seen when it was made, so a resumed
		// attempt still counts them.
		{name: "ResumedUsersOnly", files: []string{"logs/etl/run_1.log"}, records: addUser, kill: true, want: true},
		// A date directory the run store does not read, as a backup, holds
		// no run it finds.
		{name: "RenamedDateDirectory", records: addRunInRenamedYear, want: false},
		// A file named as a status file that holds no run's status is no
		// run record.
		{name: "StrayStatusFile", files: []string{"data/dag-runs/archive/status.jsonl"}, want: false},
		// A run copied out of the run store's layout, as a backup, is not
		// a run the store finds.
		{name: "ArchivedRun", records: addArchivedRun, want: false},
		// A backup that keeps the run store's layout one level deeper is
		// not where the store finds runs either.
		{name: "NestedArchive", records: addNestedArchive, want: false},
		{name: "UsersOnly", records: addUser, want: true},
		{name: "APIKeysOnly", records: addAPIKey, want: true},
		// An account with a namespace grant comes from a release with
		// namespaces, as when a users directory is reused.
		{name: "NamespacesAccount", records: addNamespacesUser, want: false},
		// A file that is no record, such as a backup that does not decode
		// or an empty object, is no state.
		{name: "StrayRecordFiles", files: []string{"data/users/backup.json", "data/apikeys/old.json"}, want: false},
		{name: "WorkspaceWithoutID", records: addWorkspaceWithoutID, want: false},
		// A file placed among the logs is no run record.
		{name: "LogsOnly", files: []string{"logs/README.md", "logs/etl/status.jsonl"}, want: false},
		// A placeholder a deployment adds is no record.
		{name: "Placeholder", files: []string{"data/users/.gitkeep", "data/users/README.md"}, want: false},
		// A directory with a record's name is no record.
		{name: "DirectoryNamedAsRecord", dirs: []string{"data/users/backup.json"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			cfg := v2Install(root)
			for _, rel := range tc.files {
				writeFile(t, filepath.Join(root, rel))
			}
			for _, rel := range tc.dirs {
				require.NoError(t, os.MkdirAll(filepath.Join(root, rel), 0o750))
			}
			if tc.records != nil {
				tc.records(t, cfg)
			}
			upgraded, err := UpgradedFromV2(cfg)
			require.NoError(t, err)
			assert.False(t, upgraded, "not before migration finishes")

			if tc.kill {
				first := newStateMigrator(t, cfg)
				first.afterMove = func(int) error { return errKilled }
				require.ErrorIs(t, first.Run(context.Background()), errKilled)
			}
			require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

			upgraded, err = UpgradedFromV2(cfg)
			require.NoError(t, err)
			assert.Equal(t, tc.want, upgraded)
		})
	}
}

func addRun(t *testing.T, cfg *config.Config) {
	t.Helper()
	writeV2Run(t, cfg.Paths.DAGRunsDir)
}

func addEphemeralRun(t *testing.T, cfg *config.Config) {
	t.Helper()
	writeV2Run(t, persisfile.EphemeralDAGRunsDir(cfg.Paths.DAGRunsDir))
}

// writeV2Run records a finished run of the DAG etl in the run directory
// runs, as v2 kept it.
func writeV2Run(t *testing.T, runs string) {
	t.Helper()
	ctx := context.Background()
	dataRoot := filedagrun.NewDataRoot(runs, "etl")
	run, err := dataRoot.CreateDAGRun(persis.NewUTC(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), "run_1")
	require.NoError(t, err)
	attempt, err := run.CreateAttempt(ctx, persis.NewUTC(time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC)), nil, "a1")
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: "etl", DAGRunID: "run_1", Status: ir.Succeeded}))
	require.NoError(t, attempt.Close(ctx))
}

func addUser(t *testing.T, cfg *config.Config) {
	t.Helper()
	users, err := persisfile.NewServerStores(cfg).UserStore()
	require.NoError(t, err)
	require.NoError(t, users.Create(context.Background(), auth.NewUser("alice", "hash", auth.RoleViewer)))
}

func addAPIKey(t *testing.T, cfg *config.Config) {
	t.Helper()
	keys, err := persisfile.NewServerStores(cfg).APIKeyStore()
	require.NoError(t, err)
	key, err := auth.NewAPIKey("ci", "", auth.RoleViewer, "hash", "dagu_ci", "admin")
	require.NoError(t, err)
	require.NoError(t, keys.Create(context.Background(), key))
}

func addWorkspace(t *testing.T, cfg *config.Config) {
	t.Helper()
	workspaces, err := persisfile.NewServerStores(cfg).WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, workspaces.Create(context.Background(), workspace.NewWorkspace("billing", "")))
}

// addWorkspaceWithoutID writes a workspace record with a name and no ID,
// as a hand-made backup might hold.
func addWorkspaceWithoutID(t *testing.T, cfg *config.Config) {
	t.Helper()
	path := filepath.Join(cfg.Paths.WorkspacesDir, "backup.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(`{"name":"billing"}`), 0o600))
}

// addArchivedRun places a run's record under the run directory outside the
// layout the run store reads.
func addArchivedRun(t *testing.T, cfg *config.Config) {
	t.Helper()
	tmp := t.TempDir()
	writeV2Run(t, tmp)
	runs, err := filepath.Glob(filepath.Join(tmp, "etl", "dag-runs", "*", "*", "*", "dag-run_*"))
	require.NoError(t, err)
	require.Len(t, runs, 1)
	archive := filepath.Join(cfg.Paths.DAGRunsDir, "archive", "snapshot")
	require.NoError(t, os.MkdirAll(archive, 0o750))
	require.NoError(t, os.Rename(runs[0], filepath.Join(archive, filepath.Base(runs[0]))))
}

// addNestedArchive places a whole run directory tree, layout and all, one
// level below the run directory.
func addNestedArchive(t *testing.T, cfg *config.Config) {
	t.Helper()
	writeV2Run(t, filepath.Join(cfg.Paths.DAGRunsDir, "archive"))
}

// A data directory that a release with namespaces already migrated, before
// it planned the moves of the default namespace's state, ran with namespaces
// on since, so its accounts and runs do not mark an upgrade from v2.
func TestUpgradedFromV2AfterEarlierNamespacesRelease(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	earlier := newStateMigrator(t, cfg)
	require.NoError(t, earlier.journal.writeStatus(statusFile{Progress: Progress{Phase: phaseDone}, Version: 1}))
	addUser(t, cfg)
	addRun(t, cfg)

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.False(t, upgraded)
}

func addNamespacesUser(t *testing.T, cfg *config.Config) {
	t.Helper()
	users, err := persisfile.NewServerStores(cfg).UserStore()
	require.NoError(t, err)
	user := auth.NewUser("bob", "hash", auth.RoleViewer)
	user.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p-1", Role: auth.RoleOperator}}
	require.NoError(t, users.Create(context.Background(), user))
}

// A plan of the default namespace's state that an earlier attempt recorded
// was made before the accounts that exist now, so they do not mark an
// upgrade; only the runs it moves would.
func TestUpgradedFromV2RecordedPlanIgnoresLaterAccounts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	earlier := newStateMigrator(t, cfg)
	require.NoError(t, earlier.journal.writePlan(planFile{Version: firstPlanVersion}))
	addUser(t, cfg)

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.False(t, upgraded)
}

// addRunInRenamedYear records a run whose year directory was renamed, as a
// backup keeps it.
func addRunInRenamedYear(t *testing.T, cfg *config.Config) {
	t.Helper()
	writeV2Run(t, cfg.Paths.DAGRunsDir)
	year := filepath.Join(cfg.Paths.DAGRunsDir, "etl", "dag-runs", "2026")
	require.NoError(t, os.Rename(year, year+".bak"))
}

// A plan an earlier release recorded without the origin, and without runs,
// leaves it to the namespaces migration makes of v2 workspaces.
func TestUpgradedFromV2RecordedPlanWithWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	earlier := newStateMigrator(t, cfg)
	require.NoError(t, earlier.journal.writePlan(planFile{Version: firstPlanVersion}))
	addWorkspace(t, cfg)

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.True(t, upgraded)
}

// Runs a release with namespaces wrote at the destination of a plan it had
// recorded are no v2 evidence.
func TestUpgradedFromV2RecordedPlanIgnoresLaterRuns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	to := filepath.Join(cfg.Paths.DataDir, "namespaces", "default", "runs")
	earlier := newStateMigrator(t, cfg)
	require.NoError(t, earlier.journal.writePlan(planFile{Version: firstPlanVersion, Moves: []move{{From: cfg.Paths.DAGRunsDir, To: to}}}))
	require.NoError(t, earlier.journal.markMoved(0))
	writeV2Run(t, to)

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.False(t, upgraded)
}

// The origin is fixed when migration finishes: deleting the namespaces made
// of v2 workspaces later leaves the upgrade recorded.
func TestUpgradedFromV2KeepsOriginAfterNamespaceDelete(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	earlier := newStateMigrator(t, cfg)
	require.NoError(t, earlier.journal.writePlan(planFile{Version: firstPlanVersion}))
	addWorkspace(t, cfg)
	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	registry := namespaceregistry.New(cfg.Paths.DataDir)
	namespaces, err := registry.List(context.Background())
	require.NoError(t, err)
	for _, p := range namespaces {
		if p.MigratedFrom != "" {
			require.NoError(t, registry.Delete(context.Background(), p.ID))
		}
	}

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.True(t, upgraded)
}
