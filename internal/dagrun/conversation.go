// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Errors of conversations.
var (
	// ErrConversationBusy is the error of a turn that starts while another
	// turn of the conversation is active.
	ErrConversationBusy = errors.New("another turn of the conversation is active")
	// ErrTurnNotActive is the error of keeping or releasing a turn that is
	// not the active turn of its conversation.
	ErrTurnNotActive = errors.New("the turn is not the active turn of the conversation")
	// ErrConversationAgentKind is returned when a turn of one kind of agent
	// would change a conversation of another: a CLI, which keeps files, and an
	// agent that keeps its own session never share one.
	ErrConversationAgentKind = errors.New("the conversation belongs to another kind of agent")
	// ErrConversationTooLarge is the error of a turn whose files would make
	// the conversation larger than its store's limit.
	ErrConversationTooLarge = errors.New("the conversation would exceed its size limit")
)

// ConversationStore keeps the agent conversations of root DAG-runs. A
// conversation is named within its root DAG-run, is never shared with
// another root DAG-run, and is deleted with its root DAG-run.
type ConversationStore interface {
	// Open returns the conversation called name of the root DAG-run root.
	// The conversation need not hold a turn yet. Open fails with
	// ErrDAGRunIDNotFound when the run does not exist.
	Open(ctx context.Context, root ir.DAGRunRef, name string) (Conversation, error)
	// Of returns the conversations of the root DAG-run of the attempt
	// whose directory, as AttemptDir reports it, is attemptDir: an attempt
	// of the root DAG-run or of one of its child DAG-runs. It finds the
	// root DAG-run from the directory, without a lookup of the run.
	Of(attemptDir string) (RunConversations, error)
}

// AttemptDir returns the local directory of attempt, which may wrap the
// attempt of a store, or "" for an attempt that keeps none.
func AttemptDir(attempt any) string {
	switch a := attempt.(type) {
	case interface{ Dir() string }:
		return a.Dir()
	case interface{ AttemptDir() string }:
		return a.AttemptDir()
	}
	return ""
}

// RunConversations are the conversations of one root DAG-run.
type RunConversations interface {
	// Open returns the conversation called name. The conversation need not
	// hold a turn yet.
	Open(ctx context.Context, name string) (Conversation, error)
}

// Conversation is one conversation of a root DAG-run. Its head names the
// kept turns, the active turn, and the length of each file. Readers see the
// conversation at its head only: bytes and turns past the head belong to no
// kept turn. One turn is active at a time, and only keeping it moves the
// head.
type Conversation interface {
	// Head returns the conversation's head.
	Head(ctx context.Context) (ConversationHead, error)
	// StartTurn makes a new turn the active one and returns the head that
	// names it. While another turn is active, it fails with
	// ErrConversationBusy, unless req.Stale reports that the attempt of the
	// active turn no longer runs, in which case the new turn replaces it. A
	// store that starts the turn on another host, as the store of a run on a
	// worker does, ignores req.Stale: that host decides by StaleTurn.
	StartTurn(ctx context.Context, req StartTurnRequest) (ConversationHead, error)
	// ReadFiles calls fn with each file of the head, in the order of
	// ConversationHead.Files, and a reader of the file's bytes at the head.
	// It returns the head that it read. An error of fn stops it and is
	// returned.
	ReadFiles(ctx context.Context, fn func(ConversationFile, io.Reader) error) (ConversationHead, error)
	// KeepTurn keeps the active turn req.TurnID: it stores the turn's files
	// and its record, moves the head past the turn, and ends the turn. It
	// fails with ErrTurnNotActive when the turn is not active, and with
	// ErrConversationTooLarge when the files would pass the store's limit.
	// A failed KeepTurn keeps nothing and leaves the turn active, except
	// when the store fails both to write the head and to read it back: the
	// turn is then kept if a record that Turns returns holds its ID. A
	// KeepTurn of the turn that the head names as LastTurnID returns the
	// head and keeps nothing more, so a caller that lost the answer can
	// repeat it.
	KeepTurn(ctx context.Context, req KeepTurnRequest) (ConversationHead, error)
	// ReleaseTurn ends the active turn turnID and keeps nothing of it. It
	// fails with ErrTurnNotActive when the turn is not active.
	ReleaseTurn(ctx context.Context, turnID string) error
	// Turns returns the records of the kept turns, oldest first.
	Turns(ctx context.Context) ([]ConversationTurn, error)
}

// SessionConversation is a Conversation of an agent that keeps its own
// session, such as an ACP agent. Dagu keeps a reference to the session in the
// head, and records each prompt that the agent may have seen before it sends
// it (RFC 040 "When a turn fails"). A store that cannot do this, as the
// store of a worker, is no SessionConversation.
type SessionConversation interface {
	Conversation
	// MarkPrompted sets the session of the conversation to the one that ref
	// and binding name, and stores mark as the mark of the step of the active
	// turn turnID, before that turn sends its prompt. It fails with
	// ErrTurnNotActive when the turn is not active. Only a KeepTurn of the
	// same step that is not Uncertain clears the mark, and leaves the receipt
	// of the turn in its place.
	MarkPrompted(ctx context.Context, turnID, ref string, binding SessionBinding, mark PromptMark) error
	// AckTurnReceipt drops the receipt of turn turnID. It does nothing when
	// the conversation holds no such receipt.
	AckTurnReceipt(ctx context.Context, turnID string) error
}

// ConversationSession is the reference to the session of an agent that
// keeps its own, and what the session is bound to.
type ConversationSession struct {
	// Ref is the agent's ID of the session. It is never shown to a person.
	Ref string `json:"ref"`
	// Binding is what the session continues with.
	Binding SessionBinding `json:"binding"`
	// Prompts are the marks of the prompts that the agent may have seen and
	// did not answer: the last one of each step that sent such a prompt.
	Prompts []PromptMark `json:"prompts,omitempty"`
	// Receipts are the receipts of the turns whose step has not ended in the
	// status of its run yet. A step has a mark or a receipt, never both.
	Receipts []TurnReceipt `json:"receipts,omitempty"`
}

// TurnReceipt stands for a prompt that the agent answered, from the time its
// turn is kept until the status of the run holds the end of the step. A run
// that dies or stops in between can then end the step with the kept answer,
// without sending the prompt again.
type TurnReceipt struct {
	// Prompt is the mark of the prompt.
	Prompt PromptMark `json:"prompt"`
	// TurnID is the ID of the kept turn, whose record holds the reply.
	TurnID string `json:"turnId"`
	// Restorable tells that the kept reply and Outputs are what the step got,
	// unchanged, so that it can end with them.
	Restorable bool `json:"restorable,omitempty"`
	// PromptHash is the hash of the text of the prompt of a Restorable receipt.
	// The step can have another prompt by the time it is retried, to which the
	// kept reply is no answer.
	PromptHash string `json:"promptHash,omitempty"`
	// Outputs is what the turn left in the output file of the step.
	Outputs string `json:"outputs,omitempty"`
}

// PromptMark stands for a prompt that the agent may have seen, until a turn of
// its step ends. Another step of the conversation sends a prompt of its own,
// which the mark does not stop and which does not settle the mark.
type PromptMark struct {
	// DAGRun and Step are the step that sent the prompt.
	DAGRun ir.DAGRunRef `json:"dagRun,omitzero"`
	Step   string       `json:"step,omitempty"`
	// MessageID is the ID of the person's message that is the prompt, or "" for
	// the prompt of the step. A turn that has it sends the same prompt again, as
	// a retry or a resume does.
	MessageID string `json:"messageId,omitempty"`
	// PushBack is the push-back iteration of the step. A later push-back sends
	// new feedback, which the mark does not stop.
	PushBack int `json:"pushBack,omitempty"`
}

// Prompt returns the mark of the last prompt of step in dagRun, or nil.
func (s ConversationSession) Prompt(dagRun ir.DAGRunRef, step string) *PromptMark {
	for _, mark := range s.Prompts {
		if mark.DAGRun == dagRun && mark.Step == step {
			return &mark
		}
	}
	return nil
}

// WithPrompt returns a copy of s with mark as the mark of its step, in place
// of an earlier mark or receipt of the step.
func (s ConversationSession) WithPrompt(mark PromptMark) ConversationSession {
	s = s.WithoutPrompt(mark.DAGRun, mark.Step)
	s.Prompts = append(s.Prompts, mark)
	if answered := s.Receipt(mark.DAGRun, mark.Step); answered != nil {
		s = s.WithoutReceipt(answered.TurnID)
	}
	return s
}

// WithoutPrompt returns a copy of s without the mark of step in dagRun.
func (s ConversationSession) WithoutPrompt(dagRun ir.DAGRunRef, step string) ConversationSession {
	s.Prompts = slices.DeleteFunc(slices.Clone(s.Prompts), func(mark PromptMark) bool {
		return mark.DAGRun == dagRun && mark.Step == step
	})
	return s
}

// Receipt returns the receipt of the last turn of step in dagRun, or nil.
func (s ConversationSession) Receipt(dagRun ir.DAGRunRef, step string) *TurnReceipt {
	for _, receipt := range s.Receipts {
		if receipt.Prompt.DAGRun == dagRun && receipt.Prompt.Step == step {
			return &receipt
		}
	}
	return nil
}

// HasReceipt reports whether s holds the receipt of turn turnID.
func (s ConversationSession) HasReceipt(turnID string) bool {
	return slices.ContainsFunc(s.Receipts, func(receipt TurnReceipt) bool { return receipt.TurnID == turnID })
}

// WithAnswer returns a copy of s in which receipt, as the receipt of turn,
// replaces the mark of the prompt that the turn sent. It returns s when the
// turn sent none.
func (s ConversationSession) WithAnswer(turn ActiveTurn, receipt TurnReceipt) ConversationSession {
	mark := s.Prompt(turn.DAGRun, turn.Step)
	if mark == nil {
		return s
	}
	receipt.Prompt, receipt.TurnID = *mark, turn.ID
	s = s.WithoutPrompt(turn.DAGRun, turn.Step)
	s.Receipts = append(slices.Clone(s.Receipts), receipt)
	return s
}

// WithoutReceipt returns a copy of s without the receipt of turn turnID.
func (s ConversationSession) WithoutReceipt(turnID string) ConversationSession {
	s.Receipts = slices.DeleteFunc(slices.Clone(s.Receipts), func(receipt TurnReceipt) bool {
		return receipt.TurnID == turnID
	})
	return s
}

// SessionBinding is what a session of an agent that keeps its own session
// is bound to. A turn that differs fails, since the agent may keep working
// in the old directory or lose the session. A credential is no part of it.
type SessionBinding struct {
	// Provider is the name of the provider.
	Provider string `json:"provider"`
	// Target is the address of a remote agent without its credentials, or
	// the command of a local one.
	Target string `json:"target"`
	// WorkDir is the absolute directory of the session: for a remote agent
	// the directory on its host.
	WorkDir string `json:"workDir"`
	// Owner tells whose host keeps the session: "server" for the host that
	// stores the runs, or the ID of a worker.
	Owner string `json:"owner"`
}

// Differs returns the names of the parts in which b and other differ. It
// holds no value of them.
func (b SessionBinding) Differs(other SessionBinding) []string {
	var names []string
	for _, part := range []struct {
		name string
		a, b string
	}{
		{"provider", b.Provider, other.Provider},
		{"agent endpoint or command", b.Target, other.Target},
		{"working directory", b.WorkDir, other.WorkDir},
		{"owner", b.Owner, other.Owner},
	} {
		if part.a != part.b {
			names = append(names, part.name)
		}
	}
	return names
}

// StartTurnRequest describes a turn to start.
type StartTurnRequest struct {
	// DAGRun is the DAG-run of the step that runs the turn: the root
	// DAG-run or one of its child DAG-runs.
	DAGRun ir.DAGRunRef
	// AttemptID is the attempt of DAGRun that runs the turn.
	AttemptID string
	// Step is the step that runs the turn.
	Step string
	// Stale reports whether the attempt of the active turn no longer runs.
	// A nil Stale treats every active turn as running. A caller passes
	// StaleTurn, the rule that a store on another host applies too.
	Stale func(ctx context.Context, active ActiveTurn) (bool, error)
}

// AttemptLiveness tells whether an attempt of a DAG-run still runs, which
// the Stale of a StartTurnRequest decides with.
type AttemptLiveness interface {
	// AttemptAlive reports whether the attempt attemptID of dagRun, the
	// root DAG-run root or one of its child DAG-runs, still runs.
	AttemptAlive(ctx context.Context, root, dagRun ir.DAGRunRef, attemptID string) (bool, error)
}

// KeepTurnRequest describes the turn to keep.
type KeepTurnRequest struct {
	// TurnID is the ID of the active turn.
	TurnID string
	// Files holds the files that the turn added or changed, each named
	// once. KeepTurn reads the Data in order, and each to its end when it
	// succeeds, so the readers may share one stream.
	Files []ConversationFileUpdate
	// Turn is the turn's record. KeepTurn sets its Number, and its TurnID,
	// DAGRun, AttemptID, Step, and StartedAt from the active turn.
	Turn ConversationTurn
	// Uncertain keeps the turn of an agent that may have seen its prompt
	// without ending its turn: the record is kept, and the mark that a prompt
	// is not committed stays.
	Uncertain bool
	// Receipt is the receipt that the turn of an agent with its own session
	// leaves unless it is Uncertain. KeepTurn sets its Prompt and TurnID.
	Receipt TurnReceipt
}

// ConversationFileUpdate holds what a turn wrote to one file.
type ConversationFileUpdate struct {
	// Name is the file's slash-separated path, relative to the files of the
	// conversation. KeepTurn refuses a name with an empty, ".", or ".."
	// element, a backslash, or a colon, so that no host reads it as a path
	// outside the conversation's files.
	Name string
	// Append tells that Data holds the bytes that follow the file's bytes
	// at the head. Otherwise Data holds the whole file, which a new file
	// and one whose earlier bytes changed need.
	Append bool
	// Data holds the bytes to keep.
	Data io.Reader
}

// ConversationHead is the state of a conversation that readers see.
type ConversationHead struct {
	// Turns is the number of kept turns.
	Turns int
	// LastTurnID is the ID of the last kept turn, or "" before the first
	// one, or in a head that an older release wrote.
	LastTurnID string
	// Active is the active turn, or nil when no turn is active.
	Active *ActiveTurn
	// Files holds the conversation's files, ordered by name.
	Files []ConversationFile
	// Session is the session of an agent that keeps its own, or nil.
	Session *ConversationSession
}

// ActiveTurn is a turn that has started and is not yet kept or released.
type ActiveTurn struct {
	ID        string       `json:"id"`
	DAGRun    ir.DAGRunRef `json:"dagRun"`
	AttemptID string       `json:"attemptId"`
	Step      string       `json:"step"`
	StartedAt time.Time    `json:"startedAt"`
}

// ConversationFile is one file of a conversation at its head.
type ConversationFile struct {
	// Name is the file's slash-separated path.
	Name string
	// Size is the file's length in bytes.
	Size int64
	// SHA256 is the hex-encoded SHA-256 hash of the file's bytes.
	SHA256 string
}

// ConversationTurn is the record of a kept turn.
type ConversationTurn struct {
	// Number counts the conversation's kept turns from 1.
	Number int `json:"number"`
	// TurnID is the ID that the turn had while it was active.
	TurnID string `json:"turnId"`
	// DAGRun, AttemptID, and Step name the step that ran the turn.
	DAGRun    ir.DAGRunRef `json:"dagRun"`
	AttemptID string       `json:"attemptId"`
	Step      string       `json:"step"`
	// Host is the host that ran the turn.
	Host string `json:"host,omitempty"`
	// PromptSource tells where the prompt came from.
	PromptSource TurnPromptSource `json:"promptSource"`
	// Sender and SenderID identify the person who sent the message that was
	// the prompt, as the By and ByID of ir.ChatMessage do.
	Sender   string `json:"sender,omitempty"`
	SenderID string `json:"senderId,omitempty"`
	Prompt   string `json:"prompt"`
	Reply    string `json:"reply"`
	// Succeeded tells whether the agent's CLI succeeded.
	Succeeded bool `json:"succeeded"`
	// SessionID is the provider's ID of the conversation, recorded by the
	// turn that learned it.
	SessionID string    `json:"sessionId,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
}

// TurnPromptSource tells where the prompt of a turn came from.
type TurnPromptSource string

const (
	// TurnPromptStep is the prompt of the step.
	TurnPromptStep TurnPromptSource = "prompt"
	// TurnPromptMessage is a message that a person sent.
	TurnPromptMessage TurnPromptSource = "message"
)

// stepConversationPrefix starts the name of the conversation of a chat step
// that names none. ir.ValidateConversationName refuses every name with a
// slash, so no step names it.
const stepConversationPrefix = "step/"

// StepConversation returns the name of the conversation that step, a step
// of the DAG-run dagRun, continues: the conversation that it names, which
// every step of the root DAG-run that names it shares, or for a chat step
// that names none, one of its own. No two steps of a root DAG-run share a
// conversation of their own, and every turn and retry of the step
// continues it.
func StepConversation(dagRun ir.DAGRunRef, step ir.Step) string {
	if step.Conversation != "" {
		return step.Conversation
	}
	return stepConversationPrefix + dagRun.ID + "/" + step.Name
}
