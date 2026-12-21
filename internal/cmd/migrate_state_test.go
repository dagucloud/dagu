// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/migration"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Before migration, a v2 run on a worker gets a cancel request that the
// coordinator acts on when the worker next connects. It has no local
// process, so migration does not wait for it.
func TestV2RunStopperCancelsRunsOnWorkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2StopperConfig(t)
	attempt := writeRunningV2Run(t, cfg)
	addRunOnWorker(t, cfg)

	live, cancelled, err := newV2RunStopper(cfg).stop(ctx)

	require.NoError(t, err)
	assert.Empty(t, live)
	assert.Equal(t, []string{"etl:run-1"}, cancelled)
	requireAborting(t, attempt)
}

// A stop request that fails, here because the run's record is not readable
// yet, is made again on the next call.
func TestV2RunStopperRetriesFailedStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2StopperConfig(t)
	addRunOnWorker(t, cfg)
	stopper := newV2RunStopper(cfg)

	_, cancelled, err := stopper.stop(ctx)
	require.NoError(t, err)
	assert.Empty(t, cancelled, "a failed stop cancels no run")
	attempt := writeRunningV2Run(t, cfg)
	_, cancelled, err = stopper.stop(ctx)

	require.NoError(t, err)
	assert.Equal(t, []string{"etl:run-1"}, cancelled)
	requireAborting(t, attempt)
}

// A process with namespaces off warns on a data directory that migration
// moved to namespaces, and stays quiet on one it did not.
func TestWarnMigratedWithNamespacesOff(t *testing.T) {
	t.Parallel()
	cfg := v2StopperConfig(t)
	var out bytes.Buffer
	ctx := logger.WithFixedLogger(context.Background(), logger.NewLogger(logger.WithWriter(&out)))

	warnMigrated(ctx, cfg)
	assert.Empty(t, out.String())

	require.NoError(t, migration.New(cfg, file.NewServiceRegistry(cfg), noLiveRuns).Run(ctx))
	cfg.NamespacesEnabled = false
	warnMigrated(ctx, cfg)
	assert.Contains(t, out.String(), "migrated to namespaces")
}

// In desktop mode, a process other than the desktop service refuses state
// that needs a migration and migrates nothing. It replaces the runtime
// folder check, so it does not run in parallel.
func TestDesktopCLIDoesNotMigrate(t *testing.T) {
	useRuntimeFolderCheck(t, func(desktop.ProfileID) error { return nil })
	cfg := v2StopperConfig(t)
	cfg.Desktop = &config.DesktopMode{}

	err := migrateState(context.Background(), "status", commandScopeContextAware, cfg, migrationServer{})

	require.EqualError(t, err, "The data in "+cfg.Paths.DataDir+
		" needs an update that Dagu Desktop runs. Start Dagu in Dagu Desktop, then try again.")
	assert.NoDirExists(t, filepath.Join(cfg.Paths.DataDir, "migration"))
}

// Dagu Desktop runs no profile whose runtime folder it cannot use, such as
// one whose socket path is longer than the OS allows, so a process in
// desktop mode migrates that profile's state as other processes do. It
// replaces the runtime folder check, so it does not run in parallel.
func TestDesktopCLIMigratesWhereDesktopCannotRun(t *testing.T) {
	useRuntimeFolderCheck(t, func(desktop.ProfileID) error {
		return &desktop.UnusableRuntimeFolderError{Path: "/run", Err: errors.New("the socket path is too long")}
	})
	cfg := v2StopperConfig(t)
	cfg.Desktop = &config.DesktopMode{}

	require.NoError(t, migrateState(context.Background(), "status", commandScopeContextAware, cfg, migrationServer{}))

	done, err := migration.New(cfg, file.NewServiceRegistry(cfg), noLiveRuns).Done()
	require.NoError(t, err)
	assert.True(t, done)
}

// useRuntimeFolderCheck makes check the runtime folder check until the test
// ends.
func useRuntimeFolderCheck(t *testing.T, check func(desktop.ProfileID) error) {
	t.Helper()
	checkRuntimeFolder = check
	t.Cleanup(func() { checkRuntimeFolder = desktop.CheckRuntimeFolder })
}

// A command group run without a subcommand, or with --help, only prints its
// help: it neither migrates nor creates any state, even with namespaces on.
func TestHelpReadsNoState(t *testing.T) {
	t.Parallel()
	commands := []*cobra.Command{Nodes(), Secret(), Profile(), Connection(), Computer(), Browser(),
		Backfill(), Calendar(), HumanTask(), Xlsx()}
	for _, args := range [][]string{
		{"nodes"}, {"secret"}, {"profile"}, {"connection"}, {"connection", "add"}, {"connection", "apps"},
		{"computer"}, {"computer", "cache"}, {"browser"}, {"browser", "cache"}, {"browser", "session"},
		{"browser", "writes"}, {"backfill"}, {"calendar"}, {"human-task"}, {"xlsx", "cache"},
		{"nodes", "--help"}, {"secret", "--help"}, {"profile", "--help"}, {"connection", "--help"},
	} {
		h := newNamespacesHome(t, true)
		before := treeOf(t, h.home)
		stdout, stderr, err := h.runDagu(t, commands, args...)
		require.NoError(t, err, "%v: %s", args, stderr)
		assert.Contains(t, stdout, "Usage:", args)
		assert.Equal(t, before, treeOf(t, h.home), args)
	}
}

// treeOf returns the paths under root.
func treeOf(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	}))
	return paths
}

// noLiveRuns stops no run: the test's data directory has none.
var noLiveRuns = migration.StopRuns(func(context.Context) ([]string, []string, error) { return nil, nil, nil })

func v2StopperConfig(t *testing.T) *config.Config {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Paths = config.PathsConfig{
		DataDir:     data,
		DAGRunsDir:  filepath.Join(data, "dag-runs"),
		ProcDir:     filepath.Join(data, "proc"),
		LogDir:      filepath.Join(data, "logs"),
		ArtifactDir: filepath.Join(data, "artifacts"),
	}
	return cfg
}

// writeRunningV2Run records the run etl:run-1 as running in v2's
// directories.
func writeRunningV2Run(t *testing.T, cfg *config.Config) dagrun.Attempt {
	t.Helper()
	ctx := context.Background()
	dag := &ir.DAG{Name: "etl", Steps: []ir.Step{{Name: "step", Command: "echo hi"}}}
	attempt, err := file.NewDAGRunRepository(cfg).CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: "etl", DAGRunID: "run-1", AttemptID: attempt.ID(), Status: ir.Running}))
	require.NoError(t, attempt.Close(ctx))
	return attempt
}

// addRunOnWorker records etl:run-1 as running on a worker.
func addRunOnWorker(t *testing.T, cfg *config.Config) {
	t.Helper()
	require.NoError(t, file.NewServerStores(cfg).ActiveDistributedRunStore.Upsert(context.Background(), dispatch.ActiveDistributedRun{
		AttemptKey: "etl:run-1",
		DAGRun:     ir.NewDAGRunRef("etl", "run-1"),
		WorkerID:   "worker-1",
		Status:     ir.Running,
		UpdatedAt:  time.Now().Unix(),
	}))
}

func requireAborting(t *testing.T, attempt dagrun.Attempt) {
	t.Helper()
	aborting, err := attempt.IsAborting(context.Background())
	require.NoError(t, err)
	require.True(t, aborting, "the run has a cancel request")
}

// Proxy authentication with no default access key and no mappings keeps
// v2's meaning, viewer on the default namespace, on a data directory
// migrated from v2, so the upgrade locks no one out. A fresh data
// directory keeps the namespace default, no role.
func TestKeepV2ProxyDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		v2   bool
	}{
		{name: "UpgradedFromV2", v2: true},
		{name: "Fresh", v2: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := v2StopperConfig(t)
			if tc.v2 {
				writeRunningV2Run(t, cfg)
			}
			cfg.Server.Auth.Proxy.Enabled = true
			cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessBuiltIn = true
			cfg.Server.Auth.Proxy.RoleMapping.DefaultNamespaceAccess = "none"
			ctx := context.Background()
			stopper := migration.StopRuns(func(context.Context) ([]string, []string, error) { return nil, nil, nil })
			require.NoError(t, migration.New(cfg, file.NewServiceRegistry(cfg), stopper).Run(ctx))

			require.NoError(t, keepV2ProxyDefault(cfg))

			assert.Equal(t, tc.v2, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessFromWorkspaceKey)
		})
	}
}
