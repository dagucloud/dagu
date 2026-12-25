// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
)

// RuntimeProfileEntry is non-secret metadata about a profile key injected into a run.
type RuntimeProfileEntry struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
}

// PendingStepRetry describes a step retry waiting to be scheduled.
type PendingStepRetry struct {
	StepName string        `json:"stepName"`
	Interval time.Duration `json:"interval"`
}

// MarshalJSON emits Interval as a Go duration string and leaves &, < and >
// in StepName unescaped.
func (p PendingStepRetry) MarshalJSON() ([]byte, error) {
	return jsonutil.MarshalUnescaped(struct {
		StepName string `json:"stepName"`
		Interval string `json:"interval"`
	}{
		StepName: p.StepName,
		Interval: p.Interval.String(),
	})
}

// UnmarshalJSON accepts current string durations and legacy numeric nanoseconds.
func (p *PendingStepRetry) UnmarshalJSON(data []byte) error {
	var current struct {
		StepName string `json:"stepName"`
		Interval string `json:"interval"`
	}
	if err := json.Unmarshal(data, &current); err == nil && current.Interval != "" {
		interval, parseErr := time.ParseDuration(current.Interval)
		if parseErr != nil {
			return fmt.Errorf("parse pending step retry interval: %w", parseErr)
		}
		p.StepName = current.StepName
		p.Interval = interval
		return nil
	}

	var legacy struct {
		StepName string        `json:"stepName"`
		Interval time.Duration `json:"interval"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	p.StepName = legacy.StepName
	p.Interval = legacy.Interval
	return nil
}

// RunStatus is the result returned to parent DAG executors.
type RunStatus struct {
	Name               string
	DAGRunID           string
	Params             string
	Outputs            map[string]string
	OutputValues       map[string]any
	Status             Status
	PreconditionNotMet bool `json:"-"`
	PendingStepRetries []PendingStepRetry
	// Incomplete is the run's DAGRunStatus.Incomplete, for the parent step that
	// ran it. It is not part of the step's output.
	Incomplete bool `json:"-"`
	// ModelUsage is what every step of the run used on models, for the
	// parent step that ran it. It is not part of the step's output.
	ModelUsage []ModelUsage `json:"-"`
	// Steps and FailedStep tell how far the run got, and StartedAt and
	// FinishedAt when it ran, for the records of a step with nodes. They are
	// not part of the step's output.
	Steps      *StepProgress `json:"-"`
	FailedStep string        `json:"-"`
	StartedAt  string        `json:"-"`
	FinishedAt string        `json:"-"`
	// ConnectionCause is the run's DAGRunStatus.ConnectionCause, for the
	// parent step that ran it, and CauseWorkspace is the run's workspace
	// label value, whose routes deliver those connections' messages. A run
	// whose workspace labels name no single workspace has no cause. They
	// are not part of the step's output.
	ConnectionCause []string `json:"-"`
	CauseWorkspace  string   `json:"-"`
	// AttemptID is the attempt of the run whose status the run lookup reads
	// back after the run. It is empty when the runner reads no status of
	// the run, also when it does not check. It is not part of the step's
	// output.
	AttemptID string `json:"-"`
	// Unsettled reports that the run has an unsettled failure, for the
	// parent step that ran it. It is not part of the step's output.
	Unsettled bool `json:"-"`
}

// MarshalJSON implements json.Marshaler. It leaves &, < and > unescaped so
// an encoder that disables HTML escaping writes them as they are.
func (r *RunStatus) MarshalJSON() ([]byte, error) {
	return jsonutil.MarshalUnescaped(struct {
		Name               string             `json:"name,omitempty"`
		DAGRunID           string             `json:"dagRunId,omitempty"`
		Params             string             `json:"params,omitempty"`
		Outputs            map[string]string  `json:"outputs,omitzero"`
		OutputValues       map[string]any     `json:"outputValues,omitzero"`
		Status             string             `json:"status"`
		PendingStepRetries []PendingStepRetry `json:"pendingStepRetries,omitempty"`
	}{
		Name:               r.Name,
		DAGRunID:           r.DAGRunID,
		Params:             r.Params,
		Outputs:            r.Outputs,
		OutputValues:       r.OutputValues,
		Status:             r.Status.String(),
		PendingStepRetries: r.PendingStepRetries,
	})
}
