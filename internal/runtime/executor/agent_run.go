// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"errors"
	"fmt"
)

// AgentFailureKind is the class of one attempt of an agent.run step (Spec
// 091, "Failure kinds").
type AgentFailureKind string

// The failure kinds of an attempt.
const (
	AgentKindOK           AgentFailureKind = "ok"
	AgentKindAuthRequired AgentFailureKind = "auth_required"
	AgentKindRateLimited  AgentFailureKind = "rate_limited"
	AgentKindError        AgentFailureKind = "error"
)

// The exit codes of a step whose attempt failed with a kind other than error.
const (
	agentExitRateLimited  = 75
	agentExitAuthRequired = 77
)

// AgentError is the error of a failed attempt of an agent.run step. It
// carries the failure kind and the exit code that the kind gives.
type AgentError struct {
	Kind AgentFailureKind
	// Code is the exit code of the step.
	Code int
	// Reason is a short key, such as no_result or a reason of the gateway.
	Reason string
	Err    error
}

// NewAgentError returns the error of a failed attempt. The exit code is 77
// for auth_required and 75 for rate_limited. For error, it is exitCode when
// it is above 0, and else 1.
func NewAgentError(kind AgentFailureKind, exitCode int, reason string, cause error) *AgentError {
	code := exitCode
	switch {
	case kind == AgentKindAuthRequired:
		code = agentExitAuthRequired
	case kind == AgentKindRateLimited:
		code = agentExitRateLimited
	case code <= 0:
		code = 1
	}
	return &AgentError{Kind: kind, Code: code, Reason: reason, Err: cause}
}

func (e *AgentError) Error() string {
	text := fmt.Sprintf("agent attempt ended %s", e.Kind)
	if e.Reason != "" {
		text += " (" + e.Reason + ")"
	}
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *AgentError) Unwrap() error { return e.Err }

// ExitCode returns the exit code of the step.
func (e *AgentError) ExitCode() int { return e.Code }

// AsAgentError returns the AgentError in the chain of err.
func AsAgentError(err error) (*AgentError, bool) {
	return errors.AsType[*AgentError](err)
}
