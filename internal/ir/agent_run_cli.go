// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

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
// the lowest to the highest. They are the values of --effort of the CLI claude.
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

// EffectiveMaxToolCalls returns the limit of tool calls of one attempt.
func (r *AgentRun) EffectiveMaxToolCalls() int {
	if r == nil || r.MaxToolCalls <= 0 {
		return DefaultAgentMaxToolCalls
	}
	return r.MaxToolCalls
}

// AgentCLIConfig holds the tool keys and the skills of an agent.run step.
type AgentCLIConfig struct {
	// Tools lists the tool entries, in order: the DAG tools that the tool
	// bridge serves (the key dags), the mcp entries, then the builtin entry.
	Tools []ToolEntry `json:"tools,omitempty"`
	// Skills lists the skills of the step, in order. Dagu mounts each skill as
	// a file.
	Skills []SkillEntry `json:"skills,omitempty"`
}
