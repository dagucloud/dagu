// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider claude runs Claude Code.
func init() {
	define(CLI{
		Name:       "claude",
		Harness:    Invocation{Binary: "claude", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "claude-code", Root: ".claude"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolAnthropicMessages},
			Aliases:   []string{"fable", "haiku", "opus", "sonnet"},
			Conflicts: []string{"settings", claudeSettingSourcesFlag},
			Use:       useClaudeConnection,
			Environ:   claudeEnvironment,
		},
		Telemetry: &Telemetry{Environ: claudeTelemetryEnviron, Usage: claudeRequestUsage},
		MCP: &MCP{
			Prefix:      mcpToolPrefix,
			MaxToolName: 64,
			Deliver:     claudeMCPConfig,
			Harness: &MCPHarness{
				Refused: []string{"mcpconfig", "strictmcpconfig", "allowedtools", "disallowedtools", "permissionprompttool"},
				Approve: claudeApprove,
			},
		},
		Agent: &Driver{
			Build:         claudeCommand,
			Read:          parseClaudeStream,
			Watch:         claudeWatch,
			System:        true,
			Tools:         &claudeTools,
			Skills:        SkillFiles{Dir: claudeSkillsDir},
			Schema:        true,
			Turns:         CLITurns{},
			BridgeMissed:  claudeBridgeMissed,
			GatewayMissed: claudeGatewayMissed,
			ToolCalls:     streamCalls,
		},
	})
}

const (
	// claudeConfigDirEnv names the config directory of Claude Code, which
	// holds its settings, its login, and its state.
	claudeConfigDirEnv = "CLAUDE_CONFIG_DIR"
	// claudeHostRoutingEnv makes Claude Code ignore the provider, endpoint,
	// and credential variables of its settings files, so no settings file,
	// managed ones included, routes the CLI past the relay.
	claudeHostRoutingEnv = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"
	// claudeSettingSourcesFlag selects the settings files that Claude Code
	// loads. Only "user", the empty config directory, is passed, so no
	// project or local settings file sets a variable or a credential.
	claudeSettingSourcesFlag = "setting-sources"
	// claudeEffortFlag is the effort level of the model.
	claudeEffortFlag = "effort"
)

// useClaudeConnection sets the options of an attempt of claude on route:
// the model ID and the effort level pass as written, and only the settings
// of the empty config directory load.
func useClaudeConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options["model"] = route.Model
	}
	if route.Effort != "" {
		a.Options[claudeEffortFlag] = route.Effort
	}
	a.Options[claudeSettingSourcesFlag] = "user"
}

// claudeEnvironment returns env with the relay of route as the only route
// and credential of claude, routing that no settings file overrides,
// configDir as its config directory, and 127.0.0.1 and localhost in
// NO_PROXY, so that a proxy of the deployment never gets a request for the
// relay. It drops each variable that can pick the CLI's model, route, key,
// effort, permissions, or what it loads, in any letter case, as Windows
// reads them: every ANTHROPIC_ and CLAUDE_CODE_ variable but those of
// telemetry, which stay the operator's choice, and each of claudeLoneEnv.
func claudeEnvironment(env []string, route Route, secret, configDir string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "ANTHROPIC_") || (strings.HasPrefix(key, "CLAUDE_CODE_") && !claudeTelemetry(key)) ||
			slices.Contains(claudeLoneEnv, key) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out,
		"ANTHROPIC_BASE_URL="+route.BaseURL,
		"ANTHROPIC_API_KEY="+secret,
		claudeConfigDirEnv+"="+configDir,
		claudeHostRoutingEnv+"=1",
	)
}

// claudeLoneEnv are the variables outside the ANTHROPIC_ and CLAUDE_CODE_
// families that claudeEnvironment drops: the config directory, which the
// attempt sets, the thinking budget, a script that runs before each shell
// command, and the switch that removes the built-in subagents.
var claudeLoneEnv = []string{claudeConfigDirEnv, "MAX_THINKING_TOKENS", "CLAUDE_ENV_FILE", "CLAUDE_AGENT_SDK_DISABLE_BUILTIN_AGENTS"}

// claudeTelemetryEnv are the CLAUDE_CODE_ variables of the telemetry of the
// CLI, beside those that start with CLAUDE_CODE_OTEL_: whether it exports
// metrics, logs, and traces and passes on the trace context, whether it
// sends Anthropic telemetry and feature-flag requests, and the client
// certificate of an OTLP exporter over HTTP. The relay is a loopback HTTP
// address, so that certificate reaches no model route.
var claudeTelemetryEnv = []string{
	"CLAUDE_CODE_ENABLE_TELEMETRY",
	"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA",
	"CLAUDE_CODE_PROPAGATE_TRACEPARENT",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	"CLAUDE_CODE_DISABLE_FEATURE_FLAGS",
	"CLAUDE_CODE_CLIENT_CERT",
	"CLAUDE_CODE_CLIENT_KEY",
	"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",
}

// claudeTelemetry reports whether the CLAUDE_CODE_ variable key, in upper
// case, sets the telemetry of the CLI.
func claudeTelemetry(key string) bool {
	return strings.HasPrefix(key, "CLAUDE_CODE_OTEL_") || slices.Contains(claudeTelemetryEnv, key)
}

// claudeTelemetryEnviron sends the log events of claude to endpoint,
// uncompressed whatever compression the operator set for OTLP, and leaves
// its metrics as the operator set them.
func claudeTelemetryEnviron(endpoint string) []string {
	return []string{
		"CLAUDE_CODE_ENABLE_TELEMETRY=1",
		"OTEL_LOGS_EXPORTER=otlp",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/json",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION=none",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=" + endpoint,
	}
}

// claudeRequestUsage reads the event api_request, which claude exports for
// each model request. Its input_tokens leaves out the tokens that the cache
// read and wrote.
func claudeRequestUsage(event TelemetryEvent) (ir.ModelUsage, bool) {
	if event.Name != "api_request" {
		return ir.ModelUsage{}, false
	}
	read, written := event.Int("cache_read_tokens"), event.Int("cache_creation_tokens")
	return ir.ModelUsage{
		Model: event.Attrs["model"], Calls: 1,
		InputTokens: event.Int("input_tokens") + read + written, CachedInputTokens: read, CacheWriteTokens: written,
		OutputTokens: event.Int("output_tokens"),
	}, true
}

// claudeMCPServer is a server of the MCP config of an attempt.
type claudeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// claudeMCPConfig writes the MCP config of an attempt with servers, in the
// order of their names, and returns the arguments that make them the only
// MCP servers of the CLI. A header carries a secret of the attempt, so the
// config goes to its file and nowhere else.
func claudeMCPConfig(servers []Server, files Files) (Delivery, error) {
	config := make(map[string]claudeMCPServer, len(servers))
	for _, server := range servers {
		config[server.Name] = claudeMCPServer{
			Type:    "http",
			URL:     server.URL,
			Headers: map[string]string{"Authorization": "Bearer " + server.Secret},
		}
	}
	content, err := json.Marshal(map[string]any{"mcpServers": config})
	if err != nil {
		return Delivery{}, err
	}
	path, err := files.ReadOnly("mcp.json", content)
	if err != nil {
		return Delivery{}, err
	}
	return Delivery{Args: []string{"--strict-mcp-config", "--mcp-config", path}}, nil
}

// claudeApprove returns the allow rule of each tool of gateway, with the
// flag that takes them, or nil when it offers none.
func claudeApprove(gateway Server) []string {
	if len(gateway.Tools) == 0 {
		return nil
	}
	args := []string{"--allowedTools"}
	for _, name := range gateway.Tools {
		args = append(args, mcpToolPrefix(gateway.Name)+name)
	}
	return args
}

// claudeTools are the built-in tools of the CLI for each tool of Spec 090.
var claudeTools = ToolControl{
	Builtin: map[string][]string{
		"read": {"Read"}, "write": {"Write"}, "edit": {"Edit"}, "search": {"Grep", "Glob"}, "shell": {claudeShellTool},
	},
}

const (
	// claudeShellTool is the shell tool of the CLI, which the shell patterns
	// of a step allow and deny.
	claudeShellTool = "Bash"
	// claudeSkillTool is the tool of the CLI that reads a mounted skill.
	claudeSkillTool = "Skill"
)

// claudeSkillsDir is the folder of the agent directory where the CLI finds
// the skills. The agent directory is the config directory of the CLI, whose
// skills load under the setting source "user". The CLI loads the skills of
// a folder of --add-dir only under the setting source "project", which
// would also load the settings of the working directory.
const claudeSkillsDir = "skills"

// claudeCommand is the Command of claude: the arguments of an attempt for
// in, in the order of Spec 091, "Flags of the claude provider". A flag is
// absent when its key is absent, and no key of the step becomes a free
// flag. The CLI gets only the built-in tools of the step, and loads only the
// settings of the empty config directory of its attempt (Spec 093, "CLIs"),
// or of the agent directory when a skill is mounted. It needs no stdin.
func claudeCommand(in Input) (Command, error) {
	args := []string{
		"-p", in.Prompt,
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
	}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--"+claudeEffortFlag, in.Effort)
	}
	if in.System != "" {
		args = append(args, "--append-system-prompt", in.System)
	}
	args = append(args, claudeToolArgs(in)...)
	args = append(args, in.MCP.Args...)
	if in.MaxTurns != nil {
		args = append(args, "--max-turns", strconv.Itoa(*in.MaxTurns))
	}
	if in.SchemaJSON != "" {
		args = append(args, "--json-schema", in.SchemaJSON)
	}
	command := Command{Args: append(args, "--"+claudeSettingSourcesFlag, "user")}
	if in.AgentDir != "" {
		command.Env = []string{claudeConfigDirEnv + "=" + in.AgentDir}
	}
	return command, nil
}

// claudeToolArgs returns --tools with the built-in tools of the step of in,
// then the allow rules of those tools and of the loopback MCP servers, and
// the deny rules (Spec 091, "Flags of the claude provider"). Each rule is
// one argument. The shell tool is allowed only through its patterns.
func claudeToolArgs(in Input) []string {
	var names, allow, deny []string
	if in.Tools != nil && in.Tools.Builtin != nil {
		b := in.Tools.Builtin
		names = claudeTools.Settings(b)
		allow = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == claudeShellTool })
		if b.Shell != nil {
			for _, pattern := range b.Shell.Allow {
				allow = append(allow, claudeShellTool+"("+pattern+")")
			}
			for _, pattern := range b.Shell.Deny {
				deny = append(deny, claudeShellTool+"("+pattern+")")
			}
		}
	}
	// The tool Skill reads the mounted skills, which --tools would remove.
	if in.AgentDir != "" {
		names = append(names, claudeSkillTool)
		allow = append(allow, claudeSkillTool)
	}
	for _, server := range in.Servers {
		for _, tool := range server.Tools {
			allow = append(allow, mcpToolPrefix(server.Name)+tool)
		}
	}
	args := []string{"--tools", strings.Join(names, ",")}
	if len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if len(deny) > 0 {
		args = append(append(args, "--disallowedTools"), deny...)
	}
	return args
}
