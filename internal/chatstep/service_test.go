// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v3/internal/chatstep"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	planStep = "plan"
	nextStep = "next"
)

var (
	rootRef  = ir.NewDAGRunRef("deploy", "run-1")
	childRef = ir.NewDAGRunRef("child", "child-1")
	alice    = chatstep.Actor{Name: "alice", ID: "u-1"}
)

// A message waits in the step's status for the turn that the resumed run
// runs, and is audited with its size, never its text.
func TestSend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.service.Now = func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) }
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))

	result, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, "use token s3cr3t", alice)
	require.NoError(t, err)

	assert.True(t, result.Resumed)
	node := f.node(t, rootRef, ir.DAGRunRef{})
	assert.Equal(t, ir.NodeNotStarted, node.Status)
	require.NotNil(t, node.Chat.PendingMessage())
	assert.Equal(t, "use token s3cr3t", node.Chat.PendingMessage().Content)
	assert.Equal(t, "alice", node.Chat.PendingMessage().By)
	assert.Equal(t, "2026-12-20T01:02:03Z", node.Chat.PendingMessage().At)
	assert.Equal(t, []string{"run " + rootRef.String()}, f.resumer.calls)
	require.Len(t, f.audits, 1)
	assert.Equal(t, chatstep.AuditMessage, f.audits[0].action)
	assert.Equal(t, 16, f.audits[0].details["message_bytes"])
	assert.NotContains(t, f.audits[0].details, "message")
}

// Two messages that a person sends in the same instant with the same content
// are different messages.
func TestSendEqualMessages(t *testing.T) {
	t.Parallel()
	ids := make([]string, 2)
	for i := range ids {
		f := newFixture(t)
		f.service.Now = func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) }
		f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))
		_, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, "continue", alice)
		require.NoError(t, err)
		ids[i] = f.node(t, rootRef, ir.DAGRunRef{}).Chat.PendingMessage().ID
	}
	assert.NotEmpty(t, ids[0])
	assert.NotEqual(t, ids[0], ids[1])
}

// Ending a chat without an approval gate succeeds the step and resumes the
// run. With a gate, the step waits for its approval and the run waits too.
func TestEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		approval *ir.ApprovalConfig
		status   ir.NodeStatus
		resumed  bool
	}{
		{"NoGate", nil, ir.NodeSucceeded, true},
		{"Gate", &ir.ApprovalConfig{Prompt: "Proceed?"}, ir.NodeWaiting, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			// The step after another gate can start, as while an approval of that
			// gate resumes the run.
			ready := &ir.Node{Step: ir.Step{Name: "ready"}, Status: ir.NodeNotStarted}
			f.writeRun(t, rootRef, ir.DAGRunRef{}, append(chatNodes(tc.approval), ready))

			result, err := f.service.End(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, alice)
			require.NoError(t, err)

			assert.Equal(t, tc.resumed, result.Resumed)
			node := f.node(t, rootRef, ir.DAGRunRef{})
			assert.Equal(t, tc.status, node.Status)
			assert.True(t, node.Chat.Ended())
			assert.Equal(t, "alice", node.Chat.EndedBy)
			assert.Equal(t, tc.resumed, len(f.resumer.calls) == 1)
			require.Len(t, f.audits, 1)
			assert.Equal(t, chatstep.AuditEnd, f.audits[0].action)
		})
	}
}

// A chat whose first turn failed has no reply to end with.
func TestEndUnreplied(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	nodes := chatNodes(nil)
	nodes[0].Chat = &ir.NodeChat{}
	f.writeRun(t, rootRef, ir.DAGRunRef{}, nodes)

	_, err := f.service.End(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, alice)
	require.ErrorIs(t, err, chatstep.ErrConflict)
	require.ErrorContains(t, err, "chat has no reply yet: send a message to step plan first")
	assert.Equal(t, ir.NodeWaiting, f.node(t, rootRef, ir.DAGRunRef{}).Status)
	assert.Empty(t, f.resumer.calls)
}

// A message sent while the approval gate of an ended chat waits resumes the
// run for the turn that answers it.
func TestSendAtGate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(&ir.ApprovalConfig{}))
	target := chatstep.Target{Root: rootRef, Step: planStep}
	_, err := f.service.End(t.Context(), target, alice)
	require.NoError(t, err)

	result, err := f.service.Send(t.Context(), target, "One more change.", alice)
	require.NoError(t, err)

	assert.True(t, result.Resumed)
	node := f.node(t, rootRef, ir.DAGRunRef{})
	assert.Equal(t, ir.NodeNotStarted, node.Status)
	assert.False(t, node.Chat.Ended())
}

// A message to a chat step of a sub DAG-run and the end of its chat resume
// the sub DAG-run as one of its root, and are audited as actions on a sub
// DAG-run.
func TestSubDAGRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, []*ir.Node{{Step: ir.Step{Name: "call"}, Status: ir.NodeWaiting}})
	child := f.writeRun(t, childRef, rootRef, chatNodes(nil))
	target := chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep}

	_, err := f.service.Send(t.Context(), target, "Take plan B.", alice)
	require.NoError(t, err)
	assert.Equal(t, ir.NodeNotStarted, f.node(t, childRef, rootRef).Status)

	f.write(t, childRef, rootRef, child)
	_, err = f.service.End(t.Context(), target, alice)
	require.NoError(t, err)
	assert.Equal(t, ir.NodeSucceeded, f.node(t, childRef, rootRef).Status)

	assert.Equal(t, []string{
		"sub " + rootRef.String() + " " + rootRef.String() + " child-1 plan",
		"sub " + rootRef.String() + " " + rootRef.String() + " child-1 plan",
	}, f.resumer.calls)
	require.Len(t, f.audits, 2)
	assert.Equal(t, "sub_"+chatstep.AuditMessage, f.audits[0].action)
	assert.Equal(t, "child-1", f.audits[0].details["sub_dag_run_id"])
	assert.Equal(t, "sub_"+chatstep.AuditEnd, f.audits[1].action)
}

// A root that cannot give a message to its sub DAG-run starts to wait a moment
// after it. A message sent in between waits for the root, and one sent while the
// root is busy with something else is refused at once.
func TestSubDAGRunBeforeRootWaits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ago     time.Duration
		refusal string
	}{
		"turn just ended":   {},
		"turn ended before": {ago: time.Hour, refusal: "While the root run is running, only a plain or parallel call can continue a child run that waits. Try again once the root run waits too."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			root := f.writeRun(t, rootRef, ir.DAGRunRef{}, []*ir.Node{{Step: ir.Step{Name: "call"}, Status: ir.NodeWaiting}})
			root.Status = ir.Running
			f.write(t, rootRef, ir.DAGRunRef{}, root)
			child := f.writeRun(t, childRef, rootRef, chatNodes(nil))
			child.FinishedAt = time.Now().Add(-tc.ago).UTC().Format(time.RFC3339Nano)
			f.write(t, childRef, rootRef, child)
			// The service first reads the root while it runs.
			reads := 0
			f.service.Authorize = func(context.Context, *ir.DAGRunStatus) error {
				if reads++; reads == 2 && tc.refusal == "" {
					root.Status = ir.Waiting
					f.write(t, rootRef, ir.DAGRunRef{}, root)
				}
				return nil
			}

			_, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep}, "Take plan B.", alice)

			if tc.refusal != "" {
				require.ErrorIs(t, err, chatstep.ErrConflict)
				assert.EqualError(t, err, tc.refusal)
				assert.Empty(t, f.resumer.calls)
				return
			}
			require.NoError(t, err)
			assert.Len(t, f.resumer.calls, 1)
		})
	}
}

// dag.enqueue stores its child as a DAG-run of its own, which a step of the
// parent lists. A chat step of the child is reached through the parent, which
// need not wait, and the child resumes as its own storage root.
func TestEnqueuedSubDAGRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := f.writeRun(t, rootRef, ir.DAGRunRef{}, []*ir.Node{{
		Step:    ir.Step{Name: "enqueue"},
		Status:  ir.NodeSucceeded,
		SubRuns: []ir.SubDAGRun{{DAGRunID: childRef.ID, DAGName: childRef.Name}},
	}})
	parent.Status = ir.Succeeded
	f.write(t, rootRef, ir.DAGRunRef{}, parent)
	f.writeRun(t, childRef, ir.DAGRunRef{}, chatNodes(nil))
	target := chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep}

	// The caller also needs the permission for the root.
	denied := errors.New("denied")
	f.service.Authorize = func(_ context.Context, status *ir.DAGRunStatus) error {
		if status.DAGRun() == rootRef {
			return denied
		}
		return nil
	}
	_, err := f.service.End(t.Context(), target, alice)
	require.ErrorIs(t, err, denied)
	f.service.Authorize = nil

	result, err := f.service.End(t.Context(), target, alice)
	require.NoError(t, err)

	assert.True(t, result.Resumed)
	assert.Equal(t, ir.NodeSucceeded, f.node(t, childRef, ir.DAGRunRef{}).Status)
	assert.Equal(t, []string{
		"sub " + rootRef.String() + " " + childRef.String() + " child-1 plan",
	}, f.resumer.calls)
	conversation, err := f.service.Conversation(t.Context(), target)
	require.NoError(t, err)
	assert.True(t, conversation.Ended)
}

// An action that cannot apply changes nothing, resumes nothing, and audits
// nothing.
func TestRefused(t *testing.T) {
	t.Parallel()
	running := chatNodes(nil)
	running[0].Status = ir.NodeRunning
	ended := chatNodes(nil)
	ended[0].Status = ir.NodeSucceeded
	ended[0].Chat = &ir.NodeChat{EndedAt: "2026-12-20T00:00:00Z"}
	for _, tc := range []struct {
		name    string
		nodes   []*ir.Node
		runOK   bool
		target  chatstep.Target
		message string
		want    error
	}{
		{"TurnRuns", running, true, chatstep.Target{Root: rootRef, Step: planStep}, "hi", chatstep.ErrConflict},
		{"Ended", ended, true, chatstep.Target{Root: rootRef, Step: planStep}, "hi", chatstep.ErrConflict},
		{"NotChatStep", chatNodes(nil), true, chatstep.Target{Root: rootRef, Step: nextStep}, "hi", dagrun.ErrNotChatStep},
		{"EmptyMessage", chatNodes(nil), true, chatstep.Target{Root: rootRef, Step: planStep}, " ", dagrun.ErrInvalidChatMessage},
		{"MissingStep", chatNodes(nil), true, chatstep.Target{Root: rootRef, Step: "none"}, "hi", chatstep.ErrStepNotFound},
		{"MissingRun", chatNodes(nil), true, chatstep.Target{Root: ir.NewDAGRunRef("deploy", "none"), Step: planStep}, "hi", chatstep.ErrRunNotFound},
		{"RunEnded", chatNodes(nil), false, chatstep.Target{Root: rootRef, Step: planStep}, "hi", chatstep.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			status := f.writeRun(t, rootRef, ir.DAGRunRef{}, tc.nodes)
			if !tc.runOK {
				status.Status = ir.Failed
				f.write(t, rootRef, ir.DAGRunRef{}, status)
			}

			_, err := f.service.Send(t.Context(), tc.target, tc.message, alice)
			require.ErrorIs(t, err, tc.want)

			assert.Equal(t, tc.nodes[0].Status, f.node(t, rootRef, ir.DAGRunRef{}).Status)
			assert.Empty(t, f.resumer.calls)
			assert.Empty(t, f.audits)
		})
	}
}

// A caller that may not act on the run changes nothing.
func TestAuthorize(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))
	denied := errors.New("denied")
	f.service.Authorize = func(context.Context, *ir.DAGRunStatus) error { return denied }

	_, err := f.service.End(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, alice)
	require.ErrorIs(t, err, denied)
	assert.Equal(t, ir.NodeWaiting, f.node(t, rootRef, ir.DAGRunRef{}).Status)
}

// A run parks when a release reaches it. The run refuses the release, which its
// process could not follow up anymore, so the release takes effect in the store
// and the run resumes. A hold at the same moment stays, and resumes nothing.
func TestHoldMeetsPark(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("Hold_%t", held), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			nodes := chatNodes(nil)
			nodes[0].Status, nodes[0].Hold = ir.NodeOnHold, &ir.StepHold{By: "bob", At: "2026-12-20T00:00:00Z"}
			f.writeParkingRun(t, nodes)
			step := planStep
			if held {
				step = nextStep
			}

			result, err := f.service.SetHold(t.Context(), chatstep.Target{Root: rootRef, Step: step}, held, alice)
			require.NoError(t, err)

			stored, err := f.attempt(t, rootRef, ir.DAGRunRef{}).ReadStatus(t.Context())
			require.NoError(t, err)
			require.Len(t, stored.Answers, 1)
			assert.Equal(t, dagrun.RefusedWaiting, stored.Answers[0].Reason)
			plan, next := stored.Nodes[0], stored.Nodes[1]
			assert.Equal(t, ir.NodeNotStarted, next.Status)
			assert.Equal(t, !held, result.Resumed)
			require.Len(t, f.audits, 1)
			if held {
				assert.Equal(t, ir.NodeOnHold, plan.Status)
				assert.Equal(t, "bob", plan.Hold.By)
				assert.Equal(t, "alice", next.Hold.By)
				assert.Empty(t, f.resumer.calls)
				assert.Equal(t, chatstep.AuditHold, f.audits[0].action)
				return
			}
			assert.Equal(t, ir.NodeNotStarted, plan.Status)
			assert.Nil(t, plan.Hold)
			assert.Equal(t, []string{"run " + rootRef.String()}, f.resumer.calls)
			assert.Equal(t, chatstep.AuditRelease, f.audits[0].action)
		})
	}
}

// A step of a waiting run on a worker is held only when the coordinator keeps an
// older worker, which would start the step, from continuing the run.
func TestHoldWaitingOnWorker(t *testing.T) {
	t.Parallel()
	for _, unsupported := range []error{nil, dagrun.ErrCommandUnsupported} {
		f := newFixture(t)
		status := f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))
		status.WorkerID = "worker-1"
		f.write(t, rootRef, ir.DAGRunRef{}, status)
		f.service.Owner = remoteOwner{err: unsupported}

		_, err := f.service.SetHold(t.Context(), chatstep.Target{Root: rootRef, Step: nextStep}, true, alice)

		stored, readErr := f.attempt(t, rootRef, ir.DAGRunRef{}).ReadStatus(t.Context())
		require.NoError(t, readErr)
		if unsupported != nil {
			require.ErrorIs(t, err, chatstep.ErrConflict)
			require.ErrorContains(t, err, "older version")
			assert.Nil(t, stored.Nodes[1].Hold)
			continue
		}
		require.NoError(t, err)
		assert.NotNil(t, stored.Nodes[1].Hold)
	}
}

// A message and the restart of an agent session go to a run that runs on a worker, also
// to a sub DAG-run. An older worker refuses them.
func TestRunningOnWorker(t *testing.T) {
	t.Parallel()
	send := func(f *fixture, target chatstep.Target) error {
		_, err := f.service.Send(t.Context(), target, "Ship it.", alice)
		return err
	}
	restart := func(f *fixture, target chatstep.Target) error {
		_, err := f.service.RestartAgent(t.Context(), target, alice)
		return err
	}
	for name, tc := range map[string]struct {
		inChild bool
		act     func(*fixture, chatstep.Target) error
	}{
		"Message":        {act: send},
		"Restart":        {act: restart},
		"MessageInChild": {act: send, inChild: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			target := chatstep.Target{Root: rootRef, Step: planStep}
			nodes := chatNodes(nil)
			nodes[0].AgentSession = &ir.AgentSession{Provider: "opencode"}
			if tc.inChild {
				_, child := f.writeWaitingChild(t, nodes)
				child.Status, child.WorkerID = ir.Running, "worker-1"
				f.write(t, childRef, rootRef, child)
				target.SubDAGRunID = childRef.ID
			} else {
				status := f.writeRun(t, rootRef, ir.DAGRunRef{}, nodes)
				status.Status, status.WorkerID = ir.Running, "worker-1"
				f.write(t, rootRef, ir.DAGRunRef{}, status)
			}
			owner := &countingOwner{remoteOwner: remoteOwner{err: dagrun.ErrCommandUnsupported}}
			f.service.Owner = owner

			require.ErrorIs(t, tc.act(f, target), chatstep.ErrConflict)
			assert.Positive(t, owner.rings)
		})
	}
}

// The root run on a worker changes its waiting child run, unless its coordinator is an
// older one.
func TestWaitingChildOnWorker(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root, _ := f.writeWaitingChild(t, chatNodes(nil))
	root.WorkerID = "worker-1"
	f.write(t, rootRef, ir.DAGRunRef{}, root)
	rings := 0
	f.service.Owner = parkingOwner(func() {
		rings++
		commands := commandsOf(t, f.attempt(t, rootRef, ir.DAGRunRef{}))
		root.Answers = []ir.CommandAnswer{{
			ID: commands[len(commands)-1].ID, Verdict: ir.CommandRefused, Reason: dagrun.RefusedUnsupported,
		}}
		f.write(t, rootRef, ir.DAGRunRef{}, root)
	})
	target := chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep}

	_, err := f.service.Send(t.Context(), target, "Ship it.", alice)
	require.ErrorContains(t, err, "older version")
	target.Step = nextStep
	_, err = f.service.SetHold(t.Context(), target, true, alice)
	require.ErrorContains(t, err, "older version")
	assert.Equal(t, 2, rings)
}

// A run parks when a message reaches it. The message is applied to the parked run,
// once, unless another turn of the chat has run since the person sent it.
func TestSendMeetsPark(t *testing.T) {
	t.Parallel()
	for _, nextTurn := range []bool{false, true} {
		t.Run(fmt.Sprintf("NextTurn_%t", nextTurn), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			nodes := chatNodes(nil)
			f.writeParkingRun(t, nodes)
			if nextTurn {
				park := f.service.Owner
				f.service.Owner = parkingOwner(func() {
					nodes[0].Stdout = "turn-2.out"
					_ = park.RingRun(t.Context(), nil, dagrun.Command{})
				})
			}

			result, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, "Take plan B.", alice)

			node := f.node(t, rootRef, ir.DAGRunRef{})
			if nextTurn {
				require.ErrorIs(t, err, chatstep.ErrConflict)
				require.EqualError(t, err, "step plan has changed since")
				assert.Equal(t, ir.NodeWaiting, node.Status)
				assert.Empty(t, f.resumer.calls)
				return
			}
			require.NoError(t, err)
			assert.True(t, result.Resumed)
			require.NotNil(t, node.Chat.PendingMessage())
			assert.Len(t, f.resumer.calls, 1)
			assert.Len(t, f.audits, 1)
		})
	}
}

// gateNodes returns two waiting approval gates, plan and other, with the step next
// after plan.
func gateNodes() []*ir.Node {
	nodes := chatNodes(&ir.ApprovalConfig{})
	nodes[0].Step.Chat = false
	other := ir.Step{Name: "other", Approval: &ir.ApprovalConfig{}}
	return append(nodes, &ir.Node{Step: other, Status: ir.NodeWaiting})
}

// A decision that meets the end of a run is refused by the run and applied to the
// parked one, once.
func TestDecideMeetsPark(t *testing.T) {
	t.Parallel()
	for _, outcome := range []dagrun.Outcome{dagrun.OutcomeApproved, dagrun.OutcomeRejected, dagrun.OutcomePushedBack} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.writeParkingRun(t, gateNodes())
			target := chatstep.Target{Root: rootRef, Step: planStep}

			result, err := f.service.Decide(t.Context(), target, dagrun.Decision{Outcome: outcome}, alice)
			require.NoError(t, err)

			stored, err := f.attempt(t, rootRef, ir.DAGRunRef{}).ReadStatus(t.Context())
			require.NoError(t, err)
			require.Len(t, stored.Answers, 1)
			assert.Equal(t, dagrun.RefusedWaiting, stored.Answers[0].Reason)
			require.Len(t, f.audits, 1)
			_, err = f.service.Decide(t.Context(), target, dagrun.Decision{Outcome: outcome}, alice)
			require.ErrorContains(t, err, "is not waiting for approval")
			require.Len(t, f.audits, 1)

			details := map[string]any{"dag_name": rootRef.Name, "dag_run_id": rootRef.ID, "step_name": planStep, "resumed": true}
			switch outcome { //nolint:exhaustive // The others are decided above.
			case dagrun.OutcomeApproved:
				assert.Equal(t, ir.NodeSucceeded, stored.Nodes[0].Status)
				assert.Equal(t, audited{action: chatstep.AuditApprove, details: details}, f.audits[0])
			case dagrun.OutcomeRejected:
				delete(details, "resumed")
				assert.Equal(t, ir.Rejected, stored.Status)
				assert.False(t, result.Resumed)
				assert.Empty(t, f.resumer.calls)
				assert.Equal(t, audited{action: chatstep.AuditReject, details: details}, f.audits[0])
				return
			case dagrun.OutcomePushedBack:
				details["approval_iteration"] = 1
				assert.Equal(t, ir.NodeNotStarted, stored.Nodes[0].Status)
				assert.Equal(t, 1, result.Iteration)
				assert.Equal(t, audited{action: chatstep.AuditPushBack, details: details}, f.audits[0])
			}
			assert.True(t, result.Resumed)
			assert.Equal(t, []string{"run " + rootRef.String()}, f.resumer.calls)
		})
	}
}

// The root applies a decision to its waiting child run and stops before it saved its
// own answer. The child run holds the answer, so the decision is not refused.
func TestDecideInChildOfStoppedRoot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root, child := f.writeWaitingChild(t, gateNodes())
	f.service.Owner = parkingOwner(func() {
		attempt := f.attempt(t, rootRef, ir.DAGRunRef{})
		commands := commandsOf(t, attempt)
		require.Len(t, commands, 1)
		cmd := commands[0]
		require.Equal(t, []dagrun.RetryHop{{Step: "call", RunID: childRef.ID}}, cmd.Target.Path)
		_, err := cmd.Decide(child)
		require.NoError(t, err)
		child.Answers = []ir.CommandAnswer{{ID: cmd.ID, Verdict: ir.CommandApplied}}
		f.write(t, childRef, rootRef, child)
		root.Status = ir.Aborted
		require.NoError(t, attempt.Open(t.Context()))
		require.NoError(t, persis.ParkAttempt(t.Context(), attempt, root))
		require.NoError(t, attempt.Close(t.Context()))
	})

	_, err := f.service.Decide(t.Context(), chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep},
		dagrun.Decision{Outcome: dagrun.OutcomeApproved}, alice)
	require.NoError(t, err)

	assert.Equal(t, dagrun.RefusedStopping, root.Answers[0].Reason)
	assert.Equal(t, ir.NodeSucceeded, f.node(t, childRef, rootRef).Status)
	assert.Empty(t, f.resumer.calls)
	assert.Len(t, f.audits, 1)
}

// Two people approve the two gates before a step of a waiting child run at once.
// The answer to the approval that the root applies last says that the run goes on,
// although the other gate still waited when it was sent.
func TestDecideTogetherInChild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	nodes := gateNodes()
	nodes[1].Step.Depends = append(nodes[1].Step.Depends, nodes[2].Step.Name)
	root, child := f.writeWaitingChild(t, nodes)
	f.service.Owner = parkingOwner(func() {
		cmd := commandsOf(t, f.attempt(t, rootRef, ir.DAGRunRef{}))[0]
		child.Nodes[2].Status = ir.NodeSucceeded
		_, err := cmd.Decide(child)
		require.NoError(t, err)
		queue.QueueCheckpoint(child, true)
		f.write(t, childRef, rootRef, child)
		root.Answers = []ir.CommandAnswer{{ID: cmd.ID, Verdict: ir.CommandApplied}}
		f.write(t, rootRef, ir.DAGRunRef{}, root)
	})

	result, err := f.service.Decide(t.Context(), chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep},
		dagrun.Decision{Outcome: dagrun.OutcomeApproved}, alice)
	require.NoError(t, err)

	assert.True(t, result.Resumed)
	require.Len(t, f.audits, 1)
	assert.Equal(t, true, f.audits[0].details["resumed"])
}

// The step that calls a waiting child run can itself wait for a slot, for as long as
// other steps take. The refusal names that step instead of a queue.
func TestRefusedWhileCallWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		root, _ := f.writeWaitingChild(t, gateNodes())
		var answerTime time.Duration
		f.service.Owner = parkingOwner(func() {
			time.Sleep(answerTime)
			commands := commandsOf(t, f.attempt(t, rootRef, ir.DAGRunRef{}))
			root.Answers = []ir.CommandAnswer{{
				ID: commands[len(commands)-1].ID, Verdict: ir.CommandRefused, Reason: dagrun.RefusedQueued, Blocker: "call",
			}}
			f.write(t, rootRef, ir.DAGRunRef{}, root)
		})
		target := chatstep.Target{Root: rootRef, SubDAGRunID: childRef.ID, Step: planStep}

		_, err := f.service.Decide(t.Context(), target, dagrun.Decision{Outcome: dagrun.OutcomeApproved}, alice)
		require.EqualError(t, err, "step call, which calls the run, waits to run again, such as for a free slot; try again once it has started")
		// An answer still counts when the time runs out before it is read.
		answerTime = 10 * time.Second
		target.Step = nextStep
		_, err = f.service.SetHold(t.Context(), target, true, alice)
		require.EqualError(t, err, `Step "call", which calls the run, waits to run again, such as for a free slot. Try again once it has started.`)
		assert.Empty(t, f.audits)
	})
}

// A call with an approval gate of its own waits for its child runs first. Until each
// has succeeded, the call takes no decision, whether its root waits, runs here, or runs
// on a worker, and the refusal names the child run that it waits for. A child that
// partially succeeded counts as a success, as it does for a parallel call, and is not
// named.
func TestRefusedWhileChildWaits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status ir.Status
		worker string
		first  ir.Status
	}{
		"Waiting":            {status: ir.Waiting, first: ir.Succeeded},
		"Running":            {status: ir.Running, first: ir.Succeeded},
		"OnWorker":           {status: ir.Running, worker: "worker-1", first: ir.Succeeded},
		"PartiallySucceeded": {status: ir.Waiting, first: ir.PartiallySucceeded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			owner := &countingOwner{}
			f.service.Owner = owner
			root := f.writeRun(t, rootRef, ir.DAGRunRef{}, callNodes(ir.ExecutorTypeParallel, "child-1", "child-2"))
			root.Status, root.WorkerID = tc.status, tc.worker
			f.write(t, rootRef, ir.DAGRunRef{}, root)
			f.writeChild(t, "child-1", tc.first)
			f.writeChild(t, "child-2", ir.Waiting)

			for _, outcome := range []dagrun.Outcome{dagrun.OutcomeApproved, dagrun.OutcomeRejected, dagrun.OutcomePushedBack} {
				_, err := f.service.Decide(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, dagrun.Decision{Outcome: outcome}, alice)
				require.ErrorAs(t, err, new(dagrun.DecisionRefusal), outcome)
				require.EqualError(t, err, "step plan waits for its child run child-2 (status: waiting)", outcome)
			}
			assert.Zero(t, owner.rings)
			assert.Equal(t, ir.NodeWaiting, f.node(t, rootRef, ir.DAGRunRef{}).Status)
			assert.Empty(t, f.audits)
		})
	}
}

// A call takes its decision once each of its child runs has succeeded. A dag.enqueue
// step does not wait for the run that it queued.
func TestDecideCallAfterChild(t *testing.T) {
	t.Parallel()
	for name, executor := range map[string]string{"Called": ir.ExecutorTypeDAG, "Enqueued": ir.ExecutorTypeDAGEnqueue} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.writeRun(t, rootRef, ir.DAGRunRef{}, callNodes(executor, "child-1"))
			if executor == ir.ExecutorTypeDAG {
				f.writeChild(t, "child-1", ir.Succeeded)
			}

			result, err := f.service.Decide(t.Context(), chatstep.Target{Root: rootRef, Step: planStep},
				dagrun.Decision{Outcome: dagrun.OutcomeApproved}, alice)
			require.NoError(t, err)
			assert.True(t, result.Resumed)
			assert.Equal(t, ir.NodeSucceeded, f.node(t, rootRef, ir.DAGRunRef{}).Status)
		})
	}
}

// Two people act on two steps at once, and the resume of one takes both.
func TestActionCarried(t *testing.T) {
	t.Parallel()
	target := chatstep.Target{Root: rootRef, Step: planStep}
	for name, tc := range map[string]struct {
		nodes []*ir.Node
		act   func(ctx context.Context, service *chatstep.Service) (chatstep.Result, error)
		want  ir.NodeStatus
	}{
		"Decide": {gateNodes(), func(ctx context.Context, service *chatstep.Service) (chatstep.Result, error) {
			return service.Decide(ctx, target, dagrun.Decision{Outcome: dagrun.OutcomeApproved}, alice)
		}, ir.NodeSucceeded},
		"Send": {chatNodes(nil), func(ctx context.Context, service *chatstep.Service) (chatstep.Result, error) {
			return service.Send(ctx, target, "Take plan B.", alice)
		}, ir.NodeNotStarted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.writeRun(t, rootRef, ir.DAGRunRef{}, tc.nodes)
			f.resumer.err = queue.ErrRetryStaleLatest
			f.resumer.before = func() {
				latest, err := f.attempt(t, rootRef, ir.DAGRunRef{}).ReadStatus(t.Context())
				require.NoError(t, err)
				latest.Status = ir.Running
				f.write(t, rootRef, ir.DAGRunRef{}, latest)
			}

			result, err := tc.act(t.Context(), f.service)
			require.NoError(t, err)
			assert.True(t, result.Resumed)
			assert.NoError(t, result.ResumeError)
			assert.Equal(t, tc.want, f.node(t, rootRef, ir.DAGRunRef{}).Status)
		})
	}
}

// A run that cannot be resumed gets its step back as it was, waiting for a
// message.
func TestResumeFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))
	f.resumer.err = errors.New("no process")

	_, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, "hi", alice)
	require.ErrorIs(t, err, f.resumer.err)

	node := f.node(t, rootRef, ir.DAGRunRef{})
	assert.Equal(t, ir.NodeWaiting, node.Status)
	assert.Nil(t, node.Chat.PendingMessage())
	assert.Empty(t, f.audits)
}

// Another action resumed the root first, so the message looks for its run again.
func TestSendAfterOtherResume(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))
	f.resumer.err = queue.ErrRetryStaleLatest
	f.resumer.before = func() {
		if len(f.resumer.calls) == 2 {
			f.resumer.err = nil
		}
	}

	result, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, "hi", alice)
	require.NoError(t, err)
	assert.True(t, result.Resumed)
	assert.NotNil(t, f.node(t, rootRef, ir.DAGRunRef{}).Chat.PendingMessage())
	assert.Len(t, f.audits, 1)
}

// The undo that a resume gets restores the step as it was before the action,
// for a retry that exits before it claims the run.
func TestResumeUndo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))

	_, err := f.service.Send(t.Context(), chatstep.Target{Root: rootRef, Step: planStep}, "hi", alice)
	require.NoError(t, err)
	require.NotNil(t, f.node(t, rootRef, ir.DAGRunRef{}).Chat.PendingMessage())

	require.NoError(t, f.resumer.undo(t.Context()))
	node := f.node(t, rootRef, ir.DAGRunRef{})
	assert.Equal(t, ir.NodeWaiting, node.Status)
	assert.Nil(t, node.Chat.PendingMessage())
}

// The conversation is the step's stored messages and its state.
func TestConversation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeRun(t, rootRef, ir.DAGRunRef{}, chatNodes(nil))
	messages := []ir.LLMMessage{
		{Role: ir.LLMRoleUser, Content: "Propose a plan."},
		{Role: ir.LLMRoleAssistant, Content: "Plan A."},
	}
	attempt, err := f.repo.FindAttempt(t.Context(), rootRef)
	require.NoError(t, err)
	require.NoError(t, attempt.WriteStepMessages(t.Context(), planStep, messages))

	conversation, err := f.service.Conversation(t.Context(), chatstep.Target{Root: rootRef, Step: planStep})
	require.NoError(t, err)
	assert.Equal(t, &chatstep.Conversation{Status: ir.NodeWaiting, Waiting: true, Messages: messages}, conversation)

	_, err = f.service.Conversation(t.Context(), chatstep.Target{Root: rootRef, Step: nextStep})
	require.ErrorIs(t, err, dagrun.ErrNotChatStep)
}

// The conversation of an agent.run or harness.run chat step is the kept
// turns of its agent conversation: each turn's prompt, from the person who
// sent it, and the agent's reply.
func TestAgentConversation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	nodes := chatNodes(nil)
	nodes[0].Step.ExecutorConfig.Type = "harness"
	status := f.writeRun(t, rootRef, ir.DAGRunRef{}, nodes)
	f.keepTurn(t, status, nodes[0].Step, "Propose a plan.", "", "Plan A.")
	f.keepTurn(t, status, nodes[0].Step, "Take plan B.", "alice", "Plan B.")

	conversation, err := f.service.Conversation(t.Context(), chatstep.Target{Root: rootRef, Step: planStep})
	require.NoError(t, err)

	assert.Equal(t, []ir.LLMMessage{
		{Role: ir.LLMRoleUser, Content: "Propose a plan.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
		{Role: ir.LLMRoleAssistant, Content: "Plan A.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
		{Role: ir.LLMRoleUser, Content: "Take plan B.", Metadata: &ir.LLMMessageMetadata{Step: planStep, SentBy: "alice"}},
		{Role: ir.LLMRoleAssistant, Content: "Plan B.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
	}, conversation.Messages)
}

// The conversation of a step that names one is the kept turns of every step
// that continued it.
func TestNamedConversation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	nodes := chatNodes(nil)
	for _, node := range nodes {
		node.Step.ExecutorConfig.Type, node.Step.Conversation = "harness", "main"
	}
	status := f.writeRun(t, rootRef, ir.DAGRunRef{}, nodes)
	f.keepTurn(t, status, nodes[0].Step, "Propose a plan.", "", "Plan A.")
	f.keepTurn(t, status, nodes[1].Step, "Implement it.", "", "Done.")

	conversation, err := f.service.Conversation(t.Context(), chatstep.Target{Root: rootRef, Step: nextStep})
	require.NoError(t, err)

	assert.False(t, conversation.Waiting)
	assert.Equal(t, []ir.LLMMessage{
		{Role: ir.LLMRoleUser, Content: "Propose a plan.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
		{Role: ir.LLMRoleAssistant, Content: "Plan A.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
		{Role: ir.LLMRoleUser, Content: "Implement it.", Metadata: &ir.LLMMessageMetadata{Step: nextStep}},
		{Role: ir.LLMRoleAssistant, Content: "Done.", Metadata: &ir.LLMMessageMetadata{Step: nextStep}},
	}, conversation.Messages)
}

// A turn of a shared conversation that another DAG-run ran is read only
// when that run is visible, which is asked once per run.
func TestNamedConversationVisibility(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	named := func() []*ir.Node {
		nodes := chatNodes(nil)
		for _, node := range nodes {
			node.Step.ExecutorConfig.Type, node.Step.Conversation = "harness", "main"
		}
		return nodes
	}
	root := f.writeRun(t, rootRef, ir.DAGRunRef{}, named())
	child := f.writeRun(t, childRef, rootRef, named())
	f.keepTurn(t, root, root.Nodes[0].Step, "Propose a plan.", "", "Plan A.")
	f.keepTurn(t, child, child.Nodes[0].Step, "Review it.", "", "Looks good.")
	f.keepTurn(t, root, root.Nodes[1].Step, "Implement it.", "", "Done.")
	attempt, err := f.repo.FindAttempt(t.Context(), rootRef)
	require.NoError(t, err)
	var asked []ir.DAGRunRef
	hideChild := func(_ context.Context, dagRun ir.DAGRunRef) (bool, error) {
		asked = append(asked, dagRun)
		return dagRun != childRef, nil
	}

	messages, err := chatstep.StepMessages(t.Context(), f.repo.Conversations(), rootRef, root.Nodes[1], attempt, hideChild)
	require.NoError(t, err)

	assert.Equal(t, []ir.LLMMessage{
		{Role: ir.LLMRoleUser, Content: "Propose a plan.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
		{Role: ir.LLMRoleAssistant, Content: "Plan A.", Metadata: &ir.LLMMessageMetadata{Step: planStep}},
		{Role: ir.LLMRoleUser, Content: "Implement it.", Metadata: &ir.LLMMessageMetadata{Step: nextStep}},
		{Role: ir.LLMRoleAssistant, Content: "Done.", Metadata: &ir.LLMMessageMetadata{Step: nextStep}},
	}, messages)
	assert.Equal(t, []ir.DAGRunRef{childRef}, asked)
}

type fixture struct {
	repo    *persis.DAGRunRepository
	resumer *fakeResumer
	audits  []audited
	service *chatstep.Service
}

type audited struct {
	action  string
	details map[string]any
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		resumer: &fakeResumer{},
	}
	store := filedagrun.NewStore(t.TempDir())
	f.repo = persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{
		Conversations: filedagrun.NewConversationStore(store, 1<<20),
	})
	f.service = &chatstep.Service{
		DAGRunRepository: f.repo,
		ProcRepository:   deadProcesses{},
		Resumer:          f.resumer,
		Owner:            parkingOwner(func() {}),
		Audit: func(_ context.Context, action string, details map[string]any) {
			f.audits = append(f.audits, audited{action: action, details: details})
		},
		Now: func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) },
	}
	return f
}

// writeRun records a waiting DAG-run ref with nodes, as a sub DAG-run of
// root when root is set, and returns its status.
func (f *fixture) writeRun(t *testing.T, ref, root ir.DAGRunRef, nodes []*ir.Node) *ir.DAGRunStatus {
	t.Helper()
	dag := &ir.DAG{Name: ref.Name}
	for _, node := range nodes {
		dag.Steps = append(dag.Steps, node.Step)
	}
	attempt, err := f.repo.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	status := &ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: root,
		Status: ir.Waiting, FinishedAt: "2026-12-20T00:00:00Z", Nodes: nodes,
	}
	writeStatus(t, attempt, status)
	return status
}

// writeWaitingChild records the waiting sub DAG-run childRef with nodes, below the
// step call of the running DAG-run rootRef.
func (f *fixture) writeWaitingChild(t *testing.T, nodes []*ir.Node) (root, child *ir.DAGRunStatus) {
	t.Helper()
	root = f.writeRun(t, rootRef, ir.DAGRunRef{}, []*ir.Node{{
		Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: childRef.Name}}, Status: ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: childRef.ID}},
	}, {Step: ir.Step{Name: "other"}, Status: ir.NodeRunning}})
	root.Status = ir.Running
	f.write(t, rootRef, ir.DAGRunRef{}, root)
	child = f.writeRun(t, childRef, rootRef, nodes)
	child.Parent = rootRef
	f.write(t, childRef, rootRef, child)
	return root, child
}

// commandsOf returns the commands that the DAG-run of attempt was sent.
func commandsOf(t *testing.T, attempt dagrun.Attempt) []dagrun.Command {
	t.Helper()
	commands, err := attempt.(interface{ ControlLog() dagrun.ControlLog }).ControlLog().Commands()
	require.NoError(t, err)
	require.NotEmpty(t, commands)
	return commands
}

// writeParkingRun records a running DAG-run rootRef with nodes, which parks when a
// command arrives.
func (f *fixture) writeParkingRun(t *testing.T, nodes []*ir.Node) {
	t.Helper()
	status := f.writeRun(t, rootRef, ir.DAGRunRef{}, nodes)
	status.Status = ir.Running
	f.write(t, rootRef, ir.DAGRunRef{}, status)
	f.service.Owner = parkingOwner(func() {
		attempt, err := persis.NewRunStateStore(f.repo, f.attempt(t, rootRef, ir.DAGRunRef{})).
			BeginAttempt(t.Context(), runstate.BeginAttemptRequest{RunID: rootRef.ID})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(t.Context()))
		parked := *status
		parked.Status = ir.Waiting
		require.NoError(t, attempt.RecordStatus(t.Context(), parked))
		require.NoError(t, attempt.Close(t.Context()))
	})
}

// keepTurn keeps a turn of the agent conversation of step in the DAG-run of
// status, as a turn of an agent CLI keeps it.
func (f *fixture) keepTurn(t *testing.T, status *ir.DAGRunStatus, step ir.Step, prompt, sender, reply string) {
	t.Helper()
	root := status.Root
	if root.Zero() {
		root = status.DAGRun()
	}
	conversation, err := f.repo.Conversations().Open(t.Context(), root, dagrun.StepConversation(status.DAGRun(), step))
	require.NoError(t, err)
	head, err := conversation.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: status.DAGRun(), AttemptID: status.AttemptID, Step: step.Name})
	require.NoError(t, err)
	_, err = conversation.KeepTurn(t.Context(), dagrun.KeepTurnRequest{
		TurnID: head.Active.ID,
		Files:  []dagrun.ConversationFileUpdate{{Name: "session.jsonl", Data: strings.NewReader(prompt)}},
		Turn:   dagrun.ConversationTurn{Prompt: prompt, Sender: sender, Reply: reply},
	})
	require.NoError(t, err)
}

func (f *fixture) write(t *testing.T, ref, root ir.DAGRunRef, status *ir.DAGRunStatus) {
	t.Helper()
	writeStatus(t, f.attempt(t, ref, root), status)
}

func writeStatus(t *testing.T, attempt dagrun.Attempt, status *ir.DAGRunStatus) {
	t.Helper()
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), *status))
	require.NoError(t, attempt.Close(t.Context()))
}

func (f *fixture) node(t *testing.T, ref, root ir.DAGRunRef) *ir.Node {
	t.Helper()
	status, err := f.attempt(t, ref, root).ReadStatus(t.Context())
	require.NoError(t, err)
	node, err := status.NodeByName(planStep)
	require.NoError(t, err)
	return node
}

func (f *fixture) attempt(t *testing.T, ref, root ir.DAGRunRef) dagrun.Attempt {
	t.Helper()
	var (
		attempt dagrun.Attempt
		err     error
	)
	if root.Zero() {
		attempt, err = f.repo.FindAttempt(t.Context(), ref)
	} else {
		attempt, err = f.repo.FindSubAttempt(t.Context(), root, ref.ID)
	}
	require.NoError(t, err)
	return attempt
}

// chatNodes returns a waiting chat.completion chat step plan, with approval
// as its gate, and a step next that depends on it.
func chatNodes(approval *ir.ApprovalConfig) []*ir.Node {
	return []*ir.Node{
		{
			Step:   ir.Step{Name: planStep, Chat: true, Approval: approval, ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat}},
			Status: ir.NodeWaiting,
		},
		{Step: ir.Step{Name: nextStep, Depends: []string{planStep}}, Status: ir.NodeNotStarted},
	}
}

// callNodes returns a step plan of the executor type that calls the DAG of childRef,
// with an approval gate of its own, and waits with the child runs runIDs, and a step
// next that depends on it.
func callNodes(executor string, runIDs ...string) []*ir.Node {
	call := &ir.Node{
		Step: ir.Step{
			Name: planStep, SubDAG: &ir.SubDAG{Name: childRef.Name}, Approval: &ir.ApprovalConfig{},
			ExecutorConfig: ir.ExecutorConfig{Type: executor},
		},
		Status: ir.NodeWaiting,
	}
	for _, runID := range runIDs {
		call.SubRuns = append(call.SubRuns, ir.SubDAGRun{DAGRunID: runID, DAGName: childRef.Name})
	}
	return []*ir.Node{call, {Step: ir.Step{Name: nextStep, Depends: []string{planStep}}, Status: ir.NodeNotStarted}}
}

// writeChild records the sub DAG-run runID of rootRef with status.
func (f *fixture) writeChild(t *testing.T, runID string, status ir.Status) {
	t.Helper()
	ref := ir.NewDAGRunRef(childRef.Name, runID)
	child := f.writeRun(t, ref, rootRef, nil)
	child.Status = status
	f.write(t, ref, rootRef, child)
}

type fakeResumer struct {
	calls []string
	err   error
	// undo is the undo of the last resume.
	undo chatstep.Undo
	// before, when set, is called before a resume returns err.
	before func()
}

func (r *fakeResumer) ResumeRun(_ context.Context, ref ir.DAGRunRef, _ *ir.DAGRunStatus, action chatstep.TakenAction) error {
	r.calls = append(r.calls, "run "+ref.String())
	r.undo = action.Undo
	if r.before != nil {
		r.before()
	}
	return r.err
}

func (r *fakeResumer) ResumeSubRun(_ context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID, stepName string, action chatstep.TakenAction) error {
	r.calls = append(r.calls, "sub "+root.String()+" "+storageRoot.String()+" "+subDAGRunID+" "+stepName)
	r.undo = action.Undo
	return r.err
}

// parkingOwner is the process of a running DAG-run that parks it when a command
// arrives.
type parkingOwner func()

func (park parkingOwner) RingRun(context.Context, *ir.DAGRunStatus, dagrun.Command) error {
	park()
	return nil
}

func (parkingOwner) ResolveRootStatus(_ context.Context, _ dagrun.Attempt, status *ir.DAGRunStatus) *ir.DAGRunStatus {
	return status
}

// remoteOwner is the coordinator of a DAG-run on a worker, which answers a ring with
// err.
type remoteOwner struct {
	parkingOwner
	err error
}

func (o remoteOwner) RingRun(context.Context, *ir.DAGRunStatus, dagrun.Command) error { return o.err }

// countingOwner counts the rings of a remoteOwner.
type countingOwner struct {
	remoteOwner
	rings int
}

func (o *countingOwner) RingRun(ctx context.Context, status *ir.DAGRunStatus, cmd dagrun.Command) error {
	o.rings++
	return o.remoteOwner.RingRun(ctx, status, cmd)
}

type deadProcesses struct{}

func (deadProcesses) IsAttemptAlive(context.Context, string, ir.DAGRunRef, string) (bool, error) {
	return false, nil
}
