// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider codex runs the OpenAI Codex CLI.
func init() {
	define(CLI{
		Name: "codex",
		Harness: Invocation{
			Binary: "codex", PrefixArgs: []string{"exec"}, WorkDirOption: "cd",
			Prompt:   Prompt{Mode: ir.HarnessPromptModeArg},
			Defaults: map[string]any{"skip-git-repo-check": true},
		},
		SkillAgent: &SkillAgent{ID: "codex"},
		Model: &ModelAdapter{
			Protocols:    []connection.Protocol{connection.ProtocolOpenAIResponses},
			Conflicts:    []string{codexConfigFlag, "profile", "oss", "local-provider", "remote", "remote-auth-token-env", "cloud"},
			Use:          useCodexConnection,
			RelayOptions: codexRelayOptions,
			Environ:      codexEnvironment,
		},
		MCP: &MCP{
			Prefix: mcpToolPrefix,
			// codex does not cut a tool name of an MCP server of up to 128
			// characters.
			MaxToolName: 128,
			Deliver:     codexDeliver,
			// codex reports its MCP resource tools under the name of each MCP
			// server, as it reports a tool of that server (Spec 091 "Tool
			// bridge of codex").
			Reserved: []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"},
		},
		Agent: &Driver{
			Preflight:     checkCodexHost,
			Build:         codexCommand,
			Read:          parseCodexStream,
			System:        &SystemInput{},
			Tools:         codexTools,
			ToolConflicts: codexToolConflicts,
			Skills:        SkillTools{},
			Schema:        &SchemaInput{File: true},
			Turns:         RelayTurns{IsTurn: codexTurnRequest},
			BridgeMissed:  codexMissed("tool bridge"),
			GatewayMissed: codexMissed("MCP gateway"),
			ToolCalls:     codexToolCalls,
		},
	})
}

// The codex adapter of Spec 093 "Adapters": an attempt of codex on a model
// connection uses the model provider dagu, which points at the relay of the
// attempt and reads the relay secret from a variable, in a CODEX_HOME of
// its own that holds no login and no config.

const (
	// codexHomeEnv names the home of Codex, which holds its config, its
	// login, and its state.
	codexHomeEnv = "CODEX_HOME"
	// codexConfigFlag takes a config value of Codex as key=value, where the
	// value is TOML. It is an option_conflict for a step on a connection,
	// so only the adapter sets it.
	codexConfigFlag = "config"
	// codexEffortKey is the step key that becomes model_reasoning_effort.
	codexEffortKey = "effort"
)

// useCodexConnection sets the options of an attempt of codex on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written, and effort becomes the config value model_reasoning_effort, as
// codex has no effort flag.
func useCodexConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options["model"] = model
	}
	var config []string
	if effort, _ := a.Options[codexEffortKey].(string); effort != "" {
		config = append(config, "model_reasoning_effort="+strconv.Quote(effort))
	}
	delete(a.Options, codexEffortKey)
	a.Options[codexConfigFlag] = config
}

// codexRelayOptions selects the model provider dagu, which sends the
// Responses requests of codex to the relay at baseURL with the secret of
// relayKeyEnv as its bearer key.
func codexRelayOptions(options map[string]any, baseURL string) {
	config, _ := options[codexConfigFlag].([]string)
	options[codexConfigFlag] = append(slices.Clone(config),
		`model_provider="dagu"`,
		fmt.Sprintf(`model_providers.dagu={name="dagu",base_url=%s,env_key=%s,wire_api="responses"}`,
			strconv.Quote(baseURL), strconv.Quote(relayKeyEnv)),
	)
}

// codexEnvironment returns env with the relay secret as the only
// credential of codex and home as its CODEX_HOME. It drops each variable
// of the environment whose name starts with OPENAI_ or CODEX_, in any
// letter case, as Windows reads them: OPENAI_API_KEY, OPENAI_BASE_URL, and
// CODEX_API_KEY among them can give the CLI another route or credential.
// The relay's address is in the CLI's arguments.
func codexEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_") || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, codexHomeEnv+"="+home, relayKeyEnv+"="+secret)
}

// The codex driver of Spec 091, "The provider codex": `codex exec --json`
// reads the prompt from stdin and writes one JSON event per line. The CLI
// takes the loopback MCP servers of the attempt as settings of its
// arguments. The tool bridge also serves the skills of the step, which the
// system text lists.

// codexAgentSettings are the settings of every attempt of codex beyond those
// of its adapter and of the built-in tools of the step. They leave the model
// no other tool of the CLI and keep the CLI from loading instructions, skills
// or plugins of the host, and from sending analytics. Each one is a --config
// argument, which ranks above every config file of the CLI.
var codexAgentSettings = []string{
	`web_search="disabled"`,
	`project_doc_max_bytes=0`,
	`check_for_update_on_startup=false`,
	`features.view_image=false`,
	`features.goals=false`,
	`features.sleep_tool=false`,
	`features.plugins=false`,
	`features.statsig_gates=false`,
	`agents.enabled=false`,
	`tools.experimental_request_user_input.enabled=false`,
	`skills.include_instructions=false`,
	`skills.bundled.enabled=false`,
	`analytics.enabled=false`,
	`feedback.enabled=false`,
	`otel.metrics_exporter="none"`,
	`history.persistence="none"`,
	// No folder above the working directory counts as a project, so the CLI
	// loads no skill or configuration of a repository around it.
	`project_root_markers=[]`,
}

// Built-in tools of Spec 090 that codex gives.
const (
	codexShellTool = "shell"
	codexWriteTool = "write"
	codexEditTool  = "edit"
)

// codexTools is the ToolControl of codex. Its patch tool adds, changes,
// deletes and moves files, so it is both write and edit. It has no tool that
// only reads or searches files.
var codexTools = ToolControl{
	codexWriteTool: {"apply_patch"},
	codexEditTool:  {"apply_patch"},
	codexShellTool: {"shell"},
}

// codexToolConflicts are the tools that codex cannot turn on together: the
// mode that holds the shell tool to its patterns also refuses every patch.
var codexToolConflicts = [][2]string{{codexShellTool, codexWriteTool}, {codexShellTool, codexEditTool}}

// codexPermissionProfile names the permission profile of an attempt.
const codexPermissionProfile = "dagu"

// codexDenyAll are the settings of an attempt with no built-in tool: the CLI
// asks no one, and its permission profile denies each read and write of a
// tool on every drive, so a tool that reads a file answers alike for every
// path, whether the file exists or not.
var codexDenyAll = []string{
	`approval_policy="never"`,
	`default_permissions="` + codexPermissionProfile + `"`,
	`permissions.` + codexPermissionProfile + `.filesystem={":root"="deny"}`,
}

// codexUserHomeEnv names the home directory of the user for codex on Unix,
// below which it looks for skills.
const codexUserHomeEnv = "HOME"

// codexCatalogFile and codexRulesFile name the model catalog of an attempt
// and the file of its command rules in CODEX_HOME, which codex reads from
// the folder rules.
const (
	codexCatalogFile = "catalog.json"
	codexRulesFile   = "rules/dagu.rules"
)

// codexServerAuthEnv names, for each loopback MCP server that codex takes,
// the variable from which the CLI reads the secret of the server. A name
// that starts with DAGU_ would not reach the process of an agent step.
var codexServerAuthEnv = map[string]string{BridgeServer: "TOOL_BRIDGE_AUTH", GatewayServer: "MCP_GATEWAY_AUTH"}

// codexCallCeilingSec is the time limit of the CLI for one call of a tool
// of a loopback MCP server with no CallTimeout: one year.
const codexCallCeilingSec = 365 * 24 * 60 * 60

// errCodexOnWindows refuses a step of codex in a process on Windows, where
// this version has not shown that the settings of the attempt hold.
var errCodexOnWindows = errors.New(`agent.run: this version of Dagu does not run the provider "codex" on Windows`)

// codexHostConfigs are the files of the host from which codex loads a
// configuration of the system, a managed configuration that ranks above its
// arguments, or requirements that can name a provider, a model catalog or a
// config server, and the folder of the skills of the system.
var codexHostConfigs = []string{
	"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml", "/etc/codex/skills",
}

// codexHostConfigPatterns returns the patterns of the configuration files
// and the skill folders of the host that codex reads on this OS, whatever
// its CODEX_HOME. The skills of the user are below HOME, which the attempt
// sets.
func codexHostConfigPatterns() []string {
	if runtime.GOOS != "darwin" {
		return codexHostConfigs
	}
	// A configuration profile delivers the managed preferences of the domain
	// com.openai.codex as these files.
	return append(slices.Clone(codexHostConfigs),
		"/Library/Managed Preferences/com.openai.codex.plist",
		"/Library/Managed Preferences/*/com.openai.codex.plist")
}

// checkCodexHost fails a step of codex before its CLI starts on Windows, and
// while the host has a configuration file or a skill folder that codex reads
// beside its arguments. Such a file can add an MCP server, change the model
// route, rank above the settings of the attempt or give the model a skill,
// and no argument removes it.
func checkCodexHost() error {
	if runtime.GOOS == "windows" {
		return errCodexOnWindows
	}
	path, err := firstCodexHostConfig(codexHostConfigPatterns())
	if err != nil {
		return fmt.Errorf("agent.run: check the configuration of codex on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("agent.run: codex reads %s of the host, which can change the model route, the tools or the skills of the CLI; a codex step does not run while it exists", path)
	}
	return nil
}

// firstCodexHostConfig returns the first file of paths that exists, or "".
// A path with "*" is a pattern of filepath.Glob; any other path is literal.
// A file whose presence cannot be read counts as present.
func firstCodexHostConfig(paths []string) (string, error) {
	for _, path := range paths {
		if strings.Contains(path, "*") {
			matches, err := filepath.Glob(path)
			if err != nil {
				return "", err
			}
			if len(matches) > 0 {
				return matches[0], nil
			}
			continue
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
	}
	return "", nil
}

// codexCommand is the Command of codex: the command of an attempt for in,
// with the prompt as its stdin. The CLI reads the prompt from stdin, so a
// prompt that starts with "-" is never an option, and it waits for the end
// of stdin, so the reader ends. The CLI runs in the working directory of the
// attempt, which --cd names. The empty config directory of the attempt is
// also its home directory, so it finds no skill of the user. A model catalog
// of the attempt decides the tools of the CLI, whatever the model, and the
// settings of the built-in tools of the step decide what those tools may do.
// The settings of the loopback MCP servers follow those of the attempt.
func codexCommand(in Input) (Command, error) {
	var builtin *ir.BuiltinTools
	if in.Tools != nil {
		builtin = in.Tools.Builtin
	}
	catalog, err := json.Marshal(codexCatalog{Models: []codexModel{newCodexModel(in.Model, builtin)}})
	if err != nil {
		return Command{}, err
	}
	catalogPath, err := in.Files.ReadOnly(codexCatalogFile, catalog)
	if err != nil {
		return Command{}, fmt.Errorf("write the model catalog of codex: %w", err)
	}
	tools, err := codexToolSettings(in, builtin)
	if err != nil {
		return Command{}, err
	}

	args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--strict-config", "--cd", in.WorkDir}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	// The adapter's settings point the CLI at the relay and map effort.
	adapter, _ := in.Attempt.Options[codexConfigFlag].([]string)
	settings := slices.Concat(adapter, []string{"model_catalog_json=" + tomlString(catalogPath)}, codexAgentSettings, tools)
	for _, setting := range settings {
		args = append(args, "--"+codexConfigFlag, setting)
	}
	args = append(args, in.MCP.Args...)
	if in.System != "" {
		args = append(args, "--"+codexConfigFlag, "developer_instructions="+tomlString(in.System))
	}
	if in.SchemaFile != "" {
		args = append(args, "--output-schema", in.SchemaFile)
	}
	return Command{
		Args:  append(args, "--", "-"),
		Env:   []string{codexUserHomeEnv + "=" + in.ConfigDir},
		Stdin: strings.NewReader(in.Prompt),
	}, nil
}

// codexToolSettings returns the settings of the approval and the sandbox of
// the CLI for the built-in tools b of the attempt in, and writes the command
// rules of the shell tool:
//
//   - shell: the working directory is an untrusted project with no approval
//     policy, so the CLI runs a command that a rule allows, and refuses
//     every other command and every patch. The sandbox denies no read, so an
//     allowed command runs outside it.
//   - write and edit: the CLI asks no one and has no sandbox, so a patch
//     changes any file that the user of the CLI can change.
//   - none: codexDenyAll.
func codexToolSettings(in Input, b *ir.BuiltinTools) ([]string, error) {
	switch {
	case b != nil && b.Shell != nil:
		rules, err := codexRules(b.Shell)
		if err != nil {
			return nil, err
		}
		if _, err := in.Files.Private(codexRulesFile, rules); err != nil {
			return nil, fmt.Errorf("write the command rules of codex: %w", err)
		}
		// The CLI finds the trust of a project by the working directory that
		// --cd names.
		return []string{
			"projects={" + tomlString(in.WorkDir) + `={trust_level="untrusted"}}`,
			`sandbox_mode="read-only"`,
		}, nil
	case b != nil && b.Write:
		return []string{`approval_policy="never"`, `sandbox_mode="danger-full-access"`}, nil
	default:
		return codexDenyAll, nil
	}
}

// codexRules returns the command rules of codex for shell: a rule that
// allows each pattern of Allow and one that forbids each pattern of Deny. A
// forbidding rule wins over an allowing one. A rule of codex is a prefix of
// the words of a command, so a final word "*" of a pattern, any arguments,
// is no word of its rule. A pattern with another "*", a quote or a backslash
// is an error: codex matches no wildcard, and it compares the words of a
// command without their quotes.
func codexRules(shell *ir.BuiltinShell) ([]byte, error) {
	var rules bytes.Buffer
	for _, list := range []struct {
		patterns []string
		decision string
	}{{shell.Allow, "allow"}, {shell.Deny, "forbidden"}} {
		for _, pattern := range list.patterns {
			words := strings.Fields(pattern)
			if words[len(words)-1] == "*" {
				words = words[:len(words)-1]
			}
			if slices.ContainsFunc(words, func(word string) bool { return strings.ContainsAny(word, `*"'\`) }) {
				return nil, fmt.Errorf(`the provider "codex" takes a shell pattern as words with no quote, backslash or "*" but a final " *": %q`, pattern)
			}
			quoted, err := json.Marshal(words)
			if err != nil {
				return nil, err
			}
			// A JSON array of strings is a list of strings of Starlark, in
			// which codex writes its rules.
			fmt.Fprintf(&rules, "prefix_rule(pattern=%s, decision=%q)\n", quoted, list.decision)
		}
	}
	return rules.Bytes(), nil
}

// codexCatalog is the model catalog of an attempt of codex, which replaces
// the catalog of the CLI: one entry, for the model of the step.
type codexCatalog struct {
	Models []codexModel `json:"models"`
}

// codexModel is the metadata of the model of an attempt, which decides the
// tools that the CLI gives the model. The fields that decide no tool hold
// what codex gives a model that it has no metadata for.
type codexModel struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	// BaseInstructions is empty: the CLI sends no instructions of its own,
	// and developer_instructions holds the system text of the step.
	BaseInstructions string `json:"base_instructions"`
	// ToolMode "direct" gives the model each tool in its request, and no
	// JavaScript tool that calls the others.
	ToolMode string `json:"tool_mode"`
	// ShellType is "unified_exec" for the shell tool, or "disabled".
	ShellType string `json:"shell_type"`
	// ApplyPatchToolType is "freeform" for the patch tool, or null.
	ApplyPatchToolType *string `json:"apply_patch_tool_type"`
	// SupportedReasoningLevels is empty, so the CLI sends the effort of the
	// step as written, and none for a step with no effort.
	SupportedReasoningLevels     []string             `json:"supported_reasoning_levels"`
	ExperimentalSupportedTools   []string             `json:"experimental_supported_tools"`
	Visibility                   string               `json:"visibility"`
	SupportedInAPI               bool                 `json:"supported_in_api"`
	Priority                     int                  `json:"priority"`
	SupportVerbosity             bool                 `json:"support_verbosity"`
	IncludeAppsUsageInstructions bool                 `json:"include_apps_usage_instructions"`
	TruncationPolicy             codexTruncationLimit `json:"truncation_policy"`
	ContextWindow                int64                `json:"context_window"`
	MaxContextWindow             int64                `json:"max_context_window"`
}

// codexTruncationLimit is the limit of the output of a tool that the CLI
// sends the model.
type codexTruncationLimit struct {
	Mode  string `json:"mode"`
	Limit int64  `json:"limit"`
}

// codexContextWindow is the context window, in tokens, that codex gives a
// model that it has no metadata for.
const codexContextWindow = 272000

// newCodexModel returns the metadata of model for an attempt with the
// built-in tools b: the patch tool with write and edit, the shell tool with
// shell, and no other tool of the CLI.
func newCodexModel(model string, b *ir.BuiltinTools) codexModel {
	entry := codexModel{
		Slug: model, DisplayName: model,
		ToolMode:                   "direct",
		ShellType:                  "disabled",
		SupportedReasoningLevels:   []string{},
		ExperimentalSupportedTools: []string{},
		Visibility:                 "none",
		SupportedInAPI:             true,
		Priority:                   99,
		TruncationPolicy:           codexTruncationLimit{Mode: "bytes", Limit: 10000},
		ContextWindow:              codexContextWindow,
		MaxContextWindow:           codexContextWindow,
	}
	names := b.Names()
	if slices.Contains(names, codexShellTool) {
		entry.ShellType = "unified_exec"
	}
	if slices.Contains(names, codexWriteTool) {
		freeform := "freeform"
		entry.ApplyPatchToolType = &freeform
	}
	return entry
}

// codexDeliver is the Deliver of codex: a setting of its arguments for each
// of servers, with the secret of the server in the variable that the
// setting names. The CLI fails to start when it cannot reach a server, and
// runs each call of its tools without asking anyone. Its time limit for a
// call is the CallTimeout of the server, or codexCallCeilingSec for none.
func codexDeliver(servers []Server, _ Files) (Delivery, error) {
	var delivery Delivery
	for _, server := range servers {
		authEnv, ok := codexServerAuthEnv[server.Name]
		if !ok {
			return Delivery{}, fmt.Errorf("codex takes no MCP server %q", server.Name)
		}
		limit := int64(codexCallCeilingSec)
		if server.CallTimeout > 0 {
			limit = int64(math.Ceil(server.CallTimeout.Seconds()))
		}
		delivery.Args = append(delivery.Args, "--"+codexConfigFlag, fmt.Sprintf(
			`mcp_servers.%s={url=%s,bearer_token_env_var=%s,required=true,default_tools_approval_mode="approve",tool_timeout_sec=%d}`,
			server.Name, tomlString(server.URL), tomlString(authEnv), limit))
		delivery.Env = append(delivery.Env, authEnv+"="+server.Secret)
	}
	return delivery, nil
}

// tomlString returns text as a TOML basic string, the value form of a
// --config argument. A byte that is not valid UTF-8 becomes U+FFFD.
func tomlString(text string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range strings.ToValidUTF8(text, "�") {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// codexTurnMetadataKey is the key of client_metadata of a Responses request
// of codex that holds the metadata of its turn as a JSON text.
const codexTurnMetadataKey = "x-codex-turn-metadata"

// codexNonTurnKinds are the request_kind values of that metadata for a
// request that asks the model for no turn of the agent loop.
var codexNonTurnKinds = []string{"compaction", "prewarm", "memory"}

// codexTurnRequest is the IsTurn of codex. The CLI marks each model
// request with a kind: turn for a request of the agent loop, and one of
// codexNonTurnKinds for a request that asks for no turn. Every other
// request counts as a turn, one with an unknown kind or with no kind that
// Dagu can read included, so no request escapes the limit.
func codexTurnRequest(_ http.Header, body []byte) bool {
	var request struct {
		ClientMetadata map[string]string `json:"client_metadata"`
	}
	if json.Unmarshal(body, &request) != nil {
		return true
	}
	var metadata struct {
		RequestKind string `json:"request_kind"`
	}
	if json.Unmarshal([]byte(request.ClientMetadata[codexTurnMetadataKey]), &metadata) != nil {
		return true
	}
	return !slices.Contains(codexNonTurnKinds, metadata.RequestKind)
}
