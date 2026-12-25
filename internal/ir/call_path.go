// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

// DAGCall is how a step of a run starts a child run.
type DAGCall struct {
	// Name is the name that the step gives for the DAG, once its expressions
	// are evaluated. It is empty when no name found the DAG, as for an action
	// or for NodeStep.
	Name string `json:"name,omitempty"`
	// NodeStep is the step when it is a command step with nodes, whose child
	// runs that step of the caller's own DAG.
	NodeStep string `json:"nodeStep,omitempty"`
	// Digest is the hexadecimal SHA-256 of the definition that Name found.
	Digest string `json:"digest,omitempty"`
}

// NewDAGCall returns the call of a step that gives name and finds dag.
func NewDAGCall(name string, dag *DAG) DAGCall {
	sum := sha256.Sum256(dag.YamlData)
	return DAGCall{Name: name, Digest: hex.EncodeToString(sum[:])}
}

// CallPath is how a child run came about: the calls that lead to it from the
// run that the process of its caller was started for.
type CallPath struct {
	// From is the ID of that run.
	From  string    `json:"from,omitempty"`
	Calls []DAGCall `json:"calls,omitempty"`
}

// Extend returns the path of a child run that the run runID, whose own path is
// p, starts with call.
func (p CallPath) Extend(runID string, call DAGCall) CallPath {
	if len(p.Calls) == 0 {
		p.From = runID
	}
	p.Calls = append(slices.Clip(p.Calls), call)
	return p
}
