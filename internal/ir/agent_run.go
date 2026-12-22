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
	// Provider is the literal provider of the step: a built-in CLI or an
	// entry of harnesses.
	Provider string `json:"provider,omitempty"`
	// Connection is the model connection of the step (Spec 093). It is empty
	// when the step names none.
	Connection string `json:"connection,omitempty"`
	// Model is the model of the step. It is empty when no key sets it.
	Model string `json:"model,omitempty"`
	// Effort is the effort level of the step. It is empty when no key sets it.
	Effort string `json:"effort,omitempty"`
	// Session is the ACP session to continue, or empty to start a new one.
	Session string `json:"session,omitempty"`
	// Prompt is the prompt template. A value reference in it resolves when the
	// step runs. It is empty for a step with prompt_files, whose text fills
	// it when the step runs.
	Prompt string `json:"prompt,omitempty"`
	// Stdin is the template of the text that follows the prompt, or "" for
	// none. A value reference in it resolves when the step runs.
	Stdin string `json:"stdin,omitempty"`
	// Args are the arguments of the key args, which the CLI gets as written
	// after any subcommand and before the options that Dagu builds. A value
	// reference in each resolves when the step runs.
	Args []string `json:"args,omitempty"`
	// Fallback lists the entries of the key fallback, in the order written.
	Fallback []AgentRunFallback `json:"fallback,omitempty"`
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
	// MCPServers are the MCP servers of the step, in the order written (Spec
	// 095 "One Key"). Empty, not nil, when the key holds an empty list.
	MCPServers []MCPServer `json:"mcpServers,omitzero"`
	// Agent is the agent that the provider selected when Dagu loaded the
	// step. Only an attempt of an AgentDriven provider publishes the output
	// tool_calls (Spec 091, "Tool calls").
	Agent AgentType `json:"agent,omitempty"`
	// Needs are the keys of the with of the step that need a capability of
	// its provider (Spec 091, "Capabilities").
	Needs []string `json:"needs,omitempty"`
}

// AgentRunFallback is an entry of the key fallback of an agent.run step: a
// provider that runs the step, under the keys of the step, after a failed
// attempt (Spec 091, "Fallback").
type AgentRunFallback struct {
	// Provider is the literal provider of the entry.
	Provider string `json:"provider,omitempty"`
	// Connection, Model and Effort are the model of the entry, as those of
	// AgentRun are of the step.
	Connection string `json:"connection,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	// Args are the arguments of the key args of the entry, as those of
	// AgentRun are of the step.
	Args []string `json:"args,omitempty"`
	// Agent is the agent that the provider selected when Dagu loaded the
	// step.
	Agent AgentType `json:"agent,omitempty"`
	// Needs are the keys of the step and of the entry that need a capability
	// of its provider.
	Needs []string `json:"needs,omitempty"`
}

// PublishesToolCalls reports whether every attempt of the step publishes the
// output tool_calls: whether the step and each entry of its fallback have a
// driven provider.
func (r *AgentRun) PublishesToolCalls() bool {
	for _, entry := range r.Fallback {
		if entry.Agent != AgentDriven {
			return false
		}
	}
	return r.Agent == AgentDriven
}

// HarnessFallback returns the fallback of the harness.run step that the step
// compiles to, whose with is with: an attempt for each entry, with the model
// of the entry and the ACP session keys of with.
func (r *AgentRun) HarnessFallback(with map[string]any) []any {
	attempts := make([]any, 0, len(r.Fallback))
	for _, entry := range r.Fallback {
		attempt := map[string]any{"provider": entry.Provider}
		if entry.Connection != "" {
			attempt[HarnessConnectionKey] = entry.Connection
		}
		if entry.Model != "" {
			attempt["model"] = entry.Model
		}
		if entry.Effort != "" {
			attempt["effort"] = entry.Effort
		}
		for _, key := range []string{"session", "session_config"} {
			if raw, present := with[key]; present {
				attempt[key] = raw
			}
		}
		attempts = append(attempts, attempt)
	}
	return attempts
}

// Providers returns the provider of the step, then that of each entry of
// its fallback, in order.
func (r *AgentRun) Providers() []string {
	providers := []string{r.Provider}
	for _, entry := range r.Fallback {
		providers = append(providers, entry.Provider)
	}
	return providers
}

// AgentType is the agent that the provider of an agent.run step selects
// (Spec 091, "Provider").
type AgentType string

// The agents of a provider.
const (
	// AgentDriven is a built-in CLI that agent.run drives.
	AgentDriven AgentType = "driven"
	// AgentText is another built-in CLI, which runs as a text agent.
	AgentText AgentType = "text"
	// AgentCustom is an entry of harnesses with no protocol, which runs as
	// a text agent.
	AgentCustom AgentType = "custom"
	// AgentACP is an entry of harnesses with the protocol acp.
	AgentACP AgentType = "acp"
)

// AgentCLIConfig holds the tool keys and the skills of an agent.run step.
type AgentCLIConfig struct {
	// Tools lists the entries of the key dags, in the order written. The tool
	// bridge serves them.
	Tools []ToolEntry `json:"tools,omitempty"`
	// Builtin is the category builtin of the key tools. It is nil when the
	// step selects no built-in tool.
	Builtin *BuiltinTools `json:"builtin,omitempty"`
	// Skills lists the skills of the step, in order. The provider gets them
	// as its skill delivery states (Spec 091, "Skills"): as files, through
	// tools, or as copies in the working directory.
	Skills []SkillEntry `json:"skills,omitempty"`
}
