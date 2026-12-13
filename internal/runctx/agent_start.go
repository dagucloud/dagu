// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import "sync"

// AgentStart records whether the CLI of an agent.run step of a run has
// started, in this attempt or an earlier one (Spec 103, "Protections for
// later steps"). A step that starts afterwards gets the protections. A check
// that must not race with the start, such as opening a redirect file, holds
// the record while it runs. A nil AgentStart records no start.
type AgentStart struct {
	mu  sync.RWMutex
	ran bool
}

// NewAgentStart returns a record whose start is ran, which a retry takes
// from the status of the attempt that it retries.
func NewAgentStart(ran bool) *AgentStart {
	return &AgentStart{ran: ran}
}

// Ran reports whether an agent CLI of the run has started.
func (a *AgentStart) Ran() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ran
}

// Mark records the start of an agent CLI. The caller starts the CLI after
// Mark returns, so a check that holds the record sees either no start or a
// start that happened before the check.
func (a *AgentStart) Mark() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ran = true
}

// Hold keeps an agent CLI from starting until the returned func is called,
// and reports whether one had started. The caller uses ran for its check and
// does not read the record again before it calls release: a start that waits
// for the hold would block that read, and the hold would never end.
func (a *AgentStart) Hold() (ran bool, release func()) {
	if a == nil {
		return false, func() {}
	}
	a.mu.RLock()
	return a.ran, a.mu.RUnlock
}
