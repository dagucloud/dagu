// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"encoding/json"
	"fmt"
)

// LLMRole represents the role of a message sender in a session.
type LLMRole string

// LLM message role constants.
const (
	LLMRoleSystem    LLMRole = "system"
	LLMRoleUser      LLMRole = "user"
	LLMRoleAssistant LLMRole = "assistant"
	LLMRoleTool      LLMRole = "tool"
)

// ParseLLMRole validates and returns an LLMRole from a string.
// Returns error for invalid or empty role values.
func ParseLLMRole(s string) (LLMRole, error) {
	switch LLMRole(s) {
	case LLMRoleSystem, LLMRoleUser, LLMRoleAssistant, LLMRoleTool:
		return LLMRole(s), nil
	default:
		return "", fmt.Errorf("invalid role %q: must be one of: system, user, assistant, tool", s)
	}
}

// ThinkingEffort represents the reasoning depth level for thinking mode.
type ThinkingEffort string

// ThinkingEffort constants for reasoning/thinking depth, from least to most.
const (
	ThinkingEffortNone    ThinkingEffort = "none"
	ThinkingEffortMinimal ThinkingEffort = "minimal"
	ThinkingEffortLow     ThinkingEffort = "low"
	ThinkingEffortMedium  ThinkingEffort = "medium"
	ThinkingEffortHigh    ThinkingEffort = "high"
	ThinkingEffortXHigh   ThinkingEffort = "xhigh"
	ThinkingEffortMax     ThinkingEffort = "max"
)

// ParseThinkingEffort validates and returns a ThinkingEffort from a string.
// Returns empty string for empty input (no effort specified).
// Returns error for invalid effort values.
func ParseThinkingEffort(s string) (ThinkingEffort, error) {
	if s == "" {
		return "", nil
	}
	switch ThinkingEffort(s) {
	case ThinkingEffortNone, ThinkingEffortMinimal, ThinkingEffortLow, ThinkingEffortMedium,
		ThinkingEffortHigh, ThinkingEffortXHigh, ThinkingEffortMax:
		return ThinkingEffort(s), nil
	default:
		return "", fmt.Errorf("invalid thinking effort %q: must be one of: none, minimal, low, medium, high, xhigh, max", s)
	}
}

// ThinkingConfig contains configuration for extended thinking/reasoning.
type ThinkingConfig struct {
	// Enabled activates thinking mode for supported models.
	Enabled bool `json:"enabled,omitempty"`
	// Effort controls reasoning depth: none, minimal, low, medium, high,
	// xhigh, max. Each provider maps a level it lacks to its nearest one.
	Effort ThinkingEffort `json:"effort,omitempty"`
	// BudgetTokens sets explicit token budget (provider-specific).
	// For Anthropic: minimum 1024, max 128K.
	// For Gemini 2.5: range 128-32768.
	BudgetTokens *int `json:"budgetTokens,omitempty"`
	// IncludeInOutput includes thinking blocks in stdout.
	// Default is false for consistency across providers.
	IncludeInOutput bool `json:"includeInOutput,omitempty"`
}

// ModelEntry represents a single model in the model array for fallback support.
// When multiple models are specified, they are tried in order until one succeeds.
type ModelEntry struct {
	// Provider is the LLM provider for this model.
	Provider string `json:"provider"`
	// Connection is the model connection that serves this model. A chat
	// step uses it in place of Provider, BaseURL, and APIKeyName.
	Connection string `json:"connection,omitempty"`
	// Name is the model name (e.g., gpt-4o, claude-sonnet-4-6).
	Name string `json:"name"`
	// Temperature overrides the shared temperature for this model.
	Temperature *float64 `json:"temperature,omitempty"`
	// MaxTokens overrides the shared maxTokens for this model.
	MaxTokens *int `json:"maxTokens,omitempty"`
	// TopP overrides the shared topP for this model.
	TopP *float64 `json:"topP,omitempty"`
	// BaseURL is a custom API endpoint for this model.
	BaseURL string `json:"baseURL,omitempty"`
	// APIKeyName overrides the API key environment variable for this model.
	APIKeyName string `json:"apiKeyName,omitempty"`
	// ProviderOrder overrides the shared providerOrder for this model.
	ProviderOrder []string `json:"providerOrder,omitempty"`
}

// LLMConfig contains the configuration for LLM-based executors.
type LLMConfig struct {
	// Provider is the LLM provider (openai, anthropic, gemini, openrouter, local).
	// Used for single model config (backward compatible).
	Provider string `json:"provider,omitempty"`
	// Model is the model to use (e.g., gpt-4o, claude-sonnet-4-6).
	// Used for single model config (backward compatible).
	Model string `json:"model,omitempty"`
	// Connection is the model connection that serves Model. A chat step
	// uses it in place of Provider, BaseURL, and APIKeyName.
	Connection string `json:"connection,omitempty"`
	// Models is an array of models for fallback support.
	// First model is primary, rest are tried in order if primary fails.
	// When set, Provider/Model fields are ignored.
	Models []ModelEntry `json:"models,omitempty"`
	// System is the default system prompt for sessions.
	System string `json:"system,omitempty"`
	// Temperature controls randomness (0.0-2.0).
	Temperature *float64 `json:"temperature,omitempty"`
	// MaxTokens is the maximum number of tokens to generate.
	MaxTokens *int `json:"maxTokens,omitempty"`
	// TopP is the nucleus sampling parameter.
	TopP *float64 `json:"topP,omitempty"`
	// BaseURL is a custom API endpoint.
	BaseURL string `json:"baseURL,omitempty"`
	// APIKeyName is the name of the environment variable containing the API key.
	// If not specified, the default environment variable for the provider is used.
	APIKeyName string `json:"apiKeyName,omitempty"`
	// ProviderOrder names the upstream providers OpenRouter tries first, in
	// order. Only the openrouter provider accepts it.
	ProviderOrder []string `json:"providerOrder,omitempty"`
	// Stream enables or disables streaming output.
	// Default is true.
	Stream *bool `json:"stream,omitempty"`
	// Thinking enables extended thinking/reasoning mode.
	// Provider-specific: Anthropic uses budget_tokens, OpenAI uses reasoning.effort,
	// Gemini uses thinkingLevel/thinkingBudget, OpenRouter normalizes across providers.
	Thinking *ThinkingConfig `json:"thinking,omitempty"`
	// ToolEntries lists the tool entries in the order written.
	ToolEntries []ToolEntry `json:"toolEntries,omitempty"`
	// Skills lists the skills offered to the model, each with its body.
	Skills []SkillEntry `json:"skills,omitempty"`
	// MaxTools limits the number of tools of the effective catalog. Nil
	// means the limit of the configuration of the process.
	MaxTools *int `json:"maxTools,omitempty"`
	// ToolResultMaxBytes limits one tool result sent to the model. Zero
	// disables the limit. Nil means the limit of the configuration of the
	// process.
	ToolResultMaxBytes *int `json:"toolResultMaxBytes,omitempty"`
	// MaxToolIterations limits the number of tool calling rounds.
	// Default is 10 if not specified.
	MaxToolIterations *int `json:"maxToolIterations,omitempty"`
	// MaxContextTokens activates agent observation aging once a decision
	// prompt reaches this many tokens. Zero disables proactive aging.
	MaxContextTokens *int `json:"maxContextTokens,omitempty"`
	// ObservationMaxBytes limits the size of each agent observation. Zero
	// disables this limit.
	ObservationMaxBytes *int `json:"observationMaxBytes,omitempty"`
	// ObservationKeepRecent is the number of recent agent observations kept
	// in full after observation aging starts. Zero disables observation aging.
	ObservationKeepRecent *int `json:"observationKeepRecent,omitempty"`
	// WebSearch configures provider-native web search.
	WebSearch *WebSearchConfig `json:"webSearch,omitempty"`
	// Files names the files the model reads with the prompt.
	Files []string `json:"files,omitempty"`
	// MaxFileChars bounds the text of all the Files together, in
	// characters. Default is DefaultMaxFileChars.
	MaxFileChars *int `json:"maxFileChars,omitempty"`
	// MCPServers are the MCP servers of a chat.completion step, in the
	// order written (Spec 095 "One Key"). Empty, not nil, when the key
	// holds an empty list, which the snapshot keeps.
	MCPServers []MCPServer `json:"mcpServers,omitzero"`
}

// MCPServer is an entry of mcp_servers: one that names an mcp connection,
// or an inline entry, which names the server in the DAG file (Spec 090
// "MCP servers").
type MCPServer struct {
	// Connection names the mcp connection. It is empty in an inline entry.
	Connection string `json:"connection,omitempty"`
	// Name names the server of an inline entry.
	Name string `json:"name,omitempty"`
	// URL is the server's URL of an inline entry, as written: it can hold
	// a reference, which the step resolves when it starts.
	URL string `json:"url,omitempty"`
	// Headers are the headers of an inline entry, keyed by lower-case
	// name, with their values as written.
	Headers map[string]string `json:"headers,omitempty"`
	// Tools are the tools that the step offers. Nil offers every tool of
	// the server's catalog, and an empty list offers none.
	Tools []string `json:"tools"`
	// Unattended are the tools that run without a person.
	Unattended []string `json:"unattended,omitempty"`
}

// Inline reports whether s is an inline entry.
func (s MCPServer) Inline() bool { return s.URL != "" }

// ServerName returns the name of the server: its connection, or the name
// of an inline entry.
func (s MCPServer) ServerName() string {
	if s.Inline() {
		return s.Name
	}
	return s.Connection
}

// ToolName returns the name that the MCP gateway gives tool, a tool of the
// server: <server>__<tool>, with each character outside [A-Za-z0-9_-]
// replaced by an underscore (Spec 095 "Tool Names").
func (s MCPServer) ToolName(tool string) string {
	return toolName(s.ServerName() + "__" + tool)
}

// DefaultMaxFileChars bounds the text of a chat step's files when the step
// sets no max_file_chars.
const DefaultMaxFileChars = 1_000_000

// PromptMessage represents an authored message used to initialize an LLM session.
type PromptMessage struct {
	// Role is the message role (system, user, assistant, tool).
	Role LLMRole `json:"role,omitempty"`
	// Content is the message content. Supports variable substitution with ${VAR}.
	Content string `json:"content,omitempty"`
}

// ToolResult represents the result of a tool execution.
type ToolResult struct {
	// ToolCallID is the ID of the tool call this result corresponds to.
	ToolCallID string `json:"tool_call_id"`
	// Name is the name of the tool that was executed.
	Name string `json:"name"`
	// Content is the result content from the tool execution.
	Content string `json:"content"`
	// Error contains any error message if the tool execution failed.
	Error string `json:"error,omitempty"`
}

// StreamEnabled returns true if streaming is enabled.
// Default is true if Stream is nil.
func (c *LLMConfig) StreamEnabled() bool {
	if c.Stream == nil {
		return true
	}
	return *c.Stream
}

// GetMaxToolIterations returns the maximum number of tool calling iterations.
// Default is 10 if not specified.
func (c *LLMConfig) GetMaxToolIterations() int {
	if c.MaxToolIterations == nil {
		return 10
	}
	return *c.MaxToolIterations
}

// GetMaxFileChars returns how many characters of text the step's files may
// hold together. Default is DefaultMaxFileChars.
func (c *LLMConfig) GetMaxFileChars() int {
	if c.MaxFileChars == nil {
		return DefaultMaxFileChars
	}
	return *c.MaxFileChars
}

// UnmarshalJSON reads the tool DAGs of a dag.json written before tool
// entries, a list of names in the field tools, as entries of the list form.
func (c *LLMConfig) UnmarshalJSON(data []byte) error {
	type alias LLMConfig
	aux := struct {
		*alias
		DeprecatedTools []string `json:"tools,omitempty"`
	}{
		alias: (*alias)(c),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(c.ToolEntries) > 0 {
		return nil
	}
	for _, name := range aux.DeprecatedTools {
		c.ToolEntries = append(c.ToolEntries, ToolEntry{Kind: ToolEntryDAG, Name: name, DAG: name, NameFromDAG: true})
	}
	return nil
}

// HasTools returns true if tools are configured.
func (c *LLMConfig) HasTools() bool {
	return len(c.ToolEntries) > 0
}

// HasSkills returns true if skills are configured.
func (c *LLMConfig) HasSkills() bool {
	return len(c.Skills) > 0
}

// GetModels returns the ordered list of models to try.
// If Models array is set, returns it. Otherwise, creates single-entry list from Provider/Model.
func (c *LLMConfig) GetModels() []ModelEntry {
	if len(c.Models) > 0 {
		return c.Models
	}
	// Backward compatibility: single model from Provider/Model fields
	return []ModelEntry{{
		Provider:   c.Provider,
		Name:       c.Model,
		Connection: c.Connection,
	}}
}

// HasFallback returns true if there are multiple models configured.
func (c *LLMConfig) HasFallback() bool {
	return len(c.Models) > 1
}

// WebSearchConfig contains configuration for provider-native web search.
type WebSearchConfig struct {
	// Enabled activates provider-native web search.
	Enabled bool `json:"enabled,omitempty"`
	// MaxUses limits search invocations per request.
	MaxUses *int `json:"maxUses,omitempty"`
	// AllowedDomains restricts results to these domains (Anthropic only).
	AllowedDomains []string `json:"allowedDomains,omitempty"`
	// BlockedDomains excludes results from these domains (Anthropic only).
	BlockedDomains []string `json:"blockedDomains,omitempty"`
	// UserLocation localizes search results.
	UserLocation *WebSearchUserLocation `json:"userLocation,omitempty"`
}

// WebSearchUserLocation provides approximate location for search localization.
type WebSearchUserLocation struct {
	City     string `json:"city,omitempty"`
	Region   string `json:"region,omitempty"`
	Country  string `json:"country,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// ExecutorTypeChat is the executor type for chat steps.
const ExecutorTypeChat = "chat"
