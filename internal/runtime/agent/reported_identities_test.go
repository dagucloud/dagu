// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
)

// stepCoordinator holds the latest status that it accepted, and mints a token
// only for a step that this status shows at the requested retry and not ended.
type stepCoordinator struct {
	pushErr error
	status  *ir.DAGRunStatus
	pushes  int
}

func (c *stepCoordinator) Push(_ context.Context, status ir.DAGRunStatus) error {
	c.pushes++
	if c.pushErr != nil {
		return c.pushErr
	}
	c.status = &status
	return nil
}

func (c *stepCoordinator) Token(_ context.Context, req identity.TokenRequest) (*identity.Token, error) {
	node, err := c.status.NodeByName(req.Step)
	if err != nil {
		return nil, err
	}
	if node.Status.IsDone() || node.RetryCount != req.StepRetry {
		return nil, errors.New("identity token denied")
	}
	return &identity.Token{ID: "token-1"}, nil
}

// The pushes of a run follow its steps with a delay, so a step's request for a
// token first makes sure that the coordinator knows the step's state. It pushes
// a status only when the latest one would refuse the token.
func TestReportedIdentities(t *testing.T) {
	t.Parallel()
	step := ir.Step{Name: "upload"}
	plan, err := runtime.NewPlan(step)
	require.NoError(t, err)
	coordinator := &stepCoordinator{}
	attempt := newPushedAttempt(runstate.NewNoopAttempt(runstate.BeginAttemptRequest{AttemptID: "attempt-1"}), nil)
	a := &Agent{
		dag: &ir.DAG{Name: "backup", Steps: []ir.Step{step}}, dagRunID: "run-1", dagRunAttemptID: "attempt-1",
		plan: plan, runner: runtime.New(&runtime.Config{}), statusPusher: coordinator,
	}
	source := reportedIdentities{Source: coordinator, report: func(ctx context.Context, step string, retry int) error {
		return a.reportStepOnce(ctx, attempt, step, retry)
	}}
	node := plan.GetNodeByName("upload")
	mint := func() error {
		_, err := source.Token(t.Context(), identity.TokenRequest{Provider: "aws", Step: "upload", StepRetry: node.State().RetryCount})
		return err
	}

	node.SetStatus(ir.NodeRunning)
	require.NoError(t, mint(), "the first status is not pushed yet")
	require.NoError(t, mint())
	assert.Equal(t, 1, coordinator.pushes)

	node.IncRetryCount()
	require.NoError(t, mint(), "the coordinator holds the status before the retry")
	assert.Equal(t, 2, coordinator.pushes)

	node.IncRetryCount()
	coordinator.pushErr = errors.New("connection reset")
	assert.ErrorIs(t, mint(), coordinator.pushErr)
}

// The final status ends the lease, without which no handler gets a token, so it
// waits for the handlers that use an identity.
func TestFinalStatusWaitsForIdentity(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		handlers ir.HandlerOn
		want     bool
	}{
		"Exit":    {ir.HandlerOn{Exit: &ir.Step{Name: "onExit", InheritsIdentity: true}}, true},
		"OptsOut": {ir.HandlerOn{Exit: &ir.Step{Name: "onExit"}}, false},
		"None":    {ir.HandlerOn{}, false},
	} {
		a := &Agent{
			dag:          &ir.DAG{Name: "backup", Identities: []ir.Identity{{Connection: "backup-s3"}}, HandlerOn: test.handlers},
			statusPusher: &stepCoordinator{},
		}
		assert.Equal(t, test.want, a.shouldDelayTerminalStatus(ir.Succeeded), name)
	}
}
