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
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

// acpReplyLimit bounds the reply that the record of a turn keeps.
const acpReplyLimit = 1 << 20

// receiptOutputsLimit bounds the outputs that the receipt of a turn keeps. Each
// turn reads and writes the head with the receipts in it, and the receipt of a
// run that nobody retries stays there.
const receiptOutputsLimit = 64 << 10

// acpServerOwner is the owner of a session that the server host keeps.
const acpServerOwner = "server"

// keptTurn is a kept turn whose receipt the conversation conv holds.
type keptTurn struct {
	conv   dagrun.SessionConversation
	turnID string
}

// SettleTurnReceipt implements executor.TurnReceiptSettler.
func (e *harnessExecutor) SettleTurnReceipt(ctx context.Context) error {
	e.mu.Lock()
	kept := e.kept
	e.mu.Unlock()
	if kept == nil {
		return nil
	}
	if err := kept.conv.AckTurnReceipt(ctx, kept.turnID); err != nil {
		return fmt.Errorf("chat: drop the receipt of the turn: %w", err)
	}
	e.setKept(nil)
	return nil
}

func (e *harnessExecutor) setKept(kept *keptTurn) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.kept = kept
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
// turn could replay a prompt that the agent may have seen. When an earlier
// attempt kept the answer to prompt and the step did not end with it,
// checkACPChat returns that answer as the stdout of the step, and the agent
// does not run. Otherwise, it returns nil.
func (e *harnessExecutor) checkACPChat(ctx context.Context, prompt string) (*os.File, error) {
	rCtx := runtime.GetDAGContext(ctx)
	switch {
	case !e.step.HoldsConversation() || e.correction != "":
		return nil, nil
	case dispatch.IsRemoteWorkerID(rCtx.WorkerID):
		return nil, noFallbackError{errors.New("chat: a conversation with an ACP agent runs on the server host only; a worker cannot hold it yet")}
	case e.sandbox != nil:
		return nil, noFallbackError{errors.New("chat: a conversation with an ACP agent cannot run in a sandbox yet")}
	}
	conv, label, err := e.openConversation(ctx)
	if err != nil {
		return nil, noFallbackError{err}
	}
	head, err := conv.Head(ctx)
	if err != nil {
		return nil, noFallbackError{fmt.Errorf("chat: read %s: %w", label, err)}
	}
	if head.Session == nil {
		return nil, nil
	}
	if e.maskSecrets != nil {
		// The agent can name its session as soon as it starts.
		e.maskSecrets(head.Session.Ref)
	}
	sessions, ok := conv.(dagrun.SessionConversation)
	if receipt := e.receipt(ctx, head.Session); ok && receipt != nil && receipt.Restorable && receipt.PromptHash == promptHash(ctx, prompt) {
		stdout, err := e.restoreTurn(ctx, sessions, head.Session.Ref, receipt)
		if err != nil {
			return nil, noFallbackError{fmt.Errorf("chat: restore the answer that an earlier attempt kept: %w", err)}
		}
		return stdout, nil
	}
	return nil, e.refuseReplay(ctx, head.Session)
}

// restoreTurn returns the reply of the turn of receipt as the stdout of the
// step, and writes the outputs of the turn and the session ref to the output
// file of the step, as the turn itself did.
func (e *harnessExecutor) restoreTurn(ctx context.Context, conv dagrun.SessionConversation, ref string, receipt *dagrun.TurnReceipt) (stdout *os.File, err error) {
	// The agent has seen the prompt, so a failure from now on is unsettled.
	e.promptSeen = true
	turns, err := conv.Turns(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(turns, func(turn dagrun.ConversationTurn) bool { return turn.TurnID == receipt.TurnID })
	if i < 0 {
		return nil, fmt.Errorf("the conversation has no record of turn %s", receipt.TurnID)
	}
	spool, err := newStdoutSpool()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = cleanupStdoutSpool(spool)
		}
	}()
	if _, err := spool.WriteString(turns[i].Reply); err != nil {
		return nil, err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if receipt.Outputs != "" {
		if err := os.WriteFile(runtime.GetEnv(ctx).OutputFile, []byte(receipt.Outputs), 0o600); err != nil {
			return nil, err
		}
	}
	if err := publishACPSession(ctx, e.step, acp.SessionId(ref)); err != nil {
		return nil, err
	}
	e.setKept(&keptTurn{conv: conv, turnID: receipt.TurnID})
	_, _ = fmt.Fprintln(e.stderrWriter(), "chat: the agent answered this prompt in an earlier attempt, so the step ends with that answer")
	return spool, nil
}

// refuseReplay returns the error of a turn whose prompt the agent may have seen
// already, as its mark or its receipt in session tells, or nil when the prompt
// can go out.
func (e *harnessExecutor) refuseReplay(ctx context.Context, session *dagrun.ConversationSession) error {
	rCtx := runtime.GetDAGContext(ctx)
	if rCtx.PersonRetries && !e.step.Chat {
		// The person decided to send the prompt again. In a chat, the person sends a
		// message instead.
		return nil
	}
	var did string
	mark := session.Prompt(ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), e.step.Name)
	switch {
	case mark != nil && e.sends(*mark):
		did = "may have received"
	case e.receipt(ctx, session) != nil:
		did = "already answered"
	default:
		return nil
	}
	e.promptSeen = true
	next := "send a message to continue"
	if !e.step.Chat {
		next = "retry the step to send it again"
	}
	return noFallbackError{fmt.Errorf("chat: the agent %s the last prompt of the conversation, which Dagu never sends again by itself; %s", did, next)}
}

// receipt returns the receipt in session that stands for the prompt of this
// turn, or nil when there is none.
func (e *harnessExecutor) receipt(ctx context.Context, session *dagrun.ConversationSession) *dagrun.TurnReceipt {
	rCtx := runtime.GetDAGContext(ctx)
	receipt := session.Receipt(ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), e.step.Name)
	if receipt == nil || !e.sends(receipt.Prompt) {
		return nil
	}
	return receipt
}

// sends reports whether mark, a mark of this step, stands for the prompt of
// this turn.
func (e *harnessExecutor) sends(mark dagrun.PromptMark) bool {
	return mark.MessageID == messageID(e.chatMessage) && mark.PushBack == e.pushBackIteration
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
// its record and a receipt in place of the mark. A turn that failed after the
// mark keeps its record and the mark, so that the person decides. A turn that
// failed before it keeps nothing. whole tells that reply is all that the step
// needs from the agent.
func (c *acpChat) end(ctx context.Context, e *harnessExecutor, reply string, whole bool, turnErr error) error {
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
	req := dagrun.KeepTurnRequest{TurnID: c.turn.activeID, Turn: record, Uncertain: !succeeded}
	if succeeded && whole {
		req.Receipt = answerReceipt(ctx, masker, c.turn.record.Prompt, reply)
	}
	_, err := c.conv.KeepTurn(ctx, req)
	if err != nil {
		// A lost answer: the head tells whether the turn was kept.
		if head, headErr := c.conv.Head(ctx); headErr == nil && holdsTurn(head, c.turn.activeID) {
			err = nil
		}
	}
	if err != nil {
		c.turn.release(ctx)
		return errors.Join(turnErr, fmt.Errorf("chat: keep the turn: %w", err))
	}
	c.turn.ended = true
	if succeeded {
		e.setKept(&keptTurn{conv: c.conv, turnID: c.turn.activeID})
	}
	return turnErr
}

// holdsTurn reports whether head shows that turn turnID was kept, also when a
// turn of another step was kept since.
func holdsTurn(head dagrun.ConversationHead, turnID string) bool {
	return head.LastTurnID == turnID || head.Session != nil && head.Session.HasReceipt(turnID)
}

// answerReceipt returns the receipt of a turn on prompt that ended with reply and
// with what the output file of the step holds. Only an unchanged copy can stand in
// for the answer, so the receipt is not restorable when the store would hold a
// masked one, or when the outputs cannot be kept.
func answerReceipt(ctx context.Context, masker *masking.Masker, prompt, reply string) dagrun.TurnReceipt {
	outputs, err := readTurnOutputs(runtime.GetEnv(ctx).OutputFile)
	if err != nil || masker.Matches(reply) || masker.Matches(outputs) {
		return dagrun.TurnReceipt{}
	}
	return dagrun.TurnReceipt{Restorable: true, PromptHash: promptHash(ctx, prompt), Outputs: outputs}
}

// promptHash returns the hash by which a retry of the step knows prompt again. The
// output file of the step has a new path in each attempt, so a prompt that names
// it is the same whatever the path.
func promptHash(ctx context.Context, prompt string) string {
	if path := runtime.GetEnv(ctx).OutputFile; path != "" {
		prompt = strings.ReplaceAll(prompt, path, runenv.EnvKeyDAGUOutputFile)
	}
	return hashOf(prompt)
}

// readTurnOutputs returns the content of path, the output file of a step, or ""
// for a step without one. It fails for content that a receipt cannot keep.
func readTurnOutputs(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	file, err := os.Open(path) //nolint:gosec // path is the step output file of the run
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, receiptOutputsLimit+1))
	if err != nil {
		return "", err
	}
	if len(data) > receiptOutputsLimit || !utf8.Valid(data) {
		return "", errors.New("the outputs are too large or not valid UTF-8")
	}
	return string(data), nil
}
