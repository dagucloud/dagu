// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider pi runs the pi coding agent.
func init() {
	define(CLI{
		Name:       "pi",
		Harness:    piHarness,
		SkillAgent: &SkillAgent{ID: "pi"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
			},
			Conflicts: []string{"provider", "api-key", "approve", "extension", "agent-dir"},
			Use:       usePiConnection,
			Environ:   piEnvironment,
			Files:     piConfig,
		},
		MCP: &MCP{
			Prefix:      mcpToolPrefix,
			MaxToolName: piMaxToolName,
			Deliver:     piDeliver,
		},
		Agent: &Driver{
			Build:  piCommand,
			Read:   parsePiStream,
			System: true,
			Tools:  &piTools,
			Skills: SkillTools{},
			Turns:  RelayTurns{IsTurn: piTurnRequest},
			// pi runs on without a server that it cannot reach and with no
			// event about it.
			BridgeMissed:  bridgeUnreached,
			GatewayMissed: gatewayUnreached,
			ToolCalls:     piToolCalls,
		},
	})
}

// piHarness is how harness.run runs pi: -p, a boolean, runs one prompt and
// prints the answer. The prompt follows "--", so a prompt that starts with
// "-" is never an option. pi puts its stdin before the prompt with no
// separator, so the script follows the prompt in its argument.
var piHarness = Invocation{
	Binary: "pi", PrefixArgs: []string{"-p"}, FoldScript: true,
	Prompt: Prompt{
		Mode: ir.HarnessPromptModeFlag, Flag: "--", Position: ir.HarnessPromptPositionAfterFlags,
		escape: piPrompt,
	},
}

// The pi adapter of Spec 093 "Adapters": an attempt of pi on a model
// connection selects the provider dagu of a models.json in the config
// directory of the attempt, its PI_CODING_AGENT_DIR, which holds no login
// and no settings but those of the adapter. The provider points at the
// relay of the attempt and reads the relay secret from a variable. The CLI
// keeps its state and its sessions in that folder, and loads no
// project-local file, instruction file, or skill that it finds.

const (
	// piProvider is the provider of models.json that points at the relay.
	piProvider = "dagu"
	// piAgentDirEnv names the folder of pi's login, settings, models, and
	// sessions.
	piAgentDirEnv = "PI_CODING_AGENT_DIR"
	// piSessionDirEnv names another folder where pi writes its sessions.
	piSessionDirEnv = "PI_CODING_AGENT_SESSION_DIR"
	// piPackageDirEnv names the package folder of pi, whose package.json
	// can rename the variable of the agent folder.
	piPackageDirEnv = "PI_PACKAGE_DIR"
	// piModelsFile is the file of the agent folder that defines providers.
	piModelsFile = "models.json"
	// piSettingsFile is the file of the agent folder that holds the
	// settings.
	piSettingsFile = "settings.json"
	// piModelFlag is the option of the model ID within the provider.
	piModelFlag = "model"
	// piThinkingFlag sets the thinking level of the model.
	piThinkingFlag = "thinking"
	// piNoApproveFlag makes pi ignore the project's .pi settings,
	// extensions, and packages, which can register another provider.
	piNoApproveFlag = "no-approve"
	// piNoContextFilesFlag makes pi load no AGENTS.md or CLAUDE.md of its
	// agent folder, its working directory, or a folder above it.
	piNoContextFilesFlag = "no-context-files"
	// piNoSkillsFlag makes pi load no skill that it finds, such as one of
	// ~/.agents/skills, which it reads beside its agent folder.
	piNoSkillsFlag = "no-skills"
)

// piOptInLevels maps each thinking level that pi applies only to a model
// that maps it to the value that the model gets: the level itself.
var piOptInLevels = map[string]string{"xhigh": "xhigh", "max": "max"}

// piSettings turns off the retries of pi, which would send a failed model
// request again after a wait of its own.
const piSettings = `{"retry":{"enabled":false}}`

// piAPIs are the API types of models.json for the protocols of the pi
// consumer (Spec 093 "Choosing the Protocol").
var piAPIs = map[connection.Protocol]string{
	connection.ProtocolAnthropicMessages: "anthropic-messages",
	connection.ProtocolOpenAIResponses:   "openai-responses",
	connection.ProtocolOpenAIChat:        "openai-completions",
}

// usePiConnection sets the options of an attempt of pi on route: the
// provider is dagu, the model ID of route passes as written, its effort
// level becomes the thinking level, and no project-local file, instruction
// file, or skill that pi finds loads.
func usePiConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options[piModelFlag] = route.Model
	}
	if route.Effort != "" {
		a.Options[piThinkingFlag] = route.Effort
	}
	a.Options[piNoApproveFlag] = true
	a.Options[piNoContextFilesFlag] = true
	a.Options[piNoSkillsFlag] = true
	// provider is a key of the step, never one of its options, so the
	// attempt passes it before the other arguments.
	a.Args = append(a.Args, "--provider", piProvider)
}

// piConfig returns the config of pi in its agent folder: piSettings, and
// models.json with the provider dagu as its only provider, which sends the
// requests of the model of route to its relay in its protocol, with the
// secret of relayKeyEnv as its key. The model reasons, and accepts every
// level, xhigh and max included, when route has an effort level, since pi
// lowers a level that the model does not declare. pi expands variables and runs
// commands in the key and the headers only, so the model ID, which a run
// can set, reaches the CLI as written.
func piConfig(route Route) map[string][]byte {
	entry := map[string]any{"id": route.Model}
	if route.Effort != "" {
		entry["reasoning"] = true
		entry["thinkingLevelMap"] = piOptInLevels
	}
	content, _ := json.Marshal(map[string]any{"providers": map[string]any{piProvider: map[string]any{
		"baseUrl": route.BaseURL,
		"api":     piAPIs[route.Protocol],
		"apiKey":  "$" + relayKeyEnv,
		"models":  []any{entry},
	}}})
	return map[string][]byte{piModelsFile: content, piSettingsFile: []byte(piSettings)}
}

// piEnvironment returns env with the relay secret as the only credential
// of pi and configDir as its agent folder. It drops PI_CODING_AGENT_DIR,
// PI_CODING_AGENT_SESSION_DIR, and PI_PACKAGE_DIR, in any letter case, as
// Windows reads them: the first names another login and other settings,
// the second other sessions, and the last can rename the first. The
// relay's address is in the models.json of configDir.
func piEnvironment(env []string, _ Route, secret, configDir string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == piAgentDirEnv || key == piSessionDirEnv || key == piPackageDirEnv || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, piAgentDirEnv+"="+configDir, relayKeyEnv+"="+secret)
}

// The pi driver of Spec 091, "The provider pi": `pi --mode json` runs one
// prompt and writes one JSON event per line. The adapter's options and
// arguments select the provider dagu and keep the user's and the project's
// configuration out, as on harness.run. The loopback MCP servers of the
// attempt are servers of the mcp.json of the agent folder. The tool bridge
// also serves the skills of the step, which the system text lists, since
// pi lists the skills that it loads only to a model with its read tool.

// piTools are the built-in tools of pi for each tool of Spec 090. pi's
// shell tool takes every command, and no pattern limits it, so a step
// cannot turn on shell.
var piTools = ToolControl{
	Builtin: map[string][]string{
		"read": {"read"}, "write": {"write"}, "edit": {"edit"}, "search": {piGrepTool, piFindTool, "ls"},
	},
}

const (
	// piGrepTool and piFindTool are the tools of pi that run rg and fd.
	piGrepTool = "grep"
	piFindTool = "find"
	// piMCPFile is the file of the agent folder that lists the MCP servers.
	piMCPFile = "mcp.json"
	// piMCPExtension is the built-in extension of pi that connects to the
	// MCP servers of mcp.json.
	piMCPExtension = "builtin:mcp"
	// piCallCeilingSec is pi's time limit for one call of a tool of a
	// loopback MCP server with no CallTimeout: a day.
	piCallCeilingSec = 24 * 60 * 60
	// piMaxCallSec is the longest time limit for a call that pi keeps: with
	// a longer one, pi never connects to the server and says nothing.
	piMaxCallSec = 2147483
)

// piSearchPrograms are the programs that the tools grep and find of pi
// run, each with the names under which pi looks for it on the PATH. With
// no network of its own, pi cannot download a missing one.
var piSearchPrograms = [][]string{{"rg"}, {"fd", "fdfind"}}

// piServerAuthEnv names, for each loopback MCP server that pi takes, the
// variable from which pi reads the secret of the server. A name that
// starts with DAGU_ would not reach the process of an agent step.
var piServerAuthEnv = map[string]string{BridgeServer: "TOOL_BRIDGE_AUTH", GatewayServer: "MCP_GATEWAY_AUTH"}

// piCommand is the Build of pi: the command of an attempt for in. pi runs
// the prompt in JSON mode with no session, no network of its own, no
// prompt template, and no extension but its MCP support for the servers of
// the attempt. It gets the system text as a file, and only the built-in
// tools of the step and the tools of the loopback MCP servers.
func piCommand(in Input) (Command, error) {
	tools, err := piToolList(in)
	if err != nil {
		return Command{}, err
	}
	args := append(slices.Clone(in.Args), "--mode", "json", "--no-session", "--offline", "--no-prompt-templates", "--no-extensions")
	args = append(args, in.MCP.Args...)
	args = append(args, in.Attempt.Args...)
	args = append(args, piHarness.Flags(in.Attempt.Options)...)
	system, err := systemFile(in)
	if err != nil {
		return Command{}, err
	}
	if system != "" {
		args = append(args, "--append-system-prompt", system)
	}
	if len(tools) == 0 {
		args = append(args, "--no-tools")
	} else {
		args = append(args, "--tools", strings.Join(tools, ","))
	}
	return Command{Args: append(args, "--", piPrompt(in.Prompt))}, nil
}

// piToolList returns the tools of pi that the attempt of in turns on: the
// built-in tools of the step, and every tool of each loopback MCP server,
// which pi drops unless the list names them. A step with search fails when
// a program of piSearchPrograms is not on the PATH, since its tool would
// fail each call.
func piToolList(in Input) ([]string, error) {
	var tools []string
	if in.Tools != nil && in.Tools.Builtin != nil {
		tools = piTools.Settings(in.Tools.Builtin)
	}
	if slices.Contains(tools, piGrepTool) {
		for _, names := range piSearchPrograms {
			if !slices.ContainsFunc(names, onPath) {
				return nil, fmt.Errorf("the built-in tool search of pi runs %s, which is not on the PATH", names[0])
			}
		}
	}
	for _, server := range in.Servers {
		tools = append(tools, mcpToolPrefix(server.Name)+"*")
	}
	return tools, nil
}

// onPath reports whether the program name is on the PATH.
func onPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// piPrompt returns prompt as the argument of pi after "--". pi attaches
// the file that an argument starting with "@" names, and runs the command
// that a prompt starting with "/" names, so such a prompt gets one leading
// space, which pi passes to the model.
func piPrompt(prompt string) string {
	if strings.HasPrefix(prompt, "/") || strings.HasPrefix(prompt, "@") {
		return " " + prompt
	}
	return prompt
}

// piMCPServer is a server of the mcp.json of an attempt.
type piMCPServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	// Exposure "direct" gives the model each tool of the server as a tool
	// of its own.
	Exposure string `json:"exposure"`
	// Timeout is the time limit for a call, in seconds.
	Timeout int64 `json:"timeout"`
}

// piDeliver is the Deliver of pi: the mcp.json of the agent folder of the
// attempt with servers, each with the secret of the server in the variable
// that its header names, and the MCP support of pi. pi calls each tool of
// the servers without asking anyone. With no server, the attempt loads no
// MCP support, since its command loads no extension.
func piDeliver(servers []Server, files Files) (Delivery, error) {
	if len(servers) == 0 {
		return Delivery{}, nil
	}
	config := make(map[string]piMCPServer, len(servers))
	var delivery Delivery
	for _, server := range servers {
		authEnv, ok := piServerAuthEnv[server.Name]
		if !ok {
			return Delivery{}, fmt.Errorf("pi takes no MCP server %q", server.Name)
		}
		config[server.Name] = piMCPServer{
			URL:      server.URL,
			Headers:  map[string]string{"Authorization": "Bearer ${" + authEnv + "}"},
			Exposure: "direct",
			Timeout:  piCallTimeout(server.CallTimeout),
		}
		delivery.Env = append(delivery.Env, authEnv+"="+server.Secret)
	}
	content, err := json.Marshal(map[string]any{"mcpServers": config})
	if err != nil {
		return Delivery{}, err
	}
	if _, err := files.Private(piMCPFile, content); err != nil {
		return Delivery{}, err
	}
	delivery.Args = []string{"--extension", piMCPExtension}
	return delivery, nil
}

// piCallTimeout returns pi's time limit for one call of a tool of a server
// whose CallTimeout is timeout: timeout rounded up to a second, or
// piCallCeilingSec for none, and at most piMaxCallSec.
func piCallTimeout(timeout time.Duration) int64 {
	if timeout <= 0 {
		return piCallCeilingSec
	}
	return min(int64(math.Ceil(timeout.Seconds())), piMaxCallSec)
}
