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

// A step of a build workflow in an ended child run waits for the end of the root
// run, also when includeDownstream would run the later step that used its result.
func TestChildRefusalBuildStep(t *testing.T) {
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
}
