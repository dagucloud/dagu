// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
)

// NormalizeHarnessPromptFilePath validates a portable literal file path. Prompt
// sources may not escape the authored DAG directory or use dependency globs.
func NormalizeHarnessPromptFilePath(raw string) (string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || path.IsAbs(raw) ||
		strings.HasPrefix(raw, "~") || strings.ContainsAny(raw, "\\:$*?[]\x00\r\n\t") {
		return "", errors.New("must be a literal relative file path")
	}
	for part := range strings.SplitSeq(raw, "/") {
		if strings.TrimRight(part, " ") == ".." || strings.EqualFold(strings.TrimRight(part, ". "), ".git") {
			return "", errors.New("parent traversal and .git paths are not allowed")
		}
	}
	clean := path.Clean(raw)
	if clean == "." {
		return "", errors.New("must name a file")
	}
	if clean != strings.TrimSpace(clean) || strings.HasPrefix(clean, "~") {
		return "", errors.New("must be a literal relative file path")
	}
	return clean, nil
}

type HarnessPromptMode string

const (
	HarnessPromptModeArg   HarnessPromptMode = "arg"
	HarnessPromptModeFlag  HarnessPromptMode = "flag"
	HarnessPromptModeStdin HarnessPromptMode = "stdin"
)

type HarnessPromptPosition string

const (
	HarnessPromptPositionBeforeFlags HarnessPromptPosition = "before_flags"
	HarnessPromptPositionAfterFlags  HarnessPromptPosition = "after_flags"
)

type HarnessFlagStyle string

const (
	HarnessFlagStyleGNULong    HarnessFlagStyle = "gnu_long"
	HarnessFlagStyleSingleDash HarnessFlagStyle = "single_dash"
)

// HarnessProtocol selects CLI invocation or an ACP connection.
type HarnessProtocol string

const (
	HarnessProtocolCLI HarnessProtocol = "cli"
	HarnessProtocolACP HarnessProtocol = "acp"
)

// HarnessTransport selects the wire transport for an ACP connection.
type HarnessTransport string

const (
	HarnessTransportStdio     HarnessTransport = "stdio"
	HarnessTransportWebSocket HarnessTransport = "websocket"
	HarnessTransportHTTP      HarnessTransport = "http"
)

// HarnessInheritedOptionsKey is the executor metadata key listing the DAG-level
// harness options merged into a step whose provider is chosen by a variable.
// Options the resolved provider cannot accept are dropped at run time.
const HarnessInheritedOptionsKey = "harness_inherited_options"

// HarnessDefinition describes how to invoke a CLI or connect to an ACP agent.
type HarnessDefinition struct {
	Protocol          HarnessProtocol       `json:"protocol,omitempty"`
	Transport         HarnessTransport      `json:"transport,omitempty"`
	URL               string                `json:"url,omitempty"`
	CAFile            string                `json:"caFile,omitempty"`
	BearerSubprotocol bool                  `json:"bearerSubprotocol,omitempty"`
	Headers           map[string]string     `json:"headers,omitempty"`
	Cwd               string                `json:"cwd,omitempty"`
	Binary            string                `json:"binary,omitempty"`
	PrefixArgs        []string              `json:"prefixArgs,omitempty"`
	PromptMode        HarnessPromptMode     `json:"promptMode,omitempty"`
	PromptFlag        string                `json:"promptFlag,omitempty"`
	PromptPosition    HarnessPromptPosition `json:"promptPosition,omitempty"`
	FlagStyle         HarnessFlagStyle      `json:"flagStyle,omitempty"`
	OptionFlags       map[string]string     `json:"optionFlags,omitempty"`
}

// IsRemote reports whether the definition connects to an ACP agent over the network.
func (d *HarnessDefinition) IsRemote() bool {
	return d.Transport == HarnessTransportWebSocket || d.Transport == HarnessTransportHTTP
}

// ValidateConnection checks the mutually exclusive local and remote launch settings.
// URL and cwd values with variable references are checked again after runtime
// variable resolution.
func (d *HarnessDefinition) ValidateConnection() error {
	if d.Transport != "" && d.Transport != HarnessTransportStdio && d.Transport != HarnessTransportWebSocket && d.Transport != HarnessTransportHTTP {
		return errors.New("transport must be stdio, websocket, or http")
	}
	if d.Transport != "" && d.Protocol != HarnessProtocolACP {
		return errors.New("transport requires protocol: acp")
	}
	if d.BearerSubprotocol && d.Transport != HarnessTransportWebSocket {
		return errors.New("bearer_subprotocol requires transport: websocket")
	}
	if !d.IsRemote() {
		if d.URL != "" || len(d.Headers) != 0 || d.Cwd != "" || d.CAFile != "" {
			return errors.New("url, headers, cwd, and ca_file require a remote transport")
		}
		if d.Binary == "" {
			return errors.New("binary is required")
		}
		return nil
	}
	if d.Binary != "" || len(d.PrefixArgs) != 0 || len(d.OptionFlags) != 0 {
		return errors.New("remote transport does not support binary, prefix_args, or option_flags")
	}
	if d.URL == "" || d.Cwd == "" {
		return errors.New("remote transport requires url and cwd")
	}
	if !strings.Contains(d.URL, "$") {
		u, err := url.Parse(d.URL)
		validScheme := err == nil && ((d.Transport == HarnessTransportWebSocket && (u.Scheme == "ws" || u.Scheme == "wss")) || (d.Transport == HarnessTransportHTTP && (u.Scheme == "http" || u.Scheme == "https")))
		if !validScheme || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return errors.New("url must match the transport (ws/wss or http/https), without user info or a fragment")
		}
	}
	// The path belongs to the agent host, which may use a different OS.
	driveAbsolute := len(d.Cwd) >= 3 &&
		((d.Cwd[0] >= 'A' && d.Cwd[0] <= 'Z') || (d.Cwd[0] >= 'a' && d.Cwd[0] <= 'z')) &&
		d.Cwd[1] == ':' && (d.Cwd[2] == '/' || d.Cwd[2] == '\\')
	absolute := path.IsAbs(d.Cwd) || driveAbsolute || strings.HasPrefix(d.Cwd, `\\`)
	if !strings.Contains(d.Cwd, "$") && !absolute {
		return errors.New("cwd must be an absolute path on the remote agent host")
	}
	return nil
}

// HarnessDefinitions contains named reusable harness definitions.
// Nil values are used internally during base-config merge to delete inherited entries.
type HarnessDefinitions map[string]*HarnessDefinition

var builtinHarnessCLIProviders = map[string]struct{}{
	"aider":    {},
	"amp":      {},
	"claude":   {},
	"cline":    {},
	"codex":    {},
	"copilot":  {},
	"cursor":   {},
	"deepseek": {},
	"droid":    {},
	"gemini":   {},
	"goose":    {},
	"kiro":     {},
	"kilo":     {},
	"opencode": {},
	"pi":       {},
	"qwen":     {},
}

// IsBuiltinCLIHarnessProvider reports whether name selects a built-in CLI
// harness provider.
func IsBuiltinCLIHarnessProvider(name string) bool {
	_, ok := builtinHarnessCLIProviders[name]
	return ok
}

// IsEffectiveBuiltinCLIHarnessProvider reports whether name resolves to a
// built-in provider after applying custom harness definitions.
func IsEffectiveBuiltinCLIHarnessProvider(name string, defs HarnessDefinitions) bool {
	if def, ok := defs[name]; ok && def != nil {
		return false
	}
	return IsBuiltinCLIHarnessProvider(name)
}

// HarnessConnectionKey is the key of a harness attempt that names a model
// connection. A provider with an adapter reserves it; a custom harness
// passes it to its CLI as a flag (Spec 093 "Keys").
const HarnessConnectionKey = "connection"

// harnessAdapterProviders lists the built-in CLI providers that have an
// adapter for a model connection (Spec 093 "CLIs").
var harnessAdapterProviders = []string{"claude", "codex", "opencode", "pi"}

// HasHarnessAdapter reports whether provider resolves under defs to a
// built-in CLI that has an adapter for a model connection.
func HasHarnessAdapter(provider string, defs HarnessDefinitions) bool {
	return slices.Contains(harnessAdapterProviders, provider) && IsEffectiveBuiltinCLIHarnessProvider(provider, defs)
}

// agentProviderBuiltinTools lists the agent providers of an agent.run step,
// each with the names of the category builtin of tools that it has (Spec
// 091 "Built-in tools").
var agentProviderBuiltinTools = map[string][]string{
	"claude": {"read", "write", "edit", "search", "shell"},
	"codex":  nil,
}

// AgentProviderNames returns the agent providers that an agent.run step can
// name, sorted.
func AgentProviderNames() []string {
	return slices.Sorted(maps.Keys(agentProviderBuiltinTools))
}

// HasAgentBuiltinTool reports whether the agent provider has the built-in
// tool name.
func HasAgentBuiltinTool(provider, name string) bool {
	return slices.Contains(agentProviderBuiltinTools[provider], name)
}

// agentProviderReservedTools lists, for an agent provider, the tools of its
// CLI that its stream reports under the server of the tool bridge, as it
// reports a tool of the bridge: the MCP resource tools of codex (Spec 091
// "Tool bridge of codex").
var agentProviderReservedTools = map[string][]string{
	"codex": {"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"},
}

// IsAgentReservedToolName reports whether the tool name is reserved for a
// tool of the CLI of the agent provider, so no tool of the bridge takes it.
func IsAgentReservedToolName(provider, name string) bool {
	return slices.Contains(agentProviderReservedTools[provider], name)
}

// agentSkillToolProviders lists the agent providers whose skills reach the
// agent through the tools load_skill and read_skill_file of the tool bridge,
// and not through files that the CLI reads (Spec 091 "The provider codex").
var agentSkillToolProviders = []string{"codex"}

// HasAgentSkillTools reports whether the tool bridge of the agent provider
// serves the skills of a step through tools.
func HasAgentSkillTools(provider string) bool {
	return slices.Contains(agentSkillToolProviders, provider)
}

// agentMCPGatewayProviders lists the agent providers whose CLI this version
// connects to the MCP gateway of Spec 095.
var agentMCPGatewayProviders = []string{"claude"}

// HasAgentMCPGateway reports whether an agent.run step of the agent provider
// takes mcp_servers in this version.
func HasAgentMCPGateway(provider string) bool {
	return slices.Contains(agentMCPGatewayProviders, provider)
}

// HarnessMCPServersKey is the key of a harness.run step that names its MCP
// servers (Spec 067 "MCP servers"). It never becomes a CLI flag.
const HarnessMCPServersKey = "mcp_servers"

// harnessMCPRefusedOptions lists, for each built-in CLI whose harness.run
// attempts reach the MCP gateway in this version, the names of the options
// that set its MCP servers or tool permissions, which mcp_servers decides.
var harnessMCPRefusedOptions = map[string][]string{
	"claude": {"mcpconfig", "strictmcpconfig", "allowedtools", "disallowedtools", "permissionprompttool"},
}

// ErrHarnessMCPContainer refuses mcp_servers on a harness.run step that runs
// in a container, its own or the DAG's.
var ErrHarnessMCPContainer = errors.New("a harness.run step with mcp_servers cannot run in a container")

// HarnessMCPProviderError returns the error of an attempt of provider in a
// harness.run step with mcp_servers, or nil when its CLI reaches the MCP
// gateway in this version. def is the harnesses entry of provider, or nil
// for a built-in provider.
func HarnessMCPProviderError(provider string, def *HarnessDefinition) error {
	switch {
	case def != nil && def.IsRemote():
		return fmt.Errorf("harness provider %q cannot use mcp_servers: a remote ACP agent cannot reach the MCP gateway; remove mcp_servers, or use claude", provider)
	case def != nil && def.Protocol == HarnessProtocolACP, def == nil && provider == "codex":
		return fmt.Errorf("harness provider %q cannot use mcp_servers in this version of Dagu yet; remove mcp_servers, or use claude", provider)
	case def != nil || harnessMCPRefusedOptions[provider] == nil:
		return fmt.Errorf("harness provider %q cannot use mcp_servers: Dagu has no MCP adapter for %s; remove mcp_servers, or use claude", provider, provider)
	}
	return nil
}

// HarnessMCPRefusedOptions returns the sorted keys of attempt, an attempt of
// the built-in provider in a harness.run step with mcp_servers, that name a
// setting of the CLI's MCP servers or tool permissions, or no option at all,
// as a bare "--" that ends the options does. A key names the option of its
// flag without leading dashes, an "=" and what follows it, letter case, "-",
// and "_". An option set to false is refused too.
func HarnessMCPRefusedOptions(provider string, attempt map[string]any) []string {
	refused := harnessMCPRefusedOptions[provider]
	var keys []string
	for key := range attempt {
		name, _, _ := strings.Cut(strings.TrimLeft(strings.TrimSpace(key), "-"), "=")
		name = strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name))
		if name == "" || slices.Contains(refused, name) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// HarnessMCPOptionConflict is the option_conflict error of the option key of
// an attempt in a harness.run step with mcp_servers.
func HarnessMCPOptionConflict(key string) error {
	return fmt.Errorf("option_conflict: option %q can change the MCP servers or the tool permissions of the CLI, which mcp_servers decides", key)
}

// HarnessMCPSwitchValues returns the sorted keys of attempt, an attempt in a
// harness.run step with mcp_servers, with a string value, or a string in a
// list, that starts with "-". The CLI would read such a value as an option
// of its own when the option of the key takes no value.
func HarnessMCPSwitchValues(attempt map[string]any) []string {
	switchLike := func(value any) bool {
		text, ok := value.(string)
		return ok && strings.HasPrefix(text, "-")
	}
	var keys []string
	for key, value := range attempt {
		switch v := value.(type) {
		case []any:
			if slices.ContainsFunc(v, switchLike) {
				keys = append(keys, key)
			}
		case []string:
			if slices.ContainsFunc(v, func(text string) bool { return switchLike(text) }) {
				keys = append(keys, key)
			}
		default:
			if switchLike(v) {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// HarnessMCPSwitchValue is the option_conflict error of the option key of an
// attempt in a harness.run step with mcp_servers whose value starts with
// "-".
func HarnessMCPSwitchValue(key string) error {
	return fmt.Errorf("option_conflict: a value of option %q starts with \"-\", which the CLI can read as an option that changes the MCP servers or the tool permissions, which mcp_servers decides", key)
}

// HarnessModelConnection is the model connection that one attempt of a
// harness.run step uses.
type HarnessModelConnection struct {
	// Attempt is 0 for the step's own provider and i+1 for its fallback[i].
	Attempt int
	// Provider is the CLI of the attempt, which consumes the connection.
	Provider string
	// Name is the connection's name.
	Name string
	// Model is the attempt's model, or llm.model of the DAG when the attempt
	// has no model key and llm.connection names the same connection. It is
	// empty when neither applies or the attempt's model is not a string.
	Model string
	// Inherited reports that the attempt names no connection and takes
	// llm.connection of the DAG, step 2 of the CLI order, which applies
	// only under ai.require_connections and only when the CLI accepts a
	// protocol of the connection.
	Inherited bool
}

// HarnessModelConnections returns the model connections that step uses when
// it is a harness.run step, an agent.run step included, one for each attempt
// that uses one (Spec 093 "Keys"). An attempt whose provider has an adapter
// uses its own connection, or else, when inherit is set, llm.connection of
// dagLLM, the DAG-level block. A custom harness, a built-in CLI with no
// adapter, and a provider that is a reference use none.
//
// inherit is set by a caller that runs the step under ai.require_connections,
// and by one that declares or authorizes every connection that the step can
// use, whatever the policy of the process that runs it.
func HarnessModelConnections(step Step, defs HarnessDefinitions, dagLLM *LLMConfig, inherit bool) []HarnessModelConnection {
	if step.ExecutorConfig.Type != "harness" {
		return nil
	}
	inherit = inherit && dagLLM != nil && dagLLM.Connection != ""
	var uses []HarnessModelConnection
	for i, attempt := range HarnessAttempts(step.ExecutorConfig.Config) {
		provider, _ := attempt["provider"].(string)
		provider = strings.TrimSpace(provider)
		if strings.Contains(provider, "${") || !HasHarnessAdapter(provider, defs) {
			continue
		}
		raw, own := attempt[HarnessConnectionKey]
		if !own && !inherit {
			continue
		}
		use := HarnessModelConnection{Attempt: i, Provider: provider, Inherited: !own}
		switch {
		case !own:
			use.Name = dagLLM.Connection
		// A value of another type is a load error; it still counts here, so
		// that no attempt runs beside it.
		case raw != nil:
			use.Name = fmt.Sprint(raw)
		}
		rawModel, ownModel := attempt["model"]
		use.Model, _ = rawModel.(string)
		if !ownModel && dagLLM != nil && dagLLM.Connection == use.Name && len(dagLLM.Models) == 0 {
			use.Model = dagLLM.Model
		}
		uses = append(uses, use)
	}
	return uses
}

// harnessConflictOptions lists, for each CLI with an adapter, the options
// that change the CLI's provider, base URL, credential, or server, which a
// model connection decides (Spec 093 "Keys"). The settings files that
// setting-sources loads can set each of them.
var harnessConflictOptions = map[string][]string{
	"claude":   {"settings", "setting-sources"},
	"codex":    {"config", "profile", "oss", "local-provider", "remote", "remote-auth-token-env", "cloud"},
	"opencode": {"attach", "managed"},
	"pi":       {"api-key", "approve", "extension"},
}

// HarnessConflictingOptions returns the sorted keys of attempt, an attempt
// of provider on a model connection, that conflict with the connection. A
// key names the option that the CLI reads from its flag, up to an "=" that
// the flag would carry. An option set to false changes nothing.
func HarnessConflictingOptions(provider string, attempt map[string]any) []string {
	var keys []string
	for key, value := range attempt {
		name, _, _ := strings.Cut(key, "=")
		option := strings.ReplaceAll(name, "_", "-")
		if slices.Contains(harnessConflictOptions[provider], option) && value != false {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// HarnessOptionConflict is the option_conflict error of the option key of
// an attempt that uses use.
func HarnessOptionConflict(use HarnessModelConnection, key string) error {
	return fmt.Errorf("option_conflict: option %q changes the provider, base URL, credential, or server of %s, which connection %q decides", key, use.Provider, use.Name)
}

// HarnessContainerConflict is the option_conflict error of a step that runs
// in a container and uses use, which no adapter supports there yet.
func HarnessContainerConflict(use HarnessModelConnection) error {
	return fmt.Errorf("option_conflict: a harness.run step that runs in a container cannot use model connection %q yet", use.Name)
}

// HarnessAttempts returns the provider attempts of a harness step config: the
// config itself, then each entry of its fallback.
func HarnessAttempts(config map[string]any) []map[string]any {
	attempts := []map[string]any{config}
	switch fallback := config["fallback"].(type) {
	case []map[string]any:
		attempts = append(attempts, fallback...)
	case []any:
		for _, item := range fallback {
			attempt, _ := item.(map[string]any)
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

// BuiltinCLIHarnessProviderNames returns the built-in CLI harness provider names.
func BuiltinCLIHarnessProviderNames() []string {
	names := make([]string, 0, len(builtinHarnessCLIProviders))
	for name := range builtinHarnessCLIProviders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// NormalizeBuiltinHarnessFlagKeys clones cfg and canonicalizes builtin harness
// flag aliases to kebab-case so equivalent keys merge predictably.
func NormalizeBuiltinHarnessFlagKeys(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}

	normalized := make(map[string]any, len(cfg))
	sourceKeys := make(map[string]string, len(cfg))
	keys := make([]string, 0, len(cfg))
	for key := range cfg {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		canonical := canonicalBuiltinHarnessFlagKey(key)
		prevKey, exists := sourceKeys[canonical]
		if exists && !preferBuiltinHarnessKeyVariant(key, prevKey) {
			continue
		}
		normalized[canonical] = cloneConfigValue(cfg[key])
		sourceKeys[canonical] = key
	}

	return normalized
}

func canonicalBuiltinHarnessFlagKey(key string) string {
	if isBuiltinHarnessReservedKey(key) {
		return key
	}
	return strings.ReplaceAll(key, "_", "-")
}

// isBuiltinHarnessReservedKey reports keys that Dagu reads itself, so their
// spelling is kept: mcp_servers stays distinct from a raw mcp-servers flag.
func isBuiltinHarnessReservedKey(key string) bool {
	switch key {
	case "provider", "fallback", "acp_permission", "mcp_servers":
		return true
	default:
		return false
	}
}

func preferBuiltinHarnessKeyVariant(candidate, current string) bool {
	candidateCanonical := !strings.Contains(candidate, "_")
	currentCanonical := !strings.Contains(current, "_")
	if candidateCanonical != currentCanonical {
		return candidateCanonical
	}
	return false
}

// CloneHarnessDefinition copies a definition without sharing mutable slices or maps.
func CloneHarnessDefinition(def *HarnessDefinition) *HarnessDefinition {
	if def == nil {
		return nil
	}
	cloned := *def
	cloned.PrefixArgs = append([]string(nil), def.PrefixArgs...)
	cloned.OptionFlags = maps.Clone(def.OptionFlags)
	cloned.Headers = maps.Clone(def.Headers)
	return &cloned
}

func cloneHarnessDefinitions(defs HarnessDefinitions) HarnessDefinitions {
	if defs == nil {
		return nil
	}
	cloned := make(HarnessDefinitions, len(defs))
	for name, def := range defs {
		cloned[name] = CloneHarnessDefinition(def)
	}
	return cloned
}
