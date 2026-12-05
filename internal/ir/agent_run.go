// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "github.com/dagucloud/dagu/v2/internal/llm"

// Defaults of the keys of an agent.run step.
const (
	// DefaultAgentMaxToolCalls is the default of max_tool_calls.
	DefaultAgentMaxToolCalls = 100
	// AgentToolCallsOutput is the name of the output with the normalized
	// tool calls of an agent.run step.
	AgentToolCallsOutput = "tool_calls"
	// AgentStreamSuffix is the suffix of the file that holds the raw stream of
	// a CLI agent. The file is next to the stdout log.
	AgentStreamSuffix = ".stream.jsonl"
)

// AgentEffortLevels are the values of the key effort of an agent.run step, from
// the lowest to the highest (Spec 093, "Keys").
var AgentEffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// AgentFailureKind is the result class of one attempt of an agent.run step.
type AgentFailureKind string

// Failure kinds of an attempt.
const (
	AgentKindOK           AgentFailureKind = "ok"
	AgentKindAuthRequired AgentFailureKind = "auth_required"
	AgentKindRateLimited  AgentFailureKind = "rate_limited"
	AgentKindError        AgentFailureKind = "error"
)

// Exit codes of a step that fails with a kind other than error.
const (
	// AgentExitRateLimited is the exit code for rate_limited.
	AgentExitRateLimited = 75
	// AgentExitAuthRequired is the exit code for auth_required.
	AgentExitAuthRequired = 77
)

// AgentRun is the compiled form of an agent.run step. The loader keeps it with
// the step, next to the harness.run configuration that the step runs as.
type AgentRun struct {
	// Provider is the literal provider of the step. It is a CLI provider.
	Provider string `json:"provider,omitempty"`
	// Connection is the model connection of the step (Spec 093). It is empty
	// when the step names none.
	Connection string `json:"connection,omitempty"`
	// Model is the model of the step. It is empty when no key sets it.
	Model string `json:"model,omitempty"`
	// Effort is the effort level of the step. It is empty when no key sets it.
	Effort string `json:"effort,omitempty"`
	// Prompt is the prompt template. A value reference in it resolves when the
	// step runs.
	Prompt string `json:"prompt,omitempty"`
	// System is the system text of the step.
	System string `json:"system,omitempty"`
	// MaxToolIterations is the value of --max-turns of the CLI. Nil means that
	// the step passes no limit.
	MaxToolIterations *int `json:"maxToolIterations,omitempty"`
	// MaxToolCalls limits the calls of the tool bridge in one attempt. A call
	// over the limit gets an error result. Zero selects
	// DefaultAgentMaxToolCalls.
	MaxToolCalls int `json:"maxToolCalls,omitempty"`
}

// EffectiveMaxToolCalls returns the limit of tool calls of one attempt.
func (r *AgentRun) EffectiveMaxToolCalls() int {
	if r == nil || r.MaxToolCalls <= 0 {
		return DefaultAgentMaxToolCalls
	}
	return r.MaxToolCalls
}

// IsAgentRun reports whether the step is an agent.run step.
func (s Step) IsAgentRun() bool {
	return s.Agent != nil
}

// IsAgentCLIProvider reports whether the name is a CLI provider of Spec 091: a
// built-in CLI harness provider that is not also a chat provider. A name of both
// kinds is a chat provider for agent.run, so no agent worker serves it.
func IsAgentCLIProvider(name string) bool {
	if !IsBuiltinCLIHarnessProvider(name) {
		return false
	}
	_, err := llm.ParseProviderType(name)
	return err != nil
}

// AgentCLIProviderNames returns the CLI providers of Spec 091, sorted.
func AgentCLIProviderNames() []string {
	var names []string
	for _, name := range BuiltinCLIHarnessProviderNames() {
		if IsAgentCLIProvider(name) {
			names = append(names, name)
		}
	}
	return names
}
