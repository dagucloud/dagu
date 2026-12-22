// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package subflow_test

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator/subflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRouterPrefersFirstMatchingRunner(t *testing.T) {
	t.Parallel()

	distributed := &stubRunner{
		shouldRun: true,
		result: &ir.RunStatus{
			Name:     "child",
			DAGRunID: "child-run",
			Status:   ir.Succeeded,
		},
	}
	local := &stubRunner{
		shouldRun: true,
		result: &ir.RunStatus{
			Name:     "child",
			DAGRunID: "child-run",
			Status:   ir.Failed,
		},
	}
	router := subflow.NewRouter(distributed, local)

	req := validSubWorkflowRequest()
	got, err := router.Run(context.Background(), req)
	require.NoError(t, err)

	assert.Equal(t, ir.Succeeded, got.Status)
	assert.Equal(t, 1, distributed.runCount)
	assert.Equal(t, 0, local.runCount)
}

func TestRouterFallsBackToLocalRunner(t *testing.T) {
	t.Parallel()

	distributed := &stubRunner{shouldRun: false}
	local := &stubRunner{
		shouldRun: true,
		result: &ir.RunStatus{
			Name:     "child",
			DAGRunID: "child-run",
			Status:   ir.Succeeded,
		},
	}
	router := subflow.NewRouter(distributed, local)

	req := validSubWorkflowRequest()
	got, err := router.Run(context.Background(), req)
	require.NoError(t, err)

	assert.Equal(t, ir.Succeeded, got.Status)
	assert.Equal(t, 0, distributed.runCount)
	assert.Equal(t, 1, local.runCount)
}

func TestRouterEnqueueUsesSelectedLocalRunner(t *testing.T) {
	t.Parallel()

	enqueuer := &stubEnqueuer{stubRunner: &stubRunner{shouldRun: true}}
	router := subflow.NewRouter(&stubRunner{}, enqueuer)

	got, err := router.Enqueue(context.Background(), executor.EnqueueRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: ir.NewDAGRunRef("root", "root-run"),
		RunID:      "child-run",
	})
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, got.Status)
	assert.Equal(t, 1, enqueuer.enqueueCount)
}

func TestRouterEnqueueUsesControlPlaneAdmissionForDistributedSelection(t *testing.T) {
	t.Parallel()

	distributed := &stubRunner{shouldRun: true}
	local := &stubEnqueuer{stubRunner: &stubRunner{shouldRun: true}}
	router := subflow.NewRouter(distributed, local)

	result, err := router.Enqueue(context.Background(), executor.EnqueueRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: ir.NewDAGRunRef("root", "root-run"),
		RunID:      "child-run",
	})

	require.NoError(t, err)
	assert.Equal(t, ir.Queued, result.Status)
	assert.Equal(t, 1, local.enqueueCount)
}

func TestRouterEnqueueRoutesWorkerSelectorThroughExecutionPolicy(t *testing.T) {
	t.Parallel()

	distributed := &stubRunner{
		shouldRunFunc: func(req executor.SubWorkflowRequest) bool {
			return len(req.WorkerSelector) > 0
		},
	}
	local := &stubEnqueuer{stubRunner: &stubRunner{shouldRun: true}}
	router := subflow.NewRouter(distributed, local)

	result, err := router.Enqueue(context.Background(), executor.EnqueueRequest{
		DAG:            &ir.DAG{Name: "child"},
		RootDAGRun:     ir.NewDAGRunRef("root", "root-run"),
		RunID:          "child-run",
		WorkerSelector: map[string]string{"gpu": "true"},
	})

	require.NoError(t, err)
	assert.Equal(t, ir.Queued, result.Status)
	assert.Equal(t, 1, local.enqueueCount)
}

func TestRouterEnqueueRejectsRequestWithoutMatchingRunner(t *testing.T) {
	t.Parallel()

	local := &stubEnqueuer{stubRunner: &stubRunner{shouldRun: false}}
	router := subflow.NewRouter(local)

	_, err := router.Enqueue(context.Background(), executor.EnqueueRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: ir.NewDAGRunRef("root", "root-run"),
		RunID:      "child-run",
	})

	require.EqualError(t, err, "no child workflow runner matched request")
	assert.Equal(t, 0, local.enqueueCount)
}

func TestRouterCancelRoutesToSelectedRunner(t *testing.T) {
	t.Parallel()

	distributed := newBlockingRunner(true)
	local := &stubRunner{shouldRun: true}
	router := subflow.NewRouter(distributed, local)

	req := validSubWorkflowRequest()
	done := make(chan error, 1)
	go func() {
		_, err := router.Run(context.Background(), req)
		done <- err
	}()

	<-distributed.started
	err := router.Cancel(context.Background(), executor.SubWorkflowCancelRequest{
		DAG:        req.DAG,
		RootDAGRun: req.RootDAGRun,
		RunID:      req.RunID,
	})
	require.NoError(t, err)

	close(distributed.release)
	require.NoError(t, <-done)

	assert.Equal(t, 1, distributed.cancelCount)
	assert.Equal(t, 0, local.cancelCount)
}

func TestRouterCancelFallsBackToAllRunnersWhenOwnerUnknown(t *testing.T) {
	t.Parallel()

	distributed := &stubRunner{shouldRun: true}
	local := &stubRunner{shouldRun: true}
	router := subflow.NewRouter(distributed, local)

	req := validSubWorkflowRequest()
	err := router.Cancel(context.Background(), executor.SubWorkflowCancelRequest{
		DAG:        req.DAG,
		RootDAGRun: req.RootDAGRun,
		RunID:      req.RunID,
	})
	require.NoError(t, err)

	assert.Equal(t, 1, distributed.cancelCount)
	assert.Equal(t, 1, local.cancelCount)
}

func TestLocalShouldRunValidInProcessRequestWithoutDAGLocation(t *testing.T) {
	t.Parallel()

	req := validSubWorkflowRequest()
	req.DAG.Location = ""
	req.DAG.YamlData = []byte("name: child\nsteps:\n  - name: ok\n    run: echo ok\n")
	runner := subflow.NewLocal(runtime.Manager{}, nil)

	assert.True(t, runner.ShouldRun(context.Background(), req))
}

func TestLocalRejectsWorkerSelector(t *testing.T) {
	t.Parallel()

	req := validSubWorkflowRequest()
	req.WorkerSelector = map[string]string{"gpu": "true"}
	runner := subflow.NewLocal(runtime.Manager{}, nil)

	assert.False(t, runner.ShouldRun(context.Background(), req))
}

func TestLocalForceLocalOverridesWorkerSelector(t *testing.T) {
	t.Parallel()

	req := validSubWorkflowRequest()
	req.DAG.ForceLocal = true
	req.WorkerSelector = map[string]string{"gpu": "true"}
	runner := subflow.NewLocal(runtime.Manager{}, nil)

	assert.True(t, runner.ShouldRun(context.Background(), req))
}

// A child bound to a worker node runs only on that worker, even under
// ForceLocal.
func TestLocalRejectsTargetWorker(t *testing.T) {
	t.Parallel()

	req := validSubWorkflowRequest()
	req.DAG.ForceLocal = true
	req.Node, req.TargetWorkerID = "tokyo-gw", "tokyo-gw"
	runner := subflow.NewLocal(runtime.Manager{}, nil)

	assert.False(t, runner.ShouldRun(context.Background(), req))
}

// A child of a run of a namespace other than the default one goes to a
// worker as any other child does, and waits in its parent's namespace's
// queues.
func TestRouterRoutesOfOtherNamespaces(t *testing.T) {
	t.Parallel()

	inNamespace := func(name string) context.Context {
		return runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "parent-run", "",
			runtime.WithNamespace(name))
	}
	dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
		{Found: false},
		{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-run", Status: ir.Succeeded}},
	}}
	distributed := newFastRunner(dispatcher)
	local := &stubEnqueuer{stubRunner: &stubRunner{shouldRun: true, result: &ir.RunStatus{Status: ir.Succeeded}}}

	got, err := subflow.NewRouter(distributed, local).Run(inNamespace("weather"), validSubWorkflowRequest())
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, got.Status)
	assert.Len(t, dispatcher.dispatches, 1)

	enqueue := executor.EnqueueRequest{DAG: &ir.DAG{Name: "child"}, RootDAGRun: ir.NewDAGRunRef("root", "root-run"), RunID: "child-run"}
	namespaces := []string{"weather", "default", ""}
	for _, name := range namespaces {
		_, err = subflow.NewRouter(local).Enqueue(inNamespace(name), enqueue)
		require.NoError(t, err, name)
	}
	assert.Equal(t, namespaces, local.namespaces, "each child is queued in its parent's namespace")
}

func validSubWorkflowRequest() executor.SubWorkflowRequest {
	return executor.SubWorkflowRequest{
		DAG: &ir.DAG{
			Name:     "child",
			Location: "/tmp/child.yaml",
		},
		RootDAGRun:   ir.NewDAGRunRef("root", "root-run"),
		ParentDAGRun: ir.NewDAGRunRef("parent", "parent-run"),
		RunID:        "child-run",
	}
}

type stubRunner struct {
	shouldRun     bool
	shouldRunFunc func(executor.SubWorkflowRequest) bool
	result        *ir.RunStatus
	runCount      int
	cancelCount   int
}

type stubEnqueuer struct {
	*stubRunner
	enqueueCount int
	// namespaces holds the namespace of the run each enqueue came from.
	namespaces []string
}

func (r *stubEnqueuer) Enqueue(ctx context.Context, _ executor.EnqueueRequest) (executor.EnqueueResult, error) {
	r.enqueueCount++
	rCtx, _ := runctx.LookupContext(ctx)
	r.namespaces = append(r.namespaces, rCtx.Namespace)
	return executor.EnqueueResult{Status: ir.Queued}, nil
}

func (r *stubRunner) ShouldRun(_ context.Context, req executor.SubWorkflowRequest) bool {
	if r.shouldRunFunc != nil {
		return r.shouldRunFunc(req)
	}
	return r.shouldRun
}

func (r *stubRunner) Run(context.Context, executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	r.runCount++
	return r.result, nil
}

func (r *stubRunner) Retry(context.Context, executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	return r.result, nil
}

func (r *stubRunner) Cancel(context.Context, executor.SubWorkflowCancelRequest) error {
	r.cancelCount++
	return nil
}

type blockingRunner struct {
	shouldRun   bool
	started     chan struct{}
	release     chan struct{}
	cancelCount int
}

func newBlockingRunner(shouldRun bool) *blockingRunner {
	return &blockingRunner{
		shouldRun: shouldRun,
		started:   make(chan struct{}),
		release:   make(chan struct{}),
	}
}

func (r *blockingRunner) ShouldRun(context.Context, executor.SubWorkflowRequest) bool {
	return r.shouldRun
}

func (r *blockingRunner) Run(context.Context, executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	close(r.started)
	<-r.release
	return &ir.RunStatus{
		Name:     "child",
		DAGRunID: "child-run",
		Status:   ir.Succeeded,
	}, nil
}

func (r *blockingRunner) Retry(context.Context, executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	return nil, nil
}

func (r *blockingRunner) Cancel(context.Context, executor.SubWorkflowCancelRequest) error {
	r.cancelCount++
	return nil
}
