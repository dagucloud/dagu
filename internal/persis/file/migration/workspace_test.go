// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	fileartifact "github.com/dagucloud/dagu/v3/internal/persis/file/artifact"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespacerecord"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	"github.com/dagucloud/dagu/v3/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dagState lists, relative to a namespace's state directory, where the stores
// keep each kind of state of the DAG invoices once migration is done.
var dagState = []string{
	"runs/invoices/dag-runs/2026/01/02/dag-run_1/status.jsonl",
	"state/dag-runs-ephemeral/invoices/dag-runs/2026/01/02/dag-run_2/status.jsonl",
	"state/dag-run-work/invoices/run1/root/work.txt",
	"logs/invoices/dag-run_1/run.log",
	"artifacts/invoices/dag-run_0/old.md",
	"artifacts/2026/01/02/" + invoicesArtifactDir + "/report.md",
	"artifacts/2026/01/02/" + invoicesArtifactDir + artifactpath.MetaSuffix,
	"state/queue/invoices/item_low_20260102_000000_000000000Z_run_9.json",
	"state/suspend/invoices.suspend",
	"state/dag-settings/invoices.json",
	"state/scheduler/dags/invoices.json",
	"state/slot-index/" + hex.EncodeToString([]byte("invoices")) + "/2026-01-02.jsonl",
	"state/dag-state/v1/dag/" + hex.EncodeToString([]byte("invoices")) + "/6b.json",
	"settings/webhook-dag-claims/invoices.json",
	"settings/webhooks/w1.json",
}

var invoicesArtifactDir = "120000_invoices_" + artifactpath.RunSuffix("run_1")

// workspaceInstall is a v2 install with the workspaces billing and con, a
// Windows device name. The DAG invoices is billing's, deploy is con's, and
// cleanup and typo, whose label names no workspace, are the default
// namespace's. Every kind of state of invoices, and the runs of cleanup and
// deploy, are in v2's directories.
type workspaceInstall struct {
	root string
	cfg  *config.Config
}

func newWorkspaceInstall(t *testing.T) *workspaceInstall {
	t.Helper()
	return newWorkspaceInstallAt(t, t.TempDir())
}

func newWorkspaceInstallAt(t *testing.T, root string) *workspaceInstall {
	t.Helper()
	in := &workspaceInstall{root: root}
	in.cfg = v2Install(in.root)
	ctx := context.Background()

	in.addWorkspaces(t, "billing", "con")
	in.writeDAG(t, "invoices", "billing")
	in.writeDAG(t, "deploy", "con")
	in.writeDAG(t, "typo", "nowhere")
	in.writeDAG(t, "cleanup", "")

	// v2 keeps the state of invoices in these places, relative to the
	// install; the artifact sidecar and the collections are written below.
	v2 := []string{
		"data/dag-runs/invoices/dag-runs/2026/01/02/dag-run_1/status.jsonl",
		"data/dag-runs-ephemeral/invoices/dag-runs/2026/01/02/dag-run_2/status.jsonl",
		"data/dag-run-work/invoices/run1/root/work.txt",
		"logs/invoices/dag-run_1/run.log",
		"data/artifacts/invoices/dag-run_0/old.md",
		"data/artifacts/2026/01/02/" + invoicesArtifactDir + "/report.md",
		"data/queue/invoices/item_low_20260102_000000_000000000Z_run_9.json",
		"data/suspend/invoices.suspend",
		"data/dag-settings/invoices.json",
		"data/scheduler/dags/invoices.json",
		"data/slot-index/" + hex.EncodeToString([]byte("invoices")) + "/2026-01-02.jsonl",
		"data/dag-state/v1/dag/" + hex.EncodeToString([]byte("invoices")) + "/6b.json",
	}
	for _, rel := range v2 {
		writeFile(t, filepath.Join(in.root, rel))
	}
	require.NoError(t, fileartifact.WriteRecord(
		filepath.Join(in.root, "data/artifacts/2026/01/02", invoicesArtifactDir+artifactpath.MetaSuffix),
		fileartifact.Record{Version: fileartifact.RecordVersion, Name: "invoices", DAGRunID: "run_1"}))
	put := func(dir, id, data string) {
		now := time.Now()
		require.NoError(t, persisfile.NewCollection(filepath.Join(in.root, "data", dir)).Create(ctx,
			&persis.Record{ID: id, Data: []byte(data), CreatedAt: now, UpdatedAt: now}))
	}
	put("webhook-dag-claims", "invoices", `{"webhookId":"w1"}`)
	put("webhooks", "w1", `{"dagName":"invoices"}`)
	writeFile(t, filepath.Join(in.root, "data/dag-runs/cleanup/dag-runs/2026/01/02/dag-run_3/status.jsonl"))
	writeFile(t, filepath.Join(in.root, "data/dag-runs/deploy/dag-runs/2026/01/02/dag-run_4/status.jsonl"))
	return in
}

// addWorkspaces creates the v2 workspaces called names.
func (in *workspaceInstall) addWorkspaces(t *testing.T, names ...string) {
	t.Helper()
	store, err := persisfile.NewServerStores(in.cfg).WorkspaceStore()
	require.NoError(t, err)
	for _, name := range names {
		require.NoError(t, store.Create(context.Background(), workspace.NewWorkspace(name, "")))
	}
}

func (in *workspaceInstall) writeDAG(t *testing.T, name, ws string) {
	t.Helper()
	content := "steps:\n  - run: echo " + name + "\n"
	if ws != "" {
		content = "labels:\n  - workspace: " + ws + "\n" + content
	}
	path := filepath.Join(in.cfg.Paths.DAGsDir, name+".yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// requireMigrated requires the namespaces that the workspaces become, the
// files that run in place, and the state of each DAG in its namespace.
func (in *workspaceInstall) requireMigrated(t *testing.T) []namespace.Namespace {
	t.Helper()
	ctx := context.Background()
	registry := namespaceregistry.New(in.cfg.Paths.DataDir)
	namespaces, err := registry.List(ctx)
	require.NoError(t, err)
	// The default namespace, which grants name, is registered as well.
	namespaces = slices.DeleteFunc(namespaces, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName })
	require.Len(t, namespaces, 2)
	billing, con := namespaces[0], namespaces[1]
	assert.Equal(t, "billing", billing.Name)
	assert.Equal(t, "billing", billing.DisplayName)
	assert.Equal(t, "billing", billing.MigratedFrom)
	assert.Equal(t, []string{"invoices"}, billing.MigratedDAGs)
	assert.Equal(t, in.cfg.Paths.DataDir, billing.SlotSeed)
	assert.Equal(t, "con-2", con.Name)
	assert.Equal(t, "con", con.DisplayName)
	assert.Equal(t, "con", con.MigratedFrom)

	records := registry.InPlace(in.cfg.Paths.NamespacesDir)
	files, err := records.InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.True(t, samePathOnDisk(t, filepath.Join(in.cfg.Paths.DAGsDir, "invoices.yaml"), files[0]))
	files, err = records.InPlaceFiles(ctx, "con-2")
	require.NoError(t, err)
	require.Len(t, files, 1)

	for _, p := range namespaces {
		record, err := namespacerecord.Read(filepath.Join(in.cfg.Paths.DataDir, "namespaces", p.Name))
		require.NoError(t, err)
		assert.Equal(t, namespacerecord.Record{ID: p.ID, Name: p.Name}, record)
		// Each namespace gets its DAG directory, empty, since its files run
		// in place.
		entries, err := os.ReadDir(filepath.Join(in.cfg.Paths.NamespacesDir, p.Name))
		require.NoError(t, err)
		assert.Empty(t, entries)
	}
	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
	for _, rel := range dagState {
		assert.FileExists(t, filepath.Join(state, "billing", filepath.FromSlash(rel)))
		assert.NoFileExists(t, filepath.Join(state, namespace.DefaultName, filepath.FromSlash(rel)))
	}
	assert.FileExists(t, filepath.Join(state, "con-2/runs/deploy/dag-runs/2026/01/02/dag-run_4/status.jsonl"))
	assert.FileExists(t, filepath.Join(state, "default/runs/cleanup/dag-runs/2026/01/02/dag-run_3/status.jsonl"))
	assert.NoDirExists(t, filepath.Join(state, "nowhere"))
	return namespaces
}

// Each workspace becomes a namespace, and each of its DAGs runs in place as
// the namespace's, with its state moved on from the default namespace.
func TestRunMakesWorkspacesNamespaces(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	in.requireMigrated(t)
	assert.FileExists(t, filepath.Join(in.cfg.Paths.DAGsDir, "invoices.yaml"), "migration moves no DAG file")
}

// An install under a path with glob metacharacters moves all its state.
func TestRunMakesWorkspacesNamespacesUnderGlobCharacters(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstallAt(t, filepath.Join(t.TempDir(), "data[1]"))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	in.requireMigrated(t)
}

// A data directory that an earlier release migrated, moving every DAG's
// state into the default namespace, migrates again: the state of workspace
// DAGs and the runs their labels place move on, and a migration killed
// partway resumes with the namespaces it registered.
func TestRunMovesWorkspaceStateAfterEarlierRelease(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	split := in.writeSplitRuns(t)
	errStop := errors.New("stopped after the earlier release's moves")
	earlier := newStateMigrator(t, in.cfg)
	planned := earlier.planMoves
	earlier.planMoves = func(ctx context.Context, version int) ([]move, error) {
		if version > firstPlanVersion {
			return nil, errStop
		}
		return planned(ctx, version)
	}
	require.ErrorIs(t, earlier.Run(context.Background()), errStop)
	require.NoError(t, earlier.journal.writeStatus(statusFile{Progress: Progress{Phase: phaseDone}, Version: firstPlanVersion}))
	assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces/default/runs/invoices/dag-runs/2026/01/02/dag-run_1/status.jsonl"))

	killed := newStateMigrator(t, in.cfg)
	killed.afterMove = func(index int) error {
		if index == 2 {
			return errKilled
		}
		return nil
	}
	require.ErrorIs(t, killed.Run(context.Background()), errKilled)
	before, err := namespaceregistry.New(in.cfg.Paths.DataDir).List(context.Background())
	require.NoError(t, err)
	before = slices.DeleteFunc(before, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName })

	resumed := newStateMigrator(t, in.cfg)
	resumed.planMoves = refusePlanOf(t, 3, resumed.planMoves)
	require.NoError(t, resumed.Run(context.Background()))

	assert.Equal(t, before, in.requireMigrated(t))
	for _, run := range split {
		in.requirePlaced(t, run)
	}
}

// v2 keeps the scheduler watermarks, saved catch-up slots, and last tick of
// every DAG in shared records. A workspace's namespace gets those of its DAGs
// and the last tick, so its schedules go on from where v2 left them instead
// of replaying the whole catch-up window.
func TestRunMovesSchedulerWatermarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	lastTick := time.Date(2026, 1, 2, 9, 16, 0, 0, time.UTC)
	invoices := schedulerstate.DAGWatermark{
		LastScheduledTime: lastTick,
		LastSlot:          &schedulerstate.ScheduleSlot{At: lastTick, Outcome: schedulerstate.SlotDispatched},
		FirstSeen:         lastTick.Add(-time.Hour),
	}
	cleanup := schedulerstate.DAGWatermark{LastScheduledTime: lastTick.Add(-time.Minute)}
	slots := map[string][]time.Time{
		"invoices": {lastTick.Add(-2 * time.Minute)},
		"cleanup":  {lastTick.Add(-3 * time.Minute)},
	}
	v2 := schedulerStates(persisfile.NewBackend(in.cfg.Paths))
	require.NoError(t, v2.Save(ctx, &schedulerstate.State{
		LastTick: lastTick,
		DAGs:     map[string]schedulerstate.DAGWatermark{"invoices": invoices, "cleanup": cleanup},
	}))
	require.NoError(t, v2.SaveCatchup(ctx, slots))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	namespaceStates := func(name string) *store.SchedulerStateStore {
		paths, err := in.cfg.NamespacePaths(name)
		require.NoError(t, err)
		return schedulerStates(persisfile.NewNamespaceBackend(paths))
	}
	billing := namespaceStates("billing")
	state, err := billing.Load(ctx)
	require.NoError(t, err)
	assert.True(t, lastTick.Equal(state.LastTick))
	assert.Equal(t, map[string]schedulerstate.DAGWatermark{"invoices": invoices}, state.DAGs)
	saved, err := billing.LoadCatchup(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string][]time.Time{"invoices": slots["invoices"]}, saved)

	// con-2's DAG has no watermark, so the namespace gets the last tick alone.
	state, err = namespaceStates("con-2").Load(ctx)
	require.NoError(t, err)
	assert.True(t, lastTick.Equal(state.LastTick))
	assert.Empty(t, state.DAGs)

	state, err = namespaceStates(namespace.DefaultName).Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, cleanup, state.DAGs["cleanup"])
}

func schedulerStates(backend *persisfile.Backend) *store.SchedulerStateStore {
	return store.NewSchedulerStateStore(backend.Collection(persis.CollectionSchedulerState))
}

// A file that does not build moves no state by a name the loader rejects,
// as one that leads out of the run directory of its name, or by one that
// keys no directory of its own, as an empty one or .yaml, which would name
// every DAG's directory.
func TestRunIgnoresInvalidRawName(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]struct{ base, data string }{
		"PathName":      {"broken.yaml", "name: ../cleanup\n"},
		"EmptyName":     {".yaml", ""},
		"ExtensionName": {"broken.yaml", "name: .yaml\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := newWorkspaceInstall(t)
			writeFile(t, filepath.Join(in.root, "logs/cleanup/dag-run_3/run.log"))
			require.NoError(t, os.WriteFile(filepath.Join(in.cfg.Paths.DAGsDir, file.base), []byte(file.data+
				"labels:\n  - workspace: billing\ntimeout_sec: abc\nsteps:\n  - run: echo\n"), 0o600))

			require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

			def, err := in.cfg.NamespacePaths(namespace.DefaultName)
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(def.DAGRunsDir, "cleanup/dag-runs/2026/01/02/dag-run_3/status.jsonl"))
			assert.FileExists(t, filepath.Join(def.LogDir, "cleanup/dag-run_3/run.log"))
		})
	}
}

// A DAG whose workspace label names no workspace is recorded: on an install
// with workspaces, so that it does not load; on an install without any, so
// that it loads hidden from fallback-only users.
func TestRunRecordsUnsettledLabels(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("WithWorkspaces", func(t *testing.T) {
		t.Parallel()
		in := newWorkspaceInstall(t)
		// con becomes con-2, and a label of the new name named no
		// workspace on v2.
		in.writeDAG(t, "renamed", "con-2")
		// A workspace's file that does not build still runs in place as
		// the namespace's once it is fixed.
		brokenPath := filepath.Join(in.cfg.Paths.DAGsDir, "broken.yaml")
		require.NoError(t, os.WriteFile(brokenPath, []byte(
			"labels:\n  - workspace: billing\ntimeout_sec: abc\nsteps:\n  - run: echo\n"), 0o600))
		// A nested file, which discovery that is not recursive skips but a
		// path lookup reaches, loads hidden whatever its label.
		nestedPath := filepath.Join(in.cfg.Paths.DAGsDir, "sub", "nested.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(nestedPath), 0o750))
		require.NoError(t, os.WriteFile(nestedPath, []byte("labels:\n  - workspace: billing\nsteps:\n  - run: echo\n"), 0o600))
		// Labels that are set replace the tags, as the loader reads them.
		tagged := filepath.Join(in.cfg.Paths.DAGsDir, "tagged.yaml")
		require.NoError(t, os.WriteFile(tagged, []byte(
			"labels:\n  - team: ops\ntags:\n  - workspace: billing\ntimeout_sec: abc\nsteps:\n  - run: echo\n"), 0o600))
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		realTagged, err := filepath.EvalSymlinks(tagged)
		require.NoError(t, err)
		taggedOwner, err := namespaceregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.NamespacesDir).InPlaceOwner(ctx, realTagged)
		require.NoError(t, err)
		assert.Empty(t, taggedOwner)
		real, err := filepath.EvalSymlinks(brokenPath)
		require.NoError(t, err)
		owner, err := namespaceregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.NamespacesDir).InPlaceOwner(ctx, real)
		require.NoError(t, err)
		assert.Equal(t, "billing", owner)
		assert.Nil(t, unsettledRecord(t, in.cfg, "broken"))
		assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=billing", HideOnly: true},
			unsettledRecord(t, in.cfg, filepath.Join("sub", "nested")))
		assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=nowhere"}, unsettledRecord(t, in.cfg, "typo"))
		assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=con-2"}, unsettledRecord(t, in.cfg, "renamed"))
		for _, settled := range []string{"invoices", "cleanup"} {
			assert.Nil(t, unsettledRecord(t, in.cfg, settled), settled)
		}
	})

	// A file that could not be read may be a workspace's, so it is recorded
	// as one whose label names no workspace, and the report says why. A file
	// that reads as a list, as a playbook does, has no label.
	t.Run("Unreadable", func(t *testing.T) {
		t.Parallel()
		in := newWorkspaceInstall(t)
		unreadable := "labels:\n  - workspace: billing\nsteps: [\n"
		in.writeFile(t, "dags/broken.yaml", unreadable)
		in.writeFile(t, "dags/sub/broken.yaml", unreadable)
		in.writeFile(t, "dags/sub/playbook.yaml", "- hosts: all\n")
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		assert.Equal(t, &namespace.UnsettledFile{}, unsettledRecord(t, in.cfg, "broken"))
		assert.Equal(t, &namespace.UnsettledFile{HideOnly: true}, unsettledRecord(t, in.cfg, filepath.Join("sub", "broken")))
		assert.Nil(t, unsettledRecord(t, in.cfg, filepath.Join("sub", "playbook")))
		dags, err := filepath.EvalSymlinks(in.cfg.Paths.DAGsDir)
		require.NoError(t, err)
		assert.Contains(t, readAttention(t, in, attentionUnsettled), filepath.Join(dags, "broken.yaml")+" (could not be read)")
		assert.Equal(t, []string{filepath.Join(dags, "sub", "broken.yaml") + " (could not be read)"},
			readAttention(t, in, attentionHidden))
	})

	t.Run("WithoutWorkspaces", func(t *testing.T) {
		t.Parallel()
		in := &workspaceInstall{root: t.TempDir()}
		in.cfg = v2Install(in.root)
		in.writeDAG(t, "gone", "deleted")
		in.writeDAG(t, "cleanup", "")
		// A file that does not build keeps its label once it is fixed.
		broken := filepath.Join(in.cfg.Paths.DAGsDir, "broken.yaml")
		require.NoError(t, os.WriteFile(broken, []byte(
			"labels:\n  - workspace: deleted\nschedule: \"not a cron\"\nsteps:\n  - run: echo\n"), 0o600))
		// A file that could not be read may have such a label too.
		in.writeFile(t, "dags/unreadable.yaml", "labels:\n  - workspace: deleted\nsteps: [\n")
		addRun(t, in.cfg)
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		hidden := &namespace.UnsettledFile{Label: "workspace=deleted", HideOnly: true}
		assert.Equal(t, hidden, unsettledRecord(t, in.cfg, "gone"))
		assert.Equal(t, hidden, unsettledRecord(t, in.cfg, "broken"))
		assert.Nil(t, unsettledRecord(t, in.cfg, "cleanup"))
		assert.Equal(t, &namespace.UnsettledFile{HideOnly: true}, unsettledRecord(t, in.cfg, "unreadable"))
	})

	// With recursive discovery, a file in a hidden directory or in one of
	// skip_dirs is left out of listings but reached by path, so it loads
	// hidden, while a listed nested file is recorded as any listed file.
	t.Run("RecursiveSkipped", func(t *testing.T) {
		t.Parallel()
		in := newWorkspaceInstall(t)
		in.cfg.DAGDiscovery.Recursive = true
		in.cfg.DAGDiscovery.SkipDirs = []string{"archive"}
		for _, rel := range []string{"archive/old", ".hidden/secret", "sub/listed"} {
			path := filepath.Join(in.cfg.Paths.DAGsDir, filepath.FromSlash(rel)+".yaml")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
			require.NoError(t, os.WriteFile(path, []byte("labels:\n  - workspace: nowhere\nsteps:\n  - run: echo\n"), 0o600))
		}
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		for _, rel := range []string{"archive/old", ".hidden/secret"} {
			assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=nowhere", HideOnly: true},
				unsettledRecord(t, in.cfg, filepath.FromSlash(rel)), rel)
		}
		assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=nowhere"},
			unsettledRecord(t, in.cfg, filepath.Join("sub", "listed")))
	})

	// A file read as YAML alone, as one that discovery leaves out or one
	// that does not build, gives the label the loader reads: past a byte
	// order mark or an empty leading document, before a document that does
	// not parse, beside a label the loader rejects, and with a repeated
	// value read once.
	t.Run("RawRead", func(t *testing.T) {
		t.Parallel()
		in := newWorkspaceInstall(t)
		files := map[string]string{
			"sub/bom":     "\ufefflabels:\n  - workspace: gone\nsteps:\n  - run: echo\n",
			"sub/empty":   "---\n---\nlabels:\n  - workspace: gone\nsteps:\n  - run: echo\n",
			"sub/invalid": "labels:\n  - workspace: gone\n  - bad key!: x\nsteps:\n  - run: echo\n",
			"sub/later":   "labels:\n  - workspace: gone\nsteps:\n  - run: echo\n---\nname: child\nsteps: [\n",
			"repeated": "labels:\n  - workspace: billing\n  - workspace: billing\n" +
				"timeout_sec: abc\nsteps:\n  - run: echo\n",
		}
		for rel, data := range files {
			path := filepath.Join(in.cfg.Paths.DAGsDir, filepath.FromSlash(rel)+".yaml")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
			require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
		}
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		for _, rel := range []string{"sub/bom", "sub/empty", "sub/later", "sub/invalid"} {
			assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true},
				unsettledRecord(t, in.cfg, filepath.FromSlash(rel)), rel)
		}
		assert.Nil(t, unsettledRecord(t, in.cfg, "repeated"))
		real, err := filepath.EvalSymlinks(filepath.Join(in.cfg.Paths.DAGsDir, "repeated.yaml"))
		require.NoError(t, err)
		owner, err := namespaceregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.NamespacesDir).InPlaceOwner(ctx, real)
		require.NoError(t, err)
		assert.Equal(t, "billing", owner)
	})

	// A label that names no valid workspace, as the reserved name default,
	// places a file that does not build in no namespace, as the loader reads
	// it, even beside a workspace record of that name that an older v2
	// stored.
	t.Run("ReservedName", func(t *testing.T) {
		t.Parallel()
		in := newWorkspaceInstall(t)
		now := time.Now()
		require.NoError(t, persisfile.NewCollection(in.cfg.Paths.WorkspacesDir).Create(ctx, &persis.Record{
			ID: "ws-default", Data: []byte(`{"id":"ws-default","name":"default"}`), CreatedAt: now, UpdatedAt: now,
		}))
		path := filepath.Join(in.cfg.Paths.DAGsDir, "reserved.yaml")
		require.NoError(t, os.WriteFile(path, []byte(
			"labels:\n  - workspace: default\ntimeout_sec: abc\nsteps:\n  - run: echo\n"), 0o600))
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=default"}, unsettledRecord(t, in.cfg, "reserved"))
		real, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		owner, err := namespaceregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.NamespacesDir).InPlaceOwner(ctx, real)
		require.NoError(t, err)
		assert.Empty(t, owner)
	})

	// Only the directory that holds the workspace base configs is no DAG
	// directory; another of its name in other case is one where the file
	// system tells case apart.
	t.Run("ReservedDirCase", func(t *testing.T) {
		t.Parallel()
		in := &workspaceInstall{root: t.TempDir()}
		in.cfg = v2Install(in.root)
		path := filepath.Join(in.cfg.Paths.DAGsDir, "Workspaces", "ops.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("labels:\n  - workspace: gone\nsteps:\n  - run: echo\n"), 0o600))
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		record := unsettledRecord(t, in.cfg, filepath.Join("Workspaces", "ops"))
		if _, err := os.Stat(filepath.Join(in.cfg.Paths.DAGsDir, "workspaces")); err == nil {
			assert.Nil(t, record, "the base config directory in other case")
		} else {
			assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true}, record)
		}
	})

	// An install that left no runs, accounts, or workspaces may still have
	// run v2 with default_workspace_access: none, so its labelled files
	// are recorded too; a hide-only record changes nothing elsewhere.
	t.Run("NoV2State", func(t *testing.T) {
		t.Parallel()
		in := &workspaceInstall{root: t.TempDir()}
		in.cfg = v2Install(in.root)
		in.writeDAG(t, "labelled", "ops")
		require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))
		assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=ops", HideOnly: true},
			unsettledRecord(t, in.cfg, "labelled"))
	})
}

// unsettledRecord returns the unsettled-label record of the DAG file name, a
// path in the DAG directory without its extension, once its links resolve,
// as a lookup by path reads it, or nil when there is none.
func unsettledRecord(t *testing.T, cfg *config.Config, name string) *namespace.UnsettledFile {
	t.Helper()
	path, err := filepath.EvalSymlinks(filepath.Join(cfg.Paths.DAGsDir, name+".yaml"))
	require.NoError(t, err)
	record, ok, err := namespaceregistry.New(cfg.Paths.DataDir).InPlace(cfg.Paths.NamespacesDir).
		Unsettled(context.Background(), path)
	require.NoError(t, err)
	if !ok {
		return nil
	}
	return &record
}

// v2 read label values in lower case and kept the case of workspace names,
// so a label names the workspace of its value, else the only one whose name
// differs from it in case alone: for a file that builds, one that does not,
// a run, also one without a file, and an open incident. A label that several
// workspaces match in case alone is unsettled.
func TestRunMatchesWorkspaceNameCase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	in.addWorkspaces(t, "Fin", "Tax", "tax", "Ops", "OPS")
	in.writeDAG(t, "ledger", "Fin")
	in.writeFile(t, "dags/payroll.yaml", "labels:\n  - workspace: Fin\ntimeout_sec: abc\nsteps:\n  - run: echo\n")
	in.writeDAG(t, "returns", "tax")
	in.writeDAG(t, "runbook", "ops")
	runs := filepath.Join(in.root, "data", "dag-runs")
	in.writeRun(t, runs, "ledger", "run_l", []string{"workspace=fin"}, 1)
	payrollRun := in.writeRun(t, runs, "payroll", "run_p", []string{"workspace=fin"}, 1)
	retiredRun := in.writeRun(t, runs, "retired", "run_r", []string{"workspace=fin"}, 1)
	require.NoError(t, newV2Settings(t, in.cfg).incidents.SaveState(ctx, &incident.IncidentState{
		ID: "ledger", ProviderID: "pd", PolicyID: "global", Workspace: "fin", DAGName: "ledger",
		DedupKey: "ledger", Status: incident.IncidentStatusOpen, OpenedAt: time.Now(),
	}))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	records := namespaceregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.NamespacesDir)
	for name, want := range map[string]string{"ledger": "Fin", "payroll": "Fin", "returns": "tax-2", "runbook": ""} {
		real, err := filepath.EvalSymlinks(filepath.Join(in.cfg.Paths.DAGsDir, name+".yaml"))
		require.NoError(t, err)
		owner, err := records.InPlaceOwner(ctx, real)
		require.NoError(t, err)
		assert.Equal(t, want, owner, name)
	}
	dags, err := filepath.EvalSymlinks(in.cfg.Paths.DAGsDir)
	require.NoError(t, err)
	assert.Equal(t, []string{
		filepath.Join(dags, "runbook.yaml") + " (workspace=ops)",
		filepath.Join(dags, "typo.yaml") + " (workspace=nowhere)",
	}, readAttention(t, in, attentionUnsettled))
	for name, run := range map[string]string{"payroll": payrollRun, "retired": retiredRun} {
		assert.DirExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "Fin", "runs", name, "dag-runs",
			"2026", "01", "02", run))
	}
	fin, err := persisfile.NewNamespaceSettings(in.cfg, persisfile.NewServerStores(in.cfg), "Fin")
	require.NoError(t, err)
	incidents, err := fin.IncidentStore()
	require.NoError(t, err)
	_, err = incidents.GetState(ctx, "pd", "ledger")
	assert.NoError(t, err)
}

// samePathOnDisk reports whether a and b name one existing file.
func samePathOnDisk(t *testing.T, a, b string) bool {
	t.Helper()
	ai, err := os.Stat(a)
	require.NoError(t, err)
	bi, err := os.Stat(b)
	require.NoError(t, err)
	return os.SameFile(ai, bi)
}
