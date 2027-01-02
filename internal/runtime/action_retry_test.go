// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/action"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The retry policy of an action step does not repeat a child run that failed
// unsettled or that a person rejected, also when the step fails because the
// outputs of the child do not match the schema of the action.
func TestActionChildRetryPolicy(t *testing.T) {
	t.Parallel()

	const (
		failed   = "child failed"
		rejected = "was rejected"
		mismatch = "action output does not match outputs schema"
	)
	childErr := errors.New(failed)

	for _, tc := range []struct {
		name string
		runs *childRuns
		// needsOutput makes the action require an output that no child has.
		needsOutput   bool
		wantErr       string
		wantUnsettled bool
		wantRuns      int
	}{
		{name: "Unsettled", runs: &childRuns{err: childErr, unsettled: true}, wantErr: failed, wantUnsettled: true, wantRuns: 1},
		{name: "Rejected", runs: &childRuns{status: ir.Rejected}, wantErr: rejected, wantUnsettled: true, wantRuns: 1},
		{name: "RejectedWithError", runs: &childRuns{status: ir.Rejected, err: childErr}, wantErr: failed, wantUnsettled: true, wantRuns: 1},
		{name: "Settled", runs: &childRuns{err: childErr}, wantErr: failed, wantRuns: 3},
		{name: "Succeeded", runs: &childRuns{}, wantRuns: 1},
		{name: "UnsettledNoOutput", runs: &childRuns{err: childErr, unsettled: true}, needsOutput: true, wantErr: mismatch, wantUnsettled: true, wantRuns: 1},
		{name: "RejectedNoOutput", runs: &childRuns{status: ir.Rejected}, needsOutput: true, wantErr: mismatch, wantUnsettled: true, wantRuns: 1},
		{name: "SettledNoOutput", runs: &childRuns{err: childErr}, needsOutput: true, wantErr: mismatch, wantRuns: 3},
		{name: "SucceededNoOutput", runs: &childRuns{}, needsOutput: true, wantErr: mismatch, wantRuns: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			manifest := "apiVersion: v1alpha1\nname: publish\ndag: workflow.yaml\n"
			if tc.needsOutput {
				manifest += "outputs: {type: object, required: [url]}\n"
			}
			actionDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(actionDir, "dagu-action.yaml"), []byte(manifest), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(actionDir, "workflow.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))

			r := setupRunner(t)
			r.Context = executor.WithSubWorkflowRunner(r.Context, tc.runs)
			step := newStep("publish", withExecutorType(ir.ExecutorTypeAction), withRetryPolicy(2, time.Millisecond))
			step.ExecutorConfig.Config = map[string]any{"ref": "source:" + actionDir + "@local"}
			plan := r.newPlan(t, step)
			plan.steps = []ir.Step{step}
			plan.contextOpts = []runtime.ContextOption{
				runtime.WithRootDAGRun(runtime.NewDAGRunRef("test_dag", r.cfg.DAGRunID)),
			}

			wantStatus := ir.Failed
			if tc.wantErr == "" {
				wantStatus = ir.Succeeded
			}
			state := plan.assertRun(t, wantStatus).nodeByName(t, "publish").State()

			if tc.wantErr != "" {
				require.ErrorContains(t, state.Error, tc.wantErr)
			}
			assert.Equal(t, tc.wantUnsettled, state.Unsettled)
			assert.Len(t, tc.runs.started(), tc.wantRuns)
		})
	}
}
