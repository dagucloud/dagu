// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A DAG name that DAGs of two namespaces share splits its runs by the
// workspace each run's labels name, as v2 showed them. Each run takes every
// attempt's logs and its queue item along, while a log kept directly in the
// name's directory moves on its own. The rest of the name's state stays in
// the default namespace, which the migration records for the report. The
// state v2 keeps by file name follows each file's namespace, and two files of
// one workspace with one name move that name's state once.
func TestRunSplitsSharedDAGName(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/report.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo billing\n")
	in.writeFile(t, "dags/report-default.yaml", "name: report\nsteps:\n  - run: echo default\n")
	in.writeFile(t, "dags/dup-a.yaml", "name: dup\nlabels:\n  - workspace: billing\nsteps:\n  - run: echo a\n")
	in.writeFile(t, "dags/dup-b.yaml", "name: dup\nlabels:\n  - workspace: billing\nsteps:\n  - run: echo b\n")
	runs := filepath.Join(in.root, "data", "dag-runs")
	billingRun := in.writeRun(t, runs, "report", "run_b", []string{"workspace=billing"}, 2)
	defaultRun := in.writeRun(t, runs, "report", "run_d", nil, 1)
	// A run whose ID ends in another run's ID keeps its own queue item.
	in.writeRun(t, runs, "report", "x_run_b", nil, 1)
	in.writeRun(t, runs, "dup", "run_x", []string{"workspace=billing"}, 1)
	for _, rel := range []string{
		"data/suspend/report.suspend",
		"data/suspend/report-default.suspend",
		"data/suspend/dup-a.suspend",
		"data/suspend/dup-b.suspend",
		"data/queue/report/item_low_20260102_000000_000000000Z_run_b.json",
		"data/queue/report/item_low_20260102_000000_000000000Z_run_d.json",
		"data/queue/report/item_low_20260102_000000_000000000Z_x_run_b.json",
		"data/slot-index/7265706f7274/2026-01-02.jsonl",
	} {
		writeFile(t, filepath.Join(in.root, rel))
	}

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
	runDir := func(namespace, run string) string {
		return filepath.Join(state, namespace, "runs", "report", "dag-runs", "2026", "01", "02", run)
	}
	assert.DirExists(t, runDir("billing", billingRun))
	assert.NoDirExists(t, runDir("default", billingRun))
	assert.DirExists(t, runDir("default", defaultRun))
	for _, attempt := range []string{"a1", "a2"} {
		assert.FileExists(t, filepath.Join(state, "billing", "logs", "report", billingRun, attempt, "run.log"))
	}
	assert.FileExists(t, filepath.Join(state, "billing", "logs", "report", "flat_run_b.log"))
	assert.FileExists(t, filepath.Join(state, "default", "logs", "report", defaultRun, "a1", "run.log"))
	assert.FileExists(t, filepath.Join(state, "default", "logs", "report", "flat_run_d.log"))
	assert.FileExists(t, filepath.Join(state, "billing", "state", "queue", "report", "item_low_20260102_000000_000000000Z_run_b.json"))
	assert.FileExists(t, filepath.Join(state, "default", "state", "queue", "report", "item_low_20260102_000000_000000000Z_run_d.json"))
	assert.FileExists(t, filepath.Join(state, "default", "state", "queue", "report", "item_low_20260102_000000_000000000Z_x_run_b.json"))
	assert.FileExists(t, filepath.Join(state, "default", "state", "slot-index", "7265706f7274", "2026-01-02.jsonl"))
	for _, flag := range []string{"report", "dup-a", "dup-b"} {
		assert.FileExists(t, filepath.Join(state, "billing", "state", "suspend", flag+".suspend"))
	}
	assert.FileExists(t, filepath.Join(state, "default", "state", "suspend", "report-default.suspend"))
	assert.DirExists(t, filepath.Join(state, "billing", "runs", "dup"))

	assert.Equal(t, []string{"report (namespaces billing, default)"}, readAttention(t, in, attentionSharedName))
}

// A workspace DAG takes only the runs labelled with its workspace from a
// run directory it shares with a default DAG: one whose name the run store
// keeps with its own, as report.yaml with report, or one whose file does
// not build. Each run takes its logs and queue item along. The rest of the
// state of a name of its own, as report.yaml, moves with it; that of a name
// the default DAG has too stays.
func TestRunSplitsRunsSharedWithDefault(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]struct{ defaultDAG, billingName, stateTo string }{
		"SharedRunDirectory": {"steps:\n  - run: echo default\n", "report.yaml", "billing"},
		"BrokenDefaultFile":  {"timeout_sec: abc\nsteps:\n  - run: echo default\n", "report", "default"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := newWorkspaceInstall(t)
			in.writeFile(t, "dags/report.yaml", files.defaultDAG)
			in.writeFile(t, "dags/billing-report.yaml", "name: "+files.billingName+
				"\nlabels:\n  - workspace: billing\nsteps:\n  - run: echo billing\n")
			runs := filepath.Join(in.root, "data", "dag-runs")
			billingRun := in.writeRun(t, runs, files.billingName, "run_b", []string{"workspace=billing"}, 1)
			defaultRun := in.writeRun(t, runs, "report", "run_d", nil, 1)
			item := filepath.Join("queue", files.billingName, "item_low_20260102_000000_000000000Z_run_b.json")
			writeFile(t, filepath.Join(in.root, "data", item))
			key := hex.EncodeToString([]byte(files.billingName))
			nameState := []string{
				"slot-index/" + key + "/2026-01-02.jsonl",
				"dag-state/v1/dag/" + key + "/6b.json",
			}
			for _, rel := range nameState {
				writeFile(t, filepath.Join(in.root, "data", rel))
			}

			require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

			state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
			runDir := func(namespace, run string) string {
				return filepath.Join(state, namespace, "runs", "report", "dag-runs", "2026", "01", "02", run)
			}
			assert.DirExists(t, runDir("billing", billingRun))
			assert.DirExists(t, runDir("default", defaultRun))
			assert.NoDirExists(t, runDir("billing", defaultRun))
			assert.FileExists(t, filepath.Join(state, "billing", "logs", files.billingName, billingRun, "a1", "run.log"))
			assert.FileExists(t, filepath.Join(state, "billing", "state", item))
			for _, rel := range nameState {
				assert.FileExists(t, filepath.Join(state, files.stateTo, "state", rel))
			}
		})
	}
}

// A file that does not build, or whose label placed it in no workspace,
// may not be the file its name's runs ran from, so it claims none of them:
// each run moves to the namespace of the workspace its labels name, or stays
// in the default namespace. The rest of the name's state goes with the name's
// only file.
func TestRunSplitsRunsOfUnsureFiles(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/report.yaml", "labels:\n  - workspace: billing\ntimeout_sec: abc\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/audit.yaml", "labels:\n  - workspace: nowhere\nsteps:\n  - run: echo\n")
	runs := filepath.Join(in.root, "data", "dag-runs")
	billingRun := in.writeRun(t, runs, "report", "run_b", []string{"workspace=billing"}, 1)
	conRun := in.writeRun(t, runs, "report", "run_c", []string{"workspace=con"}, 1)
	defaultRun := in.writeRun(t, runs, "report", "run_d", nil, 1)
	auditRun := in.writeRun(t, runs, "audit", "run_a", []string{"workspace=billing"}, 1)
	slots := filepath.Join("slot-index", hex.EncodeToString([]byte("report")), "2026-01-02.jsonl")
	writeFile(t, filepath.Join(in.root, "data", slots))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
	runDir := func(namespace, name, run string) string {
		return filepath.Join(state, namespace, "runs", name, "dag-runs", "2026", "01", "02", run)
	}
	assert.DirExists(t, runDir("billing", "report", billingRun))
	assert.DirExists(t, runDir("con-2", "report", conRun))
	assert.DirExists(t, runDir("default", "report", defaultRun))
	assert.NoDirExists(t, runDir("billing", "report", defaultRun))
	assert.DirExists(t, runDir("billing", "audit", auditRun))
	assert.FileExists(t, filepath.Join(state, "billing", "state", slots))
	assert.Empty(t, readAttention(t, in, attentionSharedName))
	assert.Empty(t, readAttention(t, in, attentionSharedFileName))
}

// v2 showed each run to the users of the workspace that the labels of the
// run's latest attempt name, whatever its DAG file says now. Such a run moves
// to that workspace's namespace with its logs, queue item, and work
// directory, also when its file names another workspace or none, or is gone.
// Any other run goes with its file, or stays in the default namespace without
// one; the report lists those whose label names no workspace. The DAG's other
// state follows its file.
func TestRunPlacesRunsByTheirOwnLabels(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/ledger.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/notes.yaml", "steps:\n  - run: echo\n")
	slots := filepath.Join("slot-index", hex.EncodeToString([]byte("ledger")), "2026-01-02.jsonl")
	writeFile(t, filepath.Join(in.root, "data", slots))
	runs := []labelledRun{
		{name: "ledger", id: "run_c", label: "workspace=con", to: "con-2"},
		{name: "ledger", id: "run_u", to: "billing"},
		{name: "notes", id: "run_b", label: "workspace=billing", to: "billing"},
		{name: "notes", id: "run_g", label: "workspace=gone", to: namespace.DefaultName},
		{name: "notes", id: "run_u", to: namespace.DefaultName},
		{name: "notes", id: "run_r", earlier: "workspace=billing", to: namespace.DefaultName},
		{name: "retired", id: "run_b", label: "workspace=billing", to: "billing"},
		{name: "retired", id: "run_k", label: "workspace=billing", killed: true, to: "billing"},
		{name: "retired", id: "run_g", label: "workspace=gone", to: namespace.DefaultName},
		{name: "retired", id: "run_h", label: "workspace=gone", to: namespace.DefaultName},
		{name: "retired", id: "run_u", to: namespace.DefaultName},
	}
	for i := range runs {
		in.writeLabelledRun(t, &runs[i])
	}

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	for _, run := range runs {
		in.requirePlaced(t, run)
	}
	assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "state", slots))
	assert.Equal(t, []string{"notes (1 run)", "retired (2 runs)"}, readAttention(t, in, attentionUnsettledRun))
}

// A run that moves by its labels takes the directory of its own logs alone,
// also from a log directory that its DAG set inside v2's, where the DAG's
// directory holds the logs of its other runs.
func TestRunMovesOwnLogsFromDAGLogDir(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/ledger.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n")
	ledger := filepath.Join(in.cfg.Paths.LogDir, "team", "ledger")
	runs := in.cfg.Paths.DAGRunsDir
	conRun := in.writeRunIn(t, runs, ledger, "ledger", "run_c", [][]string{{"workspace=con"}})
	billingRun := in.writeRunIn(t, runs, ledger, "ledger", "run_u", [][]string{nil})

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
	log := func(namespace, run string) string {
		return filepath.Join(state, namespace, "logs", "team", "ledger", run, "a1", "run.log")
	}
	assert.FileExists(t, log("con-2", conRun))
	assert.NoFileExists(t, log("con-2", billingRun))
	assert.FileExists(t, log("billing", billingRun))
}

// Files of one name in two namespaces, which recursive discovery finds, keep
// the state v2 keeps by that name in the default namespace, where v2's
// webhook URL of the name keeps reaching a DAG. The suspend flag is copied,
// so the workspace's DAG stays suspended too.
func TestRunKeepsSharedFileNameState(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.DAGDiscovery.Recursive = true
	in.writeFile(t, "dags/a/job.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo billing\n")
	in.writeFile(t, "dags/b/job.yaml", "steps:\n  - run: echo default\n")
	writeFile(t, filepath.Join(in.root, "data", "suspend", "job.suspend"))
	writeFile(t, filepath.Join(in.root, "data", "dag-settings", "job.json"))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
	assert.FileExists(t, filepath.Join(state, "default", "state", "suspend", "job.suspend"))
	assert.FileExists(t, filepath.Join(state, "billing", "state", "suspend", "job.suspend"))
	assert.FileExists(t, filepath.Join(state, "default", "state", "dag-settings", "job.json"))
	billing, err := namespaceregistry.New(in.cfg.Paths.DataDir).Get(context.Background(), "billing")
	require.NoError(t, err)
	assert.NotContains(t, billing.MigratedDAGs, "job")
	assert.Contains(t, readAttention(t, in, attentionSharedFileName), "job (namespaces billing, default)")
}

// A directory that a released version named for two DAGs, or that holds the
// artifacts kept by date, stays with the default namespace.
func TestRunLeavesDirectoriesOfOtherDAGs(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/my.dag.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo a\n")
	in.writeFile(t, "dags/my_dag.yaml", "steps:\n  - run: echo b\n")
	in.writeFile(t, "dags/2026.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo c\n")
	logs := filepath.Join("logs", "my_dag", "dag-run_1", "run.log")
	dated := filepath.Join("data", "artifacts", "2026", "01", "02", "120000_other_0000000000000000", "a.md")
	writeFile(t, filepath.Join(in.root, logs))
	writeFile(t, filepath.Join(in.root, dated))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces", "default")
	assert.FileExists(t, filepath.Join(state, "logs", "my_dag", "dag-run_1", "run.log"))
	assert.FileExists(t, filepath.Join(state, "artifacts", "2026", "01", "02", "120000_other_0000000000000000", "a.md"))
}

// A run of a DAG without a file that moves by its labels takes its own logs
// out of a directory of logs that moves with a DAG of billing: one that a
// released version named for both DAGs, or the one of the DAG of billing, in
// which the run's DAG set its log directory. The rest of the directory goes
// with the DAG of billing.
func TestRunMovesRunLogsOutOfMovingDirectory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// file is the name of the DAG of billing, and gone that of the DAG
		// without a file.
		file, gone string
		// fileLogs and goneLogs are the directories, in v2's log directory,
		// of the logs of the runs of file and of gone.
		fileLogs, goneLogs string
	}{
		{name: "SharedLegacyName", file: "my_dag", gone: "my.dag", fileLogs: "my_dag", goneLogs: "my_dag"},
		{name: "SharedLegacyNameOfFile", file: "my.dag", gone: "my_dag", fileLogs: "my_dag", goneLogs: "my_dag"},
		{name: "DAGLogDir", file: "etl", gone: "etl-load", fileLogs: "etl", goneLogs: filepath.Join("etl", "etl-load")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := newWorkspaceInstall(t)
			in.writeFile(t, "dags/"+tc.file+".yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n")
			runs, logs := in.cfg.Paths.DAGRunsDir, in.cfg.Paths.LogDir
			fileRun := in.writeRunIn(t, runs, filepath.Join(logs, tc.fileLogs), tc.file, "run_b", [][]string{nil})
			goneRun := in.writeRunIn(t, runs, filepath.Join(logs, tc.goneLogs), tc.gone, "run_c", [][]string{{"workspace=con"}})

			require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

			state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
			assert.FileExists(t, filepath.Join(state, "billing", "logs", tc.fileLogs, fileRun, "a1", "run.log"))
			assert.FileExists(t, filepath.Join(state, "billing", "logs", tc.fileLogs, "flat_run_b.log"))
			assert.FileExists(t, filepath.Join(state, "con-2", "logs", tc.goneLogs, goneRun, "a1", "run.log"))
			assert.FileExists(t, filepath.Join(state, "con-2", "logs", tc.goneLogs, "flat_run_c.log"))
		})
	}
}

// A run that took over a step from the run it retried records the log of
// that step, which lies in the other run's directory of logs. The log stays
// with the other run, also when the two runs go to different namespaces and
// the ID of the run that took it over is part of the other run's directory
// name.
func TestRunLeavesLogOfRetriedRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	runs := in.cfg.Paths.DAGRunsDir
	source := in.writeRun(t, runs, "retired", "run_s", []string{"workspace=billing"}, 1)
	step := filepath.Join(in.cfg.Paths.LogDir, "retired", source, "a1", "step.out")
	writeFile(t, step)
	retry := in.writeRun(t, runs, "retired", "run", []string{"workspace=con"}, 1)
	run, err := filedagrun.NewDAGRun(filepath.Join(runs, "retired", "dag-runs", "2026", "01", "02", retry))
	require.NoError(t, err)
	attempt, err := run.LatestAttempt(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: "retired", DAGRunID: "run", Status: ir.Succeeded, Labels: []string{"workspace=con"},
		Nodes: []*ir.Node{{Status: ir.NodeSkipped, SkippedByRetry: true, Stdout: step}},
	}))
	require.NoError(t, attempt.Close(ctx))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	assert.FileExists(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "logs", "retired", source, "a1", "step.out"))
}

// The logs of a workspace DAG that v2 kept on another file system through a
// link stay there: the namespace's directory of logs links beside the default
// namespace's. A link that a killed attempt left leading nowhere is completed
// or made again.
func TestRunKeepsWorkspaceLogsOnLinkedDisk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symbolic links needs a privilege on Windows")
	}
	t.Parallel()
	for _, tc := range []struct {
		name string
		// left returns the target of the link that a killed attempt left as
		// the namespace's directory of logs, or "" for none, from the real
		// path of the disk.
		left func(disk string) string
	}{
		{name: "First", left: func(string) string { return "" }},
		{name: "KilledBeforeTarget", left: func(disk string) string { return filepath.Join(disk, ".namespaces", "billing") }},
		{name: "LeadingNowhere", left: func(disk string) string { return filepath.Join(disk, "gone") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := newWorkspaceInstall(t)
			logs := in.cfg.Paths.LogDir
			disk := filepath.Join(in.root, "disk", "logs")
			require.NoError(t, os.MkdirAll(filepath.Dir(disk), 0o750))
			require.NoError(t, os.Rename(logs, disk))
			writeFile(t, filepath.Join(disk, "admin", "audit", "a.jsonl"))
			require.NoError(t, os.Symlink(disk, logs))
			billing := filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing", "logs")
			real, err := filepath.EvalSymlinks(disk)
			require.NoError(t, err)
			if target := tc.left(real); target != "" {
				require.NoError(t, os.MkdirAll(filepath.Dir(billing), 0o750))
				require.NoError(t, os.Symlink(target, billing))
			}
			m := newStateMigrator(t, in.cfg)
			m.mover.sameFileSystem = otherFileSystem

			require.NoError(t, m.Run(context.Background()))

			assert.FileExists(t, filepath.Join(billing, "invoices", "dag-run_1", "run.log"))
			assert.FileExists(t, filepath.Join(disk, ".namespaces", "billing", "invoices", "dag-run_1", "run.log"),
				"the logs stay on their disk")
		})
	}
}

// readAttention returns the items of the group of kind in the report that
// the migration of in recorded.
func readAttention(t *testing.T, in *workspaceInstall, kind string) []string {
	t.Helper()
	report, found, err := ReadReport(in.cfg)
	require.NoError(t, err)
	require.True(t, found)
	for _, group := range report.Attention {
		if group.Kind == kind {
			return group.Items
		}
	}
	return nil
}

func (in *workspaceInstall) writeFile(t *testing.T, rel, content string) {
	t.Helper()
	path := filepath.Join(in.root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// writeRun records a finished run of the DAG called name, with attempts
// attempts, in the v2 run directory runs, and returns the run's directory
// name. The run's logs lie in v2's log directory in a directory named as the
// run's, each attempt's in a directory of its own there, and its step output
// directly in the name's directory, as an older layout kept it.
func (in *workspaceInstall) writeRun(t *testing.T, runs, name, runID string, labels []string, attempts int) string {
	t.Helper()
	return in.writeRunIn(t, runs, filepath.Join(in.cfg.Paths.LogDir, name), name, runID, slices.Repeat([][]string{labels}, attempts))
}

// writeRunIn records a run as writeRun does, with an attempt of each of
// labels, the labels it recorded, and its logs in dagLogs, the DAG's
// directory of logs.
func (in *workspaceInstall) writeRunIn(t *testing.T, runs, dagLogs, name, runID string, labels [][]string) string {
	t.Helper()
	ctx := context.Background()
	at := persis.NewUTC(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	root := filedagrun.NewDataRoot(runs, name)
	run, err := root.CreateDAGRun(at, runID)
	require.NoError(t, err)
	matches, err := filepath.Glob(filepath.Join(runs, filedagrun.DAGDirName(runs, name), "dag-runs", "2026", "01", "02", filedagrun.DAGRunDirPrefix+"*_"+runID))
	require.NoError(t, err)
	require.Len(t, matches, 1)
	runDir := filepath.Base(matches[0])
	flat := filepath.Join(dagLogs, "flat_"+runID+".log")
	writeFile(t, flat)
	for i := 1; i <= len(labels); i++ {
		attemptAt := persis.NewUTC(at.Add(time.Duration(i) * time.Minute))
		attempt, err := run.CreateAttempt(ctx, attemptAt, nil, "a"+string(rune('0'+i)))
		require.NoError(t, err)
		log := filepath.Join(dagLogs, runDir, "a"+string(rune('0'+i)), "run.log")
		writeFile(t, log)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: name, DAGRunID: runID, Status: ir.Succeeded, Labels: labels[i-1], Log: log,
			Nodes: []*ir.Node{{Stdout: flat}},
		}))
		require.NoError(t, attempt.Close(ctx))
	}
	return runDir
}

// labelledRun is a run of the DAG called name, whose latest attempt with a
// status has the workspace label label, if any, and the namespace that the
// migration places it in. earlier, if set, is the label of an attempt
// before, and killed adds a later attempt that a kill stopped before it
// recorded a status. dir is the name of its directory, which
// writeLabelledRun sets.
type labelledRun struct {
	name, id, earlier, label, to, dir string
	killed                            bool
}

// writeLabelledRun records run in v2's stores, as writeRun does, with a queue
// item and a file in its work directory.
func (in *workspaceInstall) writeLabelledRun(t *testing.T, run *labelledRun) {
	t.Helper()
	labelsOf := func(label string) []string {
		if label == "" {
			return nil
		}
		return []string{label}
	}
	attempts := [][]string{labelsOf(run.label)}
	if run.earlier != "" {
		attempts = [][]string{labelsOf(run.earlier), labelsOf(run.label)}
	}
	runs := in.cfg.Paths.DAGRunsDir
	run.dir = in.writeRunIn(t, runs, filepath.Join(in.cfg.Paths.LogDir, run.name), run.name, run.id, attempts)
	if run.killed {
		dagRun, err := filedagrun.NewDAGRun(filepath.Join(runs, filedagrun.DAGDirName(runs, run.name), "dag-runs", "2026", "01", "02", run.dir))
		require.NoError(t, err)
		_, err = dagRun.CreateAttempt(context.Background(), persis.NewUTC(time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)), nil, "killed")
		require.NoError(t, err)
	}
	writeFile(t, filepath.Join(in.cfg.Paths.QueueDir, run.name, queueItem(run.id)))
	writeFile(t, filepath.Join(filedagrun.RunWorkDir(in.cfg.Paths.DAGRunWorkDir, run.name, run.id), "root", "out.txt"))
}

// writeSplitRuns records, as writeLabelledRun does, a run labelled billing
// of cleanup, a DAG of the default namespace whose directory holds another
// run, and one of retired, a DAG without a file. It returns the runs.
func (in *workspaceInstall) writeSplitRuns(t *testing.T) []labelledRun {
	t.Helper()
	runs := []labelledRun{
		{name: "cleanup", id: "run_b", label: "workspace=billing", to: "billing"},
		{name: "retired", id: "run_b", label: "workspace=billing", to: "billing"},
	}
	for i := range runs {
		in.writeLabelledRun(t, &runs[i])
	}
	return runs
}

// requirePlaced requires run, its log, queue item, and work directory in the
// namespace run.to and in no other.
func (in *workspaceInstall) requirePlaced(t *testing.T, run labelledRun) {
	t.Helper()
	for _, ns := range []string{namespace.DefaultName, "billing", "con-2"} {
		paths, err := in.cfg.NamespacePaths(ns)
		require.NoError(t, err)
		files := []string{
			filepath.Join(paths.DAGRunsDir, run.name, "dag-runs", "2026", "01", "02", run.dir),
			filepath.Join(paths.LogDir, run.name, run.dir, "a1", "run.log"),
			filepath.Join(paths.QueueDir, run.name, queueItem(run.id)),
			filepath.Join(filedagrun.RunWorkDir(paths.DAGRunWorkDir, run.name, run.id), "root", "out.txt"),
		}
		for _, file := range files {
			_, err := os.Stat(file)
			assert.Equal(t, ns == run.to, err == nil, "%s %s in %s", run.name, run.id, file)
		}
	}
}

// queueItem returns the name of the file of the queue item of the run runID.
func queueItem(runID string) string {
	return "item_low_20260102_000000_000000000Z_" + runID + ".json"
}
