// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider gemini runs the Gemini CLI.
func init() {
	define(CLI{
		Name: "gemini",
		Harness: Invocation{
			Binary: "gemini", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"},
			// Without a terminal, the CLI refuses to run in a folder that the
			// user has not trusted.
			Defaults: map[string]any{geminiSkipTrustFlag: true},
		},
		SkillAgent: &SkillAgent{ID: "gemini-cli"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolGeminiGenerateContent},
			Efforts:   []string{"low", "medium", "high"},
			HostCheck: checkGeminiHost,
			Use:       useGeminiConnection,
			Environ:   geminiEnvironment,
			Files:     geminiConfig,
		},
		MCP: &MCP{
			Prefix:      geminiToolPrefix,
			MaxToolName: geminiMaxToolName,
			Deliver:     geminiDeliver,
			AddedInputs: []string{"wait_for_previous"},
		},
		Agent: &Driver{
			Build:  geminiCommand,
			Read:   parseGeminiStream,
			System: true,
			Tools:  &geminiTools,
			Skills: SkillTools{},
			Turns:  CLITurns{},
			// The CLI runs on without an MCP server that it cannot reach or
			// that refuses its secret, with no event about it.
			BridgeMissed:  bridgeUnreached,
			GatewayMissed: gatewayUnreached,
			ToolCalls:     streamCalls,
			SystemDir:     geminiSystemDir,
		},
		Sandbox: &Sandbox{
			Unattended:  map[string]any{"yolo": true},
			Permission:  Refusal{"yolo", "approvalmode", "allowedtools"},
			NotSignedIn: "Please set an Auth method",
			KeyEnv:      "GEMINI_API_KEY",
		},
	})
}

// The gemini adapter of Spec 093 "Adapters": an attempt of gemini on a model
// connection sends its requests to the relay as the base URL of the Gemini
// API, with the relay secret as its Gemini API key. The config directory of
// the attempt is its GEMINI_CLI_HOME, whose settings hold no login and no
// setting but those of the adapter.

const (
	// geminiHomeEnv names the folder whose folder .gemini holds the
	// settings, the login, the policies and the state of the CLI.
	geminiHomeEnv = "GEMINI_CLI_HOME"
	// geminiSettingsFile is the settings file of the user, in the home.
	geminiSettingsFile = ".gemini/settings.json"
	// geminiSkipTrustFlag trusts the working directory for one run, and
	// loads no settings of the folder .gemini there.
	geminiSkipTrustFlag = "skip-trust"
	// geminiModelFlag is the option of the model ID.
	geminiModelFlag = "model"
	// geminiAPIVersion is the version of the Gemini API that the relay
	// serves.
	geminiAPIVersion = "v1beta"
)

// useGeminiConnection sets the options of an attempt of gemini on route:
// the model ID passes as written. The CLI has no effort flag: the settings
// of the adapter carry the effort level.
func useGeminiConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options[geminiModelFlag] = route.Model
	}
}

// geminiSystemDir is the folder of the system that gemini reads on Linux,
// which holds its policies.
const geminiSystemDir = "/etc/gemini-cli"

// geminiHostPolicies returns the folder of the policies of the system that
// gemini reads on this OS. gemini ranks them above the policies of the
// attempt, and no switch of the CLI skips them.
func geminiHostPolicies() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Library/Application Support/GeminiCli/policies"}
	case "windows":
		return []string{`C:\ProgramData\gemini-cli\policies`}
	}
	return []string{geminiSystemDir + "/policies"}
}

// checkGeminiHost is the HostCheck of gemini: a policy of the system that
// gemini reads can allow a tool or a command of the shell that the step
// denies.
func checkGeminiHost() error {
	path, err := firstHostConfig(geminiHostPolicies())
	if err != nil {
		return fmt.Errorf("check the policies of gemini on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("gemini reads %s of the host, which can change the tools of the CLI; a gemini step on a model connection does not run while it exists", path)
	}
	return nil
}

// geminiEnvironment returns env with the relay of route as the only route
// of gemini, secret as its only credential, and home as its
// GEMINI_CLI_HOME. It drops each variable whose name starts with GEMINI_ or
// GOOGLE_, in any letter case, as Windows reads them: GOOGLE_API_KEY,
// GOOGLE_GENAI_USE_VERTEXAI and GOOGLE_APPLICATION_CREDENTIALS among them
// give the CLI another route or credential. A .env file that the CLI finds
// sets only a variable that is not set, so each variable of the route is
// set, an empty GEMINI_CLI_CUSTOM_HEADERS included.
func geminiEnvironment(env []string, route Route, secret, home string) []string {
	out := make([]string, 0, len(env)+9)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "GEMINI_") || strings.HasPrefix(key, "GOOGLE_") {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out,
		geminiHomeEnv+"="+home,
		"GOOGLE_GEMINI_BASE_URL="+route.BaseURL,
		"GOOGLE_GENAI_API_VERSION="+geminiAPIVersion,
		"GEMINI_API_KEY="+secret,
		"GEMINI_CLI_CUSTOM_HEADERS=",
		// The settings of the system rank above those of the home. These
		// paths name no file.
		"GEMINI_CLI_SYSTEM_SETTINGS_PATH="+filepath.Join(home, "system-settings.json"),
		"GEMINI_CLI_SYSTEM_DEFAULTS_PATH="+filepath.Join(home, "system-defaults.json"),
	)
}

// geminiConfig is the Files of gemini: the settings of the home of an
// attempt on route.
func geminiConfig(route Route) map[string][]byte {
	content, _ := json.Marshal(geminiConnectionSettings(route.Model, route.Effort))
	return map[string][]byte{geminiSettingsFile: content}
}

// geminiConnectionSettings returns the settings of an attempt on a model
// connection with the model ID model and the effort level effort, or ""
// for none. The CLI authenticates with its Gemini API key, sends no usage
// statistics, and retries no model request, since Dagu decides the
// retries. Each of its requests, its own helper requests included, names
// model as written, and the requests of the agent get the thinking level of
// effort.
func geminiConnectionSettings(model, effort string) map[string]any {
	overrides := []any{map[string]any{
		"match":       map[string]any{"overrideScope": "core"},
		"modelConfig": map[string]any{"model": model},
	}}
	if effort != "" {
		thinking := map[string]any{"thinkingLevel": strings.ToUpper(effort)}
		overrides = append(overrides, map[string]any{
			"match":       map[string]any{"model": model},
			"modelConfig": map[string]any{"generateContentConfig": map[string]any{"thinkingConfig": thinking}},
		})
	}
	return map[string]any{
		"security": map[string]any{"auth": map[string]any{"selectedType": "gemini-api-key"}},
		"privacy":  map[string]any{"usageStatisticsEnabled": false},
		"general":  map[string]any{"maxAttempts": 1},
		// The CLI would send a newer model for a Gemini model ID that it
		// knows, and other models for its helper requests.
		"experimental": map[string]any{"dynamicModelConfiguration": true},
		"modelConfigs": map[string]any{
			"modelIdResolutions": map[string]any{model: map[string]any{"default": model, "contexts": []any{}}},
			"customOverrides":    overrides,
		},
	}
}

// The gemini driver of Spec 091, "The provider gemini": `gemini
// --output-format stream-json` reads the prompt from stdin and writes one
// JSON event per line. The CLI reads one settings file of the user, so an
// attempt runs in a home of its own in its config directory, whose settings
// add to those of the adapter the tools, the loopback MCP servers and the
// turn limit of the step. The tool bridge also serves the skills of the
// step, which the system text lists.

const (
	// geminiAgentHome is the home of an agent.run attempt, in its config
	// directory.
	geminiAgentHome = "agent"
	// geminiShellTool is the shell tool of the CLI.
	geminiShellTool = "run_shell_command"
	// geminiMaxPrompt is the longest stdin that the CLI reads. It cuts a
	// longer one and says nothing.
	geminiMaxPrompt = 8 << 20
	// geminiMaxToolName is the longest name of a tool of an MCP server that
	// the CLI keeps. It cuts a longer name to its first and last 30
	// characters.
	geminiMaxToolName = 63
	// geminiCallCeiling is the longest time limit, in milliseconds, of the
	// CLI for one request to a loopback MCP server: the longest delay of a
	// timer of Node.js, about 24.8 days. A longer one ends each request at
	// once.
	geminiCallCeiling = math.MaxInt32
)

// geminiTools are the built-in tools of the CLI for each tool of Spec 090.
// The edit tool of the CLI also writes a new file, so write and edit turn on
// only together.
var geminiTools = ToolControl{
	Builtin: map[string][]string{
		"read": {"read_file"}, "write": {"write_file", "replace"}, "edit": {"write_file", "replace"},
		"search": {"grep_search", "glob"}, "shell": {geminiShellTool},
	},
}

// geminiCallNames names a call of each built-in tool of the CLI in
// tool_calls by its tool of Spec 090.
var geminiCallNames = map[string]string{
	"read_file": "read", "write_file": "write", "replace": "edit",
	"grep_search": "search", "glob": "search", geminiShellTool: "shell",
}

// geminiServerAuthEnv names, for each loopback MCP server that gemini takes,
// the variable that holds the secret of the server. The header of the
// server in the settings names the variable, which the CLI expands, so no
// file holds the secret. A name that starts with DAGU_ would not reach the
// process of an agent step.
var geminiServerAuthEnv = map[string]string{BridgeServer: "TOOL_BRIDGE_AUTH", GatewayServer: "MCP_GATEWAY_AUTH"}

// geminiMCPServer is a loopback MCP server in the settings of an attempt.
type geminiMCPServer struct {
	HTTPURL string            `json:"httpUrl"`
	Headers map[string]string `json:"headers"`
	// Timeout is the time limit of one request to the server, in
	// milliseconds.
	Timeout int64 `json:"timeout"`
}

// geminiCommand is the Build of gemini: the command of an attempt for in.
// It writes the home of the attempt: the settings, the system text as the
// file GEMINI.md, which the CLI adds to its own system prompt, and the
// policy of the shell patterns of the step. The CLI reads a word of that
// file that starts with @ as an import of a file of its folder.
func geminiCommand(in Input) (Command, error) {
	if len(in.Prompt) > geminiMaxPrompt {
		return Command{}, fmt.Errorf("the prompt has %d bytes, and gemini reads at most %d", len(in.Prompt), geminiMaxPrompt)
	}
	settings, err := json.Marshal(geminiAgentSettings(in))
	if err != nil {
		return Command{}, err
	}
	files := []struct{ name, content string }{{geminiSettingsFile, string(settings)}}
	if in.System != "" {
		files = append(files, struct{ name, content string }{".gemini/GEMINI.md", in.System})
	}
	if policy := geminiShellPolicy(in.Tools); policy != "" {
		files = append(files, struct{ name, content string }{".gemini/policies/dagu.toml", policy})
	}
	for _, file := range files {
		if _, err := in.Files.Private(path.Join(geminiAgentHome, file.name), []byte(file.content)); err != nil {
			return Command{}, fmt.Errorf("write %s of gemini: %w", file.name, err)
		}
	}
	return Command{
		Args: append(slices.Clone(in.Args), "--output-format", "stream-json", "--"+geminiSkipTrustFlag, "--model", in.Model),
		Env: []string{
			geminiHomeEnv + "=" + filepath.Join(in.ConfigDir, geminiAgentHome),
			// No .env file replaces the system prompt of the CLI.
			"GEMINI_SYSTEM_MD=false",
		},
		Stdin: []byte(in.Prompt),
	}, nil
}

// geminiAgentSettings returns the settings of an attempt for in: those of
// the adapter, the tools of geminiCoreTools, the loopback MCP servers, and
// the turn limit. The CLI loads no skill of its own and no GEMINI.md of a
// folder above the working directory, and keeps no loop detection, which
// would end the attempt as a success.
func geminiAgentSettings(in Input) map[string]any {
	settings := geminiConnectionSettings(in.Model, in.Effort)
	servers := make(map[string]geminiMCPServer, len(in.Servers))
	for _, server := range in.Servers {
		servers[geminiServerName(server.Name)] = geminiMCPServer{
			HTTPURL: server.URL,
			Headers: map[string]string{"Authorization": "Bearer $" + geminiServerAuthEnv[server.Name]},
			Timeout: geminiCallTimeout(server.CallTimeout),
		}
	}
	model := map[string]any{"disableLoopDetection": true}
	if in.MaxTurns != nil {
		model["maxSessionTurns"] = *in.MaxTurns
	}
	settings["model"] = model
	settings["skills"] = map[string]any{"enabled": false}
	settings["context"] = map[string]any{"memoryBoundaryMarkers": []any{}}
	settings["tools"] = map[string]any{"core": geminiCoreTools(in)}
	settings["mcpServers"] = servers
	return settings
}

// geminiCoreTools returns the tools of the CLI that an attempt for in
// offers the model: the built-in tools of the step and the tools of each
// loopback MCP server. The CLI offers no other tool, and runs each of these
// without asking anyone.
func geminiCoreTools(in Input) []string {
	core := []string{}
	if in.Tools != nil && in.Tools.Builtin != nil {
		core = append(core, geminiTools.Settings(in.Tools.Builtin)...)
	}
	for _, server := range in.Servers {
		core = append(core, geminiToolPrefix(server.Name)+"*")
	}
	return core
}

// The priorities of the rules of the shell patterns of a step in its
// policy file: the highest of a policy of the user, above the tools of the
// settings. A deny pattern wins over an allow pattern, and the shell tool
// runs no other command.
const (
	geminiDenyPriority  = 999
	geminiAllowPriority = 998
	geminiShellPriority = 997
)

// geminiShellPolicy returns the policy file of the shell patterns of tools,
// or "" for a step with no shell. The policy file holds the patterns,
// since the CLI replaces a variable such as $HOME in its settings.
func geminiShellPolicy(tools *ir.AgentCLIConfig) string {
	if tools == nil || tools.Builtin == nil || tools.Builtin.Shell == nil {
		return ""
	}
	shell := tools.Builtin.Shell
	var policy strings.Builder
	rule := func(patterns []string, decision string, priority int) {
		fmt.Fprintf(&policy, "[[rule]]\ntoolName = %s\n", tomlString(geminiShellTool))
		if len(patterns) > 0 {
			prefixes := make([]string, len(patterns))
			for i, pattern := range patterns {
				prefixes[i] = tomlString(geminiCommandPrefix(pattern))
			}
			fmt.Fprintf(&policy, "commandPrefix = [%s]\n", strings.Join(prefixes, ", "))
		}
		fmt.Fprintf(&policy, "decision = %q\npriority = %d\n\n", decision, priority)
	}
	if len(shell.Deny) > 0 {
		rule(shell.Deny, "deny", geminiDenyPriority)
	}
	rule(shell.Allow, "allow", geminiAllowPriority)
	rule(nil, "deny", geminiShellPriority)
	return policy.String()
}

// geminiCommandPrefix returns the command prefix of the CLI for a shell
// pattern of Spec 090, a command prefix whose final " *" means any
// arguments. The CLI matches a prefix with any arguments after it.
func geminiCommandPrefix(pattern string) string {
	return strings.TrimSuffix(pattern, " *")
}

// geminiCallTimeout returns the time limit of the CLI for one request to a
// loopback MCP server: limit, the timeout of the step, rounded up to a
// millisecond, or geminiCallCeiling for none or a longer one.
func geminiCallTimeout(limit time.Duration) int64 {
	if limit <= 0 {
		return geminiCallCeiling
	}
	return min((limit + time.Millisecond - 1).Milliseconds(), geminiCallCeiling)
}

// geminiDeliver is the Deliver of gemini: the secret of each of servers in
// the variable that the header of the server names. The settings of the
// attempt, which Build writes, hold the servers.
func geminiDeliver(servers []Server, _ Files) (Delivery, error) {
	var delivery Delivery
	for _, server := range servers {
		env, ok := geminiServerAuthEnv[server.Name]
		if !ok {
			return Delivery{}, fmt.Errorf("gemini takes no MCP server %q", server.Name)
		}
		delivery.Env = append(delivery.Env, env+"="+server.Secret)
	}
	return delivery, nil
}

// geminiServerName returns the name of the loopback MCP server server in the
// settings of the CLI. The CLI names a tool mcp_<server>_<tool>, so a
// server name with "_" could give a tool of another server the same name:
// dagu_gateway becomes dagu-gateway.
func geminiServerName(server string) string {
	return strings.ReplaceAll(server, "_", "-")
}

// geminiToolPrefix is the Prefix of gemini.
func geminiToolPrefix(server string) string {
	return "mcp_" + geminiServerName(server) + "_"
}
