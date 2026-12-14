// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider deepseek runs the DeepSeek CLI, dsh, in its headless
// profile. The skills installer has no agent for it.
func init() {
	define(CLI{
		Name: "deepseek",
		Harness: Invocation{
			Binary: "dsh", PrefixArgs: deepseekProfile, FoldScript: true,
			LeadingKeys: deepseekLauncherKeys,
			// The prompt follows "--", so a prompt that starts with "-" is
			// never an option.
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--", Position: ir.HarnessPromptPositionAfterFlags},
		},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolOpenAIChat, connection.ProtocolOpenAIResponses,
				connection.ProtocolAnthropicMessages, connection.ProtocolGeminiGenerateContent,
			},
			Conflicts:    []string{deepseekPatchFlag},
			Use:          useDeepseekConnection,
			RelayOptions: deepseekRelayOptions,
			Environ:      deepseekEnvironment,
			Files:        deepseekConfig,
		},
		MCP: &MCP{
			Prefix:      mcpToolPrefix,
			MaxToolName: deepseekMaxToolName,
			Deliver:     deepseekDeliver,
		},
		Agent: &Driver{
			Build: deepseekCommand,
			Read:  parseDeepseekStream,
			// dsh has a shell, but no allow or deny list of its commands.
			Tools:         deepseekTools,
			Skills:        SkillFiles{Dir: deepseekSkillsDir},
			Turns:         RelayTurns{IsTurn: deepseekTurn},
			BridgeMissed:  deepseekBridgeMissed,
			GatewayMissed: deepseekGatewayMissed,
			ToolCalls:     deepseekToolCalls,
		},
	})
}

// deepseekProfile selects the headless profile of dsh, which runs one
// prompt without a terminal.
var deepseekProfile = []string{"--profile", "headless"}

// deepseekLauncherKeys are the keys of the options of the launcher of dsh,
// which stops reading its options at the first one of the app.
var deepseekLauncherKeys = []string{deepseekPatchFlag, "from_default_profile", "dump_config", "dump_config_schema", "dump_default_config"}

// The deepseek adapter of Spec 093 "Adapters": an attempt of dsh on a model
// connection has the config directory of the attempt as its DSH_HOME, which
// holds no login, settings, or session of the user, and where the CLI keeps
// its own. The patch layer of that folder, which dsh applies over every
// profile, adds the route dagu of the pi-ai package of dsh, which points at
// the relay of the attempt and reads the relay secret from a variable, and
// selects the model of the attempt on it.

// deepseekRow is a row of a patch layer of dsh. It inserts entries into the
// profile, or sets the config of the entry ID, or turns that entry off.
type deepseekRow struct {
	ID       string          `json:"id,omitempty"`
	Insert   []deepseekEntry `json:"insert,omitempty"`
	Config   any             `json:"config,omitempty"`
	Disabled bool            `json:"disabled,omitempty"`
}

// deepseekEntry is an entry of a profile of dsh: a plugin and its config.
type deepseekEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Config any    `json:"config"`
}

// deepseekRoute is the config of a route of the pi-ai package of dsh.
type deepseekRoute struct {
	Provider string `json:"provider"`
	API      string `json:"api"`
	BaseURL  string `json:"baseURL"`
	// APIKeyEnv names the variable that holds the key of the route.
	APIKeyEnv   string              `json:"apiKeyEnv"`
	RetryPolicy deepseekRetryPolicy `json:"retryPolicy"`
	Models      []deepseekModel     `json:"models"`
}

// deepseekRetryPolicy is how often a route sends a failed request again.
type deepseekRetryPolicy struct {
	Mode       string `json:"mode"`
	MaxRetries int    `json:"maxRetries"`
}

// deepseekModel is a model of a route. ReasoningEfforts maps each effort
// level that the model takes to the level that the request names.
type deepseekModel struct {
	ID               string            `json:"id"`
	ReasoningEfforts map[string]string `json:"reasoningEfforts,omitempty"`
}

// deepseekSelection is the config of the default model of the agent of dsh.
type deepseekSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

const (
	// deepseekHomeEnv names the home of dsh, which holds its profiles,
	// sessions, login, and deepseekHomePatch.
	deepseekHomeEnv = "DSH_HOME"
	// deepseekHomePatch is the patch layer of DSH_HOME, which applies over
	// the layer of every profile.
	deepseekHomePatch = "cordis.patch.yml"
	// deepseekKeyEnv holds the key of the DeepSeek provider of dsh, which
	// its web search also sends to DeepSeek.
	deepseekKeyEnv = "DEEPSEEK_API_KEY"
	// deepseekEnvPrefix starts the name of each variable of the DeepSeek
	// provider of dsh, such as DEEPSEEK_BASE_URL.
	deepseekEnvPrefix = "DEEPSEEK_"
	// deepseekPatchFlag adds a patch layer after the layers of the profile,
	// which can add a route or select another model.
	deepseekPatchFlag = "patch"
	// deepseekProvider is the route that points at the relay.
	deepseekProvider = "dagu"
	// deepseekRouteName is the plugin of a route of the pi-ai package.
	deepseekRouteName = "@deepseek-ai/dsh-llm-pi-ai/provider"
	// deepseekModelKey and deepseekEffortKey are the step keys of the model
	// and the effort, which the patch layer selects.
	deepseekModelKey  = "model"
	deepseekEffortKey = "effort"
)

// deepseekAPI is the API of a route of the pi-ai package, and the path that
// the base URL of the route adds to the address of the relay.
type deepseekAPI struct {
	name string
	path string
}

// deepseekAPIs are the APIs of the protocols of the deepseek consumer (Spec
// 093 "Choosing the Protocol"). The package appends the path of each
// operation to the base URL, and the Gemini API names its version there.
var deepseekAPIs = map[connection.Protocol]deepseekAPI{
	connection.ProtocolOpenAIChat:            {name: "openai-completions"},
	connection.ProtocolOpenAIResponses:       {name: "openai-responses"},
	connection.ProtocolAnthropicMessages:     {name: "anthropic-messages"},
	connection.ProtocolGeminiGenerateContent: {name: "google-generative-ai", path: "/v1beta"},
}

// useDeepseekConnection sets the options of an attempt of dsh on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written to the patch layer of the attempt.
func useDeepseekConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool.
		a.Options[deepseekModelKey] = model
	}
}

// deepseekRelayOptions drops the model and the effort from the options of
// the attempt: dsh has no flag for either, and the patch layer of its
// DSH_HOME selects both.
func deepseekRelayOptions(options map[string]any, _ string) {
	delete(options, deepseekModelKey)
	delete(options, deepseekEffortKey)
}

// deepseekConfig returns the patch layer of DSH_HOME: the route dagu, which
// sends the requests of the model of options to the relay at baseURL in
// protocol, with the secret of relayKeyEnv as its key and no retry of its
// own, since a rate-limited attempt fails at once (Spec 091 "Failure
// kinds"), and the model of options as the default model of the agent, with
// the effort of options. dsh evaluates no part of a value of the layer, so
// the model ID reaches the CLI as written.
func deepseekConfig(protocol connection.Protocol, baseURL string, options map[string]any) map[string][]byte {
	api := deepseekAPIs[protocol]
	model := deepseekModel{}
	model.ID, _ = options[deepseekModelKey].(string)
	selection := deepseekSelection{Provider: deepseekProvider, Model: model.ID}
	if effort, _ := options[deepseekEffortKey].(string); effort != "" {
		model.ReasoningEfforts = map[string]string{effort: effort}
		selection.ReasoningEffort = effort
	}
	// JSON is YAML, and a JSON string holds no tag of YAML.
	content, _ := json.Marshal([]deepseekRow{
		{Insert: []deepseekEntry{{ID: "dagu-route", Name: deepseekRouteName, Config: deepseekRoute{
			Provider: deepseekProvider, API: api.name, BaseURL: baseURL + api.path,
			APIKeyEnv: relayKeyEnv, RetryPolicy: deepseekRetryPolicy{Mode: "normal"}, Models: []deepseekModel{model},
		}}}},
		{ID: "agent-default-model", Config: selection},
	})
	return map[string][]byte{deepseekHomePatch: content}
}

// deepseekEnvironment returns env with the relay secret as the only
// credential of dsh. It drops DSH_HOME, which names another login,
// settings, and patch layer, and each variable that starts with DEEPSEEK_,
// such as DEEPSEEK_BASE_URL, in any letter case, as Windows reads them.
// DEEPSEEK_API_KEY stays set and empty: dsh reads a .env file of its
// working directory for each variable that its environment lacks, and its
// web search sends that key to DeepSeek. configDir is the new DSH_HOME.
func deepseekEnvironment(env []string, _, secret, configDir string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == deepseekHomeEnv || key == relayKeyEnv || strings.HasPrefix(key, deepseekEnvPrefix) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, deepseekHomeEnv+"="+configDir, deepseekKeyEnv+"=", relayKeyEnv+"="+secret)
}

// The driver of Spec 091 "The provider deepseek": an attempt runs the
// headless profile with a patch layer of its own, which turns on only the
// tools of the step and loads no instructions or skills of the user or the
// project.

// deepseekFileTools is the config of the file tools of dsh. Each field
// turns one tool on.
type deepseekFileTools struct {
	Read       bool `json:"read"`
	ReadImage  bool `json:"readImage"`
	Write      bool `json:"write"`
	Edit       bool `json:"edit"`
	ApplyPatch bool `json:"applyPatch"`
}

// deepseekSkillRoots is the config of the folders where dsh finds skills.
type deepseekSkillRoots struct {
	// IncludeDefaultRoots adds the skill folders of the user, of DSH_HOME,
	// and of the project.
	IncludeDefaultRoots bool     `json:"includeDefaultRoots"`
	Watch               bool     `json:"watch"`
	CustomSkillDirs     []string `json:"customSkillDirs"`
}

// deepseekMCPClient is the config of the client of one MCP server of dsh.
type deepseekMCPClient struct {
	ServerName string            `json:"serverName"`
	Transport  string            `json:"transport"`
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers"`
	// FailOnStartupError reports a failed connection to the server on
	// stderr. The CLI runs on without the server either way.
	FailOnStartupError bool  `json:"failOnStartupError"`
	ToolCallTimeoutMs  int64 `json:"toolCallTimeoutMs"`
}

const (
	// deepseekAttemptPatch and deepseekMCPPatch are the files of the patch
	// layers of an attempt.
	deepseekAttemptPatch = "dagu.yml"
	deepseekMCPPatch     = "mcp.yml"
	// deepseekSkillsDir is the folder of the agent directory that holds the
	// skills of the step.
	deepseekSkillsDir = "skills"
	// deepseekMCPClientName is the plugin of a client of an MCP server.
	deepseekMCPClientName = "@deepseek-ai/dsh-mcp-client"
	// deepseekMaxCallMs is the longest time limit of a call of an MCP tool
	// that dsh keeps, the longest delay of a timer of Node.js. A longer one
	// ends the call at once.
	deepseekMaxCallMs = math.MaxInt32
	// deepseekMaxToolName is the longest name that dsh gives a tool of an
	// MCP server. dsh cuts a longer name and ends it with a hash.
	deepseekMaxToolName = 64
)

// deepseekTools are the tools of dsh that turn on each built-in tool of
// Spec 090.
var deepseekTools = ToolControl{
	"read": {"read"}, "write": {"write"}, "edit": {"edit"}, "search": {"glob", "grep"},
}

// deepseekOff are the entries of the headless profile that every attempt
// turns off: the request for the title of the session, the instruction
// files of the user and the project, and each tool that no key of Spec 090
// names, among them the shell, the web tools, and the resource tools of the
// MCP servers. The shell of Windows is tool-pwsh.
var deepseekOff = []string{
	"session-title-llm", "agent-instructions",
	"tool-bash", "tool-pwsh", "tool-jobs", "tool-web", "tool-todo", "tool-goal",
	"tool-subagent", "tool-subagent-fork", "tool-subagent-control", "tool-agent-team", "tool-workflow",
	"mcp-resources",
}

// deepseekCommand is the Build of dsh: the headless profile with the patch
// layers of the MCP servers and of the attempt, then the options of the
// headless app, then "-- -", so the CLI reads the prompt from stdin and a
// prompt that starts with "-" is never an option. The launcher of dsh reads
// --patch only before the first option of the app. The CLI asks no one to
// approve a call.
func deepseekCommand(in Input) (Command, error) {
	content, err := json.Marshal(deepseekAttemptRows(in))
	if err != nil {
		return Command{}, err
	}
	patch, err := in.Files.ReadOnly(deepseekAttemptPatch, content)
	if err != nil {
		return Command{}, fmt.Errorf("write the patch layer of the attempt: %w", err)
	}
	return Command{
		Args: slices.Concat(deepseekProfile, in.MCP.Args,
			[]string{"--" + deepseekPatchFlag, patch, "--approval-policy", "never", "--json", "--", "-"}),
		Stdin: strings.NewReader(in.Prompt),
	}, nil
}

// deepseekAttemptRows returns the patch layer of the attempt of in: the
// file tools and the search of the step on, the skill tool on for a step
// with skills, which come only from the agent directory of the attempt, and
// each entry of deepseekOff off.
func deepseekAttemptRows(in Input) []deepseekRow {
	var builtin *ir.BuiltinTools
	if in.Tools != nil {
		builtin = in.Tools.Builtin
	}
	tools := deepseekTools.Settings(builtin)
	skills := deepseekSkillRoots{CustomSkillDirs: []string{}}
	off := slices.Clone(deepseekOff)
	if in.AgentDir != "" {
		skills.CustomSkillDirs = []string{filepath.Join(in.AgentDir, deepseekSkillsDir)}
	} else {
		off = append(off, "tool-skill")
	}
	if !slices.Contains(tools, "glob") {
		off = append(off, "tool-fs-search")
	}
	rows := []deepseekRow{
		{ID: "tool-fs", Config: deepseekFileTools{
			Read: slices.Contains(tools, "read"), Write: slices.Contains(tools, "write"), Edit: slices.Contains(tools, "edit"),
		}},
		{ID: "skill-filesystem", Config: skills},
	}
	for _, id := range off {
		rows = append(rows, deepseekRow{ID: id, Disabled: true})
	}
	return rows
}

// deepseekDeliver is the Deliver of dsh: a patch layer that adds a client
// of each of servers, with the secret of the server in its header, in a
// file that only the user of the CLI can read. dsh runs each call of an MCP
// tool without asking anyone. Its time limit for a call is the CallTimeout
// of the server, or deepseekMaxCallMs for none. With no server, the
// attempt reaches none: its DSH_HOME holds no MCP server.
func deepseekDeliver(servers []Server, files Files) (Delivery, error) {
	if len(servers) == 0 {
		return Delivery{}, nil
	}
	clients := make([]deepseekEntry, 0, len(servers))
	for _, server := range servers {
		clients = append(clients, deepseekEntry{ID: "mcp-" + server.Name, Name: deepseekMCPClientName, Config: deepseekMCPClient{
			ServerName: server.Name, Transport: "streamable-http", URL: server.URL,
			Headers:            map[string]string{"Authorization": "Bearer " + server.Secret},
			FailOnStartupError: true, ToolCallTimeoutMs: deepseekCallTimeout(server.CallTimeout),
		}})
	}
	content, err := json.Marshal([]deepseekRow{{Insert: clients}})
	if err != nil {
		return Delivery{}, err
	}
	path, err := files.ReadOnly(deepseekMCPPatch, content)
	if err != nil {
		return Delivery{}, err
	}
	return Delivery{Args: []string{"--" + deepseekPatchFlag, path}}, nil
}

// deepseekCallTimeout returns the time limit of dsh for one call of a tool
// of a server whose CallTimeout is timeout, in milliseconds rounded up.
func deepseekCallTimeout(timeout time.Duration) int64 {
	ms := (timeout + time.Millisecond - 1).Milliseconds()
	if timeout <= 0 || ms > deepseekMaxCallMs {
		return deepseekMaxCallMs
	}
	return ms
}

// deepseekBridgeMissed is the BridgeMissed of dsh. The CLI connects each
// MCP server when it starts. It reports no server that it cannot reach,
// answers without its tools, and can exit 0. So the bridge decides, whatever
// the outcome: the attempt missed it when it got no request with the secret
// of the attempt.
func deepseekBridgeMissed(_ Transcript, reached bool) string {
	return deepseekMissed("tool bridge", reached)
}

// deepseekGatewayMissed is the GatewayMissed of dsh, which the MCP gateway
// decides as the bridge decides deepseekBridgeMissed.
func deepseekGatewayMissed(_ Transcript, reached bool) string {
	return deepseekMissed("MCP gateway", reached)
}

func deepseekMissed(server string, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the " + server
}
