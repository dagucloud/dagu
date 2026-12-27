// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// NewAttemptID returns a random ID for a new attempt of a dag-run. It is long
// enough to tell the attempts of all sub DAG-runs of a root apart, because a
// coordinator keeps their logs in folders side by side, named by attempt ID.
func NewAttemptID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to read random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Attempt represents a single execution of a dag-run to record the status and execution details.
type Attempt interface {
	// ID returns the identifier for the attempt that is unique within the dag-run.
	ID() string
	// Open prepares the attempt for writing status updates
	Open(ctx context.Context) error
	// Write updates the status of the attempt
	Write(ctx context.Context, status ir.DAGRunStatus) error
	// Close finalizes writing to the attempt
	Close(ctx context.Context) error
	// ReadStatus retrieves the current status of the attempt. The status may
	// be shared with other readers, so the caller must not modify it.
	ReadStatus(ctx context.Context) (*ir.DAGRunStatus, error)
	// ReadStatusUncached retrieves the current status without retaining it in
	// a shared cache. The caller owns the returned status and may modify it.
	ReadStatusUncached(ctx context.Context) (*ir.DAGRunStatus, error)
	// ReadDAG reads the DAG associated with this run attempt
	ReadDAG(ctx context.Context) (*ir.DAG, error)
	// SetDAG sets the DAG for this attempt (must be called before Open for DAG to be persisted)
	SetDAG(dag *ir.DAG)
	// Abort requests aborting the attempt
	Abort(ctx context.Context) error
	// IsAborting checks if an abort has been requested for the attempt
	IsAborting(ctx context.Context) (bool, error)
	// Hide marks the attempt as hidden from normal operations.
	// This is useful for preserving previous state visibility when dequeuing.
	Hide(ctx context.Context) error
	// Hidden returns true if the attempt is hidden from normal operations.
	Hidden() bool
	// WriteOutputs writes the collected step outputs for the dag-run.
	// Does nothing if outputs is nil or has no output entries.
	WriteOutputs(ctx context.Context, outputs *ir.DAGRunOutputs) error
	// ReadOutputs reads the collected step outputs for the dag-run.
	// Returns nil when outputs are unavailable or use the legacy representation.
	ReadOutputs(ctx context.Context) (*ir.DAGRunOutputs, error)
	// WriteStepMessages writes LLM messages for a single step.
	WriteStepMessages(ctx context.Context, stepName string, messages []ir.LLMMessage) error
	// ReadStepMessages reads LLM messages for a single step.
	// Returns nil if no messages exist for the step.
	ReadStepMessages(ctx context.Context, stepName string) ([]ir.LLMMessage, error)
}
