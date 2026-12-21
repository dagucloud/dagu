// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag_test

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/dag"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/require"
)

// The worker publishes each terminal attempt before the parent receives its result.
func TestParallelLiveRetryBetweenResults(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		child := &ir.DAG{Name: "child", YamlData: []byte("name: child\nsteps:\n  - name: work\n    run: echo child\n")}
		parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
		runner := &delayedChildResults{results: make(chan ir.Status)}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		parentRef := ir.NewDAGRunRef(parent.Name, "root-run")
		ctx = runtime.NewContext(executor.WithSubWorkflowRunner(ctx, runner), parent, parentRef.ID, "",
			runtime.WithRootDAGRun(parentRef))
		impl, err := executor.NewExecutor(ctx, ir.Step{
			Name:           "fanout",
			ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
			SubDAG:         &ir.SubDAG{Name: child.Name},
		})
		require.NoError(t, err)
		impl.(executor.ParallelExecutor).SetParamsList([]executor.RunParams{{RunID: "child-run", DAGName: child.Name}})
		live := impl.(interface {
			RetryLiveChild(context.Context, dagrun.LiveRetryDelivery) error
		})
		done := make(chan error, 1)
		go func() { done <- impl.Run(ctx) }()

		var owners dagrun.LiveRetryRegistry
		defer owners.Register(ctx, parentRef, parentRef, "owner", live.RetryLiveChild)()
		accepted := 0
		confirm := make(chan struct{})
		submit := func(req dagrun.LiveRetry) chan error {
			delivery := dagrun.LiveRetryDelivery{
				Request: req,
				Accept: func(context.Context) error {
					accepted++
					return nil
				},
			}
			reply := make(chan error, 1)
			go func() {
				err := owners.Deliver(ctx, delivery)
				if err == nil {
					<-confirm
				}
				reply <- err
			}()
			synctest.Wait()
			return reply
		}

		req := dagrun.LiveRetry{
			Root: parentRef, Owner: parentRef, OwnerAttempt: "owner",
			ChildAttempt: "original", TargetAttempt: "original",
			Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "fanout", RunID: "child-run"}}, Step: "work"},
		}
		first := submit(req)
		require.Empty(t, first)
		runner.results <- ir.Failed
		synctest.Wait()
		require.Empty(t, first)
		stale := submit(req)
		blocked := len(stale) == 0
		close(confirm)
		require.False(t, blocked, "confirmation blocked the parallel executor")
		require.NoError(t, <-first)
		require.ErrorContains(t, <-stale, "child DAG-run child-run is running")

		// A different leaf does not mean the immediate child finished.
		req.Path.Hops = append(req.Path.Hops, dagrun.RetryHop{Step: "nested", RunID: "leaf-run"})
		req.TargetAttempt = "leaf"
		stale = submit(req)
		require.NotEmpty(t, stale)
		require.ErrorContains(t, <-stale, "direct")
		req.Path.Hops = req.Path.Hops[:1]
		req.TargetAttempt = "retried"

		req.ChildAttempt = "retried"
		next := submit(req)
		require.Empty(t, next)
		require.Equal(t, 1, accepted)
		runner.results <- ir.Failed
		require.NoError(t, <-next)
		require.Equal(t, 2, accepted)
		runner.results <- ir.Succeeded
		require.NoError(t, <-done)
	})
}

func TestParallelLiveRetryScheduling(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		name := "slow authorization"
		if automatic {
			name = "automatic retry wins"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				child := &ir.DAG{Name: "child", YamlData: []byte("name: child\nsteps:\n  - name: work\n    run: echo child\n")}
				other := &ir.DAG{Name: "other", YamlData: []byte("name: other\nsteps:\n  - name: work\n    run: echo other\n")}
				fanout := ir.Step{Name: "fanout", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel}, SubDAG: &ir.SubDAG{Name: child.Name}, Parallel: &ir.ParallelConfig{MaxConcurrent: 1, Items: []ir.ParallelItem{{Value: "target"}, {Value: "sibling"}, {Value: "next"}}}}
				branch := ir.Step{Name: "branch", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel}, SubDAG: &ir.SubDAG{Name: other.Name}, Parallel: &ir.ParallelConfig{Items: []ir.ParallelItem{{Value: "branch"}}}}
				join := branch
				join.Name, join.Depends = "join", []string{"branch"}
				dag := &ir.DAG{Name: "root", WorkingDir: dir, Steps: []ir.Step{fanout, branch, join}, LocalDAGs: map[string]*ir.DAG{"child": child, "other": other}}
				plan, err := runtime.NewPlan(dag.Steps...)
				require.NoError(t, err)
				children := &delayedChildResults{results: make(chan ir.Status, 3), other: make(chan ir.Status, 2), automatic: automatic}
				ctx = runtime.NewContext(executor.WithSubWorkflowRunner(ctx, children), dag, "root-run", "", runtime.WithRootDAGRun(ir.NewDAGRunRef("root", "root-run")))
				runner := runtime.New(&runtime.Config{LogDir: dir, DAGRunID: "root-run"})
				done := make(chan error, 1)
				go func() { done <- runner.Run(ctx, plan, nil) }()
				synctest.Wait()
				runs := plan.GetNodeByName("fanout").State().SubRuns
				require.Len(t, runs, 3)
				authorizing := make(chan struct{})
				reply := make(chan error, 1)
				go func() {
					reply <- runner.ReceiveLiveRetry(ctx, plan)(ctx, dagrun.LiveRetryDelivery{
						Request: dagrun.LiveRetry{Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "fanout", RunID: runs[0].DAGRunID}}, Step: "work"}},
						Accept:  func(ctx context.Context) error { close(authorizing); <-ctx.Done(); return ctx.Err() },
					})
				}()
				synctest.Wait()
				children.other <- ir.Succeeded
				synctest.Wait()
				require.Equal(t, ir.NodeRunning, plan.GetNodeByName("join").Status(), "waiting for the result blocked another branch")
				children.results <- ir.Failed
				synctest.Wait()
				if automatic {
					require.ErrorContains(t, <-reply, "attempt pending")
					select {
					case <-authorizing:
						t.Fatal("manual retry was authorized")
					default:
					}
				} else {
					select {
					case <-authorizing:
					default:
						t.Fatal("authorization did not start")
					}
				}
				children.results <- ir.Succeeded
				children.other <- ir.Succeeded
				synctest.Wait()
				require.Equal(t, ir.NodeSucceeded, plan.GetNodeByName("join").Status())
				require.Equal(t, 3, children.started, "authorization held a parallel slot")
				runner.Signal(ctx, plan, syscall.SIGTERM, nil, false)
				synctest.Wait()
				require.NotEmpty(t, done, "stop blocked on authorization")
				if !automatic {
					require.Error(t, <-reply)
				}
				require.Equal(t, ir.Aborted, runner.Status(ctx, plan))
			})
		})
	}
}

type delayedChildResults struct {
	other     chan ir.Status
	started   int
	automatic bool
	retryRecorder
	results chan ir.Status
}

func (r *delayedChildResults) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	results := r.results
	if req.DAG.Name == "other" {
		results = r.other
	} else {
		r.started++
	}
	select {
	case status := <-results:
		if r.automatic && status == ir.Failed {
			return &ir.RunStatus{DAGRunID: req.RunID, Status: ir.Queued, PendingStepRetries: []ir.PendingStepRetry{{StepName: "work"}}}, nil
		}
		return &ir.RunStatus{DAGRunID: req.RunID, Status: status}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *delayedChildResults) Retry(ctx context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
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
	return result, nil
}

func (r *retryRecorder) Retry(_ context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	r.mu.Lock()
	r.retries = append(r.retries, req)
	r.mu.Unlock()
	return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Params: req.Params, Status: ir.Succeeded}, nil
}

func (*retryRecorder) Cancel(context.Context, executor.SubWorkflowCancelRequest) error {
	return nil
}

func (r *retryRecorder) requests() ([]executor.SubWorkflowRequest, []executor.SubWorkflowRetryRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]executor.SubWorkflowRequest(nil), r.runs...), append([]executor.SubWorkflowRetryRequest(nil), r.retries...)
}
