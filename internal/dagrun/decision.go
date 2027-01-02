// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Outcome is how a decision settles a step.
type Outcome string

const (
	// OutcomeApproved opens an approval gate.
	OutcomeApproved Outcome = "approved"
	// OutcomeRejected closes an approval gate.
	OutcomeRejected Outcome = "rejected"
	// OutcomeCompleted completes a human task.
	OutcomeCompleted Outcome = "completed"
	// OutcomePushedBack runs the rewind target of a gate or a human task again,
	// and every step after it.
	OutcomePushedBack Outcome = "pushed_back"
	// OutcomeChatEnded ends the chat of a chat step. The step succeeds, or waits
	// for its approval.
	OutcomeChatEnded Outcome = "chat_ended"
	// OutcomeSessionRestarted runs a waiting step again from its start, in a new
	// generation of its agent session.
	OutcomeSessionRestarted Outcome = "session_restarted"
)

// Decision is what a person decides about a step that waits for them.
type Decision struct {
	Outcome Outcome `json:"outcome"`
	// Inputs are the values given with an approval, or the feedback of a push back.
	Inputs map[string]string `json:"inputs,omitempty"`
	// Reason explains a rejection. Nil keeps the recorded one.
	Reason *string `json:"reason,omitempty"`
	// TaskInput is the validated input that completes a human task, and
	// TaskOutputs the outputs that it gives the step.
	TaskInput   json.RawMessage `json:"taskInput,omitempty"`
	TaskOutputs *string         `json:"taskOutputs,omitempty"`
	// ActorID is the ID of the person whom the command names.
	ActorID string `json:"actorId,omitempty"`
}

// DecisionRefusal is the reason, for a person, why a step cannot be decided.
type DecisionRefusal string

func (r DecisionRefusal) Error() string { return string(r) }

func refuseDecision(format string, args ...any) error {
	return DecisionRefusal(fmt.Sprintf(format, args...))
}

// Decide applies the decision, the message, or the answer of c to its step in status
// and returns the steps that it changed. A DecisionRefusal, or any other error,
// changes nothing.
func (c Command) Decide(status *ir.DAGRunStatus) ([]*ir.Node, error) {
	node := nodeByStepName(status.Nodes, c.Target.Step)
	if node == nil {
		return nil, refuseDecision("step %s does not exist", c.Target.Step)
	}
	if node.Status == ir.NodeWaiting && node.ApprovalIteration != c.Target.Iteration {
		return nil, refuseDecision("step %s has changed since", c.Target.Step)
	}
	if c.Delivers() {
		if c.Answer != nil {
			return []*ir.Node{node}, answerAgent(node, *c.Answer, c.Actor, c.At)
		}
		return []*ir.Node{node}, SendChatMessage(node, *c.Message)
	}
	if err := c.Decision.check(node); err != nil {
		return nil, err
	}
	by, byID := c.Actor, c.Decision.ActorID
	switch c.Decision.Outcome {
	case OutcomeApproved:
		approveStep(node, c.Decision.Inputs, by, byID)
	case OutcomeRejected:
		rejectStep(status, node, c.Decision.Reason, by, byID)
	case OutcomeCompleted:
		node.HumanTaskInput = slices.Clone(c.Decision.TaskInput)
		node.HumanTaskCompletedBy, node.HumanTaskCompletedByID = by, byID
		node.StepOutputsValue = c.Decision.TaskOutputs
		node.FinishedAt = c.At.UTC().Format(time.RFC3339)
		node.Status = ir.NodeSucceeded
	case OutcomePushedBack:
		return c.pushBack(status, node)
	case OutcomeChatEnded:
		return []*ir.Node{node}, EndChat(node, by, byID, c.At)
	case OutcomeSessionRestarted:
		return []*ir.Node{node}, RestartAgentSession(node, c.At)
	}
	return []*ir.Node{node}, nil
}

// SameExecution reports whether a and b, read at different times and maybe from
// different attempts, are the same execution of a step. Two turns of a chat can
// start in the same second, but each has its own log.
func SameExecution(a, b *ir.Node) bool {
	return a.StartedAt == b.StartedAt && a.Stdout == b.Stdout && a.ApprovalIteration == b.ApprovalIteration
}

// Preview returns status as Decide would leave it, or its error.
func (c Command) Preview(status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
	next := *status
	next.Nodes = make([]*ir.Node, len(status.Nodes))
	for i, node := range status.Nodes {
		next.Nodes[i] = new(*node)
	}
	_, err := c.Decide(&next)
	return &next, err
}

// check reports why node cannot be decided as d asks.
func (d Decision) check(node *ir.Node) error {
	name, task := node.Step.Name, node.Step.HumanTask != nil
	switch {
	case d.Outcome == OutcomeChatEnded:
		return checkChatEnd(node)
	case d.Outcome == OutcomeSessionRestarted:
		if node.Status != ir.NodeWaiting {
			return refuseDecision("step %s is not waiting (status: %s)", name, node.Status)
		}
		return nil
	case node.Status != ir.NodeWaiting:
		return refuseDecision("step %s is not waiting for approval (status: %s)", name, node.Status)
	case task && (d.Outcome == OutcomeApproved || d.Outcome == OutcomeRejected):
		return refuseDecision("human-task state requires the human-task completion API: step %s is a human task", name)
	case d.Outcome == OutcomeCompleted && !task:
		return refuseDecision("step %s is not a human task", name)
	case !task && node.Step.Approval == nil:
		return refuseDecision("manual step is not an approval: step %s does not have approval configuration", name)
	case ChatWaiting(node):
		// The approval gate of a chat step opens when its chat ends.
		return refuseDecision("chat step waits for a message; end its chat before its approval: step %s", name)
	}
	if !task && d.Outcome == OutcomeApproved {
		if undeclared := undeclaredInputs(node.Step.Approval.Input, d.Inputs); len(undeclared) > 0 {
			return refuseDecision("approval.input of step %s does not declare inputs: %v", name, undeclared)
		}
	}
	if !task && d.Outcome != OutcomeRejected {
		if err := checkRequiredInputs(node.Step.Approval.Required, d.Inputs); err != nil {
			return DecisionRefusal(err.Error())
		}
	}
	return nil
}

// pushBack resets the rewind target of node and every step after it.
func (c Command) pushBack(status *ir.DAGRunStatus, node *ir.Node) ([]*ir.Node, error) {
	target, allowed := node.Step.Name, []string(nil)
	if task := node.Step.HumanTask; task != nil {
		if task.PushBack == nil {
			return nil, refuseDecision("human task step %s does not declare with.push_back", node.Step.Name)
		}
		var err error
		if allowed, err = formPropertyNames(task.PushBack.Form); err != nil {
			return nil, err
		}
		if undeclared := undeclaredInputs(allowed, c.Decision.Inputs); len(undeclared) > 0 {
			return nil, refuseDecision("with.push_back.form of human task step %s does not declare inputs: %v", node.Step.Name, undeclared)
		}
		target = task.PushBack.RewindTo
	} else {
		allowed = node.Step.Approval.Input
		if rewindTo := strings.TrimSpace(node.Step.Approval.RewindTo); rewindTo != "" {
			target = rewindTo
		}
	}
	if err := ValidatePushBackInputsSize(FilterPushBackInputs(allowed, c.Decision.Inputs)); err != nil {
		return nil, DecisionRefusal(err.Error())
	}
	rewound := rewoundNodes(status.Nodes, target)
	for _, next := range rewound {
		if next.Status == ir.NodeRunning || next.Status == ir.NodeRetrying || next.RetryQueued {
			return nil, refuseDecision("step %s cannot be pushed back before step %s ends, because that step would run again too", node.Step.Name, next.Step.Name)
		}
	}
	if _, err := ApplyPushBack(status, node, PushBack{
		TargetName: target, DeclaredInputs: allowed, Inputs: c.Decision.Inputs,
		By: c.Actor, ByID: c.Decision.ActorID, At: c.At.UTC().Format(time.RFC3339),
	}); err != nil {
		return nil, refuseDecision("step %s: %v", node.Step.Name, err)
	}
	return rewound, nil
}

// formPropertyNames returns the names of the values that a push-back form declares.
func formPropertyNames(form json.RawMessage) ([]string, error) {
	if len(form) == 0 {
		return nil, nil
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(form, &schema); err != nil {
		return nil, fmt.Errorf("parse stored push-back form: %w", err)
	}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}
