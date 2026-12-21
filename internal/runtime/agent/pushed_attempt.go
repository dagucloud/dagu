// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
)

// pushedAttempt is the attempt of a run that keeps no run state of its own,
// such as a run on a worker, whose status goes to the coordinator. It keeps
// the messages of the steps for the run's process, from those that the
// status of the retried run holds, so that a step reads the messages of its
// earlier turns and of the steps it depends on as on the server's host. The
// status that goes to the coordinator carries the messages of a chat step
// (withChatMessages), as it carries those of every other step.
type pushedAttempt struct {
	runstate.Attempt

	mu       sync.Mutex
	messages map[string][]ir.LLMMessage
}

func newPushedAttempt(attempt runstate.Attempt, retried *ir.DAGRunStatus) *pushedAttempt {
	messages := make(map[string][]ir.LLMMessage)
	if retried != nil {
		for _, node := range retried.Nodes {
			if node != nil && len(node.ChatMessages) > 0 {
				messages[node.Step.Name] = slices.Clone(node.ChatMessages)
			}
		}
	}
	return &pushedAttempt{Attempt: attempt, messages: messages}
}

func (a *pushedAttempt) ReadStepMessages(_ context.Context, stepName string) ([]ir.LLMMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.messages[stepName]), nil
}

func (a *pushedAttempt) WriteStepMessages(_ context.Context, stepName string, messages []ir.LLMMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.messages[stepName] = slices.Clone(messages)
	return nil
}

// withChatMessages returns status with the messages that attempt keeps for
// each chat step that waits: those of its turns, which the coordinator
// writes to the run's messages store. A chat step changes its messages only
// in a turn, after which it waits, so the status of a step in a turn leaves
// them out, as a status record of a chat step does on the server's host.
func withChatMessages(ctx context.Context, attempt runstate.Attempt, status ir.DAGRunStatus) ir.DAGRunStatus {
	if attempt == nil {
		return status
	}
	for _, node := range status.Nodes {
		if node == nil || !node.Step.Chat || node.Status != ir.NodeWaiting {
			continue
		}
		if messages, err := attempt.ReadStepMessages(ctx, node.Step.Name); err == nil {
			node.ChatMessages = messages
		}
	}
	return status
}
