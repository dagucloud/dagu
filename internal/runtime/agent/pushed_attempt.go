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
// status that goes to the coordinator carries the messages of a chat or
// ask_user step once after each change (withChatMessages), and those of
// every other step as its status records hold them.
type pushedAttempt struct {
	runstate.Attempt

	mu       sync.Mutex
	messages map[string][]ir.LLMMessage
	// changes counts the writes of each step's messages, and pushed holds
	// the count whose messages the coordinator accepted.
	changes map[string]int
	pushed  map[string]int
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
	return &pushedAttempt{Attempt: attempt, messages: messages, changes: make(map[string]int), pushed: make(map[string]int)}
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
	a.changes[stepName]++
	return nil
}

// withChatMessages returns status with the messages of each chat or
// ask_user step that changed since the coordinator last accepted them, which
// the coordinator writes to the run's messages store, and the changes that
// it carries. A status record of such a step leaves them out, as on the
// server's host. A nil attempt returns status as it is.
func (a *pushedAttempt) withChatMessages(status ir.DAGRunStatus) (ir.DAGRunStatus, map[string]int) {
	if a == nil {
		return status, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var sent map[string]int
	for i, node := range status.Nodes {
		if node == nil || !node.Step.HoldsConversation() || a.changes[node.Step.Name] == a.pushed[node.Step.Name] {
			continue
		}
		if sent == nil {
			sent = make(map[string]int)
			// The nodes belong to the caller.
			status.Nodes = slices.Clone(status.Nodes)
		}
		withMessages := *node
		withMessages.ChatMessages = slices.Clone(a.messages[node.Step.Name])
		status.Nodes[i] = &withMessages
		sent[node.Step.Name] = a.changes[node.Step.Name]
	}
	return status, sent
}

// markPushed records that the coordinator accepted the changes in sent.
func (a *pushedAttempt) markPushed(sent map[string]int) {
	if a == nil || len(sent) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for step, change := range sent {
		a.pushed[step] = max(a.pushed[step], change)
	}
}
