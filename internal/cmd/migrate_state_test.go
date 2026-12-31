// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v3/internal/proc"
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

// The desktop service leaves a run on a worker alone, since its migration
// does not wait for it.
func TestDesktopRunStopperLeavesRunsOnWorkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2StopperConfig(t)
	attempt := writeRunningV2Run(t, cfg)
	addRunOnWorker(t, cfg)

	live, cancelled, err := desktopRunStopper(cfg).stop(ctx)

	require.NoError(t, err)
	assert.Empty(t, live)
	assert.Empty(t, cancelled)
	aborting, err := attempt.IsAborting(ctx)
	require.NoError(t, err)
	assert.False(t, aborting, "the run on the worker has a cancel request")
}

// The wait of the desktop service and its stop share one watch: a run whose
// process was killed leaves the wait once its heartbeat stood still, and a
// later request to stop the runs does not count it again.
func TestDesktopRunStopperRemembersEndedRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2StopperConfig(t)
	startedAt, ok := procutil.StartTime(os.Getpid())
	require.True(t, ok, "read the start time of the test process")
	etl := ir.NewDAGRunRef("etl", "run-1")
	attempt := writeV2Attempt(t, cfg, etl, etl, killedPID(t), startedAt)
	stopper := desktopRunStopper(cfg)
	watch, clock := watchRuns(cfg, &heartbeats{entries: []proc.ProcEntry{procEntry(etl, etl, attempt.ID(), 100)}})
	stopper.watch = watch

	live, err := stopper.live(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"etl:run-1"}, live)
	*clock = clock.Add(20 * time.Second)
	live, err = stopper.live(ctx)
	require.NoError(t, err)
	assert.Empty(t, live)
	live, cancelled, err := stopper.stop(ctx)

	require.NoError(t, err)
	assert.Empty(t, live)
	assert.Empty(t, cancelled)
	aborting, err := attempt.IsAborting(ctx)
	require.NoError(t, err)
	assert.False(t, aborting, "the ended run has a cancel request")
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

// A run with a fresh process entry ends early only when the watch has seen
// its heartbeat stand still for four heartbeat intervals, 20 seconds at
// least, on a local disk, and no process on this computer has the PID and
// start time of its attempt. Without one of these signs, it stays active
// until its entry goes stale.
func TestRunWatchEndsDeadRun(t *testing.T) {
	t.Parallel()
	self := os.Getpid()
	selfStartedAt, ok := procutil.StartTime(self)
	require.True(t, ok, "read the start time of the test process")
	killed := killedPID(t)
	for _, tc := range []struct {
		name         string
		pid          int
		pidStartedAt int64
		interval     time.Duration
		network      bool
		noStatus     bool
		// quiet is how long the heartbeat stands still before the run
		// may end, 20 seconds when zero.
		quiet time.Duration
		ends  bool
	}{
		{name: "killed", pid: killed, pidStartedAt: selfStartedAt, ends: true},
		{name: "PID of another process", pid: self, pidStartedAt: selfStartedAt - 1, ends: true},
		{name: "long heartbeat interval", pid: killed, pidStartedAt: selfStartedAt, interval: 10 * time.Second, quiet: 40 * time.Second, ends: true},
		{name: "running", pid: self, pidStartedAt: selfStartedAt},
		{name: "network file system", pid: killed, pidStartedAt: selfStartedAt, network: true},
		{name: "no status", noStatus: true},
		{name: "no PID", pidStartedAt: selfStartedAt},
		{name: "no PID start time", pid: killed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := v2StopperConfig(t)
			cfg.Proc.HeartbeatInterval = tc.interval
			etl := ir.NewDAGRunRef("etl", "run-1")
			attemptID := "attempt-1"
			if !tc.noStatus {
				attemptID = writeV2Attempt(t, cfg, etl, etl, tc.pid, tc.pidStartedAt).ID()
			}
			watch, clock := watchRuns(cfg, &heartbeats{entries: []proc.ProcEntry{procEntry(etl, etl, attemptID, 100)}})
			watch.onNetworkFileSystem = func(string) (bool, error) { return tc.network, nil }
			quiet := cmp.Or(tc.quiet, 20*time.Second)

			assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch), "a single check has watched nothing")
			*clock = clock.Add(quiet - time.Second)
			assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))
			*clock = clock.Add(time.Second)
			if tc.ends {
				assert.Empty(t, liveNames(t, watch))
			} else {
				assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))
			}
		})
	}
}

// A heartbeat that moves shows a process that writes, though no process on
// this computer has the PID of the run, as for a run in another container
// on the same disk. The watch waits from the last change.
func TestRunWatchMovingHeartbeat(t *testing.T) {
	t.Parallel()
	cfg := v2StopperConfig(t)
	etl := ir.NewDAGRunRef("etl", "run-1")
	attempt := writeV2Attempt(t, cfg, etl, etl, killedPID(t), 1)
	store := &heartbeats{entries: []proc.ProcEntry{procEntry(etl, etl, attempt.ID(), 100)}}
	watch, clock := watchRuns(cfg, store)
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))

	*clock = clock.Add(15 * time.Second)
	store.entries[0].LastHeartbeatAt = 115
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))
	*clock = clock.Add(19 * time.Second)
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))
	*clock = clock.Add(time.Second)
	assert.Empty(t, liveNames(t, watch))
}

// A heartbeat that stands still shows that nothing writes the run's status
// either, so the watch reads the status once per heartbeat, and later
// checks only look up the process. A new status shows with a new
// heartbeat.
func TestRunWatchReadsStatusOncePerHeartbeat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	self := os.Getpid()
	selfStartedAt, ok := procutil.StartTime(self)
	require.True(t, ok, "read the start time of the test process")
	cfg := v2StopperConfig(t)
	etl := ir.NewDAGRunRef("etl", "run-1")
	attempt := writeV2Attempt(t, cfg, etl, etl, self, selfStartedAt)
	store := &heartbeats{entries: []proc.ProcEntry{procEntry(etl, etl, attempt.ID(), 100)}}
	watch, clock := watchRuns(cfg, store)
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))
	*clock = clock.Add(20 * time.Second)
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch), "the process of the run runs")

	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Root: etl, Name: etl.Name, DAGRunID: etl.ID, AttemptID: attempt.ID(), Status: ir.Running,
		PID: ir.PID(killedPID(t)), PIDStartedAt: selfStartedAt,
	}))
	require.NoError(t, attempt.Close(ctx))
	*clock = clock.Add(time.Second)
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch), "the status is not read again")
	store.entries[0].LastHeartbeatAt = 121
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))
	*clock = clock.Add(20 * time.Second)
	assert.Empty(t, liveNames(t, watch))
}

// A heartbeat counts as still only for the time between two of its reads,
// so a listing that goes on after the read adds nothing to the wait.
func TestRunWatchSlowListing(t *testing.T) {
	t.Parallel()
	cfg := v2StopperConfig(t)
	etl := ir.NewDAGRunRef("etl", "run-1")
	attempt := writeV2Attempt(t, cfg, etl, etl, killedPID(t), 1)
	store := &heartbeats{entries: []proc.ProcEntry{procEntry(etl, etl, attempt.ID(), 100)}}
	watch, clock := watchRuns(cfg, store)
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))

	*clock = clock.Add(19 * time.Second)
	store.listing = func() { *clock = clock.Add(2 * time.Second) }
	assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch), "the heartbeat was read 19 seconds after its first read")
	store.listing = nil
	assert.Empty(t, liveNames(t, watch))
}

// An entry of a child run is judged by the child's attempt, whose status
// lies below its root run. It keeps the root active while the child's
// process runs, whatever became of the root's process.
func TestRunWatchChildRun(t *testing.T) {
	t.Parallel()
	self := os.Getpid()
	selfStartedAt, ok := procutil.StartTime(self)
	require.True(t, ok, "read the start time of the test process")
	killed := killedPID(t)
	for _, tc := range []struct {
		name     string
		childPID int
		live     []string
	}{
		{name: "child runs", childPID: self, live: []string{"etl:run-1"}},
		{name: "child killed", childPID: killed, live: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := v2StopperConfig(t)
			etl, child := ir.NewDAGRunRef("etl", "run-1"), ir.NewDAGRunRef("load", "child-1")
			rootAttempt := writeV2Attempt(t, cfg, etl, etl, killed, selfStartedAt)
			childAttempt := writeV2Attempt(t, cfg, etl, child, tc.childPID, selfStartedAt)
			watch, clock := watchRuns(cfg, &heartbeats{entries: []proc.ProcEntry{
				procEntry(etl, etl, rootAttempt.ID(), 100),
				procEntry(etl, child, childAttempt.ID(), 100),
			}})
			assert.Equal(t, []string{"etl:run-1"}, liveNames(t, watch))

			*clock = clock.Add(20 * time.Second)
			assert.Equal(t, tc.live, liveNames(t, watch))
		})
	}
}

// A command, which serves no namespace, cancels no active v2 run: it fails,
// names the run with what to do, and leaves the data directory as it was,
// a stale corrupt record of a run on a worker included.
func TestCommandRefusesWhileV2RunIsActive(t *testing.T) {
	t.Parallel()
	cfg := v2StopperConfig(t)
	writeRunningV2Run(t, cfg)
	addRunOnWorker(t, cfg)
	writeStaleCorruptRunOnWorker(t, cfg.Paths.DataDir)
	before := contentsOf(t, cfg.Paths.DataDir)

	err := migrateState(context.Background(), "history", commandScopeContextAware, cfg, migrationServer{}, nil)

	require.EqualError(t, err, "The data in "+cfg.Paths.DataDir+" still belongs to Dagu v2, which is active: etl:run-1.\n"+
		"Wait until the run finishes, or start the Dagu server, which cancels active runs and updates the data.")
	assert.Equal(t, before, contentsOf(t, cfg.Paths.DataDir))
}

// In desktop mode, a process other than the desktop service refuses state
// that needs a migration and migrates nothing, with the message of Dagu
// Desktop also while a v2 run is active. It replaces the runtime folder
// check, so it does not run in parallel.
func TestDesktopCLIDoesNotMigrate(t *testing.T) {
	useRuntimeFolderCheck(t, func(desktop.ProfileID) error { return nil })
	cfg := v2StopperConfig(t)
	cfg.Desktop = &config.DesktopMode{}
	addRunOnWorker(t, cfg)

	err := migrateState(context.Background(), "status", commandScopeContextAware, cfg, migrationServer{}, nil)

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

	require.NoError(t, migrateState(context.Background(), "status", commandScopeContextAware, cfg, migrationServer{}, nil))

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
// help: it neither migrates nor creates any state.
func TestHelpReadsNoState(t *testing.T) {
	t.Parallel()
	commands := []*cobra.Command{Nodes(), Secret(), Profile(), Connection(), Computer(), Browser(),
		Backfill(), Calendar(), HumanTask(), Xlsx(), Namespace()}
	for _, args := range [][]string{
		{"nodes"}, {"secret"}, {"profile"}, {"connection"}, {"connection", "add"}, {"connection", "apps"},
		{"computer"}, {"computer", "cache"}, {"browser"}, {"browser", "cache"}, {"browser", "session"},
		{"browser", "writes"}, {"backfill"}, {"calendar"}, {"human-task"}, {"xlsx", "cache"}, {"namespace"},
		{"nodes", "--help"}, {"secret", "--help"}, {"profile", "--help"}, {"connection", "--help"},
		{"namespace", "--help"},
	} {
		h := newNamespacesHome(t)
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

// contentsOf returns the paths under root, each with the content of its
// file.
func contentsOf(t *testing.T, root string) map[string]string {
	t.Helper()
	contents := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			contents[path] = "(directory)"
			return err
		}
		data, err := os.ReadFile(path)
		contents[path] = string(data)
		return err
	}))
	return contents
}

// noLiveRuns stops no run: the test's data directory has none.
var noLiveRuns = migration.StopRuns(func(context.Context) ([]string, []string, error) { return nil, nil, nil })

func v2StopperConfig(t *testing.T) *config.Config {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	cfg := &config.Config{}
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
	etl := ir.NewDAGRunRef("etl", "run-1")
	return writeV2Attempt(t, cfg, etl, etl, 0, 0)
}

// writeV2Attempt records in v2's directories an attempt of run, below root
// when that is another run, that the process pid started at pidStartedAt
// runs.
func writeV2Attempt(t *testing.T, cfg *config.Config, root, run ir.DAGRunRef, pid int, pidStartedAt int64) dagrun.Attempt {
	t.Helper()
	ctx := context.Background()
	var opts persis.DAGRunCreateAttemptOptions
	if root != run {
		opts.RootDAGRun = root
	}
	dag := &ir.DAG{Name: run.Name, Steps: []ir.Step{{Name: "step", Command: "echo hi"}}}
	attempt, err := file.NewDAGRunRepository(cfg).CreateAttempt(ctx, dag, time.Now(), run.ID, opts)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Root: root, Name: run.Name, DAGRunID: run.ID, AttemptID: attempt.ID(), Status: ir.Running,
		PID: ir.PID(pid), PIDStartedAt: pidStartedAt,
	}))
	require.NoError(t, attempt.Close(ctx))
	return attempt
}

// killedPID returns the PID of a process that was killed.
func killedPID(t *testing.T) int {
	t.Helper()
	process := exec.Command(os.Args[0], "-test.run=^$")
	require.NoError(t, process.Start())
	_ = process.Process.Kill()
	_ = process.Wait()
	return process.Process.Pid
}

// heartbeats is a process store that lists the entries a test sets.
type heartbeats struct {
	persis.ProcStore
	entries []proc.ProcEntry
	// listing, when set, runs after the store has read the entries and
	// before it returns them.
	listing func()
}

func (h *heartbeats) ListAllEntries(context.Context) ([]proc.ProcEntry, error) {
	if h.listing != nil {
		h.listing()
	}
	return h.entries, nil
}

// procEntry returns the fresh process entry of the attempt attemptID of
// run, below root, with the heartbeat at.
func procEntry(root, run ir.DAGRunRef, attemptID string, at int64) proc.ProcEntry {
	return proc.ProcEntry{
		Identity: proc.NewProcEntryID(run.String()),
		Meta: proc.ProcMeta{
			StartedAt: 1, Name: run.Name, DAGRunID: run.ID, AttemptID: attemptID,
			RootName: root.Name, RootDAGRunID: root.ID,
		},
		LastHeartbeatAt: at,
		Fresh:           true,
	}
}

// watchRuns returns a watch of the runs in cfg's v2 directories, on a local
// disk, whose process entries store lists, and the clock that it reads,
// which the test moves.
func watchRuns(cfg *config.Config, store *heartbeats) (*runWatch, *time.Time) {
	watch := newRunWatch(cfg, persis.NewProcRepository(store), file.NewDAGRunRepository(cfg))
	clock := time.Now()
	watch.now = func() time.Time { return clock }
	watch.onNetworkFileSystem = func(string) (bool, error) { return false, nil }
	return watch, &clock
}

// liveNames returns the names of the runs that watch counts as active.
func liveNames(t *testing.T, watch *runWatch) []string {
	t.Helper()
	live, err := watch.liveRoots(context.Background())
	require.NoError(t, err)
	return runNames(live)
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
