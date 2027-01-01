// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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

type keptTurnReceipt struct {
	conv   dagrun.SessionConversation
	dagRun ir.DAGRunRef
	step   string
	turnID string
}

// SettleTurnReceipt implements executor.TurnReceiptSettler.
func (e *harnessExecutor) SettleTurnReceipt(ctx context.Context) error {
	e.mu.Lock()
	kept := e.keptTurn
	e.mu.Unlock()
	if kept == nil {
		return nil
	}
	if err := kept.conv.AckTurnReceipt(ctx, kept.dagRun, kept.step, kept.turnID); err != nil {
		return err
	}
	e.mu.Lock()
	if e.keptTurn == kept {
		e.keptTurn = nil
	}
	e.mu.Unlock()
	return nil
}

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
	return e.refuseReplay(ctx, head.Session)
}

// recoverACPChat checks whether the current prompt already has a durable
// turn-completion receipt whose node completion has not yet been reported.
// If so, it recovers the kept reply without starting the agent or sending the
// prompt again.
func (e *harnessExecutor) recoverACPChat(ctx context.Context) (*os.File, bool, error) {
	if !e.step.HoldsConversation() || e.correction != "" {
		return nil, false, nil
	}
	conv, label, err := e.openConversation(ctx)
	if err != nil {
		return nil, false, noFallbackError{err}
	}
	sessConv, ok := conv.(dagrun.SessionConversation)
	if !ok {
		return nil, false, nil
	}
	head, err := sessConv.Head(ctx)
	if err != nil {
		return nil, false, noFallbackError{fmt.Errorf("chat: read %s: %w", label, err)}
	}
	if head.Session == nil {
		return nil, false, nil
	}
	rCtx := runtime.GetDAGContext(ctx)
	dagRun := ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID)
	receipt := head.Session.Receipt(dagRun, e.step.Name)
	if receipt == nil || receipt.MessageID != messageID(e.chatMessage) || receipt.PushBack != e.pushBackIteration {
		return nil, false, nil
	}
	e.promptSeen = true
	turns, err := sessConv.Turns(ctx)
	if err != nil {
		return nil, false, noFallbackError{fmt.Errorf("chat: turn %q already completed, but Dagu cannot read its kept reply: %w", receipt.TurnID, err)}
	}
	var kept *dagrun.ConversationTurn
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].TurnID == receipt.TurnID && turns[i].DAGRun == dagRun && turns[i].Step == e.step.Name {
			kept = &turns[i]
			break
		}
	}
	if kept == nil || !kept.Succeeded {
		return nil, false, noFallbackError{fmt.Errorf("chat: turn %q of the last prompt already completed, and Dagu cannot recover its reply automatically", receipt.TurnID)}
	}
	if kept.ReplyTruncated {
		return nil, false, noFallbackError{fmt.Errorf("chat: turn %q of the last prompt already completed, and Dagu cannot recover its truncated reply automatically", receipt.TurnID)}
	}
	if kept.OutputsTruncated {
		return nil, false, noFallbackError{fmt.Errorf("chat: turn %q of the last prompt already completed, and Dagu cannot recover its named outputs automatically", receipt.TurnID)}
	}
	spool, err := newStdoutSpool()
	if err != nil {
		return nil, false, noFallbackError{err}
	}
	if _, err := io.WriteString(spool, kept.Reply); err != nil {
		_ = cleanupStdoutSpool(spool)
		return nil, false, noFallbackError{err}
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		_ = cleanupStdoutSpool(spool)
		return nil, false, noFallbackError{err}
	}
	if kept.StepOutputs != "" {
		outPath := runtime.GetEnv(ctx).OutputFile
		if outPath == "" {
			_ = cleanupStdoutSpool(spool)
			return nil, false, noFallbackError{fmt.Errorf("chat: turn %q of the last prompt already completed, but Dagu has no step output file to restore its named outputs", receipt.TurnID)}
		}
		if err := os.WriteFile(outPath, []byte(kept.StepOutputs), 0o600); err != nil {
			_ = cleanupStdoutSpool(spool)
			return nil, false, noFallbackError{fmt.Errorf("chat: turn %q of the last prompt already completed, and Dagu cannot restore its named outputs: %w", receipt.TurnID, err)}
		}
	}
	if err := publishACPSession(ctx, e.step, &acpHarnessClient{session: acp.SessionId(head.Session.Ref)}); err != nil {
		_ = cleanupStdoutSpool(spool)
		return nil, false, noFallbackError{err}
	}
	e.mu.Lock()
	e.keptTurn = &keptTurnReceipt{conv: sessConv, dagRun: dagRun, step: e.step.Name, turnID: receipt.TurnID}
	e.mu.Unlock()
	return spool, true, nil
}

// refuseReplay returns the error of a turn whose prompt the agent may have seen
// already, as its mark in session tells, or nil when the prompt can go out.
func (e *harnessExecutor) refuseReplay(ctx context.Context, session *dagrun.ConversationSession) error {
	rCtx := runtime.GetDAGContext(ctx)
	if rCtx.PersonRetries && !e.step.Chat {
		// The person decided to send the prompt again. In a chat, the person sends a
		// message instead.
		return nil
	}
	mark := session.Prompt(ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), e.step.Name)
	if mark == nil || mark.MessageID != messageID(e.chatMessage) || mark.PushBack != e.pushBackIteration {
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
// cannot continue, that would continue the session elsewhere, or that could
// replay a prompt.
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
	// Another attempt of the step can have marked or kept the prompt since checkACPChat.
	if err := e.refuseReplay(ctx, session); err != nil {
		turn.release(ctx)
		return nil, err
	}
	rCtx := runtime.GetDAGContext(ctx)
	if receipt := session.Receipt(ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), e.step.Name); receipt != nil &&
		receipt.MessageID == messageID(e.chatMessage) && receipt.PushBack == e.pushBackIteration {
		e.promptSeen = true
		turn.release(ctx)
		return nil, noFallbackError{fmt.Errorf("chat: turn %q of the last prompt already completed; Dagu never sends it again by itself", receipt.TurnID)}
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

// Unsettled implements executor.Unsettler: once the agent of a conversation
// may have seen the prompt, only a person decides what follows a failure.
func (e *harnessExecutor) Unsettled() bool { return e.promptSeen }

// messageID returns the ID of the message of a turn, or "" for a turn on the
// prompt of the step.
func messageID(message *ir.ChatMessage) string {
	if message == nil {
		return ""
	}
	return message.ID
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
func (c *acpChat) end(ctx context.Context, e *harnessExecutor, reply string, replyTruncated bool, turnErr error) error {
	ctx = context.WithoutCancel(ctx)
	if !c.prompted {
		c.turn.release(ctx)
		return turnErr
	}
	succeeded := turnErr == nil
	masker := newStepMasker(ctx, slices.Concat(c.secrets, []string{c.ref}))
	record := c.turn.record
	record.Prompt, record.Reply, record.Succeeded = masker.MaskString(record.Prompt), masker.MaskString(reply), succeeded
	if succeeded {
		record.ReplyTruncated = replyTruncated
		outputs, outputsTruncated := readStepOutputSnapshot(ctx)
		record.StepOutputs = masker.MaskString(outputs)
		record.OutputsTruncated = outputsTruncated
	}
	record.Host, _ = os.Hostname()
	record.EndedAt = time.Now().UTC()
	_, err := c.conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: c.turn.activeID, Turn: record, Uncertain: !succeeded})
	if err != nil {
		// A lost answer: the head tells whether the turn was kept for this step.
		if head, headErr := c.conv.Head(ctx); headErr == nil && hasKeptTurn(head, record.DAGRun, record.Step, c.turn.activeID) {
			err = nil
		}
	}
	if err != nil {
		c.turn.release(ctx)
		return errors.Join(turnErr, fmt.Errorf("chat: keep the turn: %w", err))
	}
	c.turn.ended = true
	if succeeded {
		e.mu.Lock()
		e.keptTurn = &keptTurnReceipt{
			conv:   c.conv,
			dagRun: record.DAGRun,
			step:   record.Step,
			turnID: c.turn.activeID,
		}
		e.mu.Unlock()
	}
	return turnErr
}

func hasKeptTurn(head dagrun.ConversationHead, dagRun ir.DAGRunRef, step, turnID string) bool {
	if head.LastTurnID == turnID {
		return true
	}
	if head.Session == nil {
		return false
	}
	receipt := head.Session.Receipt(dagRun, step)
	return receipt != nil && receipt.TurnID == turnID
}

func readStepOutputSnapshot(ctx context.Context) (string, bool) {
	outPath := runtime.GetEnv(ctx).OutputFile
	if outPath == "" {
		return "", false
	}
	// #nosec G304 -- outPath is created and owned by the step runtime for DAGU_OUTPUT_FILE.
	file, err := os.Open(outPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false
		}
		return "", true
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, acpReplyLimit+1))
	if err != nil || len(data) > acpReplyLimit || !utf8.Valid(data) {
		return "", true
	}
	return string(data), false
}
