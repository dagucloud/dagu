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
			ToolCalls:     claudeToolCalls,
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
// and credential of claude, routing that no settings file overrides, and
// configDir as its config directory.
func claudeEnvironment(env []string, route Route, secret, configDir string) []string {
	env = slices.DeleteFunc(relayEnvironment(env, route.BaseURL, secret), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, claudeConfigDirEnv) || strings.EqualFold(key, claudeHostRoutingEnv)
	})
	return append(env, claudeConfigDirEnv+"="+configDir, claudeHostRoutingEnv+"=1")
}

// relayEnvironment returns the environment of the CLI for an attempt with a
// relay: the base URL of the relay, the relay secret as the placeholder key, and
// NO_PROXY with 127.0.0.1 and localhost added, so that a proxy of the deployment
// never gets a request for the relay. It drops each variable of the environment
// that can give the CLI another route or another credential: the names that
// start with ANTHROPIC_ or CLAUDE_CODE_USE_, and CLAUDE_CODE_OAUTH_TOKEN, in
// any letter case, as Windows reads them. The step gets no model route of
// the egress proxy.
func relayEnvironment(env []string, baseURL, secret string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_CODE_USE_") || key == "CLAUDE_CODE_OAUTH_TOKEN" {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out,
		"ANTHROPIC_BASE_URL="+baseURL,
		"ANTHROPIC_API_KEY="+secret,
	)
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
// the skills.
const claudeSkillsDir = ".claude/skills"

// claudeInvocation is what the command of one attempt of an agent.run step
// with the provider claude needs. A key of the step never becomes a free
// flag of the CLI.
type claudeInvocation struct {
	prompt string
	model  string
	// effort is empty when the step has no key effort.
	effort string
	// system passes as written. It is empty when the step has no key
	// system, or one that adds no text.
	system string
	// tools holds the tool keys of the step. It is nil when the step has
	// none.
	tools *ir.AgentCLIConfig
	// serverRules are the allow rules of the tools of the loopback MCP
	// servers of the attempt, and mcp the arguments that give the CLI those
	// servers.
	serverRules []string
	mcp         []string
	// agentDir is the agent directory of the mounted skills. It is empty
	// when the step has no skill.
	agentDir string
	// maxTurns is nil when the step has no key max_tool_iterations.
	maxTurns *int
	// jsonSchema is the output_schema of the step as one line of JSON. It
	// is empty when the step has none.
	jsonSchema string
}

// claudeCommand is the Command of claude: the arguments of an attempt for
// in. claude needs no variable beyond those of its adapter and no stdin.
func claudeCommand(in Input) (Command, error) {
	var rules []string
	for _, server := range in.Servers {
		for _, tool := range server.Tools {
			rules = append(rules, mcpToolPrefix(server.Name)+tool)
		}
	}
	return Command{Args: claudeInvocation{
		prompt: in.Prompt, model: in.Model, effort: in.Effort, system: in.System,
		tools: in.Tools, serverRules: rules, mcp: in.MCP.Args,
		agentDir: in.AgentDir, maxTurns: in.MaxTurns, jsonSchema: in.SchemaJSON,
	}.args()}, nil
}

// args returns the arguments in the order of Spec 091, "Flags of the claude
// provider". A flag is absent when its key is absent. The CLI gets only the
// built-in tools of the step, and loads only the settings of the empty config
// directory of its attempt (Spec 093, "CLIs").
func (c claudeInvocation) args() []string {
	args := []string{
		"-p", c.prompt,
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
	}
	if c.model != "" {
		args = append(args, "--model", c.model)
	}
	if c.effort != "" {
		args = append(args, "--effort", c.effort)
	}
	if c.system != "" {
		args = append(args, "--append-system-prompt", c.system)
	}
	args = append(args, c.toolArgs()...)
	args = append(args, c.mcp...)
	if c.agentDir != "" {
		args = append(args, "--add-dir", c.agentDir)
	}
	if c.maxTurns != nil {
		args = append(args, "--max-turns", strconv.Itoa(*c.maxTurns))
	}
	if c.jsonSchema != "" {
		args = append(args, "--json-schema", c.jsonSchema)
	}
	return append(args, "--"+claudeSettingSourcesFlag, "user")
}

// toolArgs returns --tools with the built-in tools of the step, then the
// allow rules of those tools and of the loopback MCP servers, and the deny
// rules
// (Spec 091, "Flags of the claude provider"). Each rule is one argument. The
// shell tool is allowed only through its patterns.
func (c claudeInvocation) toolArgs() []string {
	var names, allow, deny []string
	if c.tools != nil && c.tools.Builtin != nil {
		b := c.tools.Builtin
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
	if c.agentDir != "" {
		names = append(names, claudeSkillTool)
		allow = append(allow, claudeSkillTool)
	}
	allow = append(allow, c.serverRules...)
	args := []string{"--tools", strings.Join(names, ",")}
	if len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if len(deny) > 0 {
		args = append(append(args, "--disallowedTools"), deny...)
	}
	return args
}
