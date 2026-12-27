// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider copilot runs the GitHub Copilot CLI.
func init() {
	define(CLI{
		Name:       "copilot",
		Harness:    Invocation{Binary: "copilot", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "github-copilot"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
			},
			HostCheck: checkCopilotHost,
			Use:       useCopilotConnection,
			Environ:   copilotEnvironment,
			Config:    copilotProvider,
		},
		MCP: &MCP{
			Prefix: copilotToolPrefix,
			// copilot cuts the name of a tool of an MCP server at 64
			// characters.
			MaxToolName: 64,
			Deliver:     copilotDeliver,
		},
		Agent: &Driver{
			SystemDir:     copilotSystemDir,
			Build:         copilotCommand,
			Read:          parseCopilotStream,
			Watch:         copilotWatch,
			System:        true,
			Tools:         &copilotTools,
			Skills:        SkillTools{},
			Turns:         RelayTurns{IsTurn: copilotTurnRequest},
			BridgeMissed:  copilotBridgeMissed,
			GatewayMissed: copilotGatewayMissed,
			ToolCalls:     streamCalls,
		},
		Sandbox: &Sandbox{
			// copilot -p denies each tool that no option allows.
			Unattended: map[string]any{"allow-all": true},
			Permission: Refusal{"allowall", "yolo", "allowalltools", "allowallpaths", "allowallurls", "allowtool", "allowurl", "assistedapproval"},
			Release:    &copilotRelease,

			NotSignedIn: "No authentication information found.",
			KeyEnv:      "COPILOT_GITHUB_TOKEN",
		},
	})
}

// copilotRelease is the Linux builds of copilot that GitHub publishes, with
// the digests of its release.
var copilotRelease = Release{
	Version: copilotVersion,
	Builds: []Build{
		{
			Arch: "amd64", Libc: LibcGNU, URL: copilotBuildURL + "copilot-linux-x64.tar.gz", Program: "copilot",
			SHA256: "b505a3226876543e5f24a20fe00916b80ece8d349a78e7ab6d37dcb368bddf87",
		},
		{
			Arch: "amd64", Libc: LibcMusl, URL: copilotBuildURL + "copilot-linuxmusl-x64.tar.gz", Program: "copilot",
			SHA256: "e89a2420568d3596f476c25b6093ff9fce313635bb0c38c2be1f82872f4646c3",
		},
		{
			Arch: "arm64", Libc: LibcGNU, URL: copilotBuildURL + "copilot-linux-arm64.tar.gz", Program: "copilot",
			SHA256: "cf54443fc1a324fa72eb1a5a94f22f622252b54bf43af7c9d8e892f155ea6701",
		},
		{
			Arch: "arm64", Libc: LibcMusl, URL: copilotBuildURL + "copilot-linuxmusl-arm64.tar.gz", Program: "copilot",
			SHA256: "0fb981542876c915b352628fdee195b1992b487d8baa4d1435ce792f6c2913ea",
		},
	},
}

const (
	// copilotVersion is the version of copilotRelease.
	copilotVersion = "1.0.129"
	// copilotBuildURL is the address of the files of copilotRelease.
	copilotBuildURL = "https://github.com/github/copilot-cli/releases/download/v" + copilotVersion + "/"
)

// The copilot adapter of Spec 093 "Adapters": an attempt of copilot on a
// model connection runs offline, with the relay of the attempt as its only
// model provider, in a COPILOT_HOME of its own that holds no login and no
// config.

const (
	// copilotHomeEnv names the folder of the config, the login and the
	// state of the CLI.
	copilotHomeEnv = "COPILOT_HOME"
	// copilotCacheHomeEnv names the cache of the CLI, which holds the
	// unpacked program of each version that runs, and no login or config.
	// The attempts share it, as a new cache unpacks the program again.
	copilotCacheHomeEnv = "COPILOT_CACHE_HOME"
	// copilotEffortFlag sets the reasoning effort of the model.
	copilotEffortFlag = "reasoning-effort"
)

// copilotSettings are the variables of every attempt on a connection beyond
// its home, its provider and its key. Offline, the CLI reads no GitHub
// login and connects to nothing but its model provider and its MCP
// servers. With no update, it runs the version that started, and no newer
// one that the cache holds.
var copilotSettings = []string{"COPILOT_OFFLINE=true", "COPILOT_AUTO_UPDATE=false"}

// copilotProviders are the variables of the provider of the CLI for each
// protocol of the copilot consumer (Spec 093 "Choosing the Protocol"). The
// CLI adds the path of each operation of the protocol to the base URL. The
// CLI calls these variables legacy, but its providers.json takes a key only
// as plain text or from a shell command that it runs before each request,
// and ignores COPILOT_PROVIDER_API_KEY once the file names a provider.
var copilotProviders = map[connection.Protocol][]string{
	connection.ProtocolAnthropicMessages: {"COPILOT_PROVIDER_TYPE=anthropic"},
	connection.ProtocolOpenAIResponses:   {"COPILOT_PROVIDER_TYPE=openai", "COPILOT_PROVIDER_WIRE_API=responses"},
	connection.ProtocolOpenAIChat:        {"COPILOT_PROVIDER_TYPE=openai", "COPILOT_PROVIDER_WIRE_API=completions"},
}

// useCopilotConnection sets the options of an attempt of copilot on route:
// the model ID passes as written, and the effort level becomes the
// reasoning effort.
func useCopilotConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options["model"] = route.Model
	}
	if route.Effort != "" {
		a.Options[copilotEffortFlag] = route.Effort
	}
}

// copilotProvider returns the provider of the CLI that sends the requests
// of the protocol of route to its relay. The CLI uses it in place of any
// provider of a config file.
func copilotProvider(route Route) []string {
	return append([]string{"COPILOT_PROVIDER_BASE_URL=" + route.BaseURL}, copilotProviders[route.Protocol]...)
}

// copilotSystemDir is the folder of the managed settings of the system that
// copilot reads on Linux.
const copilotSystemDir = "/etc/github-copilot"

// checkCopilotHost is the HostCheck of copilot: copilot ranks the managed
// settings of the host above every other setting, and they can change the
// model, the tools, the MCP servers or the hooks of the CLI.
func checkCopilotHost() error {
	path, err := copilotHostConfig()
	if err != nil {
		return fmt.Errorf("check the managed settings of copilot on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("copilot reads %s of the host, which can change the model route, the tools or the MCP servers of the CLI; a copilot step on a model connection does not run while it exists", path)
	}
	return nil
}

// copilotEnvironment returns env with the relay secret as the only
// credential of copilot, home as its COPILOT_HOME, and the CLI offline. It
// drops each variable of the environment whose name starts with COPILOT_
// or GITHUB_COPILOT_, in any letter case, as Windows reads them, but the
// cache: COPILOT_PROVIDERS_CONFIG, COPILOT_PROVIDER_BEARER_TOKEN and
// COPILOT_GITHUB_TOKEN among them can give the CLI another route or
// credential, COPILOT_ALLOW_ALL and COPILOT_SKILLS_DIRS another permission
// or skill, and the GITHUB_COPILOT_PROMPT_MODE_ variables load the hooks,
// MCP servers and extensions of the working directory. The relay's address
// is in the CLI's provider.
func copilotEnvironment(env []string, _ Route, secret, home string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if (strings.HasPrefix(key, "COPILOT_") && key != copilotCacheHomeEnv) || strings.HasPrefix(key, "GITHUB_COPILOT_") {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	out = append(out, copilotSettings...)
	return append(out, copilotHomeEnv+"="+home, "COPILOT_PROVIDER_API_KEY="+secret)
}

// The copilot driver of Spec 091, "The provider copilot": the CLI reads the
// prompt from stdin and writes one JSON event per line. --available-tools
// names every tool that the model gets: the built-in tools of the step and
// the tools of the loopback MCP servers of the attempt. The tool bridge also
// serves the skills of the step, which the system text lists.

// copilotTools are the tools of the CLI for each built-in tool of Spec 090.
// The CLI gives some models, such as gpt-5, apply_patch in place of create
// and edit, so write and edit turn on only together. The CLI runs a command
// that it holds to be read-only without any rule, so it cannot keep the
// shell patterns of a step, and gives no shell.
var copilotTools = ToolControl{
	Builtin: map[string][]string{
		"read":   {"view"},
		"write":  {"create", copilotPatchTool},
		"edit":   {"edit", copilotPatchTool},
		"search": {"grep", "glob"},
	},
}

const (
	// copilotPatchTool writes and edits files for a model that gets it.
	copilotPatchTool = "apply_patch"
	// copilotWriteRule lets the CLI run each of its tools that writes a
	// file without asking anyone.
	copilotWriteRule = "write"
	// copilotAgentName is the custom agent of an attempt with a system
	// text, and copilotAgentFile its file in COPILOT_HOME, where the CLI
	// finds it before any agent of the working directory.
	copilotAgentName = "dagu"
	copilotAgentFile = "agents/" + copilotAgentName + ".agent.md"
	// copilotUsageFile is the file of the private folder of an attempt
	// where the CLI writes the token usage of its session.
	copilotUsageFile = "usage.json"
	// copilotToolCacheEnv turns the snapshots of the tools of MCP servers
	// in the cache of the CLI on and off.
	copilotToolCacheEnv = "COPILOT_MCP_TOOL_CACHE"
	// copilotCompaction is the X-Interaction-Type of a model request with
	// which the CLI compacts its history.
	copilotCompaction = "conversation-compaction"
)

// copilotCommand is the Command of copilot: the command of an attempt for
// in, with the prompt as its stdin. With no -p, the CLI reads the prompt
// from stdin to its end, so a prompt that starts with "-" is never an
// option. The system text is the instructions of a custom agent in the
// COPILOT_HOME of the attempt, which the CLI adds to its system message.
// The CLI loads no instruction file, such as AGENTS.md, and writes the
// token usage of the session to a file of the private folder.
func copilotCommand(in Input) (Command, error) {
	usage := &UsageFile{Path: filepath.Join(in.ConfigDir, copilotUsageFile), Decode: copilotUsage}
	args := append(slices.Clone(in.Args), "--output-format", "json", "--no-custom-instructions")
	if in.Model != "" {
		args = append(args, "--model="+in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--"+copilotEffortFlag+"="+in.Effort)
	}
	args = append(args, "--usage-output-file", usage.Path)
	args = append(args, copilotToolArgs(in.Tools, in.Servers)...)
	args = append(args, in.MCP.Args...)
	if in.System != "" {
		if _, err := in.Files.Private(copilotAgentFile, copilotAgent(in.System)); err != nil {
			return Command{}, err
		}
		args = append(args, "--agent="+copilotAgentName)
	}
	return Command{Args: args, Stdin: []byte(in.Prompt), Usage: usage}, nil
}

// copilotToolArgs returns --available-tools with the built-in tools of
// tools and the tools of servers, the only tools that the model gets, and
// the rule that lets the CLI write files when tools turn write and edit on.
// An empty list gives the model no tool.
func copilotToolArgs(tools *ir.AgentCLIConfig, servers []Server) []string {
	var builtin *ir.BuiltinTools
	if tools != nil {
		builtin = tools.Builtin
	}
	names := copilotTools.Settings(builtin)
	for _, server := range servers {
		for _, tool := range server.Tools {
			names = append(names, copilotToolPrefix(server.Name)+tool)
		}
	}
	args := []string{"--available-tools=" + strings.Join(names, ",")}
	if builtin != nil && (builtin.Write || builtin.Edit) {
		args = append(args, "--allow-tool="+copilotWriteRule)
	}
	return args
}

// copilotAgent returns the file of the custom agent whose instructions are
// system. The CLI reads the text after the front matter as written.
func copilotAgent(system string) []byte {
	return []byte("---\nname: " + copilotAgentName + "\ndescription: The agent of a Dagu step\n---\n" + system)
}

// copilotToolPrefix is the Prefix of copilot, which names a tool of a server
// <server>-<tool>.
func copilotToolPrefix(server string) string {
	return server + "-"
}

// copilotMCPServer is a server of the MCP config of an attempt.
type copilotMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	// Timeout is the time limit of the CLI, in milliseconds, for the list
	// of the tools of the server and for each call of one.
	Timeout int64 `json:"timeout"`
}

// copilotCallCeiling is the time limit of the CLI, in milliseconds, for one
// call of a tool of a loopback MCP server with no CallTimeout or a longer
// one: about 24.8 days. The CLI takes a limit as long as a year as none and
// ends the call after 3 minutes.
const copilotCallCeiling = math.MaxInt32

// copilotDeliver is the Deliver of copilot: it writes the MCP config of an
// attempt with servers, and returns the arguments that make them the only
// MCP servers of the CLI, with no built-in one. The CLI runs each call of a
// tool of the servers and asks no one. Its time limit for a call is the
// CallTimeout of the server up to copilotCallCeiling, or copilotCallCeiling
// for none. A header carries a secret of the attempt, so the config goes to
// its file and nowhere else. The CLI keeps no snapshot of the tools of the
// servers in its shared cache, where each attempt would add a file.
func copilotDeliver(servers []Server, files Files) (Delivery, error) {
	delivery := Delivery{Args: []string{"--disable-builtin-mcps"}}
	if len(servers) == 0 {
		return delivery, nil
	}
	config := make(map[string]copilotMCPServer, len(servers))
	for _, server := range servers {
		limit := int64(copilotCallCeiling)
		if server.CallTimeout > 0 {
			limit = min(server.CallTimeout.Milliseconds(), copilotCallCeiling)
		}
		config[server.Name] = copilotMCPServer{
			Type:    "http",
			URL:     server.URL,
			Headers: map[string]string{"Authorization": "Bearer " + server.Secret},
			Timeout: limit,
		}
		delivery.Args = append(delivery.Args, "--allow-tool="+server.Name)
	}
	content, err := json.Marshal(map[string]any{"mcpServers": config})
	if err != nil {
		return Delivery{}, err
	}
	path, err := files.ReadOnly("mcp-config.json", content)
	if err != nil {
		return Delivery{}, err
	}
	delivery.Args = append(delivery.Args, "--additional-mcp-config", "@"+path)
	delivery.Env = []string{copilotToolCacheEnv + "=false"}
	return delivery, nil
}

// copilotTurnRequest is the IsTurn of copilot. The CLI marks a model
// request that compacts its history in the header X-Interaction-Type.
// Every other request counts as a turn, one with a value that Dagu does not
// know included, so no request escapes the limit.
func copilotTurnRequest(header http.Header, _ []byte) bool {
	return header.Get("X-Interaction-Type") != copilotCompaction
}
