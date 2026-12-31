// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// MaxChatMessageSize is the largest message, in bytes, that a person may send
// to a chat step. The message waits in the run's status until a turn
// answers it.
const MaxChatMessageSize = 64 << 10

var (
	// ErrNotChatStep reports a chat action on a step that is not a chat step.
	ErrNotChatStep = errors.New("step is not a chat step")
	// ErrChatNotWaiting reports a chat action on a chat step that does not
	// take the action: a turn runs, or the chat has ended.
	ErrChatNotWaiting = errors.New("chat step is not waiting for a message")
	// ErrChatUnreplied reports the end of a chat that has no reply to end with.
	ErrChatUnreplied = errors.New("chat has no reply yet")
	// ErrInvalidChatMessage reports an empty or oversized message.
	ErrInvalidChatMessage = errors.New("invalid chat message")
)

// ChatWaiting reports whether node is a chat step that waits for a person's
// message, or an ask_user step that waits for the answer to its question.
func ChatWaiting(node *ir.Node) bool {
	return node != nil && node.Step.TalksWithPerson() && node.Status == ir.NodeWaiting && !node.Chat.Ended()
}

// checkChatEnd reports why the chat of node cannot end now.
func checkChatEnd(node *ir.Node) error {
	return checkChatAction(node, ChatWaiting(node))
}

// checkChatSend reports why node cannot take a message now. A step whose
// chat has ended takes one while it waits for its approval.
func checkChatSend(node *ir.Node) error {
	return checkChatAction(node, node.Status == ir.NodeWaiting)
}

func checkChatAction(node *ir.Node, ready bool) error {
	if !node.Step.TalksWithPerson() {
		return fmt.Errorf("%w: %s", ErrNotChatStep, node.Step.Name)
	}
	if !ready {
		state := node.Status.String()
		switch {
		case node.Chat.Ended():
			state = "chat ended"
		case node.Chat.PendingMessage() != nil:
			state = "the last message has no reply yet"
		}
		return fmt.Errorf("%w: step %s (%s)", ErrChatNotWaiting, node.Step.Name, state)
	}
	return nil
}

// checkChatMessage reports an error when content cannot be sent to a chat
// step.
func checkChatMessage(content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("%w: the message is empty", ErrInvalidChatMessage)
	}
	if len(content) > MaxChatMessageSize {
		return fmt.Errorf("%w: the message is %d bytes, above the limit of %d bytes",
			ErrInvalidChatMessage, len(content), MaxChatMessageSize)
	}
	return nil
}

// SendChatMessage stores message as the message that the next turn of the
// waiting chat step node answers, and readies the step for that turn. The
// step keeps its push-back state and what it spent on models. A chat that
// ended opens again.
func SendChatMessage(node *ir.Node, message ir.ChatMessage) error {
	if err := checkChatSend(node); err != nil {
		return err
	}
	if err := checkChatMessage(message.Content); err != nil {
		return err
	}
	next := ir.NewNodeFromStep(node.Step)
	next.ModelUsage = node.ModelUsage
	next.ApprovalIteration = node.ApprovalIteration
	next.PushBackInputs = node.PushBackInputs
	next.PushBackHistory = node.PushBackHistory
	next.PushBackPreviousStdout = node.PushBackPreviousStdout
	next.ReplacedSubRuns = node.ReplacedSubRuns
	next.Chat = &ir.NodeChat{Message: &message, Reply: lastReply(node)}
	// The outputs of the last turn stay until a turn replaces them, so that a
	// failed turn leaves them to the chat. The runner moves them aside while
	// a turn runs.
	next.OutputVariables, next.OutputValue = node.OutputVariables, node.OutputValue
	next.OutputsValue, next.StepOutputsValue = node.OutputsValue, node.StepOutputsValue
	next.MaskedOutputs = node.MaskedOutputs
	*node = *next
	return nil
}

// lastReply returns the last reply in the chat of the waiting step node, or nil
// when it has none. A chat that ended has its last reply as the result of node.
func lastReply(node *ir.Node) *ir.ChatReply {
	if node.Chat != nil && !node.Chat.Ended() {
		return node.Chat.Reply
	}
	return &ir.ChatReply{Stdout: node.Stdout, Stderr: node.Stderr}
}

// EndChat ends the chat of the waiting chat step node on behalf of by and
// byID. The step succeeds with the logs and the outputs of its last reply,
// and without the error of a turn that failed after it, or, when it has an
// approval gate, waits for its approval.
func EndChat(node *ir.Node, by, byID string, at time.Time) error {
	if err := checkChatEnd(node); err != nil {
		return err
	}
	reply := lastReply(node)
	if reply == nil {
		return fmt.Errorf("%w: send a message to step %s first", ErrChatUnreplied, node.Step.Name)
	}
	endedAt := stringutil.FormatTime(at)
	node.Stdout, node.Stderr = reply.Stdout, reply.Stderr
	node.Error, node.Unsettled = "", false
	node.Chat = &ir.NodeChat{EndedAt: endedAt, EndedBy: by, EndedByID: byID}
	if node.Step.Approval == nil {
		node.Status = ir.NodeSucceeded
		node.FinishedAt = endedAt
	}
	return nil
}
