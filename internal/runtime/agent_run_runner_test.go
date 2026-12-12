// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// agentProbe fails as the executor of an agent.run step does: each
// execution returns an AgentError of one kind, with an exit status of the
// CLI as its cause.
type agentProbe struct {
	kind  runtimeexec.AgentFailureKind
	calls *atomic.Int32
}

func (agentProbe) SetStdout(io.Writer)  {}
func (agentProbe) SetStderr(io.Writer)  {}
func (agentProbe) Kill(os.Signal) error { return nil }

func (p agentProbe) Run(context.Context) error {
	p.calls.Add(1)
	return runtimeexec.NewAgentError(p.kind, 1, "", io.ErrUnexpectedEOF)
}

// A step ends with the exit code of the failure kind of its attempt.
// retry_policy never retries auth_required, retries rate_limited and error
// as for any step, and its exit_code can select the code 75 of a rate limit
// (Spec 091, "Failure kinds").
func TestAgentRunFailureKinds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kind      runtimeexec.AgentFailureKind
		exitCodes []int
		exitCode  int
		calls     int32
	}{
		"auth_required":                  {kind: runtimeexec.AgentKindAuthRequired, exitCode: 77, calls: 1},
		"auth_required selected":         {kind: runtimeexec.AgentKindAuthRequired, exitCodes: []int{77}, exitCode: 77, calls: 1},
		"rate_limited":                   {kind: runtimeexec.AgentKindRateLimited, exitCode: 75, calls: 3},
		"rate_limited selected":          {kind: runtimeexec.AgentKindRateLimited, exitCodes: []int{75}, exitCode: 75, calls: 3},
		"rate_limited another code":      {kind: runtimeexec.AgentKindRateLimited, exitCodes: []int{42}, exitCode: 75, calls: 1},
		"error with the code of the CLI": {kind: runtimeexec.AgentKindError, exitCode: 1, calls: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := &atomic.Int32{}
			executorType := "test-agent-probe-" + t.Name()
			runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return agentProbe{kind: tc.kind, calls: calls}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

			r := setupRunner(t)
			plan := r.newPlan(t, newStep("probe",
				withExecutorType(executorType),
				withRetryPolicy(2, 10*time.Millisecond),
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = tc.exitCodes },
			))
			result := plan.assertRun(t, ir.Failed)
			result.assertNodeStatus(t, "probe", ir.NodeFailed)
			assert.Equal(t, tc.exitCode, result.nodeByName(t, "probe").State().ExitCode)
			assert.Equal(t, tc.calls, calls.Load())
		})
	}
}

// unsettledProbe fails as an executor does whose attempt may have changed
// something it could not confirm.
type unsettledProbe struct{ calls *atomic.Int32 }

func (unsettledProbe) SetStdout(io.Writer)  {}
func (unsettledProbe) SetStderr(io.Writer)  {}
func (unsettledProbe) Kill(os.Signal) error { return nil }

func (p unsettledProbe) Run(context.Context) error {
	p.calls.Add(1)
	return fmt.Errorf("probe: %w", runtimeexec.Unsettled(io.ErrUnexpectedEOF))
}

// A step whose attempt may have changed something it could not confirm
// runs once, whatever its retry or repeat policy, since a second attempt
// could make the change twice.
func TestUnsettledFailureIsNotRetried(t *testing.T) {
	t.Parallel()
	for name, policy := range map[string]stepOption{
		"retry":  withRetryPolicy(2, 10*time.Millisecond),
		"repeat": withRepeatPolicy(true, 10*time.Millisecond),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := &atomic.Int32{}
			executorType := "test-unsettled-probe-" + t.Name()
			runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return unsettledProbe{calls: calls}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

			r := setupRunner(t)
			plan := r.newPlan(t, newStep("probe", withExecutorType(executorType), policy,
				func(step *ir.Step) { step.RepeatPolicy.Limit = 3 },
			))
			result := plan.assertRun(t, ir.Failed)
			result.assertNodeStatus(t, "probe", ir.NodeFailed)
			assert.True(t, result.nodeByName(t, "probe").State().Unsettled)
			assert.Equal(t, int32(1), calls.Load())
		})
	}
}

// An unsettled failure is not retried automatically by DAG-level retry_policy,
// so the failure handler runs immediately instead of waiting for an auto-retry.
func TestUnsettledFailureRunsOnFailure(t *testing.T) {
	t.Parallel()
	calls := &atomic.Int32{}
	failureRuns := &atomic.Int32{}
	probeType := "test-unsettled-handler-probe-" + t.Name()
	handlerType := "test-unsettled-handler-ok-" + t.Name()
	runtimeexec.RegisterExecutor(probeType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return unsettledProbe{calls: calls}, nil
	}, nil, registry.ExecutorCapabilities{})
	runtimeexec.RegisterExecutor(handlerType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return countProbe{calls: failureRuns}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(probeType)
		runtimeexec.UnregisterExecutor(handlerType)
	})

	r := setupRunner(t,
		withDAGAutoRetry(0, 2, true),
		withOnFailure(newStep("onFailure", withExecutorType(handlerType))),
	)
	result := r.newPlan(t, newStep("probe", withExecutorType(probeType))).assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "probe", ir.NodeFailed)
	assert.True(t, result.nodeByName(t, "probe").State().Unsettled)
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, int32(1), failureRuns.Load())
}

// If a settled step fails while automatic DAG retries remain, onFailure is
// initially deferred; if onExit then fails unsettled, automatic retries will
// be skipped so the deferred onFailure must still run.
func TestUnsettledOnExitRunsDeferredOnFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		exitUnsettled bool
		wantFailure   int32
	}{
		"unsettled onExit runs deferred onFailure": {exitUnsettled: true, wantFailure: 1},
		"settled onExit keeps onFailure deferred":  {exitUnsettled: false, wantFailure: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stepCalls := &atomic.Int32{}
			exitCalls := &atomic.Int32{}
			failureRuns := &atomic.Int32{}
			stepType := "test-settled-step-" + t.Name()
			exitType := "test-exit-probe-" + t.Name()
			handlerType := "test-failure-probe-" + t.Name()
			runtimeexec.RegisterExecutor(stepType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return settledFailProbe{calls: stepCalls}, nil
			}, nil, registry.ExecutorCapabilities{})
			runtimeexec.RegisterExecutor(exitType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				if tc.exitUnsettled {
					return unsettledProbe{calls: exitCalls}, nil
				}
				return settledFailProbe{calls: exitCalls}, nil
			}, nil, registry.ExecutorCapabilities{})
			runtimeexec.RegisterExecutor(handlerType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return countProbe{calls: failureRuns}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() {
				runtimeexec.UnregisterExecutor(stepType)
				runtimeexec.UnregisterExecutor(exitType)
				runtimeexec.UnregisterExecutor(handlerType)
			})

			r := setupRunner(t,
				withDAGAutoRetry(0, 2, true),
				withOnExit(newStep("onExit", withExecutorType(exitType))),
				withOnFailure(newStep("onFailure", withExecutorType(handlerType))),
			)
			result := r.newPlan(t, newStep("step", withExecutorType(stepType))).assertRun(t, ir.Failed)
			result.assertNodeStatus(t, "step", ir.NodeFailed)
			assert.False(t, result.nodeByName(t, "step").State().Unsettled)
			assert.Equal(t, int32(1), stepCalls.Load())
			assert.Equal(t, int32(1), exitCalls.Load())
			assert.Equal(t, tc.wantFailure, failureRuns.Load())
		})
	}
}

type settledFailProbe struct{ calls *atomic.Int32 }

func (settledFailProbe) SetStdout(io.Writer)  {}
func (settledFailProbe) SetStderr(io.Writer)  {}
func (settledFailProbe) Kill(os.Signal) error { return nil }
func (p settledFailProbe) Run(context.Context) error {
	p.calls.Add(1)
	return io.ErrUnexpectedEOF
}

// A DAG-level timeout on an unsettled step aborts the node while failing the
// run; the unsettled flag still runs onFailure immediately instead of waiting
// for an automatic DAG retry.
func TestUnsettledDAGTimeoutRunsOnFailure(t *testing.T) {
	t.Parallel()
	calls := &atomic.Int32{}
	failureRuns := &atomic.Int32{}
	probeType := "test-unsettled-dag-timeout-probe-" + t.Name()
	handlerType := "test-unsettled-dag-timeout-ok-" + t.Name()
	runtimeexec.RegisterExecutor(probeType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return blockingUnsettledProbe{calls: calls}, nil
	}, nil, registry.ExecutorCapabilities{})
	runtimeexec.RegisterExecutor(handlerType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return countProbe{calls: failureRuns}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(probeType)
		runtimeexec.UnregisterExecutor(handlerType)
	})

	// The timeout leaves the step time to start on a slow host: a deadline
	// that passes first aborts the step before its executor runs.
	r := setupRunner(t,
		withTimeout(time.Second),
		withDAGAutoRetry(0, 2, true),
		withOnFailure(newStep("onFailure", withExecutorType(handlerType))),
	)
	result := r.newPlan(t, newStep("probe", withExecutorType(probeType))).assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "probe", ir.NodeAborted)
	assert.True(t, result.nodeByName(t, "probe").State().Unsettled)
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, int32(1), failureRuns.Load())
}

// A step-level timeout that arrives while an operation is unsettled preserves
// the unsettled flag and prevents step-level retries and repeats.
func TestUnsettledStepTimeoutPreservesFlag(t *testing.T) {
	t.Parallel()
	calls := &atomic.Int32{}
	probeType := "test-unsettled-step-timeout-probe-" + t.Name()
	runtimeexec.RegisterExecutor(probeType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return timedOutUnsettledProbe{calls: calls}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(probeType) })

	r := setupRunner(t)
	result := r.newPlan(t, newStep("probe",
		withExecutorType(probeType),
		withRetryPolicy(2, 10*time.Millisecond),
		withRepeatPolicy(true, 10*time.Millisecond),
		func(step *ir.Step) {
			step.Timeout = time.Minute
			step.RepeatPolicy.Limit = 3
		},
	)).assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "probe", ir.NodeFailed)
	assert.True(t, result.nodeByName(t, "probe").State().Unsettled)
	assert.Equal(t, int32(1), calls.Load())
}

// An output-capture failure after an unsettled step error still preserves the
// unsettled marker so step-level retry and repeat policies do not rerun it.
func TestUnsettledOutputCaptureErrorNoRetry(t *testing.T) {
	t.Parallel()
	calls := &atomic.Int32{}
	probeType := "test-unsettled-output-capture-probe-" + t.Name()
	runtimeexec.RegisterExecutor(probeType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &oversizedUnsettledProbe{calls: calls}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(probeType) })

	r := setupRunner(t)
	result := r.newPlan(t, newStep("probe",
		withExecutorType(probeType),
		withOutput("OUT"),
		withRetryPolicy(2, 10*time.Millisecond),
		withRepeatPolicy(true, 10*time.Millisecond),
		func(step *ir.Step) { step.RepeatPolicy.Limit = 3 },
	)).assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "probe", ir.NodeFailed)
	state := result.nodeByName(t, "probe").State()
	assert.True(t, state.Unsettled)
	assert.ErrorContains(t, state.Error, "output exceeded maximum size limit")
	assert.Equal(t, int32(1), calls.Load())
}

// A manual retry plan resets a failed unsettled node so a person can rerun it
// after checking the application, clearing the unsettled marker for the new attempt.
func TestUnsettledManualRetryClearsFlag(t *testing.T) {
	t.Parallel()

	step := ir.Step{Name: "probe"}
	dag := &ir.DAG{Name: "manual-retry", Steps: []ir.Step{step}}
	node := runtime.NewNode(step, runtime.NodeState{
		Status:    ir.NodeFailed,
		Error:     runtimeexec.Unsettled(io.ErrUnexpectedEOF),
		Unsettled: true,
	})

	retryPlan, err := runtime.CreateRetryPlan(t.Context(), dag, node)
	require.NoError(t, err)
	reset := retryPlan.GetNodeByName("probe")
	require.NotNil(t, reset)
	assert.Equal(t, ir.NodeNotStarted, reset.State().Status)
	assert.False(t, reset.State().Unsettled)
	assert.Nil(t, reset.State().Error)
}

type blockingUnsettledProbe struct{ calls *atomic.Int32 }

func (blockingUnsettledProbe) SetStdout(io.Writer)  {}
func (blockingUnsettledProbe) SetStderr(io.Writer)  {}
func (blockingUnsettledProbe) Kill(os.Signal) error { return nil }
func (p blockingUnsettledProbe) Run(ctx context.Context) error {
	p.calls.Add(1)
	<-ctx.Done()
	return fmt.Errorf("probe: %w", runtimeexec.Unsettled(io.ErrUnexpectedEOF))
}

// timedOutUnsettledProbe fails as an executor does whose deadline passed
// while an operation was unsettled, without waiting for a deadline.
type timedOutUnsettledProbe struct{ calls *atomic.Int32 }

func (timedOutUnsettledProbe) SetStdout(io.Writer)  {}
func (timedOutUnsettledProbe) SetStderr(io.Writer)  {}
func (timedOutUnsettledProbe) Kill(os.Signal) error { return nil }
func (p timedOutUnsettledProbe) Run(context.Context) error {
	p.calls.Add(1)
	return fmt.Errorf("probe: %w", runtimeexec.Unsettled(context.DeadlineExceeded))
}

type oversizedUnsettledProbe struct {
	calls  *atomic.Int32
	stdout io.Writer
}

func (p *oversizedUnsettledProbe) SetStdout(w io.Writer) { p.stdout = w }
func (*oversizedUnsettledProbe) SetStderr(io.Writer)     {}
func (*oversizedUnsettledProbe) Kill(os.Signal) error    { return nil }
func (p *oversizedUnsettledProbe) Run(context.Context) error {
	p.calls.Add(1)
	if p.stdout != nil {
		_, _ = p.stdout.Write(bytes.Repeat([]byte("x"), 1024*1024+16))
	}
	return fmt.Errorf("probe: %w", runtimeexec.Unsettled(io.ErrUnexpectedEOF))
}

type countProbe struct{ calls *atomic.Int32 }

func (countProbe) SetStdout(io.Writer)  {}
func (countProbe) SetStderr(io.Writer)  {}
func (countProbe) Kill(os.Signal) error { return nil }
func (p countProbe) Run(context.Context) error {
	p.calls.Add(1)
	return nil
}

// logProbe records the stdout log that the runner gives it.
type logProbe struct{ stdout *atomic.Value }

func (logProbe) SetStdout(io.Writer)        {}
func (logProbe) SetStderr(io.Writer)        {}
func (logProbe) Kill(os.Signal) error       { return nil }
func (logProbe) Run(context.Context) error  { return nil }
func (p logProbe) SetStdoutLog(path string) { p.stdout.Store(path) }

// A handler gives its action its stdout log, as a step does, so an
// agent.run handler keeps its stream file next to it.
func TestHandlerGivesItsStdoutLog(t *testing.T) {
	t.Parallel()
	stdout := &atomic.Value{}
	executorType := "test-log-probe-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return logProbe{stdout: stdout}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	r := setupRunner(t, withOnExit(newStep("onExit", withExecutorType(executorType))))
	result := r.newPlan(t, successStep("step")).assertRun(t, ir.Succeeded)
	handler := result.nodeByName(t, "onExit")
	require.NotEmpty(t, handler.State().Stdout)
	assert.Equal(t, handler.State().Stdout, stdout.Load())
}
