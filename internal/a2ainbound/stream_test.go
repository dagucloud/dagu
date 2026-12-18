// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"context"
	"encoding/json"
	"iter"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func streamMessage() *a2a.SendMessageRequest {
	m := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewDataPart(map[string]any{"PROMPT": "x"}))
	m.ID = "m1"
	return &a2a.SendMessageRequest{Message: m}
}

// drain collects the events of a stream until it ends or fails.
func drain(seq iter.Seq2[a2a.Event, error]) ([]a2a.Event, error) {
	var events []a2a.Event
	for ev, err := range seq {
		if err != nil {
			return events, err
		}
		events = append(events, ev)
	}
	return events, nil
}

func collect(ctx context.Context, t *testing.T, h *Handler) []a2a.Event {
	t.Helper()
	events, err := drain(h.SendStreamingMessage(ctx, streamMessage()))
	require.NoError(t, err)
	return events
}

// workingMessages returns the working status messages of a stream.
func workingMessages(events []a2a.Event) []*a2a.Message {
	var out []*a2a.Message
	for _, ev := range events {
		if u, ok := ev.(*a2a.TaskStatusUpdateEvent); ok && u.Status.State == a2a.TaskStateWorking && u.Status.Message != nil {
			out = append(out, u.Status.Message)
		}
	}
	return out
}

func running(tools ...ir.ToolProgress) fakeState {
	return fakeState{status: ir.Running, node: ir.NodeRunning, tools: tools}
}

// newStreamHandler returns a handler whose backend answers the script, one
// state per read, and whose stream polls without waiting.
func newStreamHandler(optIn bool, script ...fakeState) *Handler {
	b := newBackend()
	b.script = script
	h := NewHandler(a2apub.Entry{ID: "a", StreamProgress: optIn}, b, time.Minute)
	h.poll = time.Nanosecond
	return h
}

func tool(id, kind, status string) ir.ToolProgress {
	return ir.ToolProgress{ID: id, Kind: kind, Status: status}
}

func TestStreamingEndsWithTerminalStatus(t *testing.T) {
	h := newStreamHandler(false, fakeState{status: ir.Succeeded})

	events := collect(WithSubject(context.Background(), alice), t, h)

	require.Len(t, events, 1)
	task, ok := events[0].(*a2a.Task)
	require.True(t, ok)
	assert.Equal(t, a2a.TaskStateCompleted, task.Status.State)
}

func TestStreamingForwardsExactSDKPartsOnlyWhenOptedIn(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		h := newStreamHandler(optIn,
			fakeState{status: ir.Queued},
			running(tool("tool-1", "bogus", "in_progress"), tool("tool-2", "read", "pending")),
			running(tool("tool-1", "bogus", "in_progress"), tool("tool-2", "read", "pending")),
			fakeState{status: ir.Succeeded},
		)

		events := collect(WithSubject(context.Background(), alice), t, h)

		messages := workingMessages(events)
		if !optIn {
			assert.Empty(t, messages, "no progress and no converter without stream_progress")
		} else {
			require.Len(t, messages, 1, "a repeated status and an unsupported status send nothing")
			require.Len(t, messages[0].Parts, 2)
			assert.Equal(t, a2a.Text("Running other"), messages[0].Parts[0].Content)
			wire, err := json.Marshal(messages[0].Parts[1])
			require.NoError(t, err)
			assert.JSONEq(t, `{"data":{"toolCall":{"id":"tool-1","title":"other","kind":"other","status":"in_progress"}}}`, string(wire))
		}
		last, ok := events[len(events)-1].(*a2a.TaskStatusUpdateEvent)
		require.True(t, ok)
		assert.Equal(t, a2a.TaskStateCompleted, last.Status.State, "nothing follows the terminal status")
	}
}

func TestStreamingForwardsStatusChangesOfACall(t *testing.T) {
	h := newStreamHandler(true,
		fakeState{status: ir.Queued},
		running(tool("tool-1", "execute", "in_progress")),
		running(tool("tool-1", "execute", "completed")),
		fakeState{status: ir.Succeeded},
	)

	messages := workingMessages(collect(WithSubject(context.Background(), alice), t, h))

	require.Len(t, messages, 2)
	assert.Equal(t, a2a.Text("Running execute"), messages[0].Parts[0].Content)
	assert.Equal(t, a2a.Text("Finished execute"), messages[1].Parts[0].Content)
}

func TestStreamingIgnoresSnapshotsOfStepsThatAreNotRunning(t *testing.T) {
	stale := fakeState{status: ir.Running, node: ir.NodeFailed, tools: []ir.ToolProgress{tool("tool-1", "read", "in_progress")}}
	h := newStreamHandler(true, fakeState{status: ir.Queued}, stale, fakeState{status: ir.Failed})

	events := collect(WithSubject(context.Background(), alice), t, h)

	assert.Empty(t, workingMessages(events))
}

func TestStreamingDropsProgressOfATerminalRun(t *testing.T) {
	terminal := fakeState{status: ir.Failed, node: ir.NodeRunning, tools: []ir.ToolProgress{tool("tool-1", "read", "in_progress")}}
	h := newStreamHandler(true, fakeState{status: ir.Queued}, terminal)

	events := collect(WithSubject(context.Background(), alice), t, h)

	assert.Empty(t, workingMessages(events))
	last, ok := events[len(events)-1].(*a2a.TaskStatusUpdateEvent)
	require.True(t, ok)
	assert.Equal(t, a2a.TaskStateFailed, last.Status.State)
}

func TestStreamingSendsNoProgressWhileTheRunWaitsForAPerson(t *testing.T) {
	waiting := fakeState{status: ir.Waiting, node: ir.NodeRunning, tools: []ir.ToolProgress{tool("tool-1", "read", "in_progress")}}
	h := newStreamHandler(true, fakeState{status: ir.Queued}, waiting, fakeState{status: ir.Succeeded})

	events := collect(WithSubject(context.Background(), alice), t, h)

	for _, message := range workingMessages(events) {
		assert.NotEqual(t, a2a.Text("Running read"), message.Parts[0].Content)
	}
}

func TestStreamingSendsLifecycleUpdateBeforeProgress(t *testing.T) {
	h := newStreamHandler(true, fakeState{status: ir.Queued}, running(tool("tool-1", "read", "in_progress")), fakeState{status: ir.Succeeded})

	events := collect(WithSubject(context.Background(), alice), t, h)

	require.Len(t, events, 4)
	lifecycle, ok := events[1].(*a2a.TaskStatusUpdateEvent)
	require.True(t, ok)
	assert.Nil(t, lifecycle.Status.Message, "the state change comes first")
	progress, ok := events[2].(*a2a.TaskStatusUpdateEvent)
	require.True(t, ok)
	require.NotNil(t, progress.Status.Message, "so the progress message stays the current status")
	assert.Equal(t, a2a.Text("Running read"), progress.Status.Message.Parts[0].Content)
}

// subscribe subscribes alice to her run r1 through h.
func subscribe(h *Handler) ([]a2a.Event, error) {
	h.backend.(*fakeBackend).runs["r1"] = &fakeRun{subject: alice}
	return drain(h.SubscribeToTask(WithSubject(context.Background(), alice), &a2a.SubscribeToTaskRequest{ID: "r1"}))
}

// A subscription starts with the task as it is, reports the tool snapshots
// the run still holds, and ends with the terminal status. It needs no
// permission to run the agent.
func TestSubscribeToTaskStreamsTheTaskAsItRuns(t *testing.T) {
	h := newStreamHandler(true, running(tool("tool-1", "read", "in_progress")), running(tool("tool-1", "read", "in_progress")), fakeState{status: ir.Succeeded})
	h.backend.(*fakeBackend).mayRun = false

	events, err := subscribe(h)

	require.NoError(t, err)
	require.Len(t, events, 3)
	task, ok := events[0].(*a2a.Task)
	require.True(t, ok, "the stream opens with the task")
	assert.Equal(t, a2a.TaskStateWorking, task.Status.State)
	messages := workingMessages(events)
	require.Len(t, messages, 1)
	assert.Equal(t, a2a.Text("Running read"), messages[0].Parts[0].Content)
	last, ok := events[2].(*a2a.TaskStatusUpdateEvent)
	require.True(t, ok)
	assert.Equal(t, a2a.TaskStateCompleted, last.Status.State)
}

func TestSubscribeToTaskRefusesATerminalTask(t *testing.T) {
	h := newStreamHandler(false, fakeState{status: ir.Failed})

	events, err := subscribe(h)

	require.ErrorIs(t, err, a2a.ErrUnsupportedOperation)
	assert.Empty(t, events)
}
