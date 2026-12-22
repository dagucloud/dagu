// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun/execution"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/require"
)

func TestClearManualFailure(t *testing.T) {
	if windowsShellTest() {
		t.Skip("POSIX shell")
	}
	dir := t.TempDir()
	h := setupRunner(t, func(c *runtime.Config) {
		c.AttemptDir = dir
		c.CheckClearStop = func(context.Context) (bool, error) { return false, nil }
	}, withOnFailure(newStep("failure", withScript("touch failed"))), withOnSuccess(newStep("success", withScript("touch succeeded"))))
	p, err := runtime.NewClearPlan([]*runtime.Node{
		runtime.NewNode(newStep("a", withCommand("echo done")), runtime.NodeState{}),
		runtime.NewNode(newStep("b", withCommand("echo retained")), runtime.NodeState{Status: ir.NodeFailed}),
	})
	require.NoError(t, err)
	ph := planHelper{testHelper: h, Plan: p, workDir: dir}
	ph.assertRun(t, ir.Failed)
	require.Equal(t, ir.NodeSucceeded, p.GetNodeByName("a").Status())
	require.FileExists(t, filepath.Join(dir, "failed"))
	require.NoFileExists(t, filepath.Join(dir, "succeeded"))
}

func TestClearGenerationLogs(t *testing.T) {
	if windowsShellTest() {
		t.Skip("POSIX shell")
	}
	dir := t.TempDir()
	h := setupRunner(t, func(c *runtime.Config) {
		c.AttemptDir = dir
		c.CheckClearStop = func(context.Context) (bool, error) { return false, nil }
	})
	task := newStep("producer", withRetryPolicy(1, 0), withScript(`if [ ! -f first ]; then touch first; echo first-token $TOKEN; exit 1; fi
echo second-token >&2
exit 2`))
	task.LogOutput = ir.LogOutputMerged
	task.ContinueOn.Output = []string{"first-token"}
	ph := h.newPlan(t, task, newStep("consumer", withDepends("producer"), withCommand("echo consumer")))
	ph.contextOpts = []runtime.ContextOption{runtime.WithAttemptID("attempt"), runtime.WithSecrets([]string{"TOKEN=private-value"})}
	ph.assertRun(t, ir.PartiallySucceeded)
	require.Equal(t, ir.NodeSucceeded, ph.GetNodeByName("consumer").Status())
	records, err := execution.History{}.List(dir, "producer")
	require.NoError(t, err)
	require.Len(t, records, 2)
	first, _, err := records[1].Stdout.Page(0)
	require.NoError(t, err)
	require.Contains(t, first, "first-token")
	require.NotContains(t, first, "private-value")
	require.NotContains(t, first, "second-token")
	second, _, err := records[0].Stderr.Page(0)
	require.NoError(t, err)
	require.Equal(t, "second-token\n", second)
}

func TestClearRunning(t *testing.T) {
	if windowsShellTest() {
		t.Skip("POSIX shell")
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		limit        int
		interval     time.Duration
	}{
		{"zero-delay", `if [ ! -e one ]; then touch one; echo first; exit 1; fi
if [ ! -e two ]; then touch two; echo second >&2; exit 2; fi
echo third`, 0, 1, 0},
		{"backoff", `if [ ! -e one ]; then touch one; echo first; exit 1; fi
if [ ! -e two ]; then touch two; echo second >&2; exit 2; fi
echo third`, 0, 1, 500 * time.Millisecond},
		{"step-timeout", `if [ ! -e one ]; then touch one; echo slow; sleep 4; fi
echo recovered`, 300 * time.Millisecond, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			h := setupRunner(t, func(c *runtime.Config) {
				c.AttemptDir = dir
				c.CheckClearStop = func(context.Context) (bool, error) { return false, nil }
			})
			step := newStep("task", withScript(tc.script), withRetryPolicy(tc.limit, tc.interval), withStepTimeout(tc.timeout))
			step.LogOutput = ir.LogOutputMerged
			ph := h.newPlan(t, step, newStep("child", withDepends("task"), withCommand("echo child")), newStep("hold", withScript(`while [ ! -f release ]; do sleep 0.02; done`)))
			ctx, cancel := context.WithTimeout(runtime.NewContext(h.Context, &ir.DAG{Name: "demo", WorkingDir: ph.workDir}, h.cfg.DAGRunID, filepath.Join(dir, "run.log"), runtime.WithAttemptID("source")), 8*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- h.runner.Run(ctx, ph.Plan, nil) }()
			task := ph.GetNodeByName("task")
			in := runtime.ClearInput{Run: ir.NewDAGRunRef("demo", h.cfg.DAGRunID), SourceStatus: ir.Running, StepName: "task", AttemptID: "source"}
			if tc.interval > 0 {
				require.Eventually(t, func() bool { return task.GetRetryCount() == 1 && task.State().ExecutionID != "" }, 3*time.Second, time.Millisecond)
				in.ExecutionID = task.State().ExecutionID
				require.NotEmpty(t, h.runner.Clear(ctx, in).Error)
			}
			var preview runtime.ClearResult
			require.Eventually(t, func() bool {
				in.ExecutionID = task.State().ExecutionID
				preview = h.runner.Clear(ctx, in)
				return preview.Confirmation != ""
			}, 5*time.Second, 5*time.Millisecond)
			require.Equal(t, []string{"child"}, preview.Recheck)
			before, err := execution.History{}.List(dir, "task")
			require.NoError(t, err)
			require.Len(t, before, tc.limit+1)
			if tc.limit == 1 {
				for i, want := range []string{"second\n", "first\n"} {
					require.Equal(t, before[i].Stdout, before[i].Stderr)
					content, next, err := before[i].Stdout.Page(0)
					require.NoError(t, err)
					require.Zero(t, next)
					require.Equal(t, want, content)
				}
			}
			old, err := os.ReadFile(before[0].Stdout.Path)
			require.NoError(t, err)
			in.Confirmation = preview.Confirmation
			require.Empty(t, h.runner.Clear(ctx, in).Error)
			require.NotEmpty(t, h.runner.Clear(ctx, in).Error)
			require.NoError(t, os.WriteFile(filepath.Join(ph.workDir, "release"), nil, 0600))
			require.NoError(t, <-done)
			require.Equal(t, ir.Succeeded, h.runner.Status(ctx, ph.Plan))
			require.Equal(t, ir.NodeSucceeded, ph.GetNodeByName("child").Status())
			require.Equal(t, tc.limit, task.GetRetryCount())
			require.NotEqual(t, in.ExecutionID, task.State().ExecutionID)
			after, err := execution.History{}.List(dir, "task")
			require.NoError(t, err)
			require.Len(t, after, tc.limit+2)
			require.NotEqual(t, before[0].Stdout.Path, after[0].Stdout.Path)
			original, err := os.ReadFile(before[0].Stdout.Path)
			require.NoError(t, err)
			require.Equal(t, old, original)
		})
	}
}
