// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"context"
	"iter"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// SendStreamingMessage admits a run as SendMessage does and streams its task:
// the task first, then a status update for each change of state, then the
// outputs artifact and the terminal status. The stream ends at the terminal
// state, when the client disconnects, or after the wait limit; a client then
// continues with GetTask. With stream_progress, each status poll also
// forwards the tool status changes the run's node statuses show.
func (h *Handler) SendStreamingMessage(ctx context.Context, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	runID, err := h.admit(ctx, req)
	if err != nil {
		return failed(err)
	}
	return func(yield func(a2a.Event, error) bool) {
		h.stream(ctx, runID, yield)
	}
}

func (h *Handler) stream(ctx context.Context, runID string, yield func(a2a.Event, error) bool) {
	run, err := h.read(ctx, runID, AccessExecute)
	if err != nil {
		yield(nil, err)
		return
	}
	task := BuildTask(run)
	if !yield(task, nil) || task.Status.State.Terminal() {
		return
	}
	last := task.Status
	var diff progressDiff
	deadline := time.NewTimer(h.maxWait)
	defer deadline.Stop()
	interval := h.poll
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-time.After(interval):
		}
		run, err := h.read(ctx, runID, AccessExecute)
		if err != nil {
			yield(nil, err)
			return
		}
		next := BuildTask(run)
		if next.Status.State != last.State || messageText(next.Status.Message) != messageText(last.Message) {
			last = next.Status
			if next.Status.State.Terminal() {
				for _, artifact := range next.Artifacts {
					if !yield(&a2a.TaskArtifactUpdateEvent{
						TaskID: task.ID, ContextID: task.ContextID, Artifact: artifact,
					}, nil) {
						return
					}
				}
			}
			if !yield(a2a.NewStatusUpdateEvent(task, next.Status.State, next.Status.Message), nil) || next.Status.State.Terminal() {
				return
			}
		}
		// Progress follows the lifecycle update, so a state change cannot clear the
		// progress message just sent. Only a running run reports progress, so a
		// waiting or terminal status message is never replaced.
		if h.entry.StreamProgress && run.Status.Status == ir.Running {
			for _, parts := range diff.parts(ctx, run.Status) {
				msg := a2a.NewMessageForTask(a2a.MessageRoleAgent, task, parts...)
				if !yield(a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, msg), nil) {
					return
				}
			}
		}
		interval = min(interval*2, pollMax)
	}
}

// messageText is the text of a status message, "" when it has none.
func messageText(m *a2a.Message) string {
	if m == nil {
		return ""
	}
	for _, p := range m.Parts {
		if text, ok := p.Content.(a2a.Text); ok {
			return string(text)
		}
	}
	return ""
}
