// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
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

// HarnessConnectionKey is the key of a harness attempt that names a model
// connection. A provider with an adapter reserves it; a custom harness
// passes it to its CLI as a flag (Spec 093 "Keys") in an attempt without
// args, and cannot take it in one with args (Spec 067 "Arguments").
const HarnessConnectionKey = "connection"

// HarnessMCPServersKey is the key of a harness.run step that names its MCP
// servers (Spec 067 "MCP servers"). It never becomes a CLI flag.
const HarnessMCPServersKey = "mcp_servers"

// HarnessChatKey is the key of a harness.run or agent.run step that makes it
// a chat step (RFC 040). It never becomes a CLI flag.
const HarnessChatKey = "chat"

// HarnessAskUserKey is the key of a harness.run or agent.run step that gives
// its agent the tool ask_user (RFC 040). It never becomes a CLI flag.
const HarnessAskUserKey = "ask_user"

// HarnessConversationKey is the key of a harness.run or agent.run step that
// names the conversation of its root DAG-run that the step continues
// (RFC 040). It never becomes a CLI flag.
const HarnessConversationKey = "conversation"

// conversationNamePattern is the form of the name of a conversation: no
// slash, so no name is that of the conversation of a chat step that names
// none.
var conversationNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// ValidateConversationName reports an error when name cannot name a
// conversation.
func ValidateConversationName(name string) error {
	if !conversationNamePattern.MatchString(name) {
		return fmt.Errorf("conversation must be a name of 1 to 64 letters, digits, '_', '.', or '-', got %q", name)
	}
	return nil
}

// HarnessArgsKey is the key of a harness attempt whose list of strings the
// CLI gets as arguments, each as written (Spec 067 "Arguments").
const HarnessArgsKey = "args"

// HarnessArgs returns the arguments of the key args of attempt, or nil when
// attempt has none. It fails when the key holds anything but a list of
// strings, and names the item at fault without its value.
func HarnessArgs(attempt map[string]any) ([]string, error) {
	raw, ok := attempt[HarnessArgsKey]
	if !ok {
		return nil, nil
	}
	switch v := raw.(type) {
	case []string:
		return slices.Clone(v), nil
	case []any:
		args := make([]string, len(v))
		for i, item := range v {
			arg, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("args[%d] must be a string; quote it", i)
			}
			args[i] = arg
		}
		return args, nil
	default:
		return nil, errors.New("args must be a list of strings")
	}
}

// ErrHarnessMCPContainer refuses mcp_servers on a harness.run step that runs
// in a container, its own or the DAG's.
var ErrHarnessMCPContainer = errors.New("a harness.run step with mcp_servers cannot run in a container")

// HarnessMCPOptionConflict is the option_conflict error of the option key of
// an attempt in a harness.run step with mcp_servers.
func HarnessMCPOptionConflict(key string) error {
	return fmt.Errorf("option_conflict: option %q can change the MCP servers or the tool permissions of the CLI, which mcp_servers and ask_user decide", key)
}

// HarnessMCPSwitchValues returns the sorted keys of attempt, an attempt in a
// harness.run step with mcp_servers, with a string value, or a string in a
// list, that starts with "-". The CLI would read such a value as an option
// of its own when the option of the key takes no value. The arguments of
// args are options as written, which the check of their names covers.
func HarnessMCPSwitchValues(attempt map[string]any) []string {
	switchLike := func(value any) bool {
		text, ok := value.(string)
		return ok && strings.HasPrefix(text, "-")
	}
	var keys []string
	for key, value := range attempt {
		if key == HarnessArgsKey {
			continue
		}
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
	return fmt.Errorf("option_conflict: a value of option %q starts with \"-\", which the CLI can read as an option that changes the MCP servers or the tool permissions, which mcp_servers and ask_user decide", key)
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

// ACPProvider returns the name of the ACP agent of d.Harnesses that a
// harness step runs, or "" for a step with another provider. An ACP agent
// keeps the session of a conversation itself.
func (d *DAG) ACPProvider(step Step) string {
	if d == nil || step.ExecutorConfig.Type != "harness" {
		return ""
	}
	name, _ := step.ExecutorConfig.Config["provider"].(string)
	if step.AgentRun != nil {
		name = step.AgentRun.Provider
	}
	name = strings.TrimSpace(name)
	if def := d.Harnesses[name]; def == nil || def.Protocol != HarnessProtocolACP {
		return ""
	}
	return name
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
	canonical := strings.ReplaceAll(key, "_", "-")
	// session_config is a key of harness.run, which the flag of either
	// spelling sets on a CLI, so the step overrides a default of either.
	if canonical == "session-config" {
		return "session_config"
	}
	return canonical
}

// isBuiltinHarnessReservedKey reports keys that Dagu reads itself, so their
// spelling is kept: mcp_servers stays distinct from a raw mcp-servers flag.
func isBuiltinHarnessReservedKey(key string) bool {
	switch key {
	case "provider", "fallback", "acp_permission", "mcp_servers", "session_config":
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
