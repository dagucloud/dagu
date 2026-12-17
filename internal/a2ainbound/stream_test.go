// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"context"
	"encoding/json"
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

func collect(ctx context.Context, t *testing.T, h *Handler) []a2a.Event {
	t.Helper()
	var events []a2a.Event
	for ev, err := range h.SendStreamingMessage(ctx, streamMessage()) {
		require.NoError(t, err)
		events = append(events, ev)
	}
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

// finishAfter makes the run succeed after d.
func finishAfter(b *fakeBackend, d time.Duration) {
	go func() {
		time.Sleep(d)
		b.mu.Lock()
		for _, run := range b.runs {
			run.status = ir.Succeeded
		}
		b.mu.Unlock()
	}()
}

func TestStreamingEndsWithTerminalStatus(t *testing.T) {
	b := newBackend()
	b.status = ir.Succeeded
	h := NewHandler(a2apub.Entry{ID: "a"}, b, time.Second)

	events := collect(WithSubject(context.Background(), alice), t, h)

	require.Len(t, events, 1)
	task, ok := events[0].(*a2a.Task)
	require.True(t, ok)
	assert.Equal(t, a2a.TaskStateCompleted, task.Status.State)
}

func TestStreamingForwardsExactSDKPartsOnlyWhenOptedIn(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		b := newBackend()
		b.status = ir.Running
		b.tools = []ir.ToolProgress{{ID: "tool-1", Kind: "bogus", Status: "in_progress"}, {ID: "tool-2", Kind: "read", Status: "pending"}}
		finishAfter(b, 450*time.Millisecond)
		h := NewHandler(a2apub.Entry{ID: "a", StreamProgress: optIn}, b, 2*time.Second)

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
	b := newBackend()
	b.status = ir.Running
	b.tools = []ir.ToolProgress{{ID: "tool-1", Kind: "execute", Status: "in_progress"}}
	finishAfter(b, 900*time.Millisecond)
	go func() {
		time.Sleep(350 * time.Millisecond)
		b.mu.Lock()
		b.tools = []ir.ToolProgress{{ID: "tool-1", Kind: "execute", Status: "completed"}}
		b.mu.Unlock()
	}()
	h := NewHandler(a2apub.Entry{ID: "a", StreamProgress: true}, b, 3*time.Second)

	messages := workingMessages(collect(WithSubject(context.Background(), alice), t, h))

	require.Len(t, messages, 2)
	assert.Equal(t, a2a.Text("Running execute"), messages[0].Parts[0].Content)
	assert.Equal(t, a2a.Text("Finished execute"), messages[1].Parts[0].Content)
}

func TestStreamingDropsProgressOfATerminalRun(t *testing.T) {
	b := newBackend()
	b.status = ir.Queued
	b.tools = []ir.ToolProgress{{ID: "tool-1", Kind: "read", Status: "in_progress"}}
	go func() {
		time.Sleep(50 * time.Millisecond)
		b.mu.Lock()
		for _, run := range b.runs {
			run.status = ir.Failed
		}
		b.mu.Unlock()
	}()
	h := NewHandler(a2apub.Entry{ID: "a", StreamProgress: true}, b, 2*time.Second)

	events := collect(WithSubject(context.Background(), alice), t, h)

	assert.Empty(t, workingMessages(events))
}
