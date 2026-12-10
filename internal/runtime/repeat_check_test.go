// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"io"
	"os"
	goruntime "runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// repeatCheckRun is what one execution was told about the check before it.
type repeatCheckRun struct {
	check  *runtimeexec.RepeatCheck
	output string
}

type repeatCheckProbe struct {
	mu   sync.Mutex
	runs []repeatCheckRun
}

func (p *repeatCheckProbe) Run(check *runtimeexec.RepeatCheck) error {
	run := repeatCheckRun{check: check}
	if check != nil {
		data, err := os.ReadFile(check.OutputFile)
		if err != nil {
			return err
		}
		run.output = string(data)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = append(p.runs, run)
	return nil
}

type repeatCheckExecutor struct {
	probe *repeatCheckProbe
	check *runtimeexec.RepeatCheck
}

func (e *repeatCheckExecutor) SetStdout(io.Writer)  {}
func (e *repeatCheckExecutor) SetStderr(io.Writer)  {}
func (e *repeatCheckExecutor) Kill(os.Signal) error { return nil }

func (e *repeatCheckExecutor) SetRepeatCheck(check runtimeexec.RepeatCheck) { e.check = &check }

func (e *repeatCheckExecutor) Run(context.Context) error { return e.probe.Run(e.check) }

// runRepeatUntil runs a step that repeats until condition holds, up to limit
// executions, and returns what each execution was told.
func runRepeatUntil(t *testing.T, condition *ir.Condition, limit int) []repeatCheckRun {
	t.Helper()

	probe := &repeatCheckProbe{}
	executorType := "repeat_check_probe_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &repeatCheckExecutor{probe: probe}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
		registry.UnregisterExecutorCapabilities(executorType)
	})

	plan := setupRunner(t).newPlan(t, newStep("1", func(step *ir.Step) {
		step.ExecutorConfig = ir.ExecutorConfig{Type: executorType}
		step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
		step.RepeatPolicy.Condition = condition
		step.RepeatPolicy.Limit = limit
	}))
	plan.assertRun(t, ir.Succeeded)

	probe.mu.Lock()
	defer probe.mu.Unlock()
	return probe.runs
}

// A failed until check leaves its output for the next execution, not the first.
func TestRepeatUntilGivesFailedCheckOutputToNextExecution(t *testing.T) {
	check := test.ForOS(
		"echo check-failed-output; exit 1",
		"Write-Output 'check-failed-output'; exit 1",
	)

	runs := runRepeatUntil(t, &ir.Condition{Condition: check}, 3)

	require.Len(t, runs, 3)
	assert.Nil(t, runs[0].check)
	for i, attempt := range []int{2, 3} {
		got := runs[i+1]
		require.NotNil(t, got.check)
		assert.Equal(t, attempt, got.check.Attempt)
		assert.Equal(t, 3, got.check.Limit)
		assert.Equal(t, check, got.check.Command)
		assert.Contains(t, got.output, "check-failed-output")
	}
}

// A check that compares a value leaves the reason it was not met.
func TestRepeatUntilExpectedCheckLeavesReason(t *testing.T) {
	runs := runRepeatUntil(t, &ir.Condition{Condition: "unit", Expected: "integration"}, 2)

	require.Len(t, runs, 2)
	require.NotNil(t, runs[1].check)
	assert.Contains(t, runs[1].output, `expected "integration", got "unit"`)
}

// A check that leaves a process holding its output still answers from its exit
// status, and its output reaches the next execution.
func TestRepeatUntilCheckLeavesProcessRunning(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("uses a POSIX background job")
	}

	runs := runRepeatUntil(t, &ir.Condition{Condition: "sleep 3 & exit 0"}, 3)
	require.Len(t, runs, 1)

	runs = runRepeatUntil(t, &ir.Condition{Condition: "sleep 3 & echo check-failed-output; exit 1"}, 2)
	require.Len(t, runs, 2)
	require.NotNil(t, runs[1].check)
	assert.Contains(t, runs[1].output, "check-failed-output")
}
