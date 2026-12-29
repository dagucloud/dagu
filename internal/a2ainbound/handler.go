// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

const (
	pollStart = 100 * time.Millisecond
	pollMax   = 2 * time.Second
)

// Handler is the Dagu-owned a2asrv.RequestHandler of one published agent. It
// implements SendMessage, SendStreamingMessage, GetTask, SubscribeToTask, and
// CancelTask; every other method is unsupported.
type Handler struct {
	entry   a2apub.Entry
	backend Backend
	maxWait time.Duration
	// poll is the first interval between status reads of a stream.
	poll time.Duration
}

var _ a2asrv.RequestHandler = (*Handler)(nil)

// NewHandler returns the handler of an agent. maxWait bounds a blocking
// SendMessage and a stream.
func NewHandler(entry a2apub.Entry, backend Backend, maxWait time.Duration) *Handler {
	return &Handler{entry: entry, backend: backend, maxWait: maxWait, poll: pollStart}
}

func unsupported(method string) error {
	return fmt.Errorf("%w: %s", a2a.ErrUnsupportedOperation, method)
}

// internal hides the cause from the client and records it.
func internal(ctx context.Context, err error) error {
	logger.Error(ctx, "A2A request failed", tag.Error(err))
	return a2a.ErrInternalError
}

// admit validates a message and admits its run, or finds the run of an
// identical earlier message, and returns the run ID.
func (h *Handler) admit(ctx context.Context, req *a2a.SendMessageRequest) (string, error) {
	subject, ok := SubjectFrom(ctx)
	if !ok {
		return "", a2a.ErrUnauthenticated
	}
	if req == nil {
		return "", invalid("message is required")
	}
	params, err := parseMessage(req.Message, h.entry.TextParam)
	if err != nil {
		return "", err
	}
	now := time.Now()
	runID, err := h.backend.Admit(ctx, h.entry, Admission{
		Subject:      subject,
		RunID:        RunID(subject, req.Message.ID, now),
		EarlierRunID: RunID(subject, req.Message.ID, now.AddDate(0, 0, -1)),
		Params:       params,
		ContextID:    req.Message.ContextID,
	})
	switch {
	case err == nil:
	case errors.Is(err, ErrAgentNotFound):
		return "", fmt.Errorf("%w: agent not found", a2a.ErrInvalidRequest)
	case errors.Is(err, ErrBusy):
		return "", fmt.Errorf("%w: %s", a2a.ErrUnsupportedOperation, strings.TrimPrefix(err.Error(), ErrBusy.Error()+": "))
	case errors.Is(err, ErrRetired):
		return "", fmt.Errorf("%w: the agent is retired and accepts no new message", a2a.ErrUnsupportedOperation)
	case errors.Is(err, ErrParamsConflict):
		return "", invalid("messageId %q was already used with other parameters", req.Message.ID)
	case errors.Is(err, ErrInvalidParams):
		return "", invalid("%s", strings.TrimPrefix(err.Error(), ErrInvalidParams.Error()+": "))
	default:
		return "", internal(ctx, err)
	}
	h.backend.Audit(ctx, "a2a_send_message", h.entry, runID)
	return runID, nil
}

// SendMessage admits one run, or finds the run of an identical earlier
// message, and answers with its task.
func (h *Handler) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	runID, err := h.admit(ctx, req)
	if err != nil {
		return nil, err
	}

	if req.Config == nil || !req.Config.ReturnImmediately {
		return h.wait(ctx, runID)
	}
	return h.task(ctx, runID, AccessExecute)
}

// wait polls the run until it is terminal or waits for a person, the limit
// passes, or the client goes away, and answers with the task as it is.
func (h *Handler) wait(ctx context.Context, runID string) (*a2a.Task, error) {
	deadline := time.NewTimer(h.maxWait)
	defer deadline.Stop()
	interval := pollStart
	for {
		run, err := h.read(ctx, runID, AccessExecute)
		if err != nil {
			return nil, err
		}
		if run.Status.Status.IsTerminal() || run.Status.Status.IsWaiting() {
			return BuildTask(run, h.entry.TextOutput), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return h.task(ctx, runID, AccessExecute)
		case <-time.After(interval):
		}
		interval = min(interval*2, pollMax)
	}
}

func (h *Handler) read(ctx context.Context, runID string, access Access) (*Run, error) {
	run, err := h.backend.Run(ctx, h.entry, runID, access)
	if errors.Is(err, ErrTaskNotFound) {
		return nil, a2a.ErrTaskNotFound
	}
	if err != nil {
		return nil, internal(ctx, err)
	}
	return run, nil
}

func (h *Handler) task(ctx context.Context, runID string, access Access) (*a2a.Task, error) {
	run, err := h.read(ctx, runID, access)
	if err != nil {
		return nil, err
	}
	return BuildTask(run, h.entry.TextOutput), nil
}

// GetTask answers with the task of a run the caller owns and may read.
func (h *Handler) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	if req == nil || req.ID == "" {
		return nil, invalid("id is required")
	}
	return h.task(ctx, string(req.ID), AccessRead)
}

// CancelTask dequeues or stops the run and answers with the task as it is.
// A run found ended other than by a cancel is not cancelable.
func (h *Handler) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	if req == nil || req.ID == "" {
		return nil, invalid("id is required")
	}
	runID := string(req.ID)
	err := h.backend.Cancel(ctx, h.entry, runID)
	switch {
	case err == nil:
	case errors.Is(err, ErrTaskNotFound):
		return nil, a2a.ErrTaskNotFound
	case errors.Is(err, ErrNotCancelable):
		return nil, a2a.ErrTaskNotCancelable
	default:
		return nil, internal(ctx, err)
	}
	// The run can end on its own after the cancel last read it.
	run, err := h.read(ctx, runID, AccessExecute)
	if err == nil && run.Status.Status.IsTerminal() && run.Status.Status != ir.Aborted {
		return nil, a2a.ErrTaskNotCancelable
	}
	h.backend.Audit(ctx, "a2a_cancel_task", h.entry, runID)
	if err != nil {
		return nil, err
	}
	return BuildTask(run, h.entry.TextOutput), nil
}

func (h *Handler) ListTasks(context.Context, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	return nil, unsupported("ListTasks")
}

func failed(err error) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) { yield(nil, err) }
}

func (h *Handler) GetTaskPushConfig(context.Context, *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	return nil, unsupported("GetTaskPushNotificationConfig")
}

func (h *Handler) ListTaskPushConfigs(context.Context, *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error) {
	return nil, unsupported("ListTaskPushNotificationConfigs")
}

func (h *Handler) CreateTaskPushConfig(context.Context, *a2a.PushConfig) (*a2a.PushConfig, error) {
	return nil, unsupported("CreateTaskPushNotificationConfig")
}

func (h *Handler) DeleteTaskPushConfig(context.Context, *a2a.DeleteTaskPushConfigRequest) error {
	return unsupported("DeleteTaskPushNotificationConfig")
}

func (h *Handler) GetExtendedAgentCard(context.Context, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	return nil, unsupported("GetExtendedAgentCard")
}
