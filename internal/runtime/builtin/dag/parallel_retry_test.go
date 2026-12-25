// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/require"
)

const (
	originalAttempt = "original"
	retriedStep     = "work"
	fanoutStep      = "fanout"
	longStep        = "long"
)

// A child that waits to retry gives up its slot, so the next child starts
// before the wait ends.
func TestParallelBackoffFreesSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)

		f.backOff()
		f.requireStarted(t, f.target, f.sibling)

		time.Sleep(childBackoff)
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling, f.target)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		require.NoError(t, <-f.done)
		require.Equal(t, 1, f.children.snapshot().peak)
	})
}

// The retried child waits for the only slot, runs once with the requested
// options, and its result replaces the failure.
func TestParallelRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)

		f.requireRefused(t, dagrun.RefusedStale, "stale")
		f.requireAccepted(t)
		f.requireRefused(t, dagrun.RefusedQueued, originalAttempt)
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
		_, err := f.retry(t, originalAttempt)
		require.ErrorIs(t, err, dagrun.ErrStepsEnded)
		require.Equal(t, ir.Failed, f.status())
	})
}

func TestParallelRetryDuringAutomaticRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.requireRefused(t, dagrun.RefusedStale, originalAttempt)

		f.children.results <- ir.RunStatus{
			Status:             ir.Queued,
			AttemptID:          originalAttempt,
			PendingStepRetries: []ir.PendingStepRetry{{StepName: retriedStep}},
		}
		synctest.Wait()
		f.requireRefused(t, dagrun.RefusedQueued, originalAttempt)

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
			f.requireRefused(t, dagrun.RefusedStopping, originalAttempt)
			requireStopped(t, f)
		})
	})

	t.Run("WhileQueued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := startFanout(t)
			f.failTarget(t)
			f.requireAccepted(t)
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
		f.requireAccepted(t)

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
		f.requireAccepted(t)
		read := make(chan struct{})
		f.beforeRead = func() {
			<-read
			f.children.setAttempt("replacement")
		}

		f.backOff()
		time.Sleep(2 * childBackoff)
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
		f.backOff()

		f.children.refuse.Store(true)
		f.requireAccepted(t)
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling)

		f.children.refuse.Store(false)
		f.requireAccepted(t)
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
		f.backOff()

		f.requireAccepted(t)
		f.children.loseResult <- struct{}{}
		synctest.Wait()
		f.requireStarted(t, f.target, f.sibling, f.target)
		f.requireRefused(t, dagrun.RefusedStale, originalAttempt)

		f.children.results <- ir.RunStatus{Status: ir.Succeeded}
		require.Error(t, <-f.done)
		require.Equal(t, ir.Failed, f.status())
	})
}

// A retry whose answer was not saved waits for its slot when the command comes
// again. It then runs once that answer is saved.
func TestParallelRetryAnsweredLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFanout(t)
		f.failTarget(t)

		cmd := f.rerunCommand(t, originalAttempt)
		f.saveFails = true
		_, err := f.answer(cmd)
		require.ErrorIs(t, err, syscall.EIO)
		f.saveFails = false
		refusal, err := f.answer(cmd)
		require.NoError(t, err)
		require.Empty(t, refusal)
		f.children.results <- ir.RunStatus{Status: ir.Succeeded}

		f.requireRetryRuns(t)
	})
}

// A child run that waits has saved a decision before the run saves its answer. It
// goes on also when that fails, whether its call still runs a sibling or has ended.
func TestDecideChildWhenSaveFails(t *testing.T) {
	for name, callEnded := range map[string]bool{"CallRuns": false, "CallEnded": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := startFanout(t, ir.Step{
					Name: longStep, SubDAG: &ir.SubDAG{Name: longStep}, ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeDAG},
				})
				f.children.results <- ir.RunStatus{Status: ir.Waiting, AttemptID: originalAttempt}
				synctest.Wait()
				if callEnded {
					f.children.results <- ir.RunStatus{Status: ir.Succeeded}
					synctest.Wait()
				}
				f.requireStarted(t, f.target, f.sibling)

				cmd, err := dagrun.NewDecisionCommand(f.targetStep(originalAttempt), dagrun.Decision{Outcome: dagrun.OutcomeApproved}, "", time.Now())
				require.NoError(t, err)
				f.saveFails = true
				_, err = f.answer(cmd)
				require.ErrorIs(t, err, syscall.EIO)
				if !callEnded {
					f.saveFails = false
					refusal, err := f.answer(cmd)
					require.NoError(t, err)
					require.Empty(t, refusal)
					f.children.results <- ir.RunStatus{Status: ir.Succeeded}
				}

				synctest.Wait()
				f.requireStarted(t, f.target, f.sibling, f.target)
				f.children.results <- ir.RunStatus{Status: ir.Succeeded}
				close(f.children.release)
				require.NoError(t, <-f.done)
				require.Equal(t, ir.Succeeded, f.status())
			})
		})
	}
}

const childBackoff = time.Second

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
	// beforeRead runs before the run reads the latest attempt of the target.
	beforeRead func()
	// saveFails makes the run fail to save its answers.
	saveFails bool
}

// startFanout starts the run, with others beside its parallel step, and returns
// once target runs. It must be called in a synctest bubble.
func startFanout(t *testing.T, others ...ir.Step) *runningFanout {
	t.Helper()
	child := &ir.DAG{Name: "child", YamlData: []byte("name: child\nsteps:\n  - name: work\n    run: echo child\n")}
	fanout := ir.Step{
		Name:           fanoutStep,
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: child.Name},
		Parallel: &ir.ParallelConfig{
			MaxConcurrent: 1,
			Items:         []ir.ParallelItem{{Value: "target"}, {Value: "sibling"}},
		},
	}
	dir := t.TempDir()
	long := &ir.DAG{Name: longStep, YamlData: []byte("name: long\nsteps:\n  - run: echo long\n")}
	root := &ir.DAG{
		Name: "root", WorkingDir: dir, Steps: append([]ir.Step{fanout}, others...),
		LocalDAGs: map[string]*ir.DAG{child.Name: child, long.Name: long},
	}
	plan, err := runtime.NewPlan(root.Steps...)
	require.NoError(t, err)

	f := &runningFanout{
		plan:     plan,
		children: &heldChildren{results: make(chan ir.RunStatus), loseResult: make(chan struct{}), release: make(chan struct{})},
		done:     make(chan error, 1),
	}
	f.beforeRead = func() {}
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
		SaveStatus: func(context.Context) error {
			if f.saveFails {
				return syscall.EIO
			}
			return nil
		},
		ChangeChild: func(context.Context, dagrun.Command) (goesOn bool, reason string, err error) { return true, "", nil },
		ChildRefusal: func(_ context.Context, cmd dagrun.Command) (reason, blocker string, err error) {
			f.beforeRead()
			if cmd.Target.Failure != ir.FailureID(f.children.snapshot().attempt, 0) {
				return dagrun.RefusedStale, "", nil
			}
			return "", "", nil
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

// backOff frees the slot of the child that runs, which runs again after a while.
func (f *runningFanout) backOff() {
	f.children.results <- ir.RunStatus{
		Status:             ir.Queued,
		PendingStepRetries: []ir.PendingStepRetry{{StepName: retriedStep, Interval: childBackoff}},
	}
	synctest.Wait()
}

// retry asks the run to retry the failure of an attempt of the target, and
// returns the reason of a refusal. It returns an error when the run does not
// know yet.
func (f *runningFanout) retry(t *testing.T, attemptID string) (string, error) {
	t.Helper()
	return f.answer(f.rerunCommand(t, attemptID))
}

func (f *runningFanout) rerunCommand(t *testing.T, attemptID string) dagrun.Command {
	t.Helper()
	cmd, err := dagrun.NewRerunCommand(f.targetStep(attemptID),
		dagrun.RerunOptions{IncludeDownstream: true, BypassPreconditions: true}, "", time.Now())
	require.NoError(t, err)
	return cmd
}

// targetStep names the step of the target as an attempt left it.
func (f *runningFanout) targetStep(attemptID string) dagrun.Target {
	return dagrun.Target{
		Path: []dagrun.RetryHop{{Step: fanoutStep, RunID: f.target}},
		Step: retriedStep, Failure: ir.FailureID(attemptID, 0),
	}
}

// answer delivers cmd to the run and returns the reason of a refusal.
func (f *runningFanout) answer(cmd dagrun.Command) (string, error) {
	if err := f.runner.AnswerCommand(f.ctx, f.plan, cmd); err != nil {
		return "", err
	}
	answers := f.runner.Answers()
	return answers[len(answers)-1].Reason, nil
}

func (f *runningFanout) requireAccepted(t *testing.T) {
	t.Helper()
	refusal, err := f.retry(t, originalAttempt)
	require.NoError(t, err)
	require.Empty(t, refusal)
}

func (f *runningFanout) requireRefused(t *testing.T, want, attemptID string) {
	t.Helper()
	refusal, err := f.retry(t, attemptID)
	require.NoError(t, err)
	require.Equal(t, want, refusal)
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
	f.requireRefused(t, dagrun.RefusedStale, originalAttempt)

	f.children.results <- ir.RunStatus{Status: ir.Succeeded, AttemptID: "new"}
	require.NoError(t, <-f.done)
	require.Equal(t, ir.Succeeded, f.status())
}

// heldChildren runs child runs that end when a test sends their result.
type heldChildren struct {
	retryRecorder
	results    chan ir.RunStatus
	loseResult chan struct{}
	// release ends the child run of the step longStep, which is not recorded.
	release chan struct{}
	// refuse makes a retry fail before it creates an attempt.
	refuse atomic.Bool

	stateMu sync.Mutex
	state   childrenState
}

type childrenState struct {
	started      []string
	active, peak int
	request      executor.SubWorkflowRetryRequest
	// attempt is the latest attempt of the target.
	attempt string
}

func (r *heldChildren) snapshot() childrenState {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.state
	state.started = slices.Clone(state.started)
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
		return &ir.RunStatus{Status: ir.Succeeded, DAGRunID: req.RunID}, nil
	}
	if req.DAG.Name == longStep {
		select {
		case <-r.release:
			return &ir.RunStatus{Status: ir.Succeeded, DAGRunID: req.RunID}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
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
		if result.AttemptID != "" {
			r.setAttempt(result.AttemptID)
		}
		result.DAGRunID = req.RunID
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
		if req.RetryPath.Live { // A person asked for it.
			s.attempt = "new"
		}
	})
	return r.Run(ctx, req.SubWorkflowRequest)
}
