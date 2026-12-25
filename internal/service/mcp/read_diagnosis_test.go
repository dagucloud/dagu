// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

type diagnosisFixture struct {
	session *mcpsdk.ClientSession
	runs    *persis.DAGRunRepository
	runsDir string
	clock   time.Time
}

func newDiagnosisFixture(t *testing.T) *diagnosisFixture {
	t.Helper()
	api, runs, runsDir := newRunsAPI(t)
	return &diagnosisFixture{
		session: connectTestClient(t, t.Context(), NewServer(api)),
		runs:    runs,
		runsDir: runsDir,
		clock:   time.Now().Add(-time.Hour),
	}
}

// newRunsAPI returns an API over DAGs and runs that it keeps in a
// temporary directory, with the run repository and its directory.
func newRunsAPI(t *testing.T) (*frontendapi.API, *persis.DAGRunRepository, string) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Paths.DAGsDir = filepath.Join(t.TempDir(), "dags")
	cfg.Paths.DAGRunsDir = filepath.Join(t.TempDir(), "runs")
	cfg.Paths.ProcDir = filepath.Join(t.TempDir(), "proc")
	cfg.Core.SkipExamples = true
	dags, err := persisfile.NewDAGRepository(cfg)
	require.NoError(t, err)
	runs := persisfile.NewDAGRunRepository(cfg)
	procs := persisfile.NewProcRepository(cfg)
	api := frontendapi.New(dags, runs, nil, procs, runtime.NewManager(runs, procs, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil, withDefaultNamespace(t))
	return api, runs, cfg.Paths.DAGRunsDir
}

// write saves status as a new run, newer than the runs written before it. A
// status with a root is saved as a child run under that root.
func (f *diagnosisFixture) write(t *testing.T, status ir.DAGRunStatus) {
	t.Helper()
	ctx := t.Context()
	f.clock = f.clock.Add(time.Second)
	attempt, err := f.runs.CreateAttempt(ctx, &ir.DAG{Name: status.Name}, f.clock, status.DAGRunID,
		persis.DAGRunCreateAttemptOptions{RootDAGRun: status.Root})
	require.NoError(t, err)
	status.AttemptID = attempt.ID()
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
}

// writeUnreadable saves status as a child run, as write does, and then
// damages its status file so that the child cannot be read.
func (f *diagnosisFixture) writeUnreadable(t *testing.T, status ir.DAGRunStatus) {
	t.Helper()
	f.write(t, status)
	var files []string
	require.NoError(t, filepath.WalkDir(f.runsDir, func(path string, entry fs.DirEntry, err error) error {
		// A child run keeps the status file of each attempt under a
		// directory named for its run ID.
		if err == nil && entry.Name() == "status.jsonl" && filepath.Base(filepath.Dir(filepath.Dir(path))) == status.DAGRunID {
			files = append(files, path)
		}
		return err
	}))
	require.Len(t, files, 1)
	require.NoError(t, os.WriteFile(files[0], []byte("not a status\n"), 0o600))
}

func (f *diagnosisFixture) diagnose(t *testing.T, ref ir.DAGRunRef) map[string]any {
	t.Helper()
	result := callTool(t, t.Context(), f.session, toolRead, readInput{Target: readTargetDiagnose, Name: ref.Name, DAGRunID: ref.ID})
	require.False(t, result.IsError, structuredMap(t, result))
	return structuredMap(t, result)["data"].(map[string]any)
}

// diagnosisStep returns a step that started, ended with status, and references
// the given child runs.
func diagnosisStep(name string, status ir.NodeStatus, errText string, children ...ir.DAGRunRef) *ir.Node {
	node := &ir.Node{Step: ir.Step{Name: name}, Status: status, Error: errText, StartedAt: "2026-03-13T10:00:00Z"}
	for _, child := range children {
		node.SubRuns = append(node.SubRuns, ir.SubDAGRun{DAGRunID: child.ID, DAGName: child.Name})
	}
	return node
}

// diagnosisPathOf renders the path of a finding or gap as one
// "dag/run/step" string per hop, with no step part for a hop that ends at a
// run.
func diagnosisPathOf(entry any) []string {
	var hops []string
	for _, hop := range entry.(map[string]any)["path"].([]any) {
		hop := hop.(map[string]any)
		text := fmt.Sprintf("%s/%s", hop["name"], hop["dagRunId"])
		if step, ok := hop["step"]; ok {
			text += "/" + step.(string)
		}
		hops = append(hops, text)
	}
	return hops
}

// A failure in a nested child of a parallel step is reported once, at the
// step that failed, with the path to it from the root. Successful branches
// and the steps that the failure kept from running are left out.
func TestDiagnoseParallelChildren(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	good := ir.NewDAGRunRef("branch", "good")
	bad := ir.NewDAGRunRef("branch", "bad")
	leaf := ir.NewDAGRunRef("task", "leaf")
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, Nodes: []*ir.Node{
		// Parallel items with the same params reference one child twice.
		diagnosisStep("fan-out", ir.NodeFailed, "parallel execution failed: 1 sub dag(s) failed", good, bad, bad),
		diagnosisStep("after", ir.NodeAborted, "upstream failed"),
	}})
	f.write(t, ir.DAGRunStatus{Name: good.Name, DAGRunID: good.ID, Root: root, Parent: root, Status: ir.Succeeded})
	f.write(t, ir.DAGRunStatus{Name: bad.Name, DAGRunID: bad.ID, Root: root, Parent: root, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("call-task", ir.NodeFailed, "child failed", leaf)}})
	f.write(t, ir.DAGRunStatus{Name: leaf.Name, DAGRunID: leaf.ID, Root: root, Parent: bad, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("work", ir.NodeFailed, "exit status 42")}})

	data := f.diagnose(t, root)
	require.Equal(t, map[string]any{
		"name": "pipeline", "dagRunId": "root", "uri": "dagu://runs/pipeline/root", "statusLabel": "failed",
	}, data["root"])
	failures := data["failures"].([]any)
	require.Len(t, failures, 1)
	require.Equal(t, []string{"pipeline/root/fan-out", "branch/bad/call-task", "task/leaf/work"}, diagnosisPathOf(failures[0]))
	failure := failures[0].(map[string]any)
	require.Equal(t, "failed", failure["statusLabel"])
	require.Equal(t, "exit status 42", failure["error"])
	require.Equal(t, "dagu://runs/pipeline/root/sub/leaf/steps/work/logs", failure["logUri"])
	path := failure["path"].([]any)
	require.Equal(t, "dagu://runs/pipeline/root", path[0].(map[string]any)["uri"])
	require.Equal(t, "dagu://runs/pipeline/root/sub/leaf", path[2].(map[string]any)["uri"])
	require.Empty(t, data["aborts"])
	require.Empty(t, data["gaps"])
	require.Equal(t, false, data["truncated"])
}

// A run that failed outside its steps is the finding itself, with its own
// error and its scheduler log.
func TestDiagnoseRunWithoutFailedStep(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	parent := ir.NewDAGRunRef("pipeline", "parent")
	setup := ir.NewDAGRunRef("child", "setup")
	f.write(t, ir.DAGRunStatus{Name: parent.Name, DAGRunID: parent.ID, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("call", ir.NodeFailed, "child failed", setup)}})
	f.write(t, ir.DAGRunStatus{Name: setup.Name, DAGRunID: setup.ID, Root: parent, Parent: parent, Status: ir.Failed,
		Error: "invalid params", Nodes: []*ir.Node{diagnosisStep("work", ir.NodeNotStarted, "")}})
	f.write(t, ir.DAGRunStatus{Name: "pipeline", DAGRunID: "newest", Status: ir.Failed, Error: "dag load failed"})

	failure := f.diagnose(t, parent)["failures"].([]any)[0].(map[string]any)
	require.Equal(t, []string{"pipeline/parent/call", "child/setup"}, diagnosisPathOf(failure))
	require.Equal(t, "invalid params", failure["error"])
	require.Equal(t, "dagu://runs/pipeline/parent/sub/setup/logs", failure["logUri"])

	data := f.diagnose(t, ir.NewDAGRunRef("pipeline", "latest"))
	require.Equal(t, "newest", data["root"].(map[string]any)["dagRunId"])
	failure = data["failures"].([]any)[0].(map[string]any)
	require.Equal(t, []string{"pipeline/newest"}, diagnosisPathOf(failure))
	require.Equal(t, "dag load failed", failure["error"])
	require.Equal(t, "dagu://runs/pipeline/newest/logs", failure["logUri"])
}

// A stop is reported where it ended a running step, through the child runs
// that step started.
func TestDiagnoseStoppedRun(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	child := ir.NewDAGRunRef("child", "c1")
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Aborted, Nodes: []*ir.Node{
		diagnosisStep("work", ir.NodeAborted, "signal: killed"),
		diagnosisStep("call", ir.NodeAborted, "", child),
		diagnosisStep("next", ir.NodeAborted, "upstream aborted"),
	}})
	f.write(t, ir.DAGRunStatus{Name: child.Name, DAGRunID: child.ID, Root: root, Parent: root, Status: ir.Aborted,
		Nodes: []*ir.Node{diagnosisStep("sleep", ir.NodeAborted, "")}})

	data := f.diagnose(t, root)
	require.Empty(t, data["failures"])
	aborts := data["aborts"].([]any)
	require.Len(t, aborts, 2)
	require.Equal(t, []string{"pipeline/root/work"}, diagnosisPathOf(aborts[0]))
	require.Equal(t, "signal: killed", aborts[0].(map[string]any)["error"])
	require.Equal(t, []string{"pipeline/root/call", "child/c1/sleep"}, diagnosisPathOf(aborts[1]))
	require.Equal(t, "aborted", aborts[1].(map[string]any)["statusLabel"])
}

// A failed step is the finding itself when no child run it started failed:
// its children succeeded, even partially, were only queued, could not be
// read, or were aborted by the step's own timeout. Children of a successful
// step are not read.
func TestDiagnoseStepOwnFailure(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	partial := ir.NewDAGRunRef("child", "partial")
	queued := ir.NewDAGRunRef("child", "queued")
	unreadable := ir.NewDAGRunRef("child", "unreadable")
	timedOut := ir.NewDAGRunRef("child", "timed-out")
	enqueue := diagnosisStep("enqueue", ir.NodeFailed, "queue is full", queued)
	enqueue.Step.ExecutorConfig.Type = ir.ExecutorTypeDAGEnqueue
	const timeoutErr = "step timed out after 2s (timeout: 2s): context deadline exceeded"
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, Nodes: []*ir.Node{
		diagnosisStep("prepare", ir.NodeSucceeded, "", ir.NewDAGRunRef("child", "pruned")),
		diagnosisStep("publish", ir.NodeFailed, "action output does not match outputs schema", partial),
		enqueue,
		diagnosisStep("call", ir.NodeFailed, "child failed", unreadable),
		diagnosisStep("deploy", ir.NodeFailed, timeoutErr, timedOut),
	}})
	// The partially succeeded child tolerated its failed step.
	f.write(t, ir.DAGRunStatus{Name: partial.Name, DAGRunID: partial.ID, Root: root, Parent: root, Status: ir.PartiallySucceeded,
		Nodes: []*ir.Node{diagnosisStep("lint", ir.NodeFailed, "exit status 2")}})
	f.write(t, ir.DAGRunStatus{Name: queued.Name, DAGRunID: queued.ID, Root: root, Parent: root, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("work", ir.NodeFailed, "exit status 1")}})
	f.writeUnreadable(t, ir.DAGRunStatus{Name: unreadable.Name, DAGRunID: unreadable.ID, Root: root, Parent: root, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("work", ir.NodeFailed, "exit status 1")}})
	f.write(t, ir.DAGRunStatus{Name: timedOut.Name, DAGRunID: timedOut.ID, Root: root, Parent: root, Status: ir.Aborted,
		Nodes: []*ir.Node{diagnosisStep("sleep", ir.NodeAborted, "context deadline exceeded")}})

	data := f.diagnose(t, root)
	failures := data["failures"].([]any)
	require.Len(t, failures, 4)
	require.Equal(t, []string{"pipeline/root/publish"}, diagnosisPathOf(failures[0]))
	require.Equal(t, "action output does not match outputs schema", failures[0].(map[string]any)["error"])
	require.Equal(t, []string{"pipeline/root/enqueue"}, diagnosisPathOf(failures[1]))
	require.Equal(t, []string{"pipeline/root/call"}, diagnosisPathOf(failures[2]))
	require.Equal(t, []string{"pipeline/root/deploy"}, diagnosisPathOf(failures[3]))
	require.Equal(t, timeoutErr, failures[3].(map[string]any)["error"])
	// The aborted child is still listed, under the step that timed out.
	aborts := data["aborts"].([]any)
	require.Len(t, aborts, 1)
	require.Equal(t, []string{"pipeline/root/deploy", "child/timed-out/sleep"}, diagnosisPathOf(aborts[0]))
	gaps := data["gaps"].([]any)
	require.Len(t, gaps, 1)
	require.Equal(t, []string{"pipeline/root/call"}, diagnosisPathOf(gaps[0]))
	require.Equal(t, "unreadable", gaps[0].(map[string]any)["dagRunId"])
	require.Equal(t, "dagu://runs/pipeline/root/sub/unreadable", gaps[0].(map[string]any)["uri"])
	require.Equal(t, false, data["truncated"])
}

// A stop or timeout that ends a parallel step before all its items start
// leaves child runs with no saved status. They never started, so they are
// not gaps, and the step is still the finding with the error that ended it.
func TestDiagnoseUnstartedChildren(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	started := ir.NewDAGRunRef("child", "started")
	starting := ir.NewDAGRunRef("child", "starting")
	children := []ir.DAGRunRef{started, starting}
	for i := range 25 {
		children = append(children, ir.NewDAGRunRef("child", fmt.Sprintf("unstarted-%d", i)))
	}
	const timeoutErr = "step timed out after 2s (timeout: 2s): context deadline exceeded"
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("fan-out", ir.NodeFailed, timeoutErr, children...)}})
	f.write(t, ir.DAGRunStatus{Name: started.Name, DAGRunID: started.ID, Root: root, Parent: root, Status: ir.Aborted,
		Nodes: []*ir.Node{diagnosisStep("sleep", ir.NodeAborted, "context deadline exceeded")}})
	// The timeout came after this child's attempt was created and before
	// its first status.
	_, err := f.runs.CreateAttempt(t.Context(), &ir.DAG{Name: starting.Name}, f.clock, starting.ID,
		persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)

	data := f.diagnose(t, root)
	failures := data["failures"].([]any)
	require.Len(t, failures, 1)
	require.Equal(t, []string{"pipeline/root/fan-out"}, diagnosisPathOf(failures[0]))
	require.Equal(t, timeoutErr, failures[0].(map[string]any)["error"])
	aborts := data["aborts"].([]any)
	require.Len(t, aborts, 1)
	require.Equal(t, []string{"pipeline/root/fan-out", "child/started/sleep"}, diagnosisPathOf(aborts[0]))
	require.Empty(t, data["gaps"])
	require.Equal(t, false, data["truncated"])
}

// A walk that fills a list stops there and reports the result as truncated,
// without blaming the step whose children it did not finish reading.
func TestDiagnoseLimit(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	var unreadable []ir.DAGRunRef
	for i := range 21 {
		unreadable = append(unreadable, ir.NewDAGRunRef("child", fmt.Sprintf("unreadable-%d", i)))
	}
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		Nodes: []*ir.Node{diagnosisStep("fan-out", ir.NodeFailed, "parallel execution failed", unreadable...)}})
	for _, child := range unreadable {
		f.writeUnreadable(t, ir.DAGRunStatus{Name: child.Name, DAGRunID: child.ID, Root: root, Parent: root, Status: ir.Failed})
	}

	data := f.diagnose(t, root)
	require.Equal(t, true, data["truncated"])
	require.Len(t, data["gaps"], 20)
	require.Empty(t, data["failures"])
}
