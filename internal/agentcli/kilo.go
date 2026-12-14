// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider kilo runs the Kilo Code CLI.
func init() {
	define(CLI{
		Name:       "kilo",
		Harness:    kiloHarness,
		SkillAgent: &SkillAgent{ID: "kilo"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses,
				connection.ProtocolGeminiGenerateContent, connection.ProtocolOpenAIChat,
			},
			Conflicts:    []string{"attach", "cloud-fork"},
			Use:          useKiloConnection,
			RelayOptions: kiloRelayOptions,
			Environ:      kiloEnvironment,
			Config:       kiloConfig,
		},
		MCP: &MCP{
			Prefix: kiloToolPrefix,
			// kilo sends a tool name of any length to the model, and the
			// Anthropic and OpenAI APIs take at most 64 characters.
			MaxToolName: 64,
			Deliver:     kiloDeliver,
		},
		Agent: &Driver{
			Build:         kiloCommand,
			Read:          parseKiloStream,
			Preflight:     checkKiloHost,
			System:        &SystemInput{},
			Tools:         kiloTools,
			Skills:        SkillTools{},
			Turns:         RelayTurns{IsTurn: kiloTurnRequest},
			BridgeMissed:  kiloBridgeMissed,
			GatewayMissed: kiloGatewayMissed,
			ToolCalls:     kiloToolCalls,
		},
	})
}

// kiloHarness is how harness.run runs kilo. The CLI quotes a prompt
// argument that holds a space, and takes one that starts with "-" as an
// option, but takes an argument after "--" as written.
var kiloHarness = Invocation{
	Binary: "kilo", PrefixArgs: []string{"run"},
	Prompt:   Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--", Position: ir.HarnessPromptPositionAfterFlags},
	Defaults: map[string]any{"auto": true},
}

// The kilo adapter of Spec 093 "Adapters": an attempt of kilo on a model
// connection uses the provider dagu of its config as its only provider. The
// provider points at the relay of the attempt and reads the relay secret
// from a variable. The CLI reaches no service of its vendor, and its
// config, data, state and cache homes are a folder of the attempt that
// holds no login and no config.

const (
	// kiloProvider is the provider of the CLI's config that points at the
	// relay.
	kiloProvider = "dagu"
	// kiloConfigContentEnv holds a config of kilo, which it merges after its
	// other configs.
	kiloConfigContentEnv = "KILO_CONFIG_CONTENT"
	// kiloPermissionEnv holds permission rules of kilo, which change no
	// route or credential, so the step's value stays.
	kiloPermissionEnv = "KILO_PERMISSION"
	// kiloModelFlag is the option of the model.
	kiloModelFlag = "model"
	// kiloVariantFlag selects a variant of the model, which the adapter's
	// config defines for the effort of the step.
	kiloVariantFlag = "variant"
	// kiloEffortKey is the step key that becomes the variant.
	kiloEffortKey = "effort"
)

// kiloHomeEnvs name the folders where kilo reads its global config and
// keeps its login, its sessions and its cache. Each holds a kilo folder of
// its own.
var kiloHomeEnvs = []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"}

// kiloAdapterSwitches keep kilo from loading the config of the project,
// sending telemetry, fetching its model catalog and checking for an
// update. The legacy rules, MCP servers and modes of the project still
// load.
var kiloAdapterSwitches = []string{
	"KILO_DISABLE_PROJECT_CONFIG=1",
	"KILO_TELEMETRY_LEVEL=off",
	"KILO_DISABLE_MODELS_FETCH=1",
	"KILO_DISABLE_AUTOUPDATE=1",
}

// kiloPackage is the AI SDK package of kilo that speaks a protocol, the path
// that the package appends its operations to, and the options of the
// package that set the reasoning effort of the model to a level.
type kiloPackage struct {
	npm    string
	path   string
	effort func(level string) kiloObject
}

// kiloPackages are the packages of the protocols of the kilo consumer
// (Spec 093 "Choosing the Protocol").
var kiloPackages = map[connection.Protocol]kiloPackage{
	connection.ProtocolAnthropicMessages: {npm: "@ai-sdk/anthropic", path: "/v1", effort: func(level string) kiloObject {
		return kiloObject{{key: "effort", value: level}}
	}},
	connection.ProtocolOpenAIResponses: {npm: "@ai-sdk/openai", effort: kiloReasoningEffort},
	connection.ProtocolGeminiGenerateContent: {npm: "@ai-sdk/google", path: "/v1beta", effort: func(level string) kiloObject {
		return kiloObject{{key: "thinkingConfig", value: kiloObject{{key: "thinkingLevel", value: level}}}}
	}},
	connection.ProtocolOpenAIChat: {npm: "@ai-sdk/openai-compatible", effort: kiloReasoningEffort},
}

// kiloReasoningEffort is the effort option of the OpenAI packages.
func kiloReasoningEffort(level string) kiloObject {
	return kiloObject{{key: "reasoningEffort", value: level}}
}

// useKiloConnection sets the options of an attempt of kilo on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written, and effort becomes the variant.
func useKiloConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options[kiloModelFlag] = model
	}
	if effort, _ := a.Options[kiloEffortKey].(string); effort != "" {
		a.Options[kiloVariantFlag] = effort
	}
	delete(a.Options, kiloEffortKey)
}

// kiloRelayOptions makes the model of options a model of the provider dagu,
// which points at the relay.
func kiloRelayOptions(options map[string]any, _ string) {
	if model, _ := options[kiloModelFlag].(string); model != "" {
		options[kiloModelFlag] = kiloProvider + "/" + model
	}
}

// kiloConfig returns the config of kilo whose only provider, dagu, sends the
// requests of the model of options to the relay at baseURL in protocol,
// with the secret of relayKeyEnv as its key. The variant of options is a
// variant of the model that sets the effort option of the package of
// protocol, since kilo passes over a variant that it does not know. The
// model ID and the variant reach the CLI as written.
func kiloConfig(protocol connection.Protocol, baseURL string, options map[string]any) []string {
	pkg := kiloPackages[protocol]
	var models kiloObject
	if model, _ := options[kiloModelFlag].(string); model != "" {
		var settings kiloObject
		if variant, _ := options[kiloVariantFlag].(string); variant != "" {
			settings = kiloObject{{key: "variants", value: kiloObject{{key: variant, value: pkg.effort(variant)}}}}
		}
		models = kiloObject{{key: model, value: settings}}
	}
	content, _ := json.Marshal(map[string]any{
		"enabled_providers": []string{kiloProvider},
		"provider": map[string]any{kiloProvider: map[string]any{
			"npm": pkg.npm,
			"options": map[string]any{
				"baseURL": baseURL + pkg.path,
				"apiKey":  "{env:" + relayKeyEnv + "}",
			},
			"models": models,
		}},
	})
	return []string{kiloConfigContentEnv + "=" + string(content)}
}

// kiloEnvironment returns env with the relay secret as the only credential
// of kilo, and home as its config, data, state and cache homes. It drops
// each variable of the environment whose name starts with KILO_, in any
// letter case, as Windows reads them, but the permission rules: KILO_CONFIG,
// KILO_CONFIG_DIR and KILO_CONFIG_CONTENT among them can give the CLI
// another route or credential. The relay's address is in the CLI's config.
func kiloEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+len(kiloHomeEnvs)+len(kiloAdapterSwitches)+3)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if (strings.HasPrefix(key, "KILO_") && key != kiloPermissionEnv) || key == relayKeyEnv || slices.Contains(kiloHomeEnvs, key) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	for _, name := range kiloHomeEnvs {
		out = append(out, name+"="+home)
	}
	out = append(out, kiloAdapterSwitches...)
	return append(out, relayKeyEnv+"="+secret)
}

// kiloObject is a JSON object of the config of kilo, with its members in
// order. kilo replaces {env:...} and {file:...} anywhere in the text of its
// config, so the braces of each key and string value are escaped, which
// JSON then reads as braces: the CLI takes the text as written.
type kiloObject []kiloMember

// kiloMember is a member of a kiloObject. A value that is a string or a
// kiloObject passes as written.
type kiloMember struct {
	key   string
	value any
}

// kiloBraces escapes the braces of a JSON string.
var kiloBraces = strings.NewReplacer("{", `\u007b`, "}", `\u007d`)

// set returns o with the member key at its end, in place of an earlier
// member of the same key.
func (o kiloObject) set(key string, value any) kiloObject {
	o = slices.DeleteFunc(o, func(m kiloMember) bool { return m.key == key })
	return append(o, kiloMember{key: key, value: value})
}

// MarshalJSON implements json.Marshaler.
func (o kiloObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, member := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(kiloString(member.key))
		b.WriteByte(':')
		if text, ok := member.value.(string); ok {
			b.Write(kiloString(text))
			continue
		}
		data, err := json.Marshal(member.value)
		if err != nil {
			return nil, err
		}
		b.Write(data)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// kiloString returns text as a JSON string with its braces escaped.
func kiloString(text string) []byte {
	data, _ := json.Marshal(text)
	return []byte(kiloBraces.Replace(string(data)))
}

// The kilo driver of Spec 091, "The provider kilo": `kilo run --format json`
// writes one JSON event per line. The agent of each attempt is the agent
// dagu of a config file of the attempt, which holds the system text, the
// permission rules of the tools and the loopback MCP servers. The tool
// bridge also serves the skills of the step, which the system text lists.

const (
	// kiloConfigEnv names a config file of kilo, which ranks above its
	// global config and below KILO_CONFIG_CONTENT.
	kiloConfigEnv = "KILO_CONFIG"
	// kiloAgent is the agent of the CLI's config that runs an attempt.
	kiloAgent = "dagu"
	// kiloShellTool is the shell tool of the CLI, which the shell patterns
	// of a step allow and deny.
	kiloShellTool = "bash"
	// kiloReadTool is the tool of the CLI that reads a file.
	kiloReadTool = "read"
)

// kiloTools are the permissions of the CLI that turn on each tool of Spec
// 090. The permission edit governs the tools edit, write and apply_patch.
var kiloTools = ToolControl{
	"read": {kiloReadTool}, "write": {"edit"}, "edit": {"edit"}, "search": {"grep", "glob"}, "shell": {kiloShellTool},
}

// kiloServer is how the CLI takes a loopback MCP server: its name in the
// config, and the variable that holds its secret. A variable that starts
// with DAGU_ would not reach the process of an agent step.
type kiloServer struct {
	name    string
	authEnv string
}

// kiloServers are the loopback MCP servers that the CLI takes, by their
// names in Server. kilo names a tool <server>_<tool>, so the name of the
// gateway in the config is dagu-gateway: no tool of the bridge, dagu_<name>,
// can take the name of a tool of the gateway.
var kiloServers = map[string]kiloServer{
	BridgeServer:  {name: "dagu", authEnv: "TOOL_BRIDGE_AUTH"},
	GatewayServer: {name: "dagu-gateway", authEnv: "MCP_GATEWAY_AUTH"},
}

// kiloCallCeilingMs is the longest time limit in milliseconds of one call
// of a tool of an MCP server that the CLI keeps: the longest timer of its
// runtime. A longer one would end the call at once.
const kiloCallCeilingMs = math.MaxInt32

// kiloToolPrefix is the Prefix of kilo.
func kiloToolPrefix(server string) string {
	return kiloServers[server].name + "_"
}

// kiloDeliver is the Deliver of kilo: the secret of each of servers in the
// variable from which the config file of the attempt reads it. The config
// file names the servers.
func kiloDeliver(servers []Server, _ Files) (Delivery, error) {
	var delivery Delivery
	for _, server := range servers {
		known, ok := kiloServers[server.Name]
		if !ok {
			return Delivery{}, fmt.Errorf("kilo takes no MCP server %q", server.Name)
		}
		delivery.Env = append(delivery.Env, known.authEnv+"="+server.Secret)
	}
	return delivery, nil
}

// kiloHostConfigs returns the managed config folder of the system that kilo
// reads on this OS, and the files of its managed preferences on macOS. kilo
// loads them after every other config, so they rank above the configs of
// the attempt, and no switch of the CLI skips them.
func kiloHostConfigs() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Library/Application Support/kilo",
			"/Library/Managed Preferences/ai.opencode.managed.plist",
			"/Library/Managed Preferences/*/ai.opencode.managed.plist",
		}
	case "windows":
		return []string{filepath.Join(cmp.Or(os.Getenv("ProgramData"), `C:\ProgramData`), "kilo")}
	}
	return []string{"/etc/kilo"}
}

// checkKiloHost is the Preflight of kilo: it fails a step of kilo before its
// CLI starts while the host has a managed config that kilo reads. Such a
// config can change the model route, add an MCP server, or allow a tool to
// the agent of the attempt.
func checkKiloHost() error {
	path, err := firstHostConfig(kiloHostConfigs())
	if err != nil {
		return fmt.Errorf("agent.run: check the managed config of kilo on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("agent.run: kilo reads %s of the host, which can change the model route, the tools or the MCP servers of the CLI; a kilo step does not run while it exists", path)
	}
	return nil
}

// kiloAgentConfig is the config file of an attempt.
type kiloAgentConfig struct {
	// Snapshot false keeps the CLI from copying the working directory to
	// its data home.
	Snapshot bool       `json:"snapshot"`
	Agent    kiloObject `json:"agent"`
	MCP      kiloObject `json:"mcp,omitempty"`
}

// kiloAgentSpec is an agent of the config. Disable removes an agent of the
// CLI.
type kiloAgentSpec struct {
	Disable bool   `json:"disable,omitempty"`
	Mode    string `json:"mode,omitempty"`
	// Prompt, a kiloString, replaces the prompt that the CLI keeps for the
	// provider of the model.
	Prompt     json.RawMessage `json:"prompt,omitempty"`
	Permission kiloObject      `json:"permission,omitempty"`
}

// kiloMCPServer is a remote MCP server of the config. The CLI reads the
// variable of {env:...} in a header, and looks for no OAuth server.
type kiloMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	OAuth   bool              `json:"oauth"`
	Timeout int64             `json:"timeout"`
	Headers map[string]string `json:"headers"`
}

// The actions of a permission rule of kilo.
const (
	kiloAllow = "allow"
	kiloDeny  = "deny"
)

// kiloCommand is the Command of kilo: the command of an attempt for in. The
// CLI runs the prompt with the agent dagu of the config file of the
// attempt, and the model and the variant of the adapter. It gets no --auto,
// so a call that it would ask a person about fails the attempt unless the
// agent's rules decide it. The prompt follows "--", so the CLI takes it as
// written, and stdin is empty. The config file holds no secret. The empty
// config folder of the attempt is the home of the CLI, which it reads from
// HOME and, on Windows, from USERPROFILE, so it finds no config, rule or
// skill of the user, and KILO_DISABLE_CLAUDE_CODE keeps it from loading
// those of Claude Code.
func kiloCommand(in Input) (Command, error) {
	agent := kiloAgentSpec{Mode: "primary", Permission: kiloPermission(in.Tools, in.Servers)}
	if in.System != "" {
		agent.Prompt = kiloString(in.System)
	}
	content, err := json.Marshal(kiloAgentConfig{
		// The agent title would ask the model for a title of the session.
		Agent: kiloObject{{key: "title", value: kiloAgentSpec{Disable: true}}, {key: kiloAgent, value: agent}},
		MCP:   kiloMCPServers(in.Servers),
	})
	if err != nil {
		return Command{}, err
	}
	path, err := in.Files.ReadOnly("kilo.json", content)
	if err != nil {
		return Command{}, err
	}
	args := []string{"run", "--pure", "--format", "json", "--agent", kiloAgent}
	for _, flag := range []string{kiloModelFlag, kiloVariantFlag} {
		if value, _ := in.Attempt.Options[flag].(string); value != "" {
			args = append(args, "--"+flag, value)
		}
	}
	return Command{
		Args: append(args, "--", in.Prompt),
		Env: []string{
			kiloConfigEnv + "=" + path,
			"HOME=" + in.ConfigDir, "USERPROFILE=" + in.ConfigDir,
			"KILO_DISABLE_CLAUDE_CODE=1",
		},
	}, nil
}

// kiloPermission returns the permission rules of the agent of an attempt
// with the tool keys tools and the loopback MCP servers servers. kilo takes
// the last rule that matches a call. Each tool is denied, which removes it
// from the tools of the model, but the tools of the servers and the
// built-in tools of the step. A call that kilo would ask a person about is
// denied: a path outside the working directory, a read of a .env file, and
// the third identical call of one answer.
func kiloPermission(tools *ir.AgentCLIConfig, servers []Server) kiloObject {
	// kilo applies no rule "*" to a path outside the working directory.
	rules := kiloObject{{key: "*", value: kiloDeny}, {key: "external_directory", value: kiloDeny}}
	for _, server := range servers {
		rules = rules.set(kiloToolPrefix(server.Name)+"*", kiloAllow)
	}
	if tools == nil || tools.Builtin == nil {
		return rules
	}
	for _, setting := range kiloTools.Settings(tools.Builtin) {
		switch setting {
		case kiloShellTool:
			rules = rules.set(setting, kiloShellRules(tools.Builtin.Shell))
		case kiloReadTool:
			// kilo asks before it reads a .env file that a rule "*" allows.
			rules = rules.set(setting, kiloObject{
				{key: "*", value: kiloAllow}, {key: "*.env", value: kiloDeny}, {key: "*.env.*", value: kiloDeny},
				{key: "*.env.example", value: kiloAllow},
			})
		default:
			rules = rules.set(setting, kiloAllow)
		}
	}
	return rules
}

// kiloShellRules returns the rules of the shell tool for shell: a command
// runs when an allow pattern matches it and no deny pattern does.
func kiloShellRules(shell *ir.BuiltinShell) kiloObject {
	var rules kiloObject
	for _, pattern := range shell.Allow {
		rules = rules.set(pattern, kiloAllow)
	}
	for _, pattern := range shell.Deny {
		rules = rules.set(pattern, kiloDeny)
	}
	return rules
}

// kiloMCPServers returns the MCP servers of the config for servers, or nil
// for none.
func kiloMCPServers(servers []Server) kiloObject {
	var config kiloObject
	for _, server := range servers {
		known := kiloServers[server.Name]
		config = append(config, kiloMember{key: known.name, value: kiloMCPServer{
			Type: "remote", URL: server.URL, Timeout: kiloCallTimeout(server.CallTimeout),
			Headers: map[string]string{"Authorization": "Bearer {env:" + known.authEnv + "}"},
		}})
	}
	return config
}

// kiloCallTimeout returns the time limit of kilo in milliseconds for one
// call of a tool of a server whose CallTimeout is timeout: timeout rounded
// up to a millisecond, or kiloCallCeilingMs for none, and at most
// kiloCallCeilingMs.
func kiloCallTimeout(timeout time.Duration) int64 {
	if timeout <= 0 {
		return kiloCallCeilingMs
	}
	return min(int64(math.Ceil(float64(timeout)/float64(time.Millisecond))), kiloCallCeilingMs)
}
