// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package rerun_test

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/rerun"
	"github.com/stretchr/testify/require"
)

func TestChildRefusalBuildStep(t *testing.T) {
	// A step of a build workflow in an ended child run waits for the end of the
	// root run, also when includeDownstream would run the later step that used its
	// result.
	t.Run("retry", func(t *testing.T) {
		child := &ir.DAGRunStatus{
			Name: "child", DAGRunID: "child-run", AttemptID: "attempt", Status: ir.PartiallySucceeded,
			Nodes: []*ir.Node{
				{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed, Build: &ir.BuildExecution{}},
				{Step: ir.Step{Name: "report", Depends: []string{"work"}}, Status: ir.NodeSucceeded},
			},
		}
		target := dagrun.Target{
			Path: []dagrun.RetryHop{{Step: "call", RunID: child.DAGRunID}}, Step: "work", Failure: child.FailureID(child.Nodes[0]),
		}
		cmd, err := dagrun.NewRerunCommand(target, dagrun.RerunOptions{IncludeDownstream: true}, "", time.Now())
		require.NoError(t, err)

		reason, _, err := rerun.ChildRefusal(t.Context(), cmd, func(string) (*ir.DAGRunStatus, error) { return child, nil })
		require.NoError(t, err)
		require.Equal(t, dagrun.RefusedUnsupported, reason)
	})

	// A call of a build workflow does not keep back a change of the run that waits
	// below it.
	t.Run("change of a waiting child run", func(t *testing.T) {
		runs := map[string]*ir.DAGRunStatus{
			"middle-run": {
				Name: "middle", DAGRunID: "middle-run", AttemptID: "attempt", Status: ir.Waiting,
				Nodes: []*ir.Node{
					{Step: ir.Step{Name: "inner", SubDAG: &ir.SubDAG{Name: "deep"}}, Status: ir.NodeRunning, Build: &ir.BuildExecution{}},
				},
			},
			"deep-run": {
				Name: "deep", DAGRunID: "deep-run", AttemptID: "attempt", Status: ir.Waiting,
				Nodes: []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeNotStarted}},
			},
		}
		target := dagrun.Target{
			Path: []dagrun.RetryHop{{Step: "call", RunID: "middle-run"}, {Step: "inner", RunID: "deep-run"}}, Step: "work",
		}
		cmd, err := dagrun.NewHoldCommand(target, true, "", time.Now())
		require.NoError(t, err)

		reason, _, err := rerun.ChildRefusal(t.Context(), cmd, func(runID string) (*ir.DAGRunStatus, error) { return runs[runID], nil })
		require.NoError(t, err)
		require.Empty(t, reason)
	})
}
