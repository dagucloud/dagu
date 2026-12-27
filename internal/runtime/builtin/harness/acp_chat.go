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
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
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

// startACPChat starts the turn of the step of e in its conversation, and
// returns nil for a step that holds none. It refuses a turn that the agent
// cannot continue, or that would continue the session elsewhere or replay a
// prompt that the agent may have seen.
func (e *harnessExecutor) startACPChat(ctx context.Context, client *acpHarnessClient, init acp.InitializeResponse, directory, prompt string) (*acpChat, error) {
	if !e.step.HoldsConversation() || e.correction != "" {
		return nil, nil
	}
	if dispatch.IsRemoteWorkerID(runtime.GetDAGContext(ctx).WorkerID) {
		return nil, noFallbackError{errors.New("chat: a conversation with an ACP agent runs on the server host only; a worker cannot hold it yet")}
	}
	if e.sandbox != nil {
		return nil, noFallbackError{errors.New("chat: a conversation with an ACP agent cannot run in a sandbox yet")}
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
		return nil, e.chatFailure(turn, false, errors.New("chat: the conversation belongs to a CLI, which an ACP agent cannot continue"))
	}
	if !init.AgentCapabilities.LoadSession {
		turn.release(ctx)
		return nil, e.chatFailure(turn, false, errors.New("chat: the agent does not support loading sessions (loadSession capability not advertised), which a conversation needs"))
	}
	chat := &acpChat{turn: turn, conv: conv, binding: client.binding}
	chat.binding.WorkDir = directory
	session := turn.head.Session
	if session == nil {
		return chat, nil
	}
	if diff := session.Binding.Differs(chat.binding); len(diff) > 0 {
		turn.release(ctx)
		return nil, e.chatFailure(turn, false, fmt.Errorf("chat: the conversation continues only with the same %s", strings.Join(diff, ", ")))
	}
	if session.Prompted && (e.chatMessage == nil || messageID(e.chatMessage) == session.PromptID) {
		turn.release(ctx)
		return nil, e.chatFailure(turn, true, errors.New("chat: the agent may have received the last prompt of the conversation, which Dagu never sends again by itself; send a message to continue"))
	}
	if e.maskSecrets != nil {
		e.maskSecrets(session.Ref)
	}
	client.load = acp.SessionId(session.Ref)
	chat.ref = session.Ref
	return chat, nil
}

// initFailure returns err, the failure of the agent to initialize, as the
// step takes it: a later turn of a chat leaves the chat waiting, which no
// prompt preceded.
func (e *harnessExecutor) initFailure(ctx context.Context, prompt string, err error) error {
	if !e.step.Chat || !e.step.HoldsConversation() || e.correction != "" {
		return err
	}
	turn, beginErr := e.beginTurn(ctx, prompt)
	if beginErr != nil {
		return err
	}
	turn.release(ctx)
	return e.chatFailure(turn, false, err)
}

// KeptTurnFailure returns err, a failure after the turn was kept, as the
// step takes it: the agent has seen the prompt, so no retry sends it again,
// and a chat waits for the person.
func (e *harnessExecutor) KeptTurnFailure(err error) error {
	if !e.turnKept {
		return err
	}
	return executor.ChatWaits(executor.Unsettled(err))
}

// messageID identifies the message of a turn by a hash that holds none of
// its content, and is "" for a turn without one. A retry or a resume
// delivers the same message again, with the same sender and time.
func messageID(message *ir.ChatMessage) string {
	if message == nil {
		return ""
	}
	return hashOf(strings.Join([]string{message.At, message.By, message.ByID, message.Content}, "\x00"))
}

// chatFailure marks err, the failure of a turn of turn, as the step takes it:
// an uncertain turn is never retried, and a person's turn of a chat step
// leaves the chat waiting.
func (e *harnessExecutor) chatFailure(turn *chatTurn, uncertain bool, err error) error {
	if uncertain {
		err = executor.Unsettled(err)
	}
	if e.step.Chat && (uncertain || turn.head.Turns > 0) {
		err = executor.ChatWaits(err)
	}
	return noFallbackError{err}
}

// mark stores the session and the mark of the prompt, before the prompt is
// sent. A failure to store them fails the turn, and no prompt goes out.
func (c *acpChat) mark(ctx context.Context, e *harnessExecutor, session acp.SessionId) error {
	err := c.conv.MarkPrompted(ctx, c.turn.activeID, dagrun.ConversationSession{Ref: string(session), Binding: c.binding, PromptID: messageID(e.chatMessage)})
	if err != nil {
		return fmt.Errorf("chat: record the prompt before sending it: %w", err)
	}
	c.prompted, c.ref = true, string(session)
	if e.maskSecrets != nil {
		e.maskSecrets(string(session))
	}
	return nil
}

// end settles the turn with the outcome of the prompt, *err, and the reply
// that the agent wrote, and replaces *err with the failure that the step
// takes. A turn that the agent ended keeps its record and clears the mark. A
// turn that failed after the mark keeps its record and the mark, so that the
// person decides. A turn that failed before it keeps nothing.
func (c *acpChat) end(ctx context.Context, e *harnessExecutor, reply string, err *error) {
	ctx = context.WithoutCancel(ctx)
	if !c.prompted {
		c.turn.release(ctx)
		if *err != nil {
			*err = e.chatFailure(c.turn, false, *err)
		}
		return
	}
	succeeded := *err == nil
	masker := newStepMasker(ctx, slices.Concat(runSecrets(ctx), []string{c.ref}))
	record := c.turn.record
	record.Prompt, record.Reply, record.Succeeded = masker.MaskString(record.Prompt), masker.MaskString(reply), succeeded
	record.Host, _ = os.Hostname()
	record.EndedAt = time.Now().UTC()
	_, keepErr := c.conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: c.turn.activeID, Turn: record, Uncertain: !succeeded})
	if keepErr != nil {
		// A lost answer: the head tells whether the turn was kept.
		if head, headErr := c.conv.Head(ctx); headErr == nil && head.LastTurnID == c.turn.activeID {
			keepErr = nil
		}
	}
	if keepErr != nil {
		c.turn.release(ctx)
		keepErr = fmt.Errorf("chat: keep the turn: %w", keepErr)
		*err = errors.Join(*err, keepErr)
	} else {
		c.turn.ended = true
		e.turnKept = succeeded
	}
	if *err != nil {
		*err = e.chatFailure(c.turn, true, *err)
	}
}
