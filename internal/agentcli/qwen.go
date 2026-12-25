// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider qwen runs Qwen Code.
func init() {
	define(CLI{
		Name: "qwen",
		// qwen deprecates -p, reads a prompt argument that starts with "-"
		// as its options, and drops one after "--", so the prompt goes on
		// stdin, as its headless mode documents.
		Harness:    Invocation{Binary: "qwen", Prompt: Prompt{Mode: ir.HarnessPromptModeStdin}},
		SkillAgent: &SkillAgent{ID: "qwen-code", Root: ".qwen"},
		Model: &ModelAdapter{
			// The Responses route posts to /v1/responses, a path that the
			// relay does not serve.
			Protocols: []connection.Protocol{connection.ProtocolOpenAIChat, connection.ProtocolAnthropicMessages},
			// A bare run takes the effort from no flag, variable or setting.
			Efforts:   []string{},
			Conflicts: []string{qwenAuthTypeFlag, "openai-api-key", "openai-base-url"},
			Use:       useQwenConnection,
			Environ:   qwenEnvironment,
		},
		MCP: &MCP{
			Prefix: mcpToolPrefix,
			// qwen renames a tool whose name, prefix included, is longer.
			MaxToolName: 63,
			Deliver:     qwenMCPConfig,
		},
		Agent: &Driver{
			Build:         qwenCommand,
			Read:          parseQwenStream,
			Watch:         qwenWatch,
			System:        true,
			Tools:         &qwenTools,
			Skills:        SkillTools{},
			Schema:        true,
			Turns:         CLITurns{},
			BridgeMissed:  qwenBridgeMissed,
			GatewayMissed: qwenGatewayMissed,
			ToolCalls:     streamCalls,
		},
		Sandbox: &Sandbox{
			Unattended: map[string]any{"yolo": true},
			Permission: Refusal{"yolo", "approvalmode", "allowedtools"},
		},
	})
}

// The qwen adapter of Spec 093 "Adapters": an attempt of qwen on a model
// connection selects the route of the protocol, whose base URL and key come
// from variables that point at the relay of the attempt. It runs bare, so no
// settings file of the user, the project or the system, and no stored
// login, takes part, and its QWEN_HOME is the empty config directory of the
// attempt.

const (
	// qwenAuthTypeFlag selects the model route of the CLI.
	qwenAuthTypeFlag = "auth-type"
	// qwenBareFlag makes the CLI load no settings, context files, skills,
	// hooks, or MCP servers but those of its arguments.
	qwenBareFlag = "bare"
	// qwenHomeEnv names the home of Qwen Code, which holds its settings,
	// its login, and its state.
	qwenHomeEnv = "QWEN_HOME"
)

// qwenRoute is the model route of qwen for a protocol: its auth type, and
// the variables of its base URL and its key, which it sends as a bearer
// key.
type qwenRoute struct {
	authType, baseURLEnv, keyEnv string
}

// qwenRoutes are the routes of the protocols of the qwen consumer (Spec 093
// "Choosing the Protocol").
var qwenRoutes = map[connection.Protocol]qwenRoute{
	connection.ProtocolOpenAIChat:        {authType: "openai", baseURLEnv: "OPENAI_BASE_URL", keyEnv: "OPENAI_API_KEY"},
	connection.ProtocolAnthropicMessages: {authType: "anthropic", baseURLEnv: "ANTHROPIC_BASE_URL", keyEnv: "ANTHROPIC_API_KEY"},
}

// useQwenConnection sets the options of an attempt of qwen on route: the
// model ID passes as written, the auth type is that of the protocol, and
// the run is bare.
func useQwenConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options["model"] = route.Model
	}
	a.Options[qwenAuthTypeFlag] = qwenRoutes[route.Protocol].authType
	a.Options[qwenBareFlag] = true
}

// qwenEnvironment returns env with the relay of route as the only route and
// secret as the only credential of qwen, and home as its QWEN_HOME. It drops
// each variable whose name starts with QWEN_, OPENAI_ or ANTHROPIC_, in any
// letter case, as Windows reads them: such a variable can select another
// route, model or home, or replace the system prompt, also in a bare run.
func qwenEnvironment(env []string, route Route, secret, home string) []string {
	out := make([]string, 0, len(env)+5)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "QWEN_") || strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "ANTHROPIC_") {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	qwen := qwenRoutes[route.Protocol]
	return append(out, qwenHomeEnv+"="+home, qwen.baseURLEnv+"="+route.BaseURL, qwen.keyEnv+"="+secret)
}

// The qwen driver of Spec 091, "The provider qwen": a bare run of qwen reads
// the prompt from stdin and writes one JSON event per line. It takes the
// loopback MCP servers of the attempt from a file of its arguments. The tool
// bridge also serves the skills of the step, which the system text lists.

// qwenTools are the built-in tools of a bare run for each tool of Spec 090.
// The tool edit also writes a new file, so write and edit turn on together.
var qwenTools = ToolControl{
	Builtin: map[string][]string{
		"read": {qwenReadTool}, "write": {qwenEditTool}, "edit": {qwenEditTool}, "shell": {qwenShellTool},
	},
}

// The built-in tools of a bare run that a step can turn on.
const (
	qwenReadTool  = "read_file"
	qwenEditTool  = "edit"
	qwenShellTool = "run_shell_command"
)

// qwenBareTools are the built-in tools that a bare run offers the model.
// Each one that the step does not turn on is excluded.
var qwenBareTools = []string{qwenReadTool, qwenEditTool, "notebook_edit", qwenShellTool, "get_goal", "update_goal"}

// qwenAgentEnv are the variables of every attempt beyond those of the
// adapter. The CLI sets a variable from a .env file only while it is unset,
// so no such file changes them.
var qwenAgentEnv = []string{
	// A model request that keeps failing ends the run after the retries of
	// the CLI, instead of a wait for capacity with no end.
	"QWEN_CODE_UNATTENDED_RETRY=0",
	// The CLI sends no usage statistics and fetches no model catalog.
	"QWEN_USAGE_STATISTICS_ENABLED=false",
	"QWEN_CODE_MODELS_DEV_REFRESH=off",
}

// qwenCommand is the Command of qwen: the command of an attempt for in, with
// the prompt as its stdin, so a prompt that starts with "-" is never an
// option. The MCP config and the schema are files of the attempt, and the
// auth type is that of the adapter.
func qwenCommand(in Input) (Command, error) {
	tools, err := qwenToolArgs(in.Tools)
	if err != nil {
		return Command{}, err
	}
	authType, _ := in.Attempt.Options[qwenAuthTypeFlag].(string)
	args := append(slices.Clone(in.Args),
		"--output-format", "stream-json",
		"--"+qwenAuthTypeFlag, authType,
		"--"+qwenBareFlag,
		"--chat-recording=false",
	)
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.System != "" {
		args = append(args, "--append-system-prompt", in.System)
	}
	args = append(args, tools...)
	args = append(args, in.MCP.Args...)
	if in.MaxTurns != nil {
		args = append(args, "--max-session-turns", strconv.Itoa(*in.MaxTurns))
	}
	schema, err := schemaFile(in)
	if err != nil {
		return Command{}, err
	}
	if schema != "" {
		args = append(args, "--json-schema", "@"+schema)
	}
	// The CLI reads the .env files of its home, so the home is the empty
	// config folder of the attempt. Node takes the home from USERPROFILE
	// on Windows.
	env := append(slices.Clone(qwenAgentEnv), "HOME="+in.ConfigDir, "USERPROFILE="+in.ConfigDir)
	return Command{Args: args, Env: env, Stdin: []byte(in.Prompt)}, nil
}

// qwenToolArgs returns --exclude-tools with each tool of qwenBareTools that
// tools does not turn on and the deny rules of the shell, then
// --allowed-tools with the allow rules, which the tool edit and the shell
// need in a run that asks no one. Each rule is one argument. The shell tool
// is allowed only through its patterns. qwen splits a rule at each comma, so
// a pattern with a comma is an error.
func qwenToolArgs(tools *ir.AgentCLIConfig) ([]string, error) {
	var on, allow, deny []string
	if tools != nil && tools.Builtin != nil {
		b := tools.Builtin
		on = qwenTools.Settings(b)
		if slices.Contains(on, qwenEditTool) {
			allow = append(allow, qwenEditTool)
		}
		if b.Shell != nil {
			for _, pattern := range slices.Concat(b.Shell.Allow, b.Shell.Deny) {
				if strings.Contains(pattern, ",") {
					return nil, fmt.Errorf("qwen splits its tool rules at commas, so it cannot take the shell pattern %q", pattern)
				}
			}
			for _, pattern := range b.Shell.Allow {
				allow = append(allow, qwenShellTool+"("+pattern+")")
			}
			for _, pattern := range b.Shell.Deny {
				deny = append(deny, qwenShellTool+"("+pattern+")")
			}
		}
	}
	exclude := slices.DeleteFunc(slices.Clone(qwenBareTools), func(tool string) bool { return slices.Contains(on, tool) })
	args := append([]string{"--exclude-tools"}, append(exclude, deny...)...)
	if len(allow) > 0 {
		args = append(append(args, "--allowed-tools"), allow...)
	}
	return args, nil
}

// qwenMCPServer is a server of the MCP config of an attempt.
type qwenMCPServer struct {
	HTTPURL string            `json:"httpUrl"`
	Headers map[string]string `json:"headers"`
	// Trust lets the CLI run each call of a tool of the server without
	// asking.
	Trust bool `json:"trust"`
	// Timeout is the time limit of the CLI for one request to the server,
	// in milliseconds.
	Timeout int64 `json:"timeout"`
}

// qwenMaxCallTimeout is the longest time limit of a call that the CLI keeps,
// the longest timer of Node.js: a longer one ends the call at once.
const qwenMaxCallTimeout = math.MaxInt32 * time.Millisecond

// qwenMCPConfig is the Deliver of qwen: the MCP config of an attempt with
// servers, which the CLI reads from the file of --mcp-config. A bare run
// takes no other MCP server and expands no variable in the config, so the
// secret of each server is in the file, and nowhere else. The time limit of
// a call is the CallTimeout of its server, or qwenMaxCallTimeout for none.
func qwenMCPConfig(servers []Server, files Files) (Delivery, error) {
	config := make(map[string]qwenMCPServer, len(servers))
	for _, server := range servers {
		limit := server.CallTimeout
		if limit <= 0 || limit > qwenMaxCallTimeout {
			limit = qwenMaxCallTimeout
		}
		config[server.Name] = qwenMCPServer{
			HTTPURL: server.URL,
			Headers: map[string]string{"Authorization": "Bearer " + server.Secret},
			Trust:   true,
			Timeout: int64((limit + time.Millisecond - 1) / time.Millisecond),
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
	return Delivery{Args: []string{"--mcp-config", path}}, nil
}
