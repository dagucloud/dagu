// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package a2ainbound serves published DAGs as A2A 1.0 agents (RFC 023,
// Spec 111). A task is one ordinary DAG run: the package keeps no task state
// and reaches runs through Backend.
package a2ainbound

import (
	"context"
	"errors"

	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Subject owns the tasks of an agent. It is the user or service account behind
// an API key, never the key.
type Subject struct {
	Type string
	ID   string
}

type subjectKey struct{}

// WithSubject returns a context that carries the authenticated subject.
func WithSubject(ctx context.Context, subject Subject) context.Context {
	return context.WithValue(ctx, subjectKey{}, subject)
}

// SubjectFrom returns the subject of the request.
func SubjectFrom(ctx context.Context) (Subject, bool) {
	subject, ok := ctx.Value(subjectKey{}).(Subject)
	return subject, ok && subject.ID != ""
}

// Access is the permission a task read needs on top of ownership.
type Access int

const (
	// AccessRead needs access to the run's workspace.
	AccessRead Access = iota
	// AccessExecute needs permission to run the DAG.
	AccessExecute
)

// Errors a Backend returns. Any other error is an internal failure.
var (
	// ErrTaskNotFound means the run is unknown, hidden, or not the caller's.
	ErrTaskNotFound = errors.New("task not found")
	// ErrAgentNotFound means the caller may not run the agent, which answers
	// as an agent that does not exist.
	ErrAgentNotFound = errors.New("agent not found")
	// ErrBusy means the agent cannot take a new message now. The error text
	// is safe for the client.
	ErrBusy = errors.New("agent is busy")
	// ErrNotCancelable means the run is terminal.
	ErrNotCancelable = errors.New("task is terminal")
	// ErrRetired means the agent accepts no new message.
	ErrRetired = errors.New("agent is retired")
	// ErrParamsConflict means the messageId was used with other params.
	ErrParamsConflict = errors.New("messageId reused with other parameters")
	// ErrInvalidParams means the params fail admission. The error text is
	// safe for the client.
	ErrInvalidParams = errors.New("invalid parameters")
)

// Admission is one message that starts a run.
type Admission struct {
	Subject Subject
	// RunID is the ID of the message's run when no earlier copy started one.
	RunID string
	// EarlierRunID is the ID the same message got the day before. A run with
	// that ID is the run of an earlier copy of the message.
	EarlierRunID string
	Params       string
	ContextID    string
}

// Run is a run as GetTask reads it: its latest attempt's status and the DAG
// stored with the run.
type Run struct {
	Status *ir.DAGRunStatus
	DAG    *ir.DAG
}

// Namespace is the agents of one namespace: its publishing files and the runs
// of its DAGs.
type Namespace struct {
	// Name is the namespace's name.
	Name     string
	Registry *a2apub.Registry
	Backend  Backend
}

// Namespaces finds the namespaces whose agents the caller of a request reaches.
type Namespaces interface {
	// Get returns the namespace called name, given in any case; "" names the
	// default namespace. It returns ErrAgentNotFound when no such namespace
	// exists or the caller cannot see it. Any other error means the namespace
	// cannot be served now.
	Get(ctx context.Context, name string) (Namespace, error)
	// List returns the namespaces the caller can see that can be served now,
	// ordered by name.
	List(ctx context.Context) ([]Namespace, error)
}

// Backend reaches Dagu's run, queue, and permission machinery in one
// namespace.
type Backend interface {
	// MayRun reports whether the caller may run the agent's DAG.
	MayRun(ctx context.Context, entry a2apub.Entry) bool
	// Admit queues the run, or finds the run of an earlier identical
	// message, and returns its ID.
	Admit(ctx context.Context, entry a2apub.Entry, adm Admission) (string, error)
	// Run reads a run the caller owns and may access.
	Run(ctx context.Context, entry a2apub.Entry, runID string, access Access) (*Run, error)
	// Cancel dequeues or stops a run the caller owns and may execute.
	Cancel(ctx context.Context, entry a2apub.Entry, runID string) error
	// Audit records a message or cancellation.
	Audit(ctx context.Context, action string, entry a2apub.Entry, runID string)
}
