// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

// acpReplyLimit bounds the reply that the record of a turn keeps.
const acpReplyLimit = 1 << 20

// acpServerOwner is the owner of a session that the server host keeps.
const acpServerOwner = "server"

// acpChat is the turn of a step whose conversation Dagu keeps with an ACP
// agent. The agent keeps the session; Dagu keeps its reference in the head
// of the conversation, bound to what it continues with, and records each
// prompt before the agent can see it (RFC 040 "When a turn fails").
type acpChat struct {
	turn    *chatTurn
	conv    dagrun.SessionConversation
	binding dagrun.SessionBinding
	// prompted tells that the mark of the prompt is stored: the agent may
	// have seen it.
	prompted bool
	// ref is the reference of the session, which no stored text may hold.
	ref string
	// secrets are the secrets that the agent can know, which the record masks.
	secrets []string
}

// acpBinding returns the binding of the session of cfg, without the working
// directory, which the turn learns once it has one.
func acpBinding(cfg providerConfig) dagrun.SessionBinding {
	binding := dagrun.SessionBinding{Provider: cfg.name, Owner: acpServerOwner}
	if def := cfg.definition; def != nil && !def.IsRemote() {
		binding.Target = hashOf(strings.Join(append([]string{def.Binary}, def.PrefixArgs...), "\x00"))
	}
	return binding
}

// hashOf returns the hash that stands for text, which can hold a credential.
func hashOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// acpEndpointTarget returns the hash of the address of a remote agent
// without the credentials that it can carry: its user, query and fragment.
// An address that does not parse is hashed as written.
func acpEndpointTarget(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return hashOf(raw)
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return hashOf(u.String())
}

// checkACPChat prepares a turn of a conversation before the agent starts. It
// masks the ID of the stored session, and refuses a turn that no answer of the
// agent could allow: where no session of an agent can be kept, and when the
// turn could replay a prompt that the agent may have seen.
func (e *harnessExecutor) checkACPChat(ctx context.Context) error {
	rCtx := runtime.GetDAGContext(ctx)
	switch {
	case !e.step.HoldsConversation() || e.correction != "":
		return nil
	case dispatch.IsRemoteWorkerID(rCtx.WorkerID):
		return noFallbackError{errors.New("chat: a conversation with an ACP agent runs on the server host only; a worker cannot hold it yet")}
	case e.sandbox != nil:
		return noFallbackError{errors.New("chat: a conversation with an ACP agent cannot run in a sandbox yet")}
	}
	conv, label, err := e.openConversation(ctx)
	if err != nil {
		return noFallbackError{err}
	}
	head, err := conv.Head(ctx)
	if err != nil {
		return noFallbackError{fmt.Errorf("chat: read %s: %w", label, err)}
	}
	if head.Session == nil {
		return nil
	}
	if e.maskSecrets != nil {
		// The agent can name its session as soon as it starts.
		e.maskSecrets(head.Session.Ref)
	}
	if e.resendAllowed() {
		return nil
	}
	mark := head.Session.Prompt(ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), e.step.Name)
	if mark == nil || !resends(*mark, e.chatMessage, e.pushBackIteration) {
		return nil
	}
	e.promptSeen = true
	next := "send a message to continue"
	if !e.step.Chat {
		next = "retry the step to send it again"
	}
	return noFallbackError{fmt.Errorf("chat: the agent may have received the last prompt of the conversation, which Dagu never sends again by itself; %s", next)}
}

// startACPChat starts the turn of the step of e in its conversation, and
// returns nil for a step that holds none. It refuses a turn that the agent
// cannot continue, or that would continue the session elsewhere.
func (e *harnessExecutor) startACPChat(ctx context.Context, client *acpHarnessClient, init acp.InitializeResponse, directory, prompt string) (*acpChat, error) {
	if !e.step.HoldsConversation() || e.correction != "" {
		return nil, nil
	}
	turn, err := e.beginTurn(ctx, prompt)
	if err != nil {
		return nil, noFallbackError{err}
	}
	conv, ok := turn.conv.(dagrun.SessionConversation)
	if !ok {
		turn.release(ctx)
		return nil, noFallbackError{errors.New("chat: this run keeps no session of an agent, which a conversation with an ACP agent needs")}
	}
	if len(turn.head.Files) > 0 && turn.head.Session == nil {
		turn.release(ctx)
		return nil, noFallbackError{errors.New("chat: the conversation belongs to a CLI, which an ACP agent cannot continue")}
	}
	if !init.AgentCapabilities.LoadSession {
		turn.release(ctx)
		return nil, noFallbackError{errors.New("chat: the agent does not support loading sessions (loadSession capability not advertised), which a conversation needs")}
	}
	chat := &acpChat{turn: turn, conv: conv, binding: client.binding, secrets: client.maskedSecrets(runSecrets(ctx))}
	chat.binding.WorkDir = directory
	session := turn.head.Session
	if session == nil {
		return chat, nil
	}
	if diff := session.Binding.Differs(chat.binding); len(diff) > 0 {
		turn.release(ctx)
		return nil, noFallbackError{fmt.Errorf("chat: the conversation continues only with the same %s", strings.Join(diff, ", "))}
	}
	if e.maskSecrets != nil {
		// A turn that this one waited for can have created the session.
		e.maskSecrets(session.Ref)
	}
	client.load = acp.SessionId(session.Ref)
	chat.ref = session.Ref
	return chat, nil
}

// resendAllowed reports whether a person decided to send the marked prompt
// again, which a retry of a step that is no chat step does. In a chat, the
// person sends a message instead.
func (e *harnessExecutor) resendAllowed() bool { return e.unsettledRetry && !e.step.Chat }

// resends reports whether a turn of the step that left mark, which answers
// message, or runs the step's prompt for nil, could repeat the marked prompt.
// Without a message, every turn could, a retry or a resume, but for one that a
// later push-back started.
func resends(mark dagrun.PromptMark, message *ir.ChatMessage, pushBack int) bool {
	if message != nil {
		return messageID(message) == mark.MessageID
	}
	return mark.PushBack == pushBack
}

// Unsettled implements executor.Unsettler: once the agent of a conversation
// may have seen the prompt, only a person decides what follows a failure.
func (e *harnessExecutor) Unsettled() bool { return e.promptSeen }

// messageID identifies the message of a turn by a hash that holds none of
// its content, and is "" for a turn without one. A retry or a resume
// delivers the same message again, with the same sender and time.
func messageID(message *ir.ChatMessage) string {
	if message == nil {
		return ""
	}
	return hashOf(strings.Join([]string{message.At, message.By, message.ByID, message.Content}, "\x00"))
}

// mark stores the session and the mark of the prompt, before the prompt is
// sent. A failure to store them fails the turn, and no prompt goes out.
func (c *acpChat) mark(ctx context.Context, e *harnessExecutor, session acp.SessionId) error {
	err := c.conv.MarkPrompted(ctx, c.turn.activeID, string(session), c.binding,
		dagrun.PromptMark{MessageID: messageID(e.chatMessage), PushBack: e.pushBackIteration})
	if err != nil {
		return fmt.Errorf("chat: record the prompt before sending it: %w", err)
	}
	c.prompted, c.ref = true, string(session)
	e.promptSeen = true
	if e.maskSecrets != nil {
		e.maskSecrets(string(session))
	}
	return nil
}

// end settles the turn that ended with turnErr and the reply that the agent
// wrote, and returns the failure of the turn. A turn that the agent ended keeps
// its record and clears the mark. A turn that failed after the mark keeps its
// record and the mark, so that the person decides. A turn that failed before
// it keeps nothing.
func (c *acpChat) end(ctx context.Context, reply string, turnErr error) error {
	ctx = context.WithoutCancel(ctx)
	if !c.prompted {
		c.turn.release(ctx)
		return turnErr
	}
	succeeded := turnErr == nil
	masker := newStepMasker(ctx, slices.Concat(c.secrets, []string{c.ref}))
	record := c.turn.record
	record.Prompt, record.Reply, record.Succeeded = masker.MaskString(record.Prompt), masker.MaskString(reply), succeeded
	record.Host, _ = os.Hostname()
	record.EndedAt = time.Now().UTC()
	_, err := c.conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: c.turn.activeID, Turn: record, Uncertain: !succeeded})
	if err != nil {
		// A lost answer: the head tells whether the turn was kept.
		if head, headErr := c.conv.Head(ctx); headErr == nil && head.LastTurnID == c.turn.activeID {
			err = nil
		}
	}
	if err != nil {
		c.turn.release(ctx)
		return errors.Join(turnErr, fmt.Errorf("chat: keep the turn: %w", err))
	}
	c.turn.ended = true
	return turnErr
}
