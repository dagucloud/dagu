// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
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

// envProbe records the stdout log that the environment of its run names.
type envProbe struct{ stdout *atomic.Value }

func (envProbe) SetStdout(io.Writer)  {}
func (envProbe) SetStderr(io.Writer)  {}
func (envProbe) Kill(os.Signal) error { return nil }

func (p envProbe) Run(ctx context.Context) error {
	p.stdout.Store(runtime.AllEnvsMap(ctx)[runenv.EnvKeyDAGRunStepStdoutFile])
	return nil
}

// A handler names its stdout log to its action, as a step does, so an
// agent.run handler keeps its stream file next to it.
func TestHandlerNamesItsStdoutLog(t *testing.T) {
	t.Parallel()
	stdout := &atomic.Value{}
	executorType := "test-env-probe-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return envProbe{stdout: stdout}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	r := setupRunner(t, withOnExit(newStep("onExit", withExecutorType(executorType))))
	result := r.newPlan(t, successStep("step")).assertRun(t, ir.Succeeded)
	handler := result.nodeByName(t, "onExit")
	require.NotEmpty(t, handler.State().Stdout)
	assert.Equal(t, handler.State().Stdout, stdout.Load())
}
