// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider droid runs the Factory CLI, droid.
func init() {
	define(CLI{
		Name:       "droid",
		Harness:    droidHarness,
		SkillAgent: &SkillAgent{ID: "droid"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
			},
			Efforts:   []string{"low", "medium", "high", "xhigh"},
			Conflicts: []string{"settings", "trust-folder", "spec-model", "worker-model", "validator-model"},
			Use:       useDroidConnection,
			Environ:   droidEnvironment,
			Files:     droidConfig,
		},
		MCP: &MCP{
			Prefix:      droidToolPrefix,
			MaxToolName: droidMaxToolName,
			Deliver:     droidDeliver,
		},
		Agent: &Driver{
			Preflight:     checkDroidHost,
			Build:         droidCommand,
			Read:          parseDroidStream,
			System:        &SystemInput{File: true},
			Tools:         droidTools,
			Skills:        SkillTools{},
			Turns:         RelayTurns{IsTurn: droidTurnRequest},
			BridgeMissed:  droidBridgeMissed,
			GatewayMissed: droidGatewayMissed,
			ToolCalls:     droidToolCalls,
		},
	})
}

// droidHarness is how harness.run runs droid.
var droidHarness = Invocation{
	Binary: "droid", PrefixArgs: []string{"exec"}, FoldScript: true,
	Prompt: Prompt{Mode: ir.HarnessPromptModeArg},
}

// The droid adapter of Spec 093 "Adapters": an attempt of droid on a model
// connection selects a custom model of the user settings of a new droid
// home, the config directory of the attempt, which holds no login. The
// custom model points at the relay of the attempt and reads the relay
// secret from a variable. Folder trust keeps out the settings of the
// project and of its folders, which rank above the user settings. The CLI
// sends Factory no telemetry, no session, and no request for its feature
// flags.

const (
	// droidHomeEnv names the folder whose .factory folder holds the
	// settings, the login, the MCP servers, and the state of droid.
	droidHomeEnv = "FACTORY_HOME_OVERRIDE"
	// droidKeyringEnv set to 1 makes droid keep its login in its home, not
	// in the keyring of the system, which holds the login of the user.
	droidKeyringEnv = "FACTORY_DISABLE_KEYRING"
	// droidSettingsFile is the user settings file of the droid home.
	droidSettingsFile = ".factory/settings.json"
	// droidModelPrefix starts the ID of a custom model, which no model of
	// Factory takes.
	droidModelPrefix = "custom:"
	// droidModelFlag selects the model of the attempt by its ID.
	droidModelFlag = "model"
	// droidEffortFlag selects the effort level among those of the model.
	droidEffortFlag = "reasoning-effort"
	// droidFolderTrustFlag makes droid load no settings, hook, MCP server,
	// skill, droid, or instruction file of the working directory and the
	// folders above it.
	droidFolderTrustFlag = "require-folder-trust"
	// droidNoTelemetryFlag and droidNoCloudSyncFlag keep the telemetry and
	// the sessions of droid on the host.
	droidNoTelemetryFlag = "no-telemetry"
	droidNoCloudSyncFlag = "no-cloud-sync"
	// droidEffortKey is the step key that becomes the effort level.
	droidEffortKey = "effort"
	// droidAPIEnv names the address of the API of Factory, where droid asks
	// for its feature flags. droid does not document it.
	droidAPIEnv = "FACTORY_API_BASE_URL"
	// droidNoAPI is an address that no connection reaches, so the request
	// of the feature flags never leaves the host.
	droidNoAPI = "http://127.0.0.1:0"
)

// droidProviders are the provider types of a custom model of droid for the
// protocols of the droid consumer (Spec 093 "Choosing the Protocol").
var droidProviders = map[connection.Protocol]string{
	connection.ProtocolAnthropicMessages: "anthropic",
	connection.ProtocolOpenAIResponses:   "openai",
	connection.ProtocolOpenAIChat:        "generic-chat-completion-api",
}

// useDroidConnection sets the options of an attempt of droid on a model
// connection: the model is the custom model of the model ID, its own or an
// inherited llm.model, effort becomes the effort level, no configuration of
// the working directory loads, and no telemetry or session leaves the host.
func useDroidConnection(a *Attempt, model string) {
	if model != "" {
		a.Options[droidModelFlag] = droidModelPrefix + model
	}
	if effort, _ := a.Options[droidEffortKey].(string); effort != "" {
		a.Options[droidEffortFlag] = effort
	}
	delete(a.Options, droidEffortKey)
	for _, flag := range []string{droidFolderTrustFlag, droidNoTelemetryFlag, droidNoCloudSyncFlag} {
		a.Options[flag] = true
	}
}

// droidConfig returns the user settings of the droid home with one custom
// model, the model of options, which sends its requests to the relay at
// baseURL in protocol with the secret of relayKeyEnv as its key. The model
// has the effort level of options as its own, since droid takes a level of
// --reasoning-effort only among the levels of the model. droid expands
// variables in the key only, so the model ID, which a run can set, reaches
// the CLI as written.
func droidConfig(protocol connection.Protocol, baseURL string, options map[string]any) map[string][]byte {
	id, _ := options[droidModelFlag].(string)
	model := map[string]any{
		"id":       id,
		"model":    strings.TrimPrefix(id, droidModelPrefix),
		"provider": droidProviders[protocol],
		"baseUrl":  baseURL,
		"apiKey":   "${" + relayKeyEnv + "}",
	}
	if effort, _ := options[droidEffortFlag].(string); effort != "" {
		model["reasoningEffort"] = effort
	}
	content, _ := json.Marshal(map[string]any{"customModels": []any{model}})
	return map[string][]byte{droidSettingsFile: content}
}

// droidEnvironment returns env with the relay secret as the only credential
// of droid, configDir as its home, and an API of Factory that no request
// reaches. It drops each variable of the environment whose name starts with
// FACTORY_ or DROID_, in any letter case, as Windows reads them:
// FACTORY_API_KEY, the addresses of Factory, and the paths of other settings
// among them can give the CLI another route, credential, or configuration.
// The relay's address is in the settings of configDir.
func droidEnvironment(env []string, _, secret, configDir string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "FACTORY_") || strings.HasPrefix(key, "DROID_") || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, droidHomeEnv+"="+configDir, droidKeyringEnv+"=1", droidAPIEnv+"="+droidNoAPI, relayKeyEnv+"="+secret)
}

// The droid driver of Spec 091, "The provider droid": `droid exec
// --output-format stream-json` reads the prompt from stdin and writes one
// JSON event per line. The adapter's options select the custom model of the
// relay and keep the configuration of the working directory and the network
// of Factory out, as on harness.run. The loopback MCP servers of the attempt
// are servers of the mcp.json of the droid home. The tool bridge also serves
// the skills of the step, which the system text lists.

// droidTools are the built-in tools of droid for each tool of Spec 090.
// The shell tool of droid runs each command that no permission rule
// blocks, and a rule cannot express a pattern of Spec 090, so a step
// cannot turn on shell.
var droidTools = ToolControl{
	"read": {"Read"}, "write": {"Create"}, "edit": {"Edit"}, "search": {"Grep", "Glob", "LS"},
}

const (
	// droidToolSearch is the tool of droid that loads the tools of its MCP
	// servers, which droid offers the model only by name until then.
	droidToolSearch = "ToolSearch"
	// droidServerSelector starts the item of --only-tools that turns on
	// every tool of an MCP server.
	droidServerSelector = "MCP:"
	// droidMCPFile is the file of the droid home that lists the MCP
	// servers.
	droidMCPFile = ".factory/mcp.json"
	// droidMaxToolName is the longest name that droid gives a tool of an
	// MCP server. droid cuts a longer name and ends it with a hash.
	droidMaxToolName = 64
	// droidMaxCallMs is the longest time limit for a call of a tool that
	// droid accepts, in milliseconds: about 24.8 days.
	droidMaxCallMs = math.MaxInt32
)

// droidServerAuthEnv names, for each loopback MCP server that droid takes,
// the variable from which droid reads the secret of the server. A name that
// starts with DAGU_ would not reach the process of an agent step.
var droidServerAuthEnv = map[string]string{BridgeServer: "TOOL_BRIDGE_AUTH", GatewayServer: "MCP_GATEWAY_AUTH"}

// droidHostConfigs returns the settings file of the system that droid reads
// on this OS, the settings of an organization for each user of the host.
// droid ranks them above the settings of the attempt, and no switch of the
// CLI skips them.
func droidHostConfigs() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Library/Application Support/Factory/settings.json"}
	case "linux":
		return []string{"/etc/factory/settings.json"}
	case "windows":
		return []string{`C:\Program Files\Factory\settings.json`}
	}
	return nil
}

// checkDroidHost is the Preflight of droid: it fails a step of droid before
// its CLI starts while the host has a settings file of the system that
// droid reads. Such a file can change the model route, add a hook that runs
// a command, or change the permissions of the tools of the attempt.
func checkDroidHost() error {
	path, err := firstHostConfig(droidHostConfigs())
	if err != nil {
		return fmt.Errorf("agent.run: check the settings of droid on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("agent.run: droid reads %s of the host, which can change the model route, the hooks or the tools of the CLI; a droid step does not run while it exists", path)
	}
	return nil
}

// droidCommand is the Build of droid: the command of an attempt for in, with
// the prompt as its stdin. droid runs the prompt with the adapter's options,
// loads none of the skills of Factory, and runs each tool that it offers
// without asking anyone. It gets the system text as a file, and only the
// tools of droidToolList.
func droidCommand(in Input) (Command, error) {
	args := []string{"exec", "--output-format", "stream-json", "--disable-builtin-skills", "--auto", "high"}
	args = append(args, droidHarness.Flags(in.Attempt.Options)...)
	args = append(args, "--only-tools", strings.Join(droidToolList(in), ","))
	if in.SystemFile != "" {
		args = append(args, "--append-system-prompt-file", in.SystemFile)
	}
	return Command{Args: args, Stdin: strings.NewReader(in.Prompt)}, nil
}

// droidToolList returns the tools of droid that an attempt of in turns on:
// ToolSearch, the built-in tools of the step, and the selector of each
// loopback MCP server with a tool. droid fails before its first model
// request when it cannot list the tools of a selected server, and refuses
// the selector of a server with no tool. ToolSearch reaches no tool beyond
// the list, and droid drops it when the list selects no MCP server.
func droidToolList(in Input) []string {
	tools := []string{droidToolSearch}
	if in.Tools != nil && in.Tools.Builtin != nil {
		tools = append(tools, droidTools.Settings(in.Tools.Builtin)...)
	}
	for _, server := range in.Servers {
		if len(server.Tools) > 0 {
			tools = append(tools, droidServerSelector+server.Name)
		}
	}
	return tools
}

// droidToolPrefix is the Prefix of droid, which names a tool of a server
// <server>__<tool>.
func droidToolPrefix(server string) string {
	return server + "__"
}

// droidMCPServer is a server of the mcp.json of an attempt.
type droidMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	// OAuth is false: the server takes the key of Headers, so droid looks
	// for no OAuth server of it.
	OAuth bool `json:"oauth"`
	// Timeout is the time limit for a call, in milliseconds.
	Timeout int64 `json:"timeout"`
}

// droidDeliver is the Deliver of droid: the mcp.json of the droid home of
// the attempt with servers, each with the secret of the server in the
// variable that its header names. With no server, the home holds no
// mcp.json, so droid has no MCP server.
func droidDeliver(servers []Server, files Files) (Delivery, error) {
	if len(servers) == 0 {
		return Delivery{}, nil
	}
	config := make(map[string]droidMCPServer, len(servers))
	var delivery Delivery
	for _, server := range servers {
		authEnv, ok := droidServerAuthEnv[server.Name]
		if !ok {
			return Delivery{}, fmt.Errorf("droid takes no MCP server %q", server.Name)
		}
		config[server.Name] = droidMCPServer{
			Type:    "http",
			URL:     server.URL,
			Headers: map[string]string{"Authorization": "Bearer ${" + authEnv + "}"},
			Timeout: droidCallTimeout(server.CallTimeout),
		}
		delivery.Env = append(delivery.Env, authEnv+"="+server.Secret)
	}
	content, err := json.Marshal(map[string]any{"mcpServers": config})
	if err != nil {
		return Delivery{}, err
	}
	if _, err := files.Private(droidMCPFile, content); err != nil {
		return Delivery{}, err
	}
	return delivery, nil
}

// droidCallTimeout returns droid's time limit for one call of a tool of a
// server whose CallTimeout is timeout: timeout rounded up to a millisecond,
// and droidMaxCallMs for none or for a longer one.
func droidCallTimeout(timeout time.Duration) int64 {
	if timeout <= 0 {
		return droidMaxCallMs
	}
	return min((timeout + time.Millisecond - 1).Milliseconds(), droidMaxCallMs)
}

// droidTurnRequest is the IsTurn of droid, which marks no request: each
// model request counts as a turn, a compaction of the history and a retry
// of the CLI included.
func droidTurnRequest(http.Header, []byte) bool {
	return true
}

// droidBridgeMissed is the BridgeMissed of droid. droid connects to each
// server of its mcp.json before its first model request, and fails without
// an event when a server of --only-tools lists no tool, so the bridge
// decides: an attempt missed it when the bridge got no request with the
// secret.
func droidBridgeMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// droidGatewayMissed is the GatewayMissed of droid, which the gateway
// decides as the bridge decides droidBridgeMissed.
func droidGatewayMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the MCP gateway"
}

// droidToolCalls is the ToolCalls of droid, whose stream names each call by
// its tool. droid keeps the name of each tool of the bridge and of the MCP
// gateway, whose characters it takes and whose length MaxToolName bounds.
func droidToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}
