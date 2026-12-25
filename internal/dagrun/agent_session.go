// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	agentDecisionOnce    = "once"
	agentDecisionSession = "session"
	agentDecisionReject  = "reject"

	maxAgentSessionEvents = 1000
)

var (
	// ErrInteractionNotFound reports an answer to a question that the agent session
	// of the step did not ask.
	ErrInteractionNotFound = errors.New("interaction not found")

	errAgentNotWaiting = refuseDecision("managed-agent session is not waiting for input")
	errAgentAnswered   = errors.New("managed-agent interaction has already been answered")
)

// AgentAnswer is what a person answers to a question of a managed agent session, or
// decides about a permission that it asks for.
type AgentAnswer struct {
	InteractionID string `json:"interactionId"`
	Decision      string `json:"decision,omitempty"`
	// Answers holds the answers to each question.
	Answers [][]string `json:"answers,omitempty"`
	// ActorID is the ID of the person whom the command names.
	ActorID string `json:"actorId,omitempty"`
}

// AgentProviderLabel names the provider of a managed agent session for a person.
func AgentProviderLabel(provider string) string {
	switch provider {
	case "opencode":
		return "OpenCode"
	case "":
		return "managed-agent"
	}
	return provider
}

// agentWaiting reports whether the managed agent session of node waits for input. A
// finished session whose step waits for its approval does not.
func agentWaiting(node *ir.Node) bool {
	return node.Status == ir.NodeWaiting && node.AgentSession != nil && node.AgentSession.State == ir.AgentSessionWaiting
}

// PendingInteraction returns the interaction of session with id, which has no answer
// yet. The error is an ErrInteractionNotFound, or tells that it has one.
func PendingInteraction(session *ir.AgentSession, id string) (*ir.AgentInteraction, error) {
	if session != nil {
		for i := range session.Interactions {
			interaction := &session.Interactions[i]
			if interaction.ID != id {
				continue
			}
			if interaction.Status != ir.AgentInteractionPending {
				return nil, errAgentAnswered
			}
			return interaction, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrInteractionNotFound, id)
}

// AnswerAgent gives answer from by to the agent session of node, which waits for it.
// The step runs again to go on with it. An error changes nothing, and does not hold
// the answer.
func AnswerAgent(node *ir.Node, answer AgentAnswer, by string, at time.Time) error {
	session := ir.CloneAgentSession(node.AgentSession)
	interaction, err := PendingInteraction(session, answer.InteractionID)
	if err != nil {
		return err
	}
	if !agentWaiting(node) {
		return errAgentNotWaiting
	}
	if err := answer.check(*interaction); err != nil {
		return err
	}
	interaction.Status = ir.AgentInteractionAnswered
	if answer.Decision == agentDecisionReject {
		interaction.Status = ir.AgentInteractionRejected
	}
	interaction.Decision, interaction.Answers = answer.Decision, trimAnswers(answer.Answers)
	interaction.RespondedAt = at.UTC().Format(time.RFC3339Nano)
	interaction.RespondedBy, interaction.RespondedByID = by, answer.ActorID
	addAgentEvent(session, "interaction.response", "answered", "Managed-agent interaction answered", at)
	runAgent(node, session)
	return nil
}

// check reports why interaction cannot take a.
func (a AgentAnswer) check(interaction ir.AgentInteraction) error {
	switch interaction.Kind {
	case ir.AgentInteractionPermission:
		return a.checkPermission(interaction)
	case ir.AgentInteractionQuestion:
		return a.checkQuestions(interaction.Questions)
	}
	return errors.New("unsupported managed-agent interaction")
}

func (a AgentAnswer) checkPermission(interaction ir.AgentInteraction) error {
	switch a.Decision {
	case "":
		return errors.New("permission response requires a decision")
	case agentDecisionOnce, agentDecisionReject:
		return nil
	case agentDecisionSession:
		if len(interaction.AllowForSessionPatterns) == 0 {
			return errors.New("OpenCode did not provide a session permission scope")
		}
		return nil
	case ir.AgentDecisionSkip:
		if interaction.Permission == ir.AgentPermissionBrowserWrite {
			return nil
		}
	}
	return errors.New("permission decision must be once, session, or reject")
}

func (a AgentAnswer) checkQuestions(questions []ir.AgentQuestion) error {
	switch {
	case a.Decision == agentDecisionReject:
		return nil
	case a.Decision != "":
		return errors.New("question responses accept answers or reject")
	case len(a.Answers) != len(questions):
		return errors.New("question response must include one answer set per question")
	}
	trimmed := trimAnswers(a.Answers)
	for i, question := range questions {
		answers := trimmed[i]
		switch {
		case len(answers) == 0:
			return fmt.Errorf("question %d requires an answer", i+1)
		case !question.Multiple && len(answers) != 1:
			return fmt.Errorf("question %d accepts one answer", i+1)
		case slices.Contains(answers, ""):
			return fmt.Errorf("question %d contains an empty answer", i+1)
		}
		offered := func(answer string) bool {
			return slices.ContainsFunc(question.Options, func(option ir.AgentQuestionOption) bool { return option.Label == answer })
		}
		if !question.Custom && slices.ContainsFunc(answers, func(answer string) bool { return !offered(answer) }) {
			return fmt.Errorf("question %d accepts only the offered options", i+1)
		}
	}
	return nil
}

func trimAnswers(answers [][]string) [][]string {
	trimmed := make([][]string, len(answers))
	for i, set := range answers {
		for _, answer := range set {
			trimmed[i] = append(trimmed[i], strings.TrimSpace(answer))
		}
	}
	return trimmed
}

// RestartAgentSession makes the step of node, which waits or has ended, run again
// from its start in a new generation of its agent session.
func RestartAgentSession(node *ir.Node, at time.Time) error {
	switch {
	case node.AgentSession == nil:
		return fmt.Errorf("step %s has no managed-agent session", node.Step.Name)
	case node.Status != ir.NodeWaiting && !node.Status.IsDone():
		return errors.New("managed-agent step is still running")
	}
	session := ir.CloneAgentSession(node.AgentSession)
	session.StartNewGeneration()
	addAgentEvent(session, "lifecycle", "restarting", fmt.Sprintf("Starting a clean %s session", AgentProviderLabel(session.Provider)), at)
	node.ChatMessages = nil
	runAgent(node, session)
	return nil
}

// MarkAgentUnavailable records on node, whose agent session waits for input, that
// nothing can resume the session anymore, because of message.
func MarkAgentUnavailable(node *ir.Node, message string, at time.Time) error {
	if !agentWaiting(node) {
		return errAgentNotWaiting
	}
	node.AgentSession.State = ir.AgentSessionUnavailable
	node.AgentSession.LastError = message
	addAgentEvent(node.AgentSession, "lifecycle", "unavailable", message, at)
	return nil
}

// runAgent readies the step of node to run again with session.
func runAgent(node *ir.Node, session *ir.AgentSession) {
	node.AgentSession = session
	node.Status = ir.NodeNotStarted
	node.Error = ""
	node.Unsettled = false
	node.FinishedAt = "-"
}

func addAgentEvent(session *ir.AgentSession, eventType, status, content string, at time.Time) {
	sequence := int64(1)
	if last := len(session.Events) - 1; last >= 0 {
		sequence = session.Events[last].Sequence + 1
	}
	events := append(session.Events, ir.AgentSessionEvent{
		Sequence: sequence, ID: fmt.Sprintf("dagu-%d-%d", session.Generation, sequence),
		Type: eventType, Status: status, Content: content, Timestamp: at.UTC().Format(time.RFC3339Nano),
	})
	session.Events = events[max(0, len(events)-maxAgentSessionEvents):]
}
