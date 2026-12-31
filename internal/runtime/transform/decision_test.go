// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package transform_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/transform"
)

// A chat that ends in a running DAG after a failed turn succeeds with its last
// reply, and shows nothing of the failure.
func TestDecideEndsChatAfterFailedTurn(t *testing.T) {
	t.Parallel()

	step := ir.Step{Name: "plan", Chat: true}
	end, err := dagrun.NewDecisionCommand(dagrun.Target{Step: "plan"}, dagrun.Decision{Outcome: dagrun.OutcomeChatEnded}, "alice", time.Now())
	require.NoError(t, err)
	states, err := transform.Decide(end, []runtime.NodeData{{Step: step, State: runtime.NodeState{
		Status: ir.NodeWaiting, Stdout: "failed.out", ExitCode: 1, Error: errors.New("the agent failed"),
		Chat: &ir.NodeChat{Reply: &ir.ChatReply{Stdout: "reply.out"}},
	}}})
	require.NoError(t, err)

	state := states["plan"]
	assert.Equal(t, ir.NodeSucceeded, state.Status)
	assert.Equal(t, "reply.out", state.Stdout)
	assert.Zero(t, state.ExitCode)
	assert.NoError(t, state.Error)
}
