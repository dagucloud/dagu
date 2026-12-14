// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// AgentToolCallsOutput is the output of an agent.run step that lists the
// normalized names of the tool calls of its agent.
const AgentToolCallsOutput = "tool_calls"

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

// AgentRun is the compiled form of an agent.run step (Spec 091). The loader
// keeps it with the step, next to the harness.run configuration that the step
// runs as.
type AgentRun struct {
	// Provider is the literal provider of the step. It is an agent provider.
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
	// MaxToolIterations is the limit of turns of the CLI. Nil means that the
	// step sets no limit.
	MaxToolIterations *int `json:"maxToolIterations,omitempty"`
	// MaxToolCalls limits the calls of the tool bridge in one attempt. It is 0
	// when the step sets no limit, and the bridge then allows 100.
	MaxToolCalls int `json:"maxToolCalls,omitempty"`
	// CLI holds the tool keys of the step.
	CLI *AgentCLIConfig `json:"cli,omitempty"`
	// Sandbox reports that the step runs its agent CLI as a restricted user
	// (Spec 103). It is false when the step sets no sandbox.
	Sandbox bool `json:"sandbox,omitempty"`
	// MCPServers are the MCP servers of the step, in the order written (Spec
	// 095 "One Key"). Empty, not nil, when the key holds an empty list.
	MCPServers []MCPServer `json:"mcpServers,omitzero"`
	// PendingKeys lists the keys of the step that this version reads and
	// does not run yet for its provider, in order. The loader refuses a step
	// with one, so no saved DAG has it.
	PendingKeys []string `json:"-"`
}

// AgentCLIConfig holds the tool keys and the skills of an agent.run step.
type AgentCLIConfig struct {
	// Tools lists the entries of the key dags, in the order written. The tool
	// bridge serves them.
	Tools []ToolEntry `json:"tools,omitempty"`
	// Builtin is the category builtin of the key tools. It is nil when the
	// step selects no built-in tool.
	Builtin *BuiltinTools `json:"builtin,omitempty"`
	// Skills lists the skills of the step, in order. Dagu mounts each skill as
	// a file.
	Skills []SkillEntry `json:"skills,omitempty"`
}
