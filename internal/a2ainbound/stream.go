// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"context"
	"fmt"
	"iter"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// SendStreamingMessage admits a run as SendMessage does and streams its task
// until the task is terminal, the client disconnects, or the wait limit passes.
func (h *Handler) SendStreamingMessage(ctx context.Context, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	runID, err := h.admit(ctx, req)
	if err != nil {
		return failed(err)
	}
	return func(yield func(a2a.Event, error) bool) {
		task, err := h.task(ctx, runID, AccessExecute)
		if err != nil {
			yield(nil, err)
			return
		}
		h.follow(ctx, task, AccessExecute, yield)
	}
}

// SubscribeToTask streams the task of a run the caller owns and may read, as
// SendStreamingMessage does. A terminal task answers UnsupportedOperationError,
// since it has nothing left to stream.
func (h *Handler) SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	if req == nil || req.ID == "" {
		return failed(invalid("id is required"))
	}
	return func(yield func(a2a.Event, error) bool) {
		task, err := h.task(ctx, string(req.ID), AccessRead)
		if err == nil && task.Status.State.Terminal() {
			err = fmt.Errorf("%w: the task is in a terminal state", a2a.ErrUnsupportedOperation)
		}
		if err != nil {
			yield(nil, err)
			return
		}
		h.follow(ctx, task, AccessRead, yield)
	}
}

// follow streams task: the task first, then a status update for each change
// of state, then the outputs artifact and the terminal status. Each poll reads
// the run with access. The stream ends at the terminal state, when the client
// disconnects, or after the wait limit. With stream_progress, each poll also
// forwards the tool status changes the run's node statuses show.
func (h *Handler) follow(ctx context.Context, task *a2a.Task, access Access, yield func(a2a.Event, error) bool) {
	if !yield(task, nil) || task.Status.State.Terminal() {
		return
	}
	runID := string(task.ID)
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
		run, err := h.read(ctx, runID, access)
		if err != nil {
			yield(nil, err)
			return
		}
		next := BuildTask(run, h.entry.TextOutput)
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
