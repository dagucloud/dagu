// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"cmp"
	"encoding/json"
	"errors"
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

// The provider opencode runs the opencode CLI. harness.run can run it as the
// managed server of its execution host instead.
func init() {
	define(CLI{
		Name:       "opencode",
		Harness:    openCodeHarness,
		SkillAgent: &SkillAgent{ID: "opencode"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat},
			Conflicts: []string{"server"},
			HostCheck: checkOpenCodeHost,
			Use:       useOpenCodeConnection,
			Environ:   openCodeEnvironment,
			Config:    openCodeConfig,
		},
		MCP: &MCP{
			Prefix: openCodeToolPrefix,
			// opencode passes a tool name of any length to the model.
			MaxToolName: math.MaxInt,
			Deliver:     openCodeDeliver,
		},
		Agent: &Driver{
			Build:  openCodeCommand,
			Read:   parseOpenCodeStream,
			System: true,
			Tools:  &openCodeTools,
			Skills: SkillTools{},
			// The step limit of the CLI ends a run with no sign in its
			// stream, so the relay keeps the limit.
			Turns: RelayTurns{IsTurn: openCodeTurnRequest},
			// A server that the CLI cannot reach leaves no event and no exit
			// code. Its stream lists each call once the agent ends, a call
			// that the CLI refused included.
			BridgeMissed:  bridgeUnreached,
			GatewayMissed: gatewayUnreached,
			ToolCalls:     streamCalls,
			SystemDir:     openCodeSystemDir,
		},
		Sandbox: &Sandbox{
			Unattended: map[string]any{"auto": true},
			Permission: Refusal{"auto"},
			Release:    &openCodeRelease,
		},
	})
}

// openCodeRelease is the Linux builds of opencode that Anomaly publishes,
// with the digests of its release. The baseline builds run on every x86-64
// CPU.
var openCodeRelease = Release{
	Version: openCodeVersion,
	Builds: []Build{
		{
			Arch: "amd64", Libc: LibcGNU, URL: openCodeBuildURL + "opencode-linux-x64-baseline.tar.gz", Program: "opencode",
			SHA256: "528ca8f31e1260ac12e3a1898227637fec5254fd0286f0b56dbe740b8ba87217",
		},
		{
			Arch: "amd64", Libc: LibcMusl, URL: openCodeBuildURL + "opencode-linux-x64-baseline-musl.tar.gz", Program: "opencode",
			SHA256: "18c3cc58bf2b81da9722d435e7af45609d194b3a504dc2cbf5806785176451a6",
		},
		{
			Arch: "arm64", Libc: LibcGNU, URL: openCodeBuildURL + "opencode-linux-arm64.tar.gz", Program: "opencode",
			SHA256: "0dfa90d9c80b232d017b6d14432306e47ed491eb9e99efdf2a8c2b4e261ee184",
		},
		{
			Arch: "arm64", Libc: LibcMusl, URL: openCodeBuildURL + "opencode-linux-arm64-musl.tar.gz", Program: "opencode",
			SHA256: "5395ecbc685f6ead39d783c8fbb9cbdd0fbbd09b6435283e1ca7cb15f96074cc",
		},
	},
}

const (
	// openCodeVersion is the version of openCodeRelease.
	openCodeVersion = "2.6.7"
	// openCodeBuildURL is the address of the files of openCodeRelease.
	openCodeBuildURL = "https://github.com/anomalyco/opencode/releases/download/v" + openCodeVersion + "/"
)

// openCodeHarness is how harness.run runs opencode.
var openCodeHarness = Invocation{
	Binary: "opencode", PrefixArgs: []string{"run"},
	Prompt:      Prompt{Mode: ir.HarnessPromptModeArg},
	Managed:     openCodeManaged,
	ManagedKeys: openCodeServerKeys,
}

// ManagedMode is how harness.run runs an attempt of a CLI that has a managed
// server: in the managed server of its execution host, or as the CLI.
type ManagedMode struct {
	// Managed runs the attempt in the managed server when its host has one.
	Managed bool
	// Required fails the attempt when the managed server cannot run it. It
	// is set whenever the key managed is true, also beside an error.
	Required bool
	// Reason tells why the attempt runs the CLI, or is "".
	Reason string
}

// errManagedSkills refuses skills to an attempt that requires the managed
// server.
var errManagedSkills = errors.New("skills do not support managed OpenCode; set managed: false")

// WithSkills returns the mode of the attempt when its step has skills, which
// only the CLI takes: the attempt runs the CLI, and one that requires the
// managed server fails.
func (m ManagedMode) WithSkills() (ManagedMode, error) {
	if m.Required {
		return m, errManagedSkills
	}
	if m.Managed {
		m.Managed, m.Reason = false, "declared skills require the local CLI"
	}
	return m, nil
}

// openCodeServerKeys are the keys of an attempt that the managed server of
// opencode takes. Any other key needs the CLI.
var openCodeServerKeys = []string{
	"provider", "managed", "fallback",
	"agent", "model", "variant", "session", "fork", "title", "file", "command", "format",
}

// openCodeManaged is the Managed policy of opencode: an attempt runs in the
// managed server unless managed is false or it has an option that only the
// CLI takes, which fails an attempt that requires the managed server.
func openCodeManaged(options map[string]any) (ManagedMode, error) {
	mode := ManagedMode{}
	if value, ok := options[managedKey]; ok {
		flag, valid := value.(bool)
		if !valid {
			return mode, errors.New("harness: config.managed must be a boolean")
		}
		if !flag {
			mode.Reason = "managed is false"
			return mode, nil
		}
		mode.Required = true
	}
	for key := range options {
		if slices.Contains(openCodeServerKeys, key) {
			continue
		}
		// An empty args gives the CLI no option. The load and the host read
		// args as a list of any, the attempt as a list of strings.
		if key == ir.HarnessArgsKey {
			if args, _ := ir.HarnessArgs(options); len(args) == 0 {
				continue
			}
		}
		mode.Reason = fmt.Sprintf("option %q requires the CLI integration", key)
		if mode.Required {
			return mode, fmt.Errorf("harness: managed OpenCode does not support option %q; set managed: false", key)
		}
		return mode, nil
	}
	if format, _ := options["format"].(string); format != "" && format != "default" {
		mode.Reason = fmt.Sprintf("format %q requires the CLI integration", format)
		if mode.Required {
			return mode, errors.New("harness: managed OpenCode supports only format: default; set managed: false")
		}
		return mode, nil
	}
	mode.Managed = true
	return mode, nil
}

// The opencode adapter of Spec 093 "Adapters": an attempt of opencode on a
// model connection runs the prompt in the process of the CLI, never in the
// managed server or a background service of the user, with the provider
// dagu of its config as its only provider. The provider points at the relay
// of the attempt and reads the relay secret from a variable. The CLI loads
// no project config and nothing of Claude Code, its homes are folders of
// the attempt that hold no login and no config, and it offers the model no
// skill and no web search.

const (
	// openCodeProvider is the provider of the CLI's config that points at
	// the relay.
	openCodeProvider = "dagu"
	// openCodeConfigContentEnv holds a config of opencode, which ranks
	// above its global, explicit, and project configs.
	openCodeConfigContentEnv = "OPENCODE_CONFIG_CONTENT"
	// openCodeNoProjectConfigEnv makes opencode skip the config files and
	// the .opencode folders of the project.
	openCodeNoProjectConfigEnv = "OPENCODE_DISABLE_PROJECT_CONFIG"
	// openCodeNoModelsFetchEnv keeps opencode from fetching its catalog of
	// models, which no model of the provider dagu needs.
	openCodeNoModelsFetchEnv = "OPENCODE_DISABLE_MODELS_FETCH"
	// openCodeNoClaudeCodeEnv keeps opencode from loading the instructions
	// and the skills of Claude Code below the home directory of the user.
	openCodeNoClaudeCodeEnv = "OPENCODE_DISABLE_CLAUDE_CODE"
	// openCodeModelFlag is the option of the model, as provider/model, with
	// the effort after a "#".
	openCodeModelFlag = "model"
	// openCodeStandaloneFlag runs the prompt in the process of the CLI.
	// Without it, a background service of the user takes the prompt, with
	// the config and the login of the service.
	openCodeStandaloneFlag = "standalone"
	// openCodeTitleFlag names the session. A session with a title needs no
	// model request that names it.
	openCodeTitleFlag = "title"
	// openCodeTitle is the title of the session of an attempt that has
	// none of its own.
	openCodeTitle = "dagu"
)

// openCodeHome is a home of opencode, which holds a folder opencode of its
// own, and the folder of the attempt that the adapter gives it.
type openCodeHome struct {
	env string
	dir string
}

// openCodeHomes are the homes where opencode reads its global config and
// keeps its login, its state and its cache.
var openCodeHomes = []openCodeHome{
	{"XDG_CONFIG_HOME", "config"}, {"XDG_DATA_HOME", "data"}, {"XDG_STATE_HOME", "state"}, {"XDG_CACHE_HOME", "cache"},
}

// openCodeBraces escapes the braces of a JSON string. opencode replaces
// {env:...} and {file:...} anywhere in the text of its config, but not
// escaped braces, which JSON then reads as braces.
var openCodeBraces = strings.NewReplacer("{", `\u007b`, "}", `\u007d`)

// openCodeText is a literal string of a config of opencode, such as a model
// ID that a run sets: opencode reads no variable or file into it.
type openCodeText string

// MarshalJSON returns t as a JSON string with its braces escaped.
func (t openCodeText) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(string(t))
	if err != nil {
		return nil, err
	}
	return []byte(openCodeBraces.Replace(string(data))), nil
}

// openCodeRule is a rule of the policies or the permissions of a config of
// opencode. The last rule that matches an action and a resource decides.
type openCodeRule struct {
	Action   openCodeText `json:"action"`
	Resource openCodeText `json:"resource"`
	Effect   string       `json:"effect"`
}

func allowOpenCode(action, resource string) openCodeRule {
	return openCodeRule{Action: openCodeText(action), Resource: openCodeText(resource), Effect: "allow"}
}

func denyOpenCode(action, resource string) openCodeRule {
	return openCodeRule{Action: openCodeText(action), Resource: openCodeText(resource), Effect: "deny"}
}

// openCodeAdapterConfig is the config of opencode on a model connection.
type openCodeAdapterConfig struct {
	Policies  []openCodeRule                   `json:"policies"`
	Providers map[string]openCodeProviderEntry `json:"providers"`
	// Permissions deny every skill: those of the home directory of the
	// user load with no switch to stop them.
	Permissions []openCodeRule `json:"permissions"`
	// WebSearch is false: the search providers of opencode are services
	// outside the connection, and a call of the tool in a run asks for an
	// answer that no one gives, which fails the run.
	WebSearch bool `json:"websearch"`
}

// openCodeProviderEntry is the provider dagu of a config of opencode.
type openCodeProviderEntry struct {
	// Package is the provider package of opencode that speaks the protocol
	// of the relay.
	Package  string `json:"package"`
	Settings struct {
		BaseURL openCodeText `json:"baseURL"`
		APIKey  string       `json:"apiKey"`
	} `json:"settings"`
	Models openCodeModels `json:"models"`
}

// openCodeModels is the only model of the provider dagu: its ID, and the
// effort that it accepts, or none.
type openCodeModels struct {
	id, effort openCodeText
}

// MarshalJSON returns the models as an object with one member, whose name
// is the model ID with its braces escaped.
func (m openCodeModels) MarshalJSON() ([]byte, error) {
	key, err := m.id.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var settings any = struct{}{}
	if m.effort != "" {
		settings = map[string]any{"capabilities": map[string]any{
			"reasoning": map[string]any{"supported": true, "effort": []openCodeText{m.effort}},
		}}
	}
	value, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return slices.Concat([]byte("{"), key, []byte(":"), value, []byte("}")), nil
}

// openCodePackage is the provider package of opencode that speaks a
// protocol, and the path that the package appends its operations to.
type openCodePackage struct {
	name string
	path string
}

// openCodePackages are the packages of the protocols of the opencode
// consumer (Spec 093 "Choosing the Protocol").
var openCodePackages = map[connection.Protocol]openCodePackage{
	connection.ProtocolAnthropicMessages: {name: "@opencode/ai/providers/anthropic", path: "/v1"},
	connection.ProtocolOpenAIChat:        {name: "@opencode/ai/providers/openai-compatible"},
}

// useOpenCodeConnection sets the options of an attempt of opencode on
// route: the model ID of route is a model of the provider dagu with the
// effort level of route after a "#", the CLI runs the prompt itself, and the
// session has a title unless the step gives one.
func useOpenCodeConnection(a *Attempt, route Route) {
	if route.Model != "" {
		ref := openCodeProvider + "/" + route.Model
		if route.Effort != "" {
			ref += "#" + route.Effort
		}
		a.Options[openCodeModelFlag] = ref
	}
	a.Options[openCodeStandaloneFlag] = true
	if _, ok := a.Options[openCodeTitleFlag]; !ok {
		a.Options[openCodeTitleFlag] = openCodeTitle
	}
}

// openCodeConfig returns the config of opencode whose only provider, dagu,
// sends the requests of the model of route to its relay in its protocol,
// with the secret of relayKeyEnv as its key. The model accepts the effort
// level of route. The CLI has no skill and no web search.
func openCodeConfig(route Route) []string {
	pkg := openCodePackages[route.Protocol]
	dagu := openCodeProviderEntry{Package: pkg.name, Models: openCodeModels{id: openCodeText(route.Model), effort: openCodeText(route.Effort)}}
	dagu.Settings.BaseURL = openCodeText(route.BaseURL + pkg.path)
	dagu.Settings.APIKey = "{env:" + relayKeyEnv + "}"
	content, _ := json.Marshal(openCodeAdapterConfig{
		Policies:    []openCodeRule{denyOpenCode("provider.use", "*"), allowOpenCode("provider.use", openCodeProvider)},
		Providers:   map[string]openCodeProviderEntry{openCodeProvider: dagu},
		Permissions: []openCodeRule{denyOpenCode("skill", "*")},
	})
	return []string{openCodeConfigContentEnv + "=" + string(content)}
}

// openCodeEnvironment returns env with the relay secret as the only
// credential of opencode, no project config, nothing of Claude Code, no
// fetch of its catalog of models, and a new folder of home as each of its
// homes. It drops each variable of the environment whose name starts with
// OPENCODE_, in any letter case, as Windows reads them:
// OPENCODE_AUTH_CONTENT, OPENCODE_API_KEY, OPENCODE_CONFIG, and
// OPENCODE_CONFIG_DIR among them can give the CLI another route or
// credential. The relay's address is in the CLI's config.
func openCodeEnvironment(env []string, _ Route, secret, home string) []string {
	out := make([]string, 0, len(env)+len(openCodeHomes)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENCODE_") || key == relayKeyEnv ||
			slices.ContainsFunc(openCodeHomes, func(h openCodeHome) bool { return h.env == key }) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	for _, h := range openCodeHomes {
		out = append(out, h.env+"="+filepath.Join(home, h.dir))
	}
	return append(out, openCodeNoProjectConfigEnv+"=1", openCodeNoClaudeCodeEnv+"=1", openCodeNoModelsFetchEnv+"=1",
		relayKeyEnv+"="+secret)
}

// The opencode driver of Spec 091, "The provider opencode": `opencode run
// --format json` reads the prompt from stdin and writes one JSON event per
// line. The config of the attempt, a file that the CLI loads below the
// config of its adapter, defines the agent dagu that the attempt runs, which
// may use only the tools of the loopback MCP servers of the attempt and the
// built-in tools of the step. The tool bridge also serves the skills of the
// step, which the system text lists.

const (
	// openCodeConfigEnv names the file of the config of the attempt.
	openCodeConfigEnv = "OPENCODE_CONFIG"
	// openCodeAgent is the agent of the config of the attempt.
	openCodeAgent = "dagu"
	// openCodeShell is the permission of the shell tool, whose resource is
	// a command.
	openCodeShell = "shell"
	// openCodeMaxCallMillis is the longest time limit of a call of an MCP
	// tool that the CLI keeps: the longest delay of a JavaScript timer.
	openCodeMaxCallMillis = math.MaxInt32
)

// openCodeTools are the permissions of opencode that turn on each built-in
// tool of Spec 090. The tools write and edit of the CLI share the
// permission edit.
var openCodeTools = ToolControl{
	Builtin: map[string][]string{
		"read":   {"read"},
		"write":  {"edit"},
		"edit":   {"edit"},
		"search": {"grep", "glob"},
		"shell":  {openCodeShell},
	},
}

// openCodeServerEntry is how the config of an attempt names a loopback MCP
// server, and the variable from which it reads the secret of the server.
type openCodeServerEntry struct {
	key     string
	authEnv string
}

// openCodeServers are the loopback MCP servers that opencode takes, by
// their names. opencode names a tool of a server <key>_<tool>, so a key
// holds no "_": the name of a tool of one server never starts with the
// prefix of another. A variable whose name starts with DAGU_ would not
// reach the process of an agent step.
var openCodeServers = map[string]openCodeServerEntry{
	BridgeServer:  {key: "dagu", authEnv: "TOOL_BRIDGE_AUTH"},
	GatewayServer: {key: "dagu-gateway", authEnv: "MCP_GATEWAY_AUTH"},
}

// openCodeServerOf returns the entry of the loopback MCP server name.
func openCodeServerOf(name string) (openCodeServerEntry, error) {
	entry, ok := openCodeServers[name]
	if !ok {
		return openCodeServerEntry{}, fmt.Errorf("opencode takes no MCP server %q", name)
	}
	return entry, nil
}

// openCodeAgentConfig is the config of an attempt beyond that of its
// adapter.
type openCodeAgentConfig struct {
	Agents       map[string]openCodeAgentEntry `json:"agents"`
	MCP          *openCodeMCP                  `json:"mcp,omitempty"`
	Instructions []openCodeText                `json:"instructions,omitempty"`
	// Snapshots is false: no one reverts a step of an attempt, and each
	// snapshot copies the files of the working directory to the data home
	// of the attempt.
	Snapshots bool `json:"snapshots"`
}

// openCodeAgentEntry is the agent dagu of the config of an attempt.
type openCodeAgentEntry struct {
	Mode        string         `json:"mode"`
	Permissions []openCodeRule `json:"permissions"`
}

// openCodeMCP holds the loopback MCP servers of an attempt.
type openCodeMCP struct {
	Servers map[string]openCodeServer `json:"servers"`
}

// openCodeServer is a loopback MCP server in the config of an attempt.
type openCodeServer struct {
	Type    string            `json:"type"`
	URL     openCodeText      `json:"url"`
	Headers map[string]string `json:"headers"`
	// OAuth is false: the server takes the secret of its header only.
	OAuth bool `json:"oauth"`
	// Codemode is false, so each tool of the server is a tool of the model.
	Codemode bool `json:"codemode"`
	// Protocol is legacy, which starts with the initialize handshake.
	Protocol string `json:"protocol"`
	Timeout  struct {
		Execution int64 `json:"execution"`
	} `json:"timeout"`
}

// openCodeSystemDir is the folder of the configuration of the system that
// opencode reads on Linux.
const openCodeSystemDir = "/etc/opencode"

// openCodeHostConfigs returns the folder of the configuration of the system
// that opencode reads on this OS, and the files of its managed preferences
// on macOS. opencode loads them after the configs of the attempt, so they
// rank above them, and no switch of the CLI skips them.
func openCodeHostConfigs() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Library/Application Support/opencode",
			"/Library/Managed Preferences/ai.opencode.managed.plist",
			"/Library/Managed Preferences/*/ai.opencode.managed.plist",
		}
	case "windows":
		drive := filepath.VolumeName(cmp.Or(os.Getenv("SystemRoot"), `C:\Windows`))
		return []string{filepath.Join(drive+`\`, "ProgramData", "opencode")}
	}
	return []string{openCodeSystemDir}
}

// openCodePolicyKey and openCodePolicyValue name the registry value of a
// managed config of opencode on Windows, which ranks above every other
// config of the CLI.
const (
	openCodePolicyKey   = `SOFTWARE\Policies\opencode`
	openCodePolicyValue = "Config"
)

// checkOpenCodeHost is the HostCheck of opencode: a configuration of the
// system that opencode reads can change the model route, add an MCP server,
// a plugin or a skill, or allow a tool to the agent of the attempt.
func checkOpenCodeHost() error {
	path, err := hostPolicy(openCodePolicyKey, openCodePolicyValue)
	if path == "" && err == nil {
		path, err = firstHostConfig(openCodeHostConfigs())
	}
	if err != nil {
		return fmt.Errorf("check the configuration of opencode on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("opencode reads %s of the host, which can change the model route, the tools or the skills of the CLI; an opencode step on a model connection does not run while it exists", path)
	}
	return nil
}

// openCodeCommand is the Command of opencode: the command of an attempt for
// in, with the options of its adapter and the prompt as its stdin. The CLI
// reads the prompt from stdin, so a prompt that starts with "-" is never an
// option. It runs the agent of the config of the attempt, which it reads
// from a file of the attempt.
func openCodeCommand(in Input) (Command, error) {
	config, err := openCodeAttemptConfig(in)
	if err != nil {
		return Command{}, err
	}
	path, err := in.Files.ReadOnly("opencode.json", config)
	if err != nil {
		return Command{}, err
	}
	args := slices.Concat([]string{"run"}, in.Args, []string{"--format", "json", "--agent", openCodeAgent},
		in.Attempt.Args, openCodeHarness.Flags(in.Attempt.Options))
	return Command{
		Args:  args,
		Env:   []string{openCodeConfigEnv + "=" + path},
		Stdin: []byte(in.Prompt),
	}, nil
}

// openCodeAttemptConfig returns the config of the attempt of in: the agent
// dagu, the loopback MCP servers, and the file of the system text, which
// the CLI appends to its own.
func openCodeAttemptConfig(in Input) ([]byte, error) {
	config := openCodeAgentConfig{
		Agents: map[string]openCodeAgentEntry{openCodeAgent: {Mode: "primary", Permissions: openCodePermissions(in)}},
	}
	for _, server := range in.Servers {
		known, err := openCodeServerOf(server.Name)
		if err != nil {
			return nil, err
		}
		entry := openCodeServer{
			Type: "remote", URL: openCodeText(server.URL), Protocol: "legacy",
			Headers: map[string]string{"Authorization": "Bearer {env:" + known.authEnv + "}"},
		}
		entry.Timeout.Execution = openCodeCallMillis(server.CallTimeout)
		if config.MCP == nil {
			config.MCP = &openCodeMCP{Servers: map[string]openCodeServer{}}
		}
		config.MCP.Servers[known.key] = entry
	}
	system, err := systemFile(in)
	if err != nil {
		return nil, err
	}
	if system != "" {
		config.Instructions = []openCodeText{openCodeText(system)}
	}
	return json.Marshal(config)
}

// openCodePermissions returns the permissions of the agent dagu for in. The
// first rule denies every action, and each later one allows a tool of a
// loopback MCP server or a built-in tool of the step. The shell tool is
// allowed only through the patterns of the step, and the deny patterns come
// last, so they win.
func openCodePermissions(in Input) []openCodeRule {
	rules := []openCodeRule{denyOpenCode("*", "*")}
	for _, server := range in.Servers {
		for _, tool := range server.Tools {
			rules = append(rules, allowOpenCode(openCodeToolPrefix(server.Name)+tool, "*"))
		}
	}
	if in.Tools == nil || in.Tools.Builtin == nil {
		return rules
	}
	b := in.Tools.Builtin
	for _, action := range openCodeTools.Settings(b) {
		if action != openCodeShell {
			rules = append(rules, allowOpenCode(action, "*"))
		}
	}
	if b.Shell != nil {
		for _, pattern := range b.Shell.Allow {
			rules = append(rules, allowOpenCode(openCodeShell, pattern))
		}
		for _, pattern := range b.Shell.Deny {
			rules = append(rules, denyOpenCode(openCodeShell, pattern))
		}
	}
	return rules
}

// openCodeCallMillis returns the time limit of the CLI for one call of a
// tool of a loopback MCP server whose CallTimeout is timeout, in
// milliseconds: timeout, or openCodeMaxCallMillis for none or a longer one.
func openCodeCallMillis(timeout time.Duration) int64 {
	if timeout <= 0 {
		return openCodeMaxCallMillis
	}
	return min(int64((timeout+time.Millisecond-1)/time.Millisecond), openCodeMaxCallMillis)
}

// openCodeDeliver is the Deliver of opencode: the secret of each of servers
// in the variable that the config of the attempt names for it. The command
// of the attempt writes the servers in that config.
func openCodeDeliver(servers []Server, _ Files) (Delivery, error) {
	var delivery Delivery
	for _, server := range servers {
		known, err := openCodeServerOf(server.Name)
		if err != nil {
			return Delivery{}, err
		}
		delivery.Env = append(delivery.Env, known.authEnv+"="+server.Secret)
	}
	return delivery, nil
}

// openCodeToolPrefix is the Prefix of opencode, which names a tool of a
// server <key>_<tool>, with the key of the server in the config of the
// attempt.
func openCodeToolPrefix(server string) string {
	return openCodeServers[server].key + "_"
}
