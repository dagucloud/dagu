// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
)

// A turn of a run on a worker starts only once the coordinator holds a
// status of the run's attempt, which it checks the turn against. Each
// attempt below loses its first report, so the coordinator would not know
// it when its first turn starts: the first attempt and its retry push their
// status first, a later turn pushes nothing more, and the turn of an
// attempt whose status the coordinator refuses does not start.
func TestReportedConversationStartsAfterStatus(t *testing.T) {
	t.Parallel()

	lost := errors.New("connection reset")
	coordinator := &turnCoordinator{}
	for _, tc := range []struct {
		attemptID string
		pushErrs  []error
		started   []string
		pushes    int
	}{
		{attemptID: "attempt-1", pushErrs: []error{lost}, started: []string{"attempt-1", "attempt-1"}, pushes: 2},
		{attemptID: "attempt-2", pushErrs: []error{lost}, started: []string{"attempt-2", "attempt-2"}, pushes: 2},
		{attemptID: "attempt-3", pushErrs: []error{lost, lost, lost}, pushes: 3},
	} {
		step := ir.Step{Name: "plan", Chat: true}
		plan, err := runtime.NewPlan(step)
		require.NoError(t, err)
		pusher := &scriptedStatusPusher{coordinator: coordinator, errs: tc.pushErrs}
		attempt := newPushedAttempt(runstate.NewNoopAttempt(runstate.BeginAttemptRequest{AttemptID: tc.attemptID}), nil)
		a := &Agent{
			conversations:   turnStore{coordinator},
			dag:             &ir.DAG{Name: "child", Steps: []ir.Step{step}},
			dagRunID:        "child-run",
			dagRunAttemptID: tc.attemptID,
			rootDAGRun:      ir.NewDAGRunRef("parent", "parent-run"),
			plan:            plan,
			runner:          runtime.New(&runtime.Config{}),
			statusPusher:    pusher,
		}
		// The attempt's first report, which the coordinator never gets.
		require.ErrorIs(t, a.writeStatus(t.Context(), attempt, a.Status(t.Context())), lost)

		coordinator.started = nil
		conv, err := a.runConversations(t.Context(), attempt).Open(t.Context(), "plan")
		require.NoError(t, err)
		for range 2 {
			_, _ = conv.StartTurn(t.Context(), dagrun.StartTurnRequest{AttemptID: tc.attemptID, Step: "plan"})
		}
		assert.Equal(t, tc.started, coordinator.started, tc.attemptID)
		assert.Equal(t, tc.pushes, pusher.calls, tc.attemptID)
	}
}

// scriptedStatusPusher fails its pushes with errs in turn, and hands the
// pushes after them to coordinator.
type scriptedStatusPusher struct {
	coordinator *turnCoordinator
	errs        []error
	calls       int
}

func (p *scriptedStatusPusher) Push(_ context.Context, status ir.DAGRunStatus) error {
	p.calls++
	if p.calls <= len(p.errs) {
		return p.errs[p.calls-1]
	}
	p.coordinator.accept(status.AttemptID)
	return nil
}

// turnStore is the conversation store of a run on a worker, whose
// conversations coordinator keeps.
type turnStore struct{ coordinator *turnCoordinator }

func (s turnStore) Open(context.Context, ir.DAGRunRef, string) (dagrun.Conversation, error) {
	return s.coordinator, nil
}

func (s turnStore) Of(string) (dagrun.RunConversations, error) { return s.coordinator, nil }

// turnCoordinator keeps the latest attempt of a run whose status it
// accepted, and starts the turns of that attempt alone.
type turnCoordinator struct {
	dagrun.Conversation

	mu      sync.Mutex
	latest  string
	started []string
}

func (c *turnCoordinator) accept(attemptID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest = attemptID
}

func (c *turnCoordinator) Open(context.Context, string) (dagrun.Conversation, error) { return c, nil }

func (c *turnCoordinator) StartTurn(_ context.Context, req dagrun.StartTurnRequest) (dagrun.ConversationHead, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if req.AttemptID != c.latest {
		return dagrun.ConversationHead{}, errors.New("conversation access denied: the turn's attempt is not the latest one")
	}
	c.started = slices.Concat(c.started, []string{req.AttemptID})
	return dagrun.ConversationHead{}, nil
}
