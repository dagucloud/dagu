// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package runstate defines the execution-state port used by the runtime.
package runstate

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Store opens execution state for workflow runs.
type Store interface {
	BeginAttempt(ctx context.Context, req BeginAttemptRequest) (Attempt, error)
	OpenAttempt(ctx context.Context, ref ir.DAGRunRef) (Attempt, error)
	OpenChildAttempt(ctx context.Context, root ir.DAGRunRef, childRunID string) (Attempt, error)
}

// BeginAttemptRequest describes the workflow run attempt to open for execution.
type BeginAttemptRequest struct {
	DAG        *ir.DAG
	RunID      string
	AttemptID  string
	Retry      bool
	RootDAGRun ir.DAGRunRef
}

// Attempt records and reads state for a single workflow execution attempt.
type Attempt interface {
	ID() string
	Open(ctx context.Context) error
	// RecordStatus saves status. A run that waits or has ended is parked by it:
	// the same write answers the commands still sent to the run, so a stop can
	// save the run as aborted instead.
	RecordStatus(ctx context.Context, status ir.DAGRunStatus) error
	// AnswerCommands saves status, a snapshot of the running run, with the
	// answers to the commands sent to it since the last call. It saves nothing
	// when there are none.
	AnswerCommands(ctx context.Context, status ir.DAGRunStatus) error
	RecordOutputs(ctx context.Context, outputs *ir.DAGRunOutputs) error
	ReadStatus(ctx context.Context) (*ir.DAGRunStatus, error)
	ReadOutputs(ctx context.Context) (*ir.DAGRunOutputs, error)
	RequestCancel(ctx context.Context) error
	CancelRequested(ctx context.Context) (bool, error)
	ReadStepMessages(ctx context.Context, stepName string) ([]ir.LLMMessage, error)
	WriteStepMessages(ctx context.Context, stepName string, messages []ir.LLMMessage) error
	MaterializeWorkDir(ctx context.Context) (string, error)
	SnapshotWorkDir(ctx context.Context, localDir string) error
	Close(ctx context.Context) error
}
