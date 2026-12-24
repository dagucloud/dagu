// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/require"
)

const (
	originalAttempt = "original"
	retriedStep     = "work"
)

// The retried child waits for the only slot, runs once with the requested
// options, and its result replaces the failure.
func TestParallelRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)

		require.Error(t, f.retry("stale"))
		require.NoError(t, f.retry(originalAttempt))
		require.Error(t, f.retry(originalAttempt), "one failure is retried once")
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}

		f.requireRetryRuns(t)
	})
}

func TestParallelRetryAfterLastSibling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}

		require.Error(t, <-f.done)
		require.Error(t, f.retry(originalAttempt))
		require.Equal(t, ir.Failed, f.status())
	})
}

func TestParallelRetryDuringAutomaticRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		require.Error(t, f.retry(originalAttempt))

		f.children.results <- ir.RunStatus{
			Status:             ir.Queued,
			AttemptID:          originalAttempt,
			PendingStepRetries: []ir.PendingStepRetry{{StepName: retriedStep}},
		}
		synctest.Wait()
		require.ErrorContains(t, f.retry(originalAttempt), "attempt pending")

		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling, f.target)
		require.False(t, f.children.snapshot().request.IncludeDownstream)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		require.NoError(t, <-f.done)
	})
}

// A stop that only the store recorded wins over a retry that did not start yet.
func TestParallelRetryStopped(t *testing.T) {
	requireStopped := func(t *testing.T, f *runningFanout) {
		t.Helper()
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling)
		require.NotEmpty(t, f.done)
		require.Equal(t, ir.Aborted, f.status())
	}

	t.Run("BeforeRequest", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFanout(t)
			f.failTarget(t)
			f.stopRecorded = true
			require.Error(t, f.retry(originalAttempt))
			requireStopped(t, f)
		})
	})

	t.Run("WhileQueued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFanout(t)
			f.failTarget(t)
			require.NoError(t, f.retry(originalAttempt))
			f.stopRecorded = true
			f.children.results <- ir.RunStatus{Status: ir.Succeeded}
			requireStopped(t, f)
		})
	})
}

// Another attempt of the child can appear while the accepted retry waits for
// its slot. The failure then stays the result of the child.
func TestParallelRetryStaleAtDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)
		require.NoError(t, f.retry(originalAttempt))

		f.children.setAttempt("replacement")
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}

		require.Error(t, <-f.done)
		require.Equal(t, ir.Failed, f.status())
		f.requireStarted(t, f.target, f.sibling)
	})
}

// A sibling whose backoff ends while a refused retry holds the only slot gets
// the slot once the retry gives it back.
func TestParallelRetryRefusedAtDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)
		require.NoError(t, f.retry(originalAttempt))
		read := make(chan struct{})
		f.isCurrent = func(string) bool {
			<-read
			return false
		}

		f.backOffSibling()
		time.Sleep(2 * siblingBackoff)
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling)

		close(read)
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling, f.sibling)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		require.Error(t, <-f.done)
		require.Equal(t, 1, f.children.snapshot().peak)
	})
}

// A retry that fails before the child gets a new attempt leaves the earlier
// failure as the result, which can be retried again.
func TestParallelRetryNotStarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)
		f.backOffSibling()

		f.children.refuse.Store(true)
		require.NoError(t, f.retry(originalAttempt))
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling)

		f.children.refuse.Store(false)
		require.NoError(t, f.retry(originalAttempt))
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling, f.target)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		require.NoError(t, <-f.done)
		require.Equal(t, ir.Succeeded, f.status())
	})
}

// A child that started but lost its result may have done its work, so the old
// failure cannot be retried again.
func TestParallelRetryLostResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)
		f.backOffSibling()

		require.NoError(t, f.retry(originalAttempt))
		f.children.loseResult <- struct{}{}
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling, f.target)
		require.ErrorContains(t, f.retry(originalAttempt), "unavailable")

		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		require.Error(t, <-f.done)
		require.Equal(t, ir.Failed, f.status())
	})
}

const siblingBackoff = time.Second

// runningFanout is a root run whose parallel step calls two children, target
// and then sibling, one at a time.
type runningFanout struct {
	ctx             context.Context
	runner          *runtime.Runner
	plan            *runtime.Plan
	children        *heldChildren
	target, sibling string
	done            chan error
	// stopRecorded is the durable stop, which only a retry reads here.
	stopRecorded bool
	// isCurrent tells whether a failure is the latest attempt of the target.
	isCurrent func(failureID string) bool
}

// startFanout starts the run and returns once target runs. It must be called
// in a synctest bubble.
func startFanout(t *testing.T) *runningFanout {
	t.Helper()
	child := &ir.DAG{Name: "child", YamlData: []byte("name: child\nsteps:\n  - name: work\n    run: echo child\n")}
	fanout := ir.Step{
		Name:           "fanout",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Parallel: &ir.ParallelConfig{
			MaxConcurrent: 1,
			Items:         []ir.ParallelItem{{Value: "target"}, {Value: "sibling"}},
		},
	}
	dir := t.TempDir()
	root := &ir.DAG{Name: "root", WorkingDir: dir, Steps: []ir.Step{fanout}, LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	plan, err := runtime.NewPlan(root.Steps...)
	require.NoError(t, err)

	f := &runningFanout{
		plan:     plan,
		children: &heldChildren{results: make(chan ir.RunStatus), loseResult: make(chan struct{})},
		done:     make(chan error, 1),
	}
	f.isCurrent = func(failureID string) bool { return failureID == f.children.snapshot().attempt }
	cfg := &runtime.Config{
		LogDir:   dir,
		DAGRunID: "root-run",
		CheckAttemptStop: func(ctx context.Context) (bool, error) {
			if f.stopRecorded {
				f.runner.RequestStop(f.plan)
				f.runner.Signal(ctx, f.plan, syscall.SIGTERM, nil, false)
			}
			return f.stopRecorded, nil
		},
	}
	f.runner = runtime.New(cfg)

	ctx, cancel := context.WithCancel(executor.WithSubWorkflowRunner(t.Context(), f.children))
	t.Cleanup(cancel)
	f.ctx = runtime.NewContext(ctx, root, cfg.DAGRunID, "", runtime.WithRootDAGRun(ir.NewDAGRunRef(root.Name, cfg.DAGRunID)))
	go func() { f.done <- f.runner.Run(f.ctx, plan, nil) }()
	synctest.Wait()

	runs := plan.GetNodeByName(fanout.Name).State().SubRuns
	require.Len(t, runs, 2)
	f.target, f.sibling = runs[0].DAGRunID, runs[1].DAGRunID
	return f
}

// failTarget ends the target with a failure, which gives its slot to sibling.
func (f *runningFanout) failTarget(t *testing.T) {
	t.Helper()
	f.children.results <- ir.RunStatus{Status: ir.Failed, AttemptID: originalAttempt}
	synctest.Wait()
	f.requireStarted(t, f.target, f.sibling)
}

// backOffSibling frees the slot of the sibling, which runs again after a while.
func (f *runningFanout) backOffSibling() {
	f.children.results <- ir.RunStatus{
		Status:             ir.Queued,
		PendingStepRetries: []ir.PendingStepRetry{{StepName: retriedStep, Interval: siblingBackoff}},
	}
	synctest.Wait()
}

func (f *runningFanout) retry(failureID string) error {
	req := runtime.StepRetryRequest{
		ParentStep:          "fanout",
		SubRunID:            f.target,
		FailureID:           failureID,
		StepName:            retriedStep,
		IncludeDownstream:   true,
		BypassPreconditions: true,
	}
	return f.runner.RetryChildStep(f.ctx, f.plan, req, func(context.Context) bool { return f.isCurrent(failureID) })
}

func (f *runningFanout) status() ir.Status { return f.runner.Status(f.ctx, f.plan) }

func (f *runningFanout) requireStarted(t *testing.T, runs ...string) {
	t.Helper()
	require.Equal(t, runs, f.children.snapshot().started)
}

// requireRetryRuns expects the retried target to run in the slot that the
// sibling left, and to end the run successfully.
func (f *runningFanout) requireRetryRuns(t *testing.T) {
	t.Helper()
	synctest.Wait()
	f.requireStarted(t, f.target, f.sibling, f.target)
	require.Equal(t, 1, f.children.snapshot().peak)
	require.Equal(t, retriedStep, f.children.snapshot().request.StepName)
	require.True(t, f.children.snapshot().request.IncludeDownstream)
	require.True(t, f.children.snapshot().request.BypassPreconditions)
	require.Error(t, f.retry(originalAttempt))

	f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
	require.NoError(t, <-f.done)
	require.Equal(t, ir.Succeeded, f.status())
}

// heldChildren runs child runs that end when a test sends their result.
type heldChildren struct {
	retryRecorder
	results    chan ir.RunStatus
	loseResult chan struct{}
	// refuse makes a retry fail before it creates an attempt.
	refuse atomic.Bool

	stateMu sync.Mutex
	state   childrenState
}

type childrenState struct {
	started      []string
	reused       []string
	active, peak int
	request      executor.SubWorkflowRetryRequest
	// attempt is the latest attempt of the target.
	attempt string
	stored  map[string]ir.RunStatus
}

func (r *heldChildren) snapshot() childrenState {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.state
	state.started = slices.Clone(state.started)
	state.reused = slices.Clone(state.reused)
	state.stored = maps.Clone(state.stored)
	return state
}

func (r *heldChildren) update(change func(*childrenState)) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	change(&r.state)
}

func (r *heldChildren) setAttempt(id string) {
	r.update(func(s *childrenState) { s.attempt = id })
}

func (r *heldChildren) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	if req.Reuse {
		var result ir.RunStatus
		var ok bool
		r.update(func(s *childrenState) {
			s.reused = append(s.reused, req.RunID)
			if s.stored != nil {
				result, ok = s.stored[req.RunID]
			}
		})
		if !ok {
			return nil, errors.New("stored child status not found for reuse: " + req.RunID)
		}
		return &result, nil
	}
	r.update(func(s *childrenState) {
		s.started = append(s.started, req.RunID)
		s.active++
		s.peak = max(s.peak, s.active)
	})
	defer r.update(func(s *childrenState) { s.active-- })
	select {
	case <-r.loseResult:
		return nil, syscall.EIO
	case result := <-r.results:
		result.DAGRunID = req.RunID
		r.update(func(s *childrenState) {
			if result.AttemptID != "" {
				s.attempt = result.AttemptID
			}
			if s.stored == nil {
				s.stored = make(map[string]ir.RunStatus)
			}
			s.stored[req.RunID] = result
		})
		return &result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *heldChildren) Retry(ctx context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	if r.refuse.Load() {
		return nil, syscall.EIO
	}
	r.update(func(s *childrenState) {
		s.request = req
		if req.RetryPath.LocalOnly { // An operator asked for it.
			s.attempt = "new"
		}
	})
	return r.Run(ctx, req.SubWorkflowRequest)
}

// heldStepExecutor is a deterministic step executor that blocks until released.
type heldStepExecutor struct {
	mu      sync.Mutex
	started chan struct{}
	release chan struct{}
	runs    *atomic.Int32
	cancel  context.CancelFunc
}

func (e *heldStepExecutor) SetStdout(io.Writer) {}
func (e *heldStepExecutor) SetStderr(io.Writer) {}
func (e *heldStepExecutor) Kill(os.Signal) error {
	e.mu.Lock()
	cancel := e.cancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (e *heldStepExecutor) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	e.cancel = cancel
	e.mu.Unlock()
	defer cancel()
	if e.runs != nil {
		e.runs.Add(1)
	}
	if e.started != nil {
		select {
		case <-e.started:
		default:
			close(e.started)
		}
	}
	if e.release == nil {
		return nil
	}
	select {
	case <-e.release:
		return nil
	case <-runCtx.Done():
		return runCtx.Err()
	}
}

type stepOverrideMap map[string]func() executor.Executor

type failingStepExecutor struct{ err error }

func (*failingStepExecutor) SetStdout(io.Writer)         {}
func (*failingStepExecutor) SetStderr(io.Writer)         {}
func (*failingStepExecutor) Kill(os.Signal) error        { return nil }
func (e *failingStepExecutor) Run(context.Context) error { return e.err }

func (m stepOverrideMap) Executor(_ context.Context, step ir.Step) (executor.Executor, bool) {
	fn, ok := m[step.Name]
	if !ok {
		return nil, false
	}
	return fn(), true
}

type finishedGroupFixture struct {
	ctx           context.Context
	runner        *runtime.Runner
	plan          *runtime.Plan
	children      *heldChildren
	btc, sol, eth string
	done          chan error
	holdStarted   chan struct{}
	holdRelease   chan struct{}
	reportStarted chan struct{}
	reportRelease chan struct{}
	reportRuns    atomic.Int32
	stopRecorded  atomic.Bool
	stopCheckErr  atomic.Pointer[error]
	isCurrent     func(failureID string) bool
}

type finishedGroupOpts struct {
	maxActiveSteps    int
	timeout           time.Duration
	withReport        bool
	reportInferred    bool
	reportJoinHold    bool
	fanoutContinue    bool
	noHold            bool
	withUnrelatedFail bool
	unrelatedFailErr  error
	dynamicItems      string
	dynamicEnv        []string
}

func startFinishedGroup(t *testing.T, opts finishedGroupOpts) *finishedGroupFixture {
	t.Helper()
	child := &ir.DAG{Name: "child", YamlData: []byte("name: child\nsteps:\n  - name: work\n    run: echo child\n")}
	parallelCfg := &ir.ParallelConfig{
		MaxConcurrent: 1,
		Items:         []ir.ParallelItem{{Value: "BTC"}, {Value: "SOL"}, {Value: "ETH"}},
	}
	if opts.dynamicItems != "" {
		parallelCfg = &ir.ParallelConfig{
			MaxConcurrent: 1,
			Variable:      opts.dynamicItems,
		}
	}
	fanout := ir.Step{
		Name:           "fanout",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Parallel:       parallelCfg,
		Env:            opts.dynamicEnv,
		ContinueOn:     ir.ContinueOn{Failure: opts.fanoutContinue},
	}
	steps := []ir.Step{fanout}
	if !opts.noHold {
		steps = append(steps, ir.Step{
			Name:           "hold",
			ExecutorConfig: ir.ExecutorConfig{Type: "command"},
		})
	}
	if opts.withReport {
		report := ir.Step{
			Name:           "report",
			ExecutorConfig: ir.ExecutorConfig{Type: "command"},
		}
		if !opts.reportInferred {
			report.Depends = append(report.Depends, "fanout")
		}
		if opts.reportJoinHold && !opts.noHold {
			report.Depends = append(report.Depends, "hold")
		}
		steps = append(steps, report)
	}
	if opts.withUnrelatedFail {
		steps = append(steps, ir.Step{
			Name:           "other",
			ExecutorConfig: ir.ExecutorConfig{Type: "command"},
		})
	}
	dir := t.TempDir()
	root := &ir.DAG{
		Name:       "root",
		WorkingDir: dir,
		Steps:      steps,
		LocalDAGs:  map[string]*ir.DAG{child.Name: child},
	}
	plan, err := runtime.NewPlan(root.Steps...)
	require.NoError(t, err)
	if opts.withReport && opts.reportInferred {
		require.NoError(t, plan.AddInferredDependency("fanout", "report"))
	}

	f := &finishedGroupFixture{
		plan:          plan,
		children:      &heldChildren{results: make(chan ir.RunStatus), loseResult: make(chan struct{})},
		done:          make(chan error, 1),
		holdStarted:   make(chan struct{}),
		holdRelease:   make(chan struct{}),
		reportStarted: make(chan struct{}),
		reportRelease: make(chan struct{}),
	}
	f.isCurrent = func(failureID string) bool { return failureID == f.children.snapshot().attempt }
	overrides := stepOverrideMap{
		"hold": func() executor.Executor {
			return &heldStepExecutor{started: f.holdStarted, release: f.holdRelease}
		},
		"report": func() executor.Executor {
			return &heldStepExecutor{started: f.reportStarted, release: f.reportRelease, runs: &f.reportRuns}
		},
	}
	if opts.withUnrelatedFail {
		failErr := opts.unrelatedFailErr
		if failErr == nil {
			failErr = errors.New("unrelated failure")
		}
		overrides["other"] = func() executor.Executor {
			return &failingStepExecutor{err: failErr}
		}
	}
	cfg := &runtime.Config{
		LogDir:           dir,
		DAGRunID:         "root-run",
		DAGRunIsRoot:     true,
		MaxActiveSteps:   opts.maxActiveSteps,
		Timeout:          opts.timeout,
		ExecutorOverride: overrides,
		CheckAttemptStop: func(ctx context.Context) (bool, error) {
			if errPtr := f.stopCheckErr.Load(); errPtr != nil {
				return false, *errPtr
			}
			if f.stopRecorded.Load() {
				f.runner.RequestStop(f.plan)
				f.runner.Signal(ctx, f.plan, syscall.SIGTERM, nil, false)
				return true, nil
			}
			return false, nil
		},
	}
	f.runner = runtime.New(cfg)

	ctx, cancel := context.WithCancel(executor.WithSubWorkflowRunner(t.Context(), f.children))
	t.Cleanup(cancel)
	f.ctx = runtime.NewContext(ctx, root, cfg.DAGRunID, "", runtime.WithRootDAGRun(ir.NewDAGRunRef(root.Name, cfg.DAGRunID)))
	go func() { f.done <- f.runner.Run(f.ctx, plan, nil) }()
	synctest.Wait()

	runs := plan.GetNodeByName("fanout").State().SubRuns
	require.Len(t, runs, 3)
	f.btc, f.sol, f.eth = runs[0].DAGRunID, runs[1].DAGRunID, runs[2].DAGRunID
	return f
}

func (f *finishedGroupFixture) finishInitialFanout(t *testing.T, ethStatus ir.Status) {
	t.Helper()
	f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "btc-1"}
	synctest.Wait()
	f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "sol-1"}
	synctest.Wait()
	f.children.results <- ir.RunStatus{Status: ethStatus, AttemptID: originalAttempt}
	synctest.Wait()
}

func (f *finishedGroupFixture) retryETH(failureID string) error {
	req := runtime.StepRetryRequest{
		ParentStep:          "fanout",
		SubRunID:            f.eth,
		FailureID:           failureID,
		StepName:            retriedStep,
		IncludeDownstream:   true,
		BypassPreconditions: true,
		Actor:               "alice",
	}
	return f.runner.RetryChildStep(f.ctx, f.plan, req, func(context.Context) bool { return f.isCurrent(failureID) })
}

// Double-click, stale ID, reuse of BTC/SOL, actor/options propagation, and
// preserved child order on a finished parallel group while hold still runs.
func TestFinishedParallelRetryDoubleClickAndOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFinishedGroup(t, finishedGroupOpts{})
		f.finishInitialFanout(t, ir.Failed)
		require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
		require.Equal(t, ir.NodeRunning, f.plan.GetNodeByName("hold").Status())

		// Stale failureId is rejected.
		require.Error(t, f.retryETH("stale"))

		// Concurrent double-click: exactly one is accepted.
		errs := make(chan error, 2)
		for range 2 {
			go func() { errs <- f.retryETH(originalAttempt) }()
		}
		synctest.Wait()
		got := []error{<-errs, <-errs}
		accepted := 0
		for _, err := range got {
			if err == nil {
				accepted++
			}
		}
		require.Equal(t, 1, accepted)

		// BTC and SOL were reused, only ETH was started again.
		snap := f.children.snapshot()
		require.ElementsMatch(t, []string{f.btc, f.sol}, snap.reused)
		require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, snap.started)
		require.Equal(t, retriedStep, snap.request.StepName)
		require.True(t, snap.request.IncludeDownstream)
		require.True(t, snap.request.BypassPreconditions)
		require.Equal(t, "alice", snap.request.TriggerActor)

		// Complete retried ETH, then release hold.
		f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
		synctest.Wait()
		require.Equal(t, ir.NodeSucceeded, f.plan.GetNodeByName("fanout").Status())
		subRuns := f.plan.GetNodeByName("fanout").State().SubRuns
		require.Equal(t, []string{f.btc, f.sol, f.eth}, []string{subRuns[0].DAGRunID, subRuns[1].DAGRunID, subRuns[2].DAGRunID})

		close(f.holdRelease)
		require.NoError(t, <-f.done)
		require.Equal(t, ir.Succeeded, f.runner.Status(f.ctx, f.plan))
		require.Zero(t, f.runner.GetMetrics()["failedNodes"])
	})
}

// Reopening a finished parallel group respects the root's MaxActiveSteps limit
// and keeps the previous completed status visible in NodeData until dispatch.
func TestFinishedParallelRetryRespectsConcurrencyLimit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		ethStatus ir.Status
		wantPrev  ir.NodeStatus
	}{
		{"FailedParent", ir.Failed, ir.NodeFailed},
		{"PartialParent", ir.PartiallySucceeded, ir.NodePartiallySucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := startFinishedGroup(t, finishedGroupOpts{maxActiveSteps: 1})
				f.finishInitialFanout(t, tc.ethStatus)
				require.Equal(t, tc.wantPrev, f.plan.GetNodeByName("fanout").Status())
				// With MaxActiveSteps=1, hold starts only after fanout finishes.
				require.Equal(t, ir.NodeRunning, f.plan.GetNodeByName("hold").Status())

				require.NoError(t, f.retryETH(originalAttempt))
				// Duplicate while queued for slot is rejected.
				require.Error(t, f.retryETH(originalAttempt))
				synctest.Wait()

				// Still queued: ETH must not have started a second time, and
				// NodeData must keep reporting the previous completed status.
				require.Equal(t, []string{f.btc, f.sol, f.eth}, f.children.snapshot().started)
				data := f.plan.NodeData()
				require.Equal(t, tc.wantPrev, data[0].State.Status)

				// Releasing hold frees the single slot so fanout dispatches.
				close(f.holdRelease)
				synctest.Wait()
				require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)

				f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
				require.NoError(t, <-f.done)
				require.Equal(t, ir.Succeeded, f.runner.Status(f.ctx, f.plan))
				require.Zero(t, f.runner.GetMetrics()["failedNodes"])
			})
		})
	}
}

// Downstream preemption: both already-queued (waiting for a slot) and
// already-started explicit or inferred dependents must reject with a reason
// naming the dependent step.
func TestFinishedParallelRetryDownstreamPreempted(t *testing.T) {
	t.Run("QueuedDependent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// MaxActiveSteps=1: fanout finishes PartiallySucceeded, enqueuing
			// report while hold takes the single slot (report stays queued).
			f := startFinishedGroup(t, finishedGroupOpts{
				maxActiveSteps: 1,
				withReport:     true,
				fanoutContinue: true,
			})
			f.finishInitialFanout(t, ir.PartiallySucceeded)
			require.Equal(t, ir.NodePartiallySucceeded, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, ir.NodeRunning, f.plan.GetNodeByName("hold").Status())
			require.Equal(t, ir.NodeNotStarted, f.plan.GetNodeByName("report").Status())

			err := f.retryETH(originalAttempt)
			var rejected *runtime.StepRetryRejectedError
			require.ErrorAs(t, err, &rejected)
			require.Contains(t, rejected.Reason, "report")
			require.Contains(t, rejected.Reason, "queued")

			close(f.holdRelease)
			close(f.reportRelease)
			require.NoError(t, <-f.done)
			require.Equal(t, int32(1), f.reportRuns.Load())
		})
	})

	t.Run("StartedInferredDependent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{
				withReport:     true,
				reportInferred: true,
			})
			f.finishInitialFanout(t, ir.PartiallySucceeded)
			require.Equal(t, ir.NodeRunning, f.plan.GetNodeByName("report").Status())

			err := f.retryETH(originalAttempt)
			var rejected *runtime.StepRetryRejectedError
			require.ErrorAs(t, err, &rejected)
			require.Contains(t, rejected.Reason, "report")
			require.Contains(t, rejected.Reason, "already used")

			close(f.reportRelease)
			close(f.holdRelease)
			require.NoError(t, <-f.done)
		})
	})
}

// Group closing and root exit: retrying when the root has no remaining active
// work is rejected; retrying across group close while hold runs never races.
func TestFinishedParallelRetryGroupCloseAndRootExit(t *testing.T) {
	t.Run("RootExiting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{noHold: true})
			f.finishInitialFanout(t, ir.Failed)
			require.Error(t, <-f.done)
			require.Error(t, f.retryETH(originalAttempt))
			require.Equal(t, ir.Failed, f.runner.Status(f.ctx, f.plan))
		})
	})

	t.Run("GroupClosingWithHold", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{})
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "btc-1"}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Failed, AttemptID: originalAttempt}
			synctest.Wait()
			// Complete the last child concurrently with a retry request for SOL.
			retryDone := make(chan error, 1)
			go func() {
				req := runtime.StepRetryRequest{
					ParentStep: "fanout", SubRunID: f.sol, FailureID: originalAttempt, StepName: retriedStep,
				}
				retryDone <- f.runner.RetryChildStep(f.ctx, f.plan, req, func(context.Context) bool {
					st := f.children.snapshot().stored[f.sol]
					return st.AttemptID == originalAttempt
				})
			}()
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "eth-1"}
			synctest.Wait()
			err := <-retryDone
			if err == nil {
				// Only send a result if the retry actually started SOL again.
				if len(f.children.snapshot().started) == 4 {
					f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
					synctest.Wait()
				}
			}
			close(f.holdRelease)
			<-f.done
		})
	})
}

// Stop and timeout while queued or running.
func TestFinishedParallelRetryStopAndTimeout(t *testing.T) {
	t.Run("DurableStopBeforeRequest", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{})
			f.finishInitialFanout(t, ir.Failed)
			f.stopRecorded.Store(true)
			require.Error(t, f.retryETH(originalAttempt))
			<-f.done
			require.Equal(t, ir.Aborted, f.runner.Status(f.ctx, f.plan))
			require.Equal(t, []string{f.btc, f.sol, f.eth}, f.children.snapshot().started)
		})
	})

	t.Run("DurableStopWhileQueued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{maxActiveSteps: 1})
			f.finishInitialFanout(t, ir.Failed)
			require.NoError(t, f.retryETH(originalAttempt))
			f.stopRecorded.Store(true)
			close(f.holdRelease)
			<-f.done
			require.Equal(t, ir.Aborted, f.runner.Status(f.ctx, f.plan))
			require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, []string{f.btc, f.sol, f.eth}, f.children.snapshot().started)
		})
	})

	t.Run("StopWhileReopenedRunning", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{})
			f.finishInitialFanout(t, ir.Failed)
			require.NoError(t, f.retryETH(originalAttempt))
			synctest.Wait()
			require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)
			f.runner.Signal(f.ctx, f.plan, syscall.SIGTERM, nil, false)
			<-f.done
			require.Equal(t, ir.Aborted, f.runner.Status(f.ctx, f.plan))
		})
	})

	t.Run("TimeoutWhileQueued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{maxActiveSteps: 1, timeout: 5 * time.Second})
			f.finishInitialFanout(t, ir.Failed)
			require.NoError(t, f.retryETH(originalAttempt))
			time.Sleep(6 * time.Second)
			err := <-f.done
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, []string{f.btc, f.sol, f.eth}, f.children.snapshot().started)
		})
	})
}

// Failure before child attempt creation (at dispatch or before child start)
// leaves the original failure retryable; losing the result after the child
// started a new attempt prevents retrying the old failureId.
func TestFinishedParallelRetryNotStartedAndLostResult(t *testing.T) {
	t.Run("DispatchStopReadErrorThenRecover", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{maxActiveSteps: 1})
			f.finishInitialFanout(t, ir.Failed)
			require.NoError(t, f.retryETH(originalAttempt))
			readErr := errors.New("transient store error")
			f.stopCheckErr.Store(&readErr)

			// Trigger dispatch failure when hold finishes? Keep another step
			// running? Here we check restoration when read error happens at
			// dispatch while maxActiveSteps=1.
			close(f.holdRelease)
			err := <-f.done
			require.Error(t, err)
			require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, []string{f.btc, f.sol, f.eth}, f.children.snapshot().started)
		})
	})

	t.Run("NotStartedBeforeChildAttemptThenRecover", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{})
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "btc-1", Outputs: map[string]string{"coin": "BTC"}}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "sol-1", Outputs: map[string]string{"coin": "SOL"}}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Failed, AttemptID: originalAttempt}
			synctest.Wait()

			f.children.refuse.Store(true)
			require.NoError(t, f.retryETH(originalAttempt))
			synctest.Wait()
			// Reopened fanout reuses ETH's untouched original result so it stays
			// Failed with all 3 results, and ETH's original attempt stays current.
			require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
			snap := f.children.snapshot()
			require.Equal(t, []string{f.btc, f.sol, f.eth}, snap.started)
			require.Contains(t, snap.reused, f.eth)

			f.children.refuse.Store(false)
			require.NoError(t, f.retryETH(originalAttempt))
			synctest.Wait()
			require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new", Outputs: map[string]string{"coin": "ETH"}}
			synctest.Wait()
			require.Equal(t, ir.NodeSucceeded, f.plan.GetNodeByName("fanout").Status())

			close(f.holdRelease)
			require.NoError(t, <-f.done)
			require.Equal(t, ir.Succeeded, f.runner.Status(f.ctx, f.plan))
		})
	})

	t.Run("NotStartedOnPartialSuccessPreservesOutputsAndEligibility", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{})
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "btc-1", Outputs: map[string]string{"coin": "BTC"}}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "sol-1", Outputs: map[string]string{"coin": "SOL"}}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.PartiallySucceeded, AttemptID: originalAttempt, Outputs: map[string]string{"coin": "ETH"}}
			synctest.Wait()
			require.Equal(t, ir.NodePartiallySucceeded, f.plan.GetNodeByName("fanout").Status())

			f.children.refuse.Store(true)
			require.NoError(t, f.retryETH(originalAttempt))
			synctest.Wait()

			// Failure before creating a new child attempt must preserve the
			// original PartiallySucceeded status, aggregated outputs (including
			// ETH's original outputs), and retry eligibility.
			fanout := f.plan.GetNodeByName("fanout")
			require.Equal(t, ir.NodePartiallySucceeded, fanout.Status())
			require.Nil(t, fanout.Error())
			snap := f.children.snapshot()
			require.Equal(t, []string{f.btc, f.sol, f.eth}, snap.started)
			require.Contains(t, snap.reused, f.eth)

			type aggDoc struct {
				Summary struct {
					Total     int `json:"total"`
					Succeeded int `json:"succeeded"`
					Failed    int `json:"failed"`
				} `json:"summary"`
				Results []struct {
					DAGRunID string `json:"dagRunId"`
					Status   string `json:"status"`
				} `json:"results"`
				Outputs []map[string]string `json:"outputs"`
			}
			var agg aggDoc
			stdoutData, err := os.ReadFile(fanout.State().Stdout)
			require.NoError(t, err)
			dec := json.NewDecoder(bytes.NewReader(stdoutData))
			count := 0
			for {
				var doc aggDoc
				if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
					break
				} else {
					require.NoError(t, err)
				}
				agg = doc
				count++
			}
			require.Equal(t, 2, count)
			require.Equal(t, 3, agg.Summary.Total)
			require.Equal(t, 3, agg.Summary.Succeeded)
			require.Equal(t, 0, agg.Summary.Failed)
			require.Len(t, agg.Results, 3)
			require.Equal(t, []string{f.btc, f.sol, f.eth}, []string{agg.Results[0].DAGRunID, agg.Results[1].DAGRunID, agg.Results[2].DAGRunID})
			require.Equal(t, "partially_succeeded", agg.Results[2].Status)
			require.Equal(t, []map[string]string{{"coin": "BTC"}, {"coin": "SOL"}, {"coin": "ETH"}}, agg.Outputs)

			// ETH's original failureId is still current, so a subsequent retry succeeds.
			f.children.refuse.Store(false)
			require.NoError(t, f.retryETH(originalAttempt))
			synctest.Wait()
			require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new", Outputs: map[string]string{"coin": "ETH-fixed"}}
			synctest.Wait()
			require.Equal(t, ir.NodeSucceeded, fanout.Status())

			close(f.holdRelease)
			require.NoError(t, <-f.done)
			require.Equal(t, ir.Succeeded, f.runner.Status(f.ctx, f.plan))
		})
	})

	t.Run("LostResultAfterChildAttemptRejectsOldFailureID", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{})
			f.finishInitialFanout(t, ir.PartiallySucceeded)
			require.Equal(t, ir.NodePartiallySucceeded, f.plan.GetNodeByName("fanout").Status())

			require.NoError(t, f.retryETH(originalAttempt))
			f.children.loseResult <- struct{}{}
			synctest.Wait()
			// Unlike notStarted before attempt creation, losing the result
			// after a new child attempt was dispatched must fail fanout (never
			// PartiallySucceeded) and reject the old failureId.
			require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)
			require.Error(t, f.retryETH(originalAttempt))

			close(f.holdRelease)
			require.Error(t, <-f.done)
			require.Equal(t, ir.Failed, f.runner.Status(f.ctx, f.plan))
		})
	})
}

// Ordinary parallel execution (not a reopened finished group) preserves its
// existing DetermineNodeStatus partial-success behavior when one child returns
// no result and an error while other children succeed.
func TestOrdinaryParallelDetermineNodeStatusUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFinishedGroup(t, finishedGroupOpts{noHold: true})
		f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "btc-1"}
		synctest.Wait()
		f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "sol-1"}
		synctest.Wait()
		// ETH returns (nil, EIO) during an ordinary parallel run.
		f.children.loseResult <- struct{}{}
		synctest.Wait()

		// Ordinary parallel execution keeps PartiallySucceeded when 2 of 3
		// children succeeded and 1 produced no result.
		require.Equal(t, ir.NodePartiallySucceeded, f.plan.GetNodeByName("fanout").Status())
		require.NoError(t, <-f.done)
		require.Equal(t, ir.PartiallySucceeded, f.runner.Status(f.ctx, f.plan))
	})
}

// Serialized graph-loop admission must re-verify failureId: if two requests
// pass pre-check with the same failureId and the first runs and fails again
// with a new attempt ID before the second enters admission, the second stale
// request must be rejected (409) instead of accepted (202).
func TestFinishedParallelRetryStaleAdmissionAfterQuickRefail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFinishedGroup(t, finishedGroupOpts{})
		f.finishInitialFanout(t, ir.Failed)
		require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())

		r2Prechecked := make(chan struct{})
		allowR2Send := make(chan struct{})
		r2Err := make(chan error, 1)
		var r2Calls atomic.Int32
		go func() {
			req := runtime.StepRetryRequest{
				ParentStep: "fanout",
				SubRunID:   f.eth,
				FailureID:  originalAttempt,
				StepName:   retriedStep,
			}
			r2Err <- f.runner.RetryChildStep(f.ctx, f.plan, req, func(context.Context) bool {
				if r2Calls.Add(1) == 1 {
					// Observe originalAttempt during pre-check, then pause
					// before entering serialized graph-loop admission.
					ok := f.isCurrent(originalAttempt)
					close(r2Prechecked)
					<-allowR2Send
					return ok
				}
				return f.isCurrent(originalAttempt)
			})
		}()
		<-r2Prechecked

		// While R2 sits between pre-check and graph-loop admission, R1 runs,
		// creates a new child attempt, and fails again so fanout is idle again.
		require.NoError(t, f.retryETH(originalAttempt))
		synctest.Wait()
		f.children.results <- ir.RunStatus{Status: ir.Failed, AttemptID: "att-2"}
		synctest.Wait()
		require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())

		// Release R2 into serialized graph-loop admission: it must be rejected.
		close(allowR2Send)
		require.Error(t, <-r2Err)
		require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)
		require.GreaterOrEqual(t, r2Calls.Load(), int32(2))

		close(f.holdRelease)
		require.Error(t, <-f.done)
		require.Equal(t, ir.Failed, f.runner.Status(f.ctx, f.plan))
	})
}

// Incomplete child retry with a downstream dependent: #5446 active-group
// retries preserve existing ErrUpstreamAborted -> Failed behavior, whereas
// reopened finished-group retries end Aborted (incomplete) without turning the
// downstream abort into ErrUpstreamAborted.
func TestIncompleteParallelRetryWithDownstreamScope(t *testing.T) {
	t.Run("ActiveGroupKeepsUpstreamAborted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{withReport: true, noHold: true})
			// Fail ETH while SOL has not finished yet (active parallel group).
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "btc-1"}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Failed, AttemptID: originalAttempt}
			synctest.Wait()
			// Retry SOL inside the still-running parallel group with
			// IncludeDownstream=false so SOL ends incomplete.
			req := runtime.StepRetryRequest{
				ParentStep:        "fanout",
				SubRunID:          f.sol,
				FailureID:         originalAttempt,
				StepName:          retriedStep,
				IncludeDownstream: false,
			}
			require.NoError(t, f.runner.RetryChildStep(f.ctx, f.plan, req, func(context.Context) bool {
				return f.children.snapshot().stored[f.sol].AttemptID == originalAttempt
			}))
			// Finish ETH, then return incomplete Aborted for retried SOL.
			f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "eth-1"}
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Aborted, Incomplete: true, AttemptID: "new"}
			synctest.Wait()

			err := <-f.done
			require.ErrorIs(t, err, runtime.ErrUpstreamAborted)
			require.Equal(t, ir.Failed, f.runner.Status(f.ctx, f.plan))
			require.Equal(t, ir.NodeAborted, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, ir.NodeAborted, f.plan.GetNodeByName("report").Status())
		})
	})

	t.Run("ReopenedFinishedGroupEndsAbortedIncomplete", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFinishedGroup(t, finishedGroupOpts{withReport: true})
			f.finishInitialFanout(t, ir.Failed)
			require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, ir.NodeAborted, f.plan.GetNodeByName("report").Status())

			req := runtime.StepRetryRequest{
				ParentStep:        "fanout",
				SubRunID:          f.eth,
				FailureID:         originalAttempt,
				StepName:          retriedStep,
				IncludeDownstream: false,
			}
			require.NoError(t, f.runner.RetryChildStep(f.ctx, f.plan, req, func(context.Context) bool {
				return f.isCurrent(originalAttempt)
			}))
			synctest.Wait()
			f.children.results <- ir.RunStatus{Status: ir.Aborted, Incomplete: true, AttemptID: "new"}
			synctest.Wait()

			close(f.holdRelease)
			err := <-f.done
			require.Error(t, err)
			require.NotErrorIs(t, err, runtime.ErrUpstreamAborted)
			require.Equal(t, ir.Aborted, f.runner.Status(f.ctx, f.plan))
			require.Error(t, f.runner.IncompleteError(f.ctx, f.plan))
			require.Equal(t, ir.NodeAborted, f.plan.GetNodeByName("fanout").Status())
			require.Equal(t, ir.NodeAborted, f.plan.GetNodeByName("report").Status())
		})
	})
}

// Reopening a finished parallel group preserves the original child identities
// and order even if the parallel items declaration or dynamic source changes
// after the first execution.
func TestFinishedParallelRetryDynamicItemsPreserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFinishedGroup(t, finishedGroupOpts{})
		f.finishInitialFanout(t, ir.Failed)

		// Mutate the declared parallel items on the DAG before reopening fanout.
		// Without preserved run params, declaredStep would evaluate DOGE/XRP.
		dag := runtime.GetDAGContext(f.ctx).DAG
		dag.Steps[0].Parallel.Items = []ir.ParallelItem{{Value: "DOGE"}, {Value: "XRP"}}

		require.NoError(t, f.retryETH(originalAttempt))
		synctest.Wait()

		snap := f.children.snapshot()
		require.ElementsMatch(t, []string{f.btc, f.sol}, snap.reused)
		require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, snap.started)

		f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
		synctest.Wait()
		subRuns := f.plan.GetNodeByName("fanout").State().SubRuns
		require.Equal(t, []string{f.btc, f.sol, f.eth}, []string{subRuns[0].DAGRunID, subRuns[1].DAGRunID, subRuns[2].DAGRunID})

		close(f.holdRelease)
		require.NoError(t, <-f.done)
		require.Equal(t, ir.Succeeded, f.runner.Status(f.ctx, f.plan))
	})
}

// If reopening a finished parallel step fails during parent preparation
// (setupVariables/prepareNode), the error belongs to the parent node rather
// than global lastError: a later successful retry clears it and succeeds the
// root, while any unrelated failed step's error is preserved.
func TestFinishedParallelRetryParentPrepareFailureScopedToNode(t *testing.T) {
	for _, tc := range []struct {
		name              string
		withUnrelatedFail bool
	}{
		{"RecoveryClearsPrepareFailure", false},
		{"RecoveryPreservesUnrelatedFailure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				unrelatedErr := errors.New("unrelated boom")
				f := startFinishedGroup(t, finishedGroupOpts{
					withUnrelatedFail: tc.withUnrelatedFail,
					unrelatedFailErr:  unrelatedErr,
				})
				f.finishInitialFanout(t, ir.Failed)
				require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
				if tc.withUnrelatedFail {
					require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("other").Status())
				}

				// Point fanout's declared Stdout through a regular file so
				// prepareNode fails on the first reopen (runner.go:670).
				dag := runtime.GetDAGContext(f.ctx).DAG
				blocker := filepath.Join(dag.WorkingDir, "stdout-blocker")
				require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
				dag.Steps[0].Stdout = filepath.Join(blocker, "fanout.out")

				require.NoError(t, f.retryETH(originalAttempt))
				synctest.Wait()
				require.Equal(t, ir.NodeFailed, f.plan.GetNodeByName("fanout").Status())
				require.Equal(t, []string{f.btc, f.sol, f.eth}, f.children.snapshot().started)

				// Remove the blocker and retry ETH again: fanout prepares and
				// succeeds, clearing its own prepareNode failure.
				require.NoError(t, os.Remove(blocker))
				dag.Steps[0].Stdout = ""
				require.NoError(t, f.retryETH(originalAttempt))
				synctest.Wait()
				require.Equal(t, []string{f.btc, f.sol, f.eth, f.eth}, f.children.snapshot().started)
				f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
				synctest.Wait()
				require.Equal(t, ir.NodeSucceeded, f.plan.GetNodeByName("fanout").Status())

				close(f.holdRelease)
				err := <-f.done
				if tc.withUnrelatedFail {
					require.ErrorIs(t, err, unrelatedErr)
					require.Equal(t, ir.Failed, f.runner.Status(f.ctx, f.plan))
				} else {
					require.NoError(t, err)
					require.Equal(t, ir.Succeeded, f.runner.Status(f.ctx, f.plan))
				}
			})
		})
	}
}
