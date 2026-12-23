// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/dag"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/require"
)

func TestParallelAttemptRetryScheduling(t *testing.T) {
	for _, mode := range []string{"accepted first", "last sibling first", "automatic retry wins", "stop at acceptance", "stop at dispatch", "between results", "stale at dispatch", "contended stop", "slow admission", "due during dispatch", "preparation failed", "lost result"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			var attemptDir string
			var attempt *filedagrun.Attempt
			if mode == "contended stop" {
				attemptDir = filepath.Join(dir, "a_20260101_000000_000Z_test")
				require.NoError(t, os.Mkdir(attemptDir, 0700))
				var err error
				attempt, err = filedagrun.NewAttempt(filepath.Join(attemptDir, "status.dat"), nil)
				require.NoError(t, err)
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				child := &ir.DAG{Name: "child", YamlData: []byte("name: child\nsteps:\n  - name: work\n    run: echo child\n")}
				fanout := ir.Step{Name: "fanout", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel}, SubDAG: &ir.SubDAG{Name: child.Name}, Parallel: &ir.ParallelConfig{MaxConcurrent: 1, Items: []ir.ParallelItem{{Value: "target"}, {Value: "sibling"}}}}
				dag := &ir.DAG{Name: "root", WorkingDir: dir, Steps: []ir.Step{fanout}, LocalDAGs: map[string]*ir.DAG{"child": child}}
				plan, err := runtime.NewPlan(dag.Steps...)
				require.NoError(t, err)
				children := &delayedChildResults{results: make(chan ir.RunStatus), loseResult: make(chan struct{})}
				ctx = runtime.NewContext(executor.WithSubWorkflowRunner(ctx, children), dag, "root-run", "", runtime.WithRootDAGRun(ir.NewDAGRunRef("root", "root-run")))
				checks := 0
				var runner *runtime.Runner
				runner = runtime.New(&runtime.Config{LogDir: dir, AttemptDir: attemptDir, DAGRunID: "root-run", CheckAttemptStop: func(ctx context.Context) (bool, error) {
					checks++
					if attempt != nil {
						stopped, err := attempt.IsAborting(ctx)
						if checks == 2 {
							short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
							defer cancel()
							return stopped, attempt.Abort(short)
						}
						if stopped {
							runner.RequestStop(plan)
						}
						return stopped, err
					}
					if (mode == "stop at acceptance" && checks == 1) || (mode == "stop at dispatch" && checks == 2) {
						runner.Signal(ctx, plan, syscall.SIGTERM, nil, false)
						return true, nil
					}
					return false, nil
				}})
				done := make(chan error, 1)
				go func() { done <- runner.Run(ctx, plan, nil) }()
				synctest.Wait()
				runs := plan.GetNodeByName("fanout").State().SubRuns
				require.Len(t, runs, 2)
				target, sibling := runs[0].DAGRunID, runs[1].DAGRunID
				unblock := make(chan struct{})
				release := sync.OnceFunc(func() { close(unblock) })
				defer release()
				retry := func(id string) error {
					req := runtime.StepRetryRequest{ParentStep: "fanout", SubRunID: target, FailureID: id, StepName: "work", IncludeDownstream: true, BypassPreconditions: true}
					return runner.RetryChildStep(ctx, plan, req, func(context.Context) bool {
						if mode == "slow admission" || (mode == "due during dispatch" && checks == 1) {
							<-unblock
							return false
						}
						return id == children.attempt
					})
				}
				reply := make(chan error, 1)
				first := ir.RunStatus{Status: ir.Failed, AttemptID: "original"}
				if mode == "between results" || mode == "automatic retry wins" {
					go func() { reply <- retry("original") }()
					synctest.Wait()
					require.Empty(t, reply)
					if mode == "automatic retry wins" {
						first.Status = ir.Queued
						first.PendingStepRetries = []ir.PendingStepRetry{{StepName: "work"}}
					}
				}
				children.results <- first
				synctest.Wait()
				require.Equal(t, []string{target, sibling}, children.started)
				switch mode {
				case "preparation failed", "lost result":
					// Leave the invocation open while the sibling backs off.
					children.results <- ir.RunStatus{Status: ir.Queued, PendingStepRetries: []ir.PendingStepRetry{{StepName: "work", Interval: time.Second}}}
					synctest.Wait()
					if mode == "preparation failed" {
						// A file in place of the temp directory prevents writing the local DAG.
						blocked := filepath.Join(dir, "blocked")
						require.NoError(t, os.WriteFile(blocked, nil, 0600))
						for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
							t.Setenv(key, blocked)
						}
						require.NoError(t, retry("original"))
						synctest.Wait()
						require.Equal(t, []string{target, sibling}, children.started)
						require.NoError(t, os.Remove(blocked))
					}
					require.NoError(t, retry("original"))
					if mode == "lost result" {
						children.loseResult <- struct{}{}
					}
					synctest.Wait()
					require.Equal(t, []string{target, sibling, target}, children.started)
					if mode == "lost result" {
						require.ErrorContains(t, retry("original"), "no matching failed attempt")
					} else {
						children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
					}
					children.results <- ir.RunStatus{Status: ir.Succeeded}
					require.NoError(t, <-done)
					require.Equal(t, []string{target, sibling, target, sibling}, children.started)
					return
				case "slow admission", "due during dispatch":
					if mode == "slow admission" {
						go func() { reply <- retry("original") }()
						synctest.Wait()
						require.ErrorContains(t, retry("original"), "pending")
					} else {
						require.NoError(t, retry("original"))
					}
					children.results <- ir.RunStatus{Status: ir.Queued, PendingStepRetries: []ir.PendingStepRetry{{StepName: "work", Interval: time.Second}}}
					synctest.Wait()
					time.Sleep(2 * time.Second)
					synctest.Wait()
					if mode == "due during dispatch" {
						release()
						synctest.Wait()
					}
					require.Equal(t, []string{target, sibling, sibling}, children.started)
					release()
					if mode == "slow admission" {
						require.Error(t, <-reply)
					}
					children.results <- ir.RunStatus{Status: ir.Succeeded}
					require.Error(t, <-done)
					require.Equal(t, 1, children.peak)
					return
				case "last sibling first":
					children.results <- ir.RunStatus{Status: ir.Succeeded}
					require.Error(t, <-done)
					require.Error(t, retry("original"))
					require.Equal(t, ir.Failed, runner.Status(ctx, plan))
					return
				case "automatic retry wins":
					require.ErrorContains(t, <-reply, "attempt pending")
				case "between results":
					require.NoError(t, <-reply)
				case "stop at acceptance":
					require.Error(t, retry("original"))
				default:
					require.Error(t, retry("stale"))
					require.NoError(t, retry("original"))
					require.Error(t, retry("original"))
				}
				if mode == "stale at dispatch" {
					children.attempt = "replacement"
					children.results <- ir.RunStatus{Status: ir.Succeeded}
					require.Error(t, <-done)
					require.Equal(t, ir.Failed, runner.Status(ctx, plan))
					require.Equal(t, []string{target, sibling}, children.started)
					return
				}
				if mode != "stop at acceptance" {
					children.results <- ir.RunStatus{Status: ir.Succeeded}
				}
				if mode == "contended stop" {
					synctest.Wait()
					time.Sleep(30 * time.Millisecond)
				}
				synctest.Wait()
				if mode == "stop at acceptance" || mode == "stop at dispatch" || mode == "contended stop" {
					require.Equal(t, []string{target, sibling}, children.started)
					require.NotEmpty(t, done)
					require.Equal(t, ir.Aborted, runner.Status(ctx, plan))
					return
				}
				require.Equal(t, []string{target, sibling, target}, children.started)
				require.Equal(t, 1, children.peak)
				require.Equal(t, "work", children.request.StepName)
				if mode == "automatic retry wins" {
					require.False(t, children.request.IncludeDownstream)
					require.Zero(t, checks)
				} else {
					require.True(t, children.request.IncludeDownstream)
					require.True(t, children.request.BypassPreconditions)
					require.ErrorContains(t, retry("original"), "is running")
					require.Equal(t, 3, checks)
				}
				children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
				require.NoError(t, <-done)
				require.Equal(t, ir.Succeeded, runner.Status(ctx, plan))
				t.Logf("starts=%v peak=%d status=succeeded", children.started, children.peak)
			})
		})
	}
}

type delayedChildResults struct {
	retryRecorder
	results      chan ir.RunStatus
	started      []string
	active, peak int
	request      executor.SubWorkflowRetryRequest
	attempt      string
	loseResult   chan struct{}
}

func (r *delayedChildResults) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	r.started = append(r.started, req.RunID)
	r.active++
	r.peak = max(r.peak, r.active)
	defer func() { r.active-- }()
	select {
	case <-r.loseResult:
		return nil, syscall.EIO
	case result := <-r.results:
		if result.AttemptID != "" {
			r.attempt = result.AttemptID
		}
		result.DAGRunID = req.RunID
		return &result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *delayedChildResults) Retry(ctx context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	r.request = req
	return r.Run(ctx, req.SubWorkflowRequest)
}

func TestParallelRetryPathReusesSiblings(t *testing.T) {
	child := &ir.DAG{
		Name:     "child",
		YamlData: []byte("name: child\nsteps:\n  - name: target\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "target"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	runner := &retryRecorder{}
	baseCtx := executor.WithSubWorkflowRunner(context.Background(), runner)
	rootRef := ir.NewDAGRunRef(parent.Name, "root-run")
	path := dagrun.RetryPath{
		Step: "target",
		Hops: []dagrun.RetryHop{{
			Step:  "parallel-child",
			RunID: "child-selected",
		}},
	}
	ctx := runtime.NewContext(
		baseCtx,
		parent,
		rootRef.ID,
		"",
		runtime.WithRootDAGRun(rootRef),
		runtime.WithRetryPath(path),
		runtime.WithBypassPreconditions(true),
	)
	step := ir.Step{
		Name:           "parallel-child",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Parallel:       &ir.ParallelConfig{MaxConcurrent: 2},
	}

	impl, err := executor.NewExecutor(ctx, step)
	require.NoError(t, err)
	parallel := impl.(executor.ParallelExecutor)
	parallel.SetParamsList([]executor.RunParams{
		{RunID: "child-succeeded", DAGName: child.Name, Params: "ITEM=one"},
		{RunID: "child-selected", DAGName: child.Name, Params: "ITEM=two"},
	})
	require.NoError(t, impl.Run(ctx))

	runRequests, retryRequests := runner.requests()
	require.Len(t, runRequests, 1)
	require.Equal(t, "child-succeeded", runRequests[0].RunID)
	require.True(t, runRequests[0].Reuse)
	require.Len(t, retryRequests, 1)
	require.Equal(t, "child-selected", retryRequests[0].RunID)
	require.Equal(t, "target", retryRequests[0].StepName)
	require.Equal(t, "target", retryRequests[0].RetryPath.Step)
	require.True(t, retryRequests[0].BypassPreconditions)
}

// A targeted retry of one node of a step with nodes reruns that node even when
// a node before it failed, since fail-fast stops only nodes that never
// started.
func TestNodesRetryPathRunsTargetAfterFailedSibling(t *testing.T) {
	child := &ir.DAG{
		Name:         "deploy-one",
		NodeRequired: true,
		YamlData:     []byte("name: deploy-one\nnode: required\nsteps:\n  - name: target\n    action: noop\n"),
		Steps:        []ir.Step{{Name: "target"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	runner := &retryRecorder{failed: map[string]bool{"run-web01": true}}
	rootRef := ir.NewDAGRunRef(parent.Name, "root-run")
	ctx := runtime.NewContext(
		executor.WithSubWorkflowRunner(context.Background(), runner),
		parent,
		rootRef.ID,
		"",
		runtime.WithRootDAGRun(rootRef),
		runtime.WithRetryPath(dagrun.RetryPath{
			Step: "target",
			Hops: []dagrun.RetryHop{{Step: "deploy", RunID: "run-web03"}},
		}),
	)
	step := ir.Step{
		Name:           "deploy",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeNodes},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Nodes:          &ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
	}

	impl, err := executor.NewExecutor(ctx, step)
	require.NoError(t, err)
	var matched []executor.NodeRun
	for _, node := range []string{"web01", "web02", "web03"} {
		matched = append(matched, executor.NodeRun{Node: node, Run: executor.RunParams{RunID: "run-" + node, DAGName: child.Name, Node: node}})
	}
	impl.(executor.NodesExecutor).SetNodes(matched)
	require.Error(t, impl.Run(ctx), "the reused failure of web01 still fails the step")

	runRequests, retryRequests := runner.requests()
	require.Len(t, runRequests, 2)
	require.Len(t, retryRequests, 1)
	require.Equal(t, "run-web03", retryRequests[0].RunID)
	require.Equal(t, "web03", retryRequests[0].Node)
}

// retriedNodesStep returns a step with nodes over deploy-one, the context of
// its run, and the runner that records the child runs it asks for.
func retriedNodesStep(t *testing.T, runner *retryRecorder, matched []executor.NodeRun) (executor.Executor, context.Context) {
	t.Helper()

	child := &ir.DAG{
		Name:         "deploy-one",
		NodeRequired: true,
		YamlData:     []byte("name: deploy-one\nnode: required\nsteps:\n  - name: target\n    action: noop\n"),
		Steps:        []ir.Step{{Name: "target"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	rootRef := ir.NewDAGRunRef(parent.Name, "root-run")
	ctx := runtime.NewContext(
		executor.WithSubWorkflowRunner(context.Background(), runner),
		parent,
		rootRef.ID,
		"",
		runtime.WithRootDAGRun(rootRef),
	)
	step := ir.Step{
		Name:           "deploy",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeNodes},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Nodes:          &ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
	}
	impl, err := executor.NewExecutor(ctx, step)
	require.NoError(t, err)
	for i := range matched {
		matched[i].Run.DAGName = child.Name
	}
	impl.(executor.NodesExecutor).SetNodes(matched)
	return impl, ctx
}

// A retried step with nodes keeps the result of a node whose child run
// succeeded and does not run a removed node. A node that fails again stops
// the nodes that never started, but not one whose result the step keeps.
func TestNodesRetryKeepsSucceededNodes(t *testing.T) {
	runner := &retryRecorder{failed: map[string]bool{"run-web02": true}}
	impl, ctx := retriedNodesStep(t, runner, []executor.NodeRun{
		{Node: "web01", Removed: true, Run: executor.RunParams{RunID: "run-web01"}},
		{Node: "web02", Run: executor.RunParams{RunID: "run-web02"}},
		{Node: "web03", Reuse: true, Run: executor.RunParams{RunID: "run-web03"}},
		{Node: "web04", Run: executor.RunParams{RunID: "run-web04"}},
	})
	var out bytes.Buffer
	impl.SetStdout(&out)
	require.Error(t, impl.Run(ctx), "web02 failed again")

	runRequests, retryRequests := runner.requests()
	require.Empty(t, retryRequests)
	reused := map[string]bool{}
	for _, req := range runRequests {
		reused[req.RunID] = req.Reuse
	}
	require.Equal(t, map[string]bool{"run-web02": false, "run-web03": true}, reused)

	var aggregate struct {
		Summary struct{ Total, Succeeded, Failed int } `json:"summary"`
		Results []struct{ Node, Status string }        `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &aggregate))
	var statuses []string
	for _, result := range aggregate.Results {
		statuses = append(statuses, result.Node+"="+result.Status)
	}
	require.Equal(t, []string{"web01=removed", "web02=failed", "web03=succeeded", "web04=not_started"}, statuses)
	require.Equal(t, 4, aggregate.Summary.Total)
	require.Equal(t, 1, aggregate.Summary.Succeeded)
	require.Equal(t, 1, aggregate.Summary.Failed)
}

// A removed node does not fail the step.
func TestNodesRetryRemovedNodeSucceeds(t *testing.T) {
	runner := &retryRecorder{}
	impl, ctx := retriedNodesStep(t, runner, []executor.NodeRun{
		{Node: "web01", Run: executor.RunParams{RunID: "run-web01"}},
		{Node: "web02", Removed: true, Run: executor.RunParams{RunID: "run-web02"}},
	})
	require.NoError(t, impl.Run(ctx))
	status, err := impl.(executor.NodeStatusDeterminer).DetermineNodeStatus()
	require.NoError(t, err)
	require.Equal(t, ir.NodeSucceeded, status)
	require.Equal(t, []ir.NodeStatusDetail{
		{Label: "web01", Status: ir.NodeSucceeded},
		{Label: "web02", Status: ir.NodeSkipped},
	}, impl.(executor.StatusDetailsProvider).GetStatusDetails())
}

// A path that ends at a parallel child run continues that run as a plain
// attempt and reuses its siblings, so waiting siblings keep the step waiting.
func TestParallelRetryPathResumesLeaf(t *testing.T) {
	child := &ir.DAG{
		Name:     "child",
		YamlData: []byte("name: child\nsteps:\n  - name: gate\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "gate"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	runner := &retryRecorder{}
	rootRef := ir.NewDAGRunRef(parent.Name, "root-run")
	ctx := runtime.NewContext(
		executor.WithSubWorkflowRunner(context.Background(), runner),
		parent,
		rootRef.ID,
		"",
		runtime.WithRootDAGRun(rootRef),
		runtime.WithRetryPath(dagrun.RetryPath{
			Hops: []dagrun.RetryHop{{Step: "parallel-child", RunID: "child-approved"}},
			Leaf: dagrun.RetryLeafResume,
		}),
	)
	step := ir.Step{
		Name:           "parallel-child",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Parallel:       &ir.ParallelConfig{MaxConcurrent: 2},
	}

	impl, err := executor.NewExecutor(ctx, step)
	require.NoError(t, err)
	impl.(executor.ParallelExecutor).SetParamsList([]executor.RunParams{
		{RunID: "child-waiting", DAGName: child.Name, Params: "ITEM=one"},
		{RunID: "child-approved", DAGName: child.Name, Params: "ITEM=two"},
	})
	require.NoError(t, impl.Run(ctx))

	runRequests, retryRequests := runner.requests()
	require.Empty(t, retryRequests)
	require.Len(t, runRequests, 2)
	reused := make(map[string]bool, len(runRequests))
	for _, req := range runRequests {
		reused[req.RunID] = req.Reuse
		require.Empty(t, req.RetryPath.Hops)
	}
	require.Equal(t, map[string]bool{"child-waiting": true, "child-approved": false}, reused)
}

// A path that ends at a called child run either continues that run or takes
// its persisted result, and never retries a step in it.
func TestSubDAGRetryPathLeaf(t *testing.T) {
	for leaf, wantReuse := range map[dagrun.RetryLeaf]bool{
		dagrun.RetryLeafResume: false,
		dagrun.RetryLeafReuse:  true,
	} {
		t.Run(string(leaf), func(t *testing.T) {
			child := &ir.DAG{
				Name:     "child",
				YamlData: []byte("name: child\nsteps:\n  - name: gate\n    run: echo child\n"),
				Steps:    []ir.Step{{Name: "gate"}},
			}
			parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
			runner := &retryRecorder{}
			rootRef := ir.NewDAGRunRef(parent.Name, "root-run")
			ctx := runtime.NewContext(
				executor.WithSubWorkflowRunner(context.Background(), runner),
				parent,
				rootRef.ID,
				"",
				runtime.WithRootDAGRun(rootRef),
				runtime.WithRetryPath(dagrun.RetryPath{
					Hops: []dagrun.RetryHop{{Step: "run-child", RunID: "child-run"}},
					Leaf: leaf,
				}),
			)
			step := ir.Step{
				Name:           "run-child",
				ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeDAG},
				SubDAG:         &ir.SubDAG{Name: child.Name},
			}

			impl, err := executor.NewExecutor(ctx, step)
			require.NoError(t, err)
			impl.(executor.DAGExecutor).SetParams(executor.RunParams{RunID: "child-run", DAGName: child.Name})
			require.NoError(t, impl.Run(ctx))

			runRequests, retryRequests := runner.requests()
			require.Empty(t, retryRequests)
			require.Len(t, runRequests, 1)
			require.Equal(t, "child-run", runRequests[0].RunID)
			require.Equal(t, wantReuse, runRequests[0].Reuse)
		})
	}
}

// TestSubDAGRetryPathRejectsUnknownTarget asserts that a retry aimed at a child
// DAG run the step does not produce fails instead of starting a fresh child run.
func TestSubDAGRetryPathRejectsUnknownTarget(t *testing.T) {
	child := &ir.DAG{
		Name:     "child",
		YamlData: []byte("name: child\nsteps:\n  - name: target\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "target"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	runner := &retryRecorder{}
	baseCtx := executor.WithSubWorkflowRunner(context.Background(), runner)
	rootRef := ir.NewDAGRunRef(parent.Name, "root-run")
	ctx := runtime.NewContext(
		baseCtx,
		parent,
		rootRef.ID,
		"",
		runtime.WithRootDAGRun(rootRef),
		runtime.WithRetryPath(dagrun.RetryPath{
			Step: "target",
			Hops: []dagrun.RetryHop{{Step: "run-child", RunID: "child-stale"}},
		}),
	)
	step := ir.Step{
		Name:           "run-child",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeDAG},
		SubDAG:         &ir.SubDAG{Name: child.Name},
	}

	impl, err := executor.NewExecutor(ctx, step)
	require.NoError(t, err)
	impl.(executor.DAGExecutor).SetParams(executor.RunParams{
		RunID:   "child-rebuilt",
		DAGName: child.Name,
	})

	err = impl.Run(ctx)
	require.ErrorContains(t, err, "target child DAG run child-stale is not present in step run-child")

	runRequests, retryRequests := runner.requests()
	require.Empty(t, runRequests)
	require.Empty(t, retryRequests)
}

// A child run in progress goes on after its DAG is disabled: one that an
// approval resumes, and one that waits above the run an approval or a rejection
// resolved. A new child run, and a retry of one that ended, is refused.
func TestDisabledChildRun(t *testing.T) {
	t.Parallel()

	child := &ir.DAG{
		Name:     "child",
		Disabled: true,
		YamlData: []byte("name: child\ndisabled: true\nsteps:\n  - name: gate\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "gate"}},
	}
	called := dagrun.RetryHop{Step: "run-child", RunID: "child-run"}
	below := dagrun.RetryHop{Step: "run-grandchild", RunID: "grandchild-run"}
	for _, tc := range []struct {
		name        string
		path        dagrun.RetryPath
		retried     bool
		runs        int
		retries     int
		wantRefused bool
	}{
		{name: "New", wantRefused: true},
		{name: "StepRetry", path: dagrun.RetryPath{Hops: []dagrun.RetryHop{called}, Step: "gate"}, wantRefused: true},
		{name: "Resume", path: dagrun.RetryPath{Hops: []dagrun.RetryHop{called}, Leaf: dagrun.RetryLeafResume}, runs: 1},
		{name: "ResumeBelow", path: dagrun.RetryPath{Hops: []dagrun.RetryHop{called, below}, Leaf: dagrun.RetryLeafResume}, retries: 1},
		{name: "RejectBelow", path: dagrun.RetryPath{Hops: []dagrun.RetryHop{called, below}, Leaf: dagrun.RetryLeafReuse}, retries: 1},
		{name: "RetryAfterResume", path: dagrun.RetryPath{Hops: []dagrun.RetryHop{called}, Leaf: dagrun.RetryLeafResume}, retried: true, wantRefused: true},
	} {
		for _, executorType := range []string{ir.ExecutorTypeDAG, ir.ExecutorTypeParallel} {
			t.Run(tc.name+"/"+executorType, func(t *testing.T) {
				t.Parallel()

				runner := &retryRecorder{}
				root := ir.NewDAGRunRef("root", "root-run")
				ctx := runtime.NewContext(
					executor.WithSubWorkflowRunner(context.Background(), runner),
					&ir.DAG{Name: root.Name},
					root.ID,
					"",
					runtime.WithRootDAGRun(root),
					runtime.WithDAGLoader(dagsByName{child.Name: child}),
					runtime.WithRetryPath(tc.path),
				)
				impl, err := executor.NewExecutor(ctx, ir.Step{
					Name:           called.Step,
					ExecutorConfig: ir.ExecutorConfig{Type: executorType},
					SubDAG:         &ir.SubDAG{Name: child.Name},
				})
				require.NoError(t, err)
				params := executor.RunParams{RunID: called.RunID, DAGName: child.Name, Retried: tc.retried}
				if parallel, ok := impl.(executor.ParallelExecutor); ok {
					parallel.SetParamsList([]executor.RunParams{params})
				} else {
					impl.(executor.DAGExecutor).SetParams(params)
				}

				err = impl.Run(ctx)
				if tc.wantRefused {
					require.ErrorContains(t, err, ir.ErrDAGDisabled.Error())
				} else {
					require.NoError(t, err)
				}
				runs, retries := runner.requests()
				require.Len(t, runs, tc.runs)
				require.Len(t, retries, tc.retries)
			})
		}
	}
}

// A parallel step retries a failed step of its child run itself. The retry
// belongs to the run an approval resumed, so it starts although the DAG was
// disabled while the run waited.
func TestParallelStepRetryOfResumedDisabledChild(t *testing.T) {
	t.Parallel()

	child := &ir.DAG{
		Name:     "child",
		Disabled: true,
		YamlData: []byte("name: child\ndisabled: true\nsteps:\n  - name: flaky\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "flaky"}},
	}
	runner := &retryRecorder{pendingStep: "flaky"}
	root := ir.NewDAGRunRef("root", "root-run")
	ctx := runtime.NewContext(
		executor.WithSubWorkflowRunner(context.Background(), runner),
		&ir.DAG{Name: root.Name},
		root.ID,
		"",
		runtime.WithRootDAGRun(root),
		runtime.WithDAGLoader(dagsByName{child.Name: child}),
		runtime.WithRetryPath(dagrun.RetryPath{
			Hops: []dagrun.RetryHop{{Step: "run-child", RunID: "child-run"}},
			Leaf: dagrun.RetryLeafResume,
		}),
	)
	impl, err := executor.NewExecutor(ctx, ir.Step{
		Name:           "run-child",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: child.Name},
	})
	require.NoError(t, err)
	impl.(executor.ParallelExecutor).SetParamsList([]executor.RunParams{{RunID: "child-run", DAGName: child.Name}})

	require.NoError(t, impl.Run(ctx))
	_, retries := runner.requests()
	require.Len(t, retries, 1)
	require.Equal(t, "flaky", retries[0].StepName)
}

// A retry can leave steps of a child run aborted, and the child run is then
// incomplete. The step that called it is aborted too: as a failure, it would
// start an automatic retry that nobody asked for. A child run that was stopped,
// or that failed beside it, still fails the step, and one that waits keeps the
// step waiting.
func TestIncompleteChildRun(t *testing.T) {
	t.Parallel()

	incomplete := ir.RunStatus{Status: ir.Aborted, Incomplete: true}
	child := &ir.DAG{
		Name:     "child",
		YamlData: []byte("name: child\nsteps:\n  - name: target\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "target"}},
	}
	stepRetry := dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "run-child", RunID: "one"}}, Step: "target"}
	resume := dagrun.RetryPath{Hops: stepRetry.Hops, Leaf: dagrun.RetryLeafResume}
	for _, tc := range []struct {
		name         string
		executorType string
		path         dagrun.RetryPath
		ends         map[string]ir.RunStatus
		want         ir.NodeStatus
	}{
		{"StepRetry", ir.ExecutorTypeDAG, stepRetry, map[string]ir.RunStatus{"one": incomplete}, ir.NodeAborted},
		{"Stopped", ir.ExecutorTypeDAG, stepRetry, map[string]ir.RunStatus{"one": {Status: ir.Aborted}}, ir.NodeFailed},
		{"ParallelStepRetry", ir.ExecutorTypeParallel, stepRetry, map[string]ir.RunStatus{"one": incomplete}, ir.NodeAborted},
		{"ParallelStopped", ir.ExecutorTypeParallel, stepRetry, map[string]ir.RunStatus{"one": {Status: ir.Aborted}}, ir.NodeFailed},
		{"ParallelFailedSibling", ir.ExecutorTypeParallel, stepRetry, map[string]ir.RunStatus{"one": incomplete, "two": {Status: ir.Failed}}, ir.NodeFailed},
		{"ParallelWaitingSibling", ir.ExecutorTypeParallel, stepRetry, map[string]ir.RunStatus{"one": incomplete, "two": {Status: ir.Waiting}}, ir.NodeWaiting},
		{"ParallelResumeBesideIncomplete", ir.ExecutorTypeParallel, resume, map[string]ir.RunStatus{"two": incomplete}, ir.NodeAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := ir.NewDAGRunRef("root", "root-run")
			ctx := runtime.NewContext(
				executor.WithSubWorkflowRunner(context.Background(), &retryRecorder{ends: tc.ends}),
				&ir.DAG{Name: root.Name},
				root.ID,
				"",
				runtime.WithRootDAGRun(root),
				runtime.WithDAGLoader(dagsByName{child.Name: child}),
				runtime.WithRetryPath(tc.path),
			)
			impl, err := executor.NewExecutor(ctx, ir.Step{
				Name:           "run-child",
				ExecutorConfig: ir.ExecutorConfig{Type: tc.executorType},
				SubDAG:         &ir.SubDAG{Name: child.Name},
			})
			require.NoError(t, err)
			one, two := executor.RunParams{RunID: "one", DAGName: child.Name}, executor.RunParams{RunID: "two", DAGName: child.Name}
			if parallel, ok := impl.(executor.ParallelExecutor); ok {
				parallel.SetParamsList([]executor.RunParams{one, two})
			} else {
				impl.(executor.DAGExecutor).SetParams(one)
			}
			runErr := impl.Run(ctx)

			status, statusErr := impl.(executor.NodeStatusDeterminer).DetermineNodeStatus()
			require.Equal(t, tc.want, status)
			if tc.want == ir.NodeFailed {
				require.Error(t, statusErr)
				return
			}
			require.NoError(t, statusErr)
			if tc.want == ir.NodeWaiting {
				require.NoError(t, runErr, "an error would fail the waiting step")
			}
		})
	}
}

type retryRecorder struct {
	mu      sync.Mutex
	runs    []executor.SubWorkflowRequest
	retries []executor.SubWorkflowRetryRequest
	// failed names the runs whose reused results failed.
	failed map[string]bool
	// unsettled names the failed runs whose failure is unsettled.
	unsettled map[string]bool
	// pendingStep names the step each run request leaves to its parent to retry.
	pendingStep string
	// ends gives the Status and Incomplete of a run by its ID. A run it does not
	// name succeeds.
	ends map[string]ir.RunStatus
}

func (r *retryRecorder) ShouldRun(context.Context, executor.SubWorkflowRequest) bool {
	return true
}

func (r *retryRecorder) Run(_ context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	r.mu.Lock()
	r.runs = append(r.runs, req)
	r.mu.Unlock()
	status := ir.Succeeded
	if r.failed[req.RunID] {
		status = ir.Failed
	}
	result := &ir.RunStatus{
		Name: req.DAG.Name, DAGRunID: req.RunID, Params: req.Params, Status: status,
		Unsettled: r.unsettled[req.RunID],
	}
	if r.pendingStep != "" {
		result.Status = ir.Queued
		result.PendingStepRetries = []ir.PendingStepRetry{{StepName: r.pendingStep}}
	}
	return r.withEnd(result), nil
}

func (r *retryRecorder) Retry(_ context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	r.mu.Lock()
	r.retries = append(r.retries, req)
	r.mu.Unlock()
	return r.withEnd(&ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Params: req.Params, Status: ir.Succeeded}), nil
}

func (r *retryRecorder) withEnd(result *ir.RunStatus) *ir.RunStatus {
	if end, ok := r.ends[result.DAGRunID]; ok {
		result.Status, result.Incomplete = end.Status, end.Incomplete
	}
	return result
}

func (*retryRecorder) Cancel(context.Context, executor.SubWorkflowCancelRequest) error {
	return nil
}

func (r *retryRecorder) requests() ([]executor.SubWorkflowRequest, []executor.SubWorkflowRetryRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]executor.SubWorkflowRequest(nil), r.runs...), append([]executor.SubWorkflowRetryRequest(nil), r.retries...)
}
