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
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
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
			Protocols: []connection.Protocol{connection.ProtocolOpenAIResponses},
			Conflicts: []string{codexConfigFlag, "profile", "oss", "local-provider", "remote", "remote-auth-token-env", "cloud"},
			HostCheck: checkCodexHost,
			Use:       useCodexConnection,
			Environ:   codexEnvironment,
			Files:     codexConfig,
		},
		Telemetry: &Telemetry{Args: codexTelemetryArgs, Usage: codexRequestUsage},
		// The config of an attempt holds its MCP servers.
		MCP: &MCP{
			Prefix: mcpToolPrefix,
			// codex does not cut a tool name of an MCP server of up to 128
			// characters.
			MaxToolName: 128,
			// codex reports its MCP resource tools under the name of each MCP
			// server, as it reports a tool of that server (Spec 091 "Tool
			// bridge of codex").
			Reserved: []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"},
		},
		Agent: &Driver{
			Preflight:     checkCodexSkills,
			SystemDir:     codexSystemDir,
			Build:         codexCommand,
			Read:          parseCodexStream,
			Activities:    codexActivities,
			System:        true,
			SignIn:        &HostSignIn{Command: "codex login", needsModel: true, folderEnv: []string{codexHomeEnv}, Environ: codexSignInEnvironment},
			Tools:         &codexTools,
			Skills:        SkillTools{},
			Schema:        true,
			Turns:         RelayTurns{IsTurn: codexTurnRequest},
			BridgeMissed:  codexMissed("tool bridge"),
			GatewayMissed: codexMissed("MCP gateway"),
			ToolCalls:     codexToolCalls,
		},
		// Only agent.run holds a conversation of codex: in harness.run, the
		// shared CODEX_HOME does not show which rollout file a turn wrote.
		Conversation: &Conversation{
			FindID: codexFindID,
			IDOf:   codexIDOf,
			Place:  codexConversationPlace,
			Files:  codexConversationFiles,
			// --remote keeps the session in another app server.
			Refused: Refusal{"ephemeral", "worktree", "cloud", "remote"},
		},
		Sandbox: &Sandbox{
			// The option also turns off the sandbox of codex for its
			// commands, which OpenAI meant for a sandbox around codex. It
			// wins over the sandbox and the approvals that --config and
			// --profile can set.
			Unattended: map[string]any{"dangerously-bypass-approvals-and-sandbox": true},
			Permission: Refusal{
				"dangerouslybypassapprovalsandsandbox", "askforapproval", "sandbox", "approveforme", "approvalsreviewer",
				"config", "profile",
			},
			Release: &codexRelease,
			// codex exec reads its key from CODEX_API_KEY, not from
			// OPENAI_API_KEY.
			NotSignedIn: "Not logged in. Run `codex login`",
			KeyEnv:      "CODEX_API_KEY",
			// codex takes the token before auth.json.
			CredentialEnv: []string{"CODEX_ACCESS_TOKEN"},
			// codex replaces auth.json under a lock beside the file that
			// a link leads to, and keeps the link.
			SignIn: &SignIn{
				Files:   []string{codexSignInFile},
				Home:    codexHomeEnv,
				HomeDir: codexHomeDir,
				Args:    []string{"login", "--device-auth"},
			},
		},
	})
}

// codexRelease is the static Linux build of codex that OpenAI publishes,
// with the digests of its release.
var codexRelease = Release{
	Version: codexVersion,
	Builds: []Build{
		{
			Arch: "amd64", URL: codexBuildURL + "codex-x86_64-unknown-linux-musl.tar.gz", Program: "codex-x86_64-unknown-linux-musl",
			SHA256: "5e71d014a798f154f0bf569f7b3b580b6506ddc3981fadbe8c7947c9bb8ea008",
		},
		{
			Arch: "arm64", URL: codexBuildURL + "codex-aarch64-unknown-linux-musl.tar.gz", Program: "codex-aarch64-unknown-linux-musl",
			SHA256: "4ed8e88d543f90fb5d695303f739f3ec50a515cf1d8cf04f6c24e3d5c9b7409c",
		},
	},
}

const (
	// codexVersion is the version of codexRelease.
	codexVersion = "0.180.0"
	// codexBuildURL is the address of the files of codexRelease.
	codexBuildURL = "https://github.com/openai/codex/releases/download/rust-v" + codexVersion + "/"
)

// The codex adapter of Spec 093 "Adapters": an attempt of codex on a model
// connection uses the model provider dagu, which points at the relay of the
// attempt and reads the relay secret from a variable, in a CODEX_HOME of
// its own whose config holds that provider and which holds no login.

const (
	// codexHomeEnv names the home of Codex, which holds its config, its
	// login, and its state.
	codexHomeEnv = "CODEX_HOME"
	// codexSignInFile is the file of CODEX_HOME that holds the sign-in, unless
	// the config of the user keeps it in the system keychain.
	codexSignInFile = "auth.json"
	// codexConfigFile is the user config of codex in CODEX_HOME, which
	// ranks above the configuration of the system.
	codexConfigFile = "config.toml"
	// codexConfigFlag takes a config value of Codex as key=value, where the
	// value is TOML. It ranks above every config file of the attempt, so it
	// is an option_conflict for a step on a connection.
	codexConfigFlag = "config"
)

// useCodexConnection sets the options of an attempt of codex on route: the
// model ID passes as written. The config of CODEX_HOME holds the rest of
// the route.
func useCodexConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options["model"] = route.Model
	}
}

// codexConfig returns the config of CODEX_HOME for route. The model
// provider dagu sends the Responses requests of codex to the relay with the
// secret of relayKeyEnv as its bearer key and retries none of them, so the
// relay and the retry policy of the step decide each retry. The effort level
// becomes model_reasoning_effort, as codex has no effort flag.
func codexConfig(route Route) map[string][]byte {
	var settings []string
	if route.Effort != "" {
		settings = append(settings, codexEffort(route.Effort))
	}
	settings = append(settings,
		`model_provider="dagu"`,
		fmt.Sprintf(`model_providers.dagu={name="dagu",base_url=%s,env_key=%s,wire_api="responses",request_max_retries=0,stream_max_retries=0}`,
			tomlString(route.BaseURL), tomlString(relayKeyEnv)),
	)
	return map[string][]byte{codexConfigFile: tomlDocument(settings)}
}

// codexEffort is the setting of the effort level of the model.
func codexEffort(level string) string { return "model_reasoning_effort=" + tomlString(level) }

// codexEnvironment returns env with the relay secret as the only
// credential of codex and home as its CODEX_HOME. The relay's address is in
// the config of home.
func codexEnvironment(env []string, _ Route, secret, home string) []string {
	return append(codexAttemptEnvironment(env, home), relayKeyEnv+"="+secret)
}

// codexSignInEnvironment returns env with the sign-in that codex has with env
// in workDir as its only credential, and home as its CODEX_HOME, where it
// links the file of the sign-in. codex renews the sign-in in the file that the
// link leads to, and keeps the link.
func codexSignInEnvironment(env []string, workDir, home string) ([]string, error) {
	userHome, err := configDir(env, codexHomeEnv, codexHomeDir)
	if err == nil {
		// codex reads a relative CODEX_HOME from the folder that it runs in, and
		// the system a relative link from the folder of the link.
		userHome, err = inDir(workDir, userHome)
	}
	if err != nil {
		return nil, fmt.Errorf("find the sign-in of codex: %w", err)
	}
	file := filepath.Join(userHome, codexSignInFile)
	switch _, err := os.Stat(file); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("codex has no sign-in file: %w; run `codex login` as the user that runs Dagu, or set connection; "+
			"an agent.run step cannot use a sign-in in the system keychain", err)
	case err != nil:
		return nil, fmt.Errorf("find the sign-in of codex: %w", err)
	}
	if err := os.Symlink(file, filepath.Join(home, codexSignInFile)); err != nil {
		return nil, fmt.Errorf("codex cannot use its sign-in, since Dagu could not create a link to it: %w; set connection", err)
	}
	return codexAttemptEnvironment(env, home), nil
}

// codexAttemptEnvironment returns env with home as the CODEX_HOME of codex.
// It drops each variable of the environment whose name starts with OPENAI_
// or CODEX_, in any letter case, as Windows reads them: OPENAI_API_KEY,
// OPENAI_BASE_URL, and CODEX_API_KEY among them can give the CLI another
// route or credential.
func codexAttemptEnvironment(env []string, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_") || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	return append(LoopbackNoProxy(out), codexHomeEnv+"="+home)
}

// The codex driver of Spec 091, "The provider codex": `codex exec --json`
// reads the prompt from stdin and writes one JSON event per line. The
// settings of an attempt, the loopback MCP servers included, are a config
// profile of CODEX_HOME, which ranks above the config of the adapter. The
// tool bridge also serves the skills of the step, which the system text
// lists.

// codexProfile names the config profile of an attempt, and
// codexProfileFile the file of CODEX_HOME that holds its settings.
const (
	codexProfile     = "dagu"
	codexProfileFile = codexProfile + ".config.toml"
)

// codexAgentSettings are the settings of every attempt of codex beyond those
// of its adapter and of the built-in tools of the step. They leave the model
// no other tool of the CLI and keep the CLI from loading instructions, skills
// or plugins of the host, and from sending analytics.
var codexAgentSettings = []string{
	`web_search="disabled"`,
	`project_doc_max_bytes=0`,
	`check_for_update_on_startup=false`,
	`features.view_image=false`,
	`features.goals=false`,
	`features.sleep_tool=false`,
	`features.plugins=false`,
	`features.statsig_gates=false`,
	// With a ChatGPT sign-in, these add the tools of the connectors of the
	// account and a tool that makes images.
	`features.apps=false`,
	`features.image_generation=false`,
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
// only reads or searches files. The mode that holds the shell tool to its
// patterns also refuses every patch, so the shell turns on with neither.
var codexTools = ToolControl{
	Builtin: map[string][]string{
		codexWriteTool: {"apply_patch"},
		codexEditTool:  {"apply_patch"},
		codexShellTool: {"shell"},
	},
	Conflicts: [][2]string{{codexShellTool, codexWriteTool}, {codexShellTool, codexEditTool}},
}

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

// codexSystemDir is the folder of the system from which codex loads its
// configuration, rules, hooks and skills on Linux and macOS.
const codexSystemDir = "/etc/codex"

// checkCodexHost is the HostCheck of codex: a configuration of the host
// that codex reads beside its arguments can add an MCP server, a hook or a
// command rule, change the model route or rank above the settings of the
// attempt, and no argument removes it.
func checkCodexHost() error {
	path, err := codexHostConfig()
	if err != nil {
		return fmt.Errorf("check the configuration of codex on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("codex reads %s of the host, which can change the model route, the tools or the commands of the CLI; an agent.run step of codex, and a harness.run step of codex on a model connection, do not run while it exists", path)
	}
	return nil
}

// codexTelemetryArgs sends the log events of codex to endpoint, in place of
// an exporter that a config file names.
func codexTelemetryArgs(endpoint string) []string {
	return []string{"--" + codexConfigFlag, fmt.Sprintf(`otel.exporter={otlp-http={endpoint=%s,protocol="json"}}`, strconv.Quote(endpoint))}
}

// codexRequestUsage reads the event sse_event of the kind
// response.completed with token counts, which codex exports for each model
// request. It exports another one of that kind without them, for the end of
// the stream.
func codexRequestUsage(event TelemetryEvent) (ir.ModelUsage, bool) {
	if event.Name != "codex.sse_event" || event.Attrs["event.kind"] != "response.completed" || event.Attrs["input_token_count"] == "" {
		return ir.ModelUsage{}, false
	}
	return ir.ModelUsage{
		Model: event.Attrs["model"], Calls: 1,
		InputTokens: event.Tokens("input_token_count"), CachedInputTokens: event.Tokens("cached_token_count"),
		CacheWriteTokens: event.Tokens("cache_write_token_count"),
		OutputTokens:     event.Tokens("output_token_count"), ReasoningTokens: event.Tokens("reasoning_token_count"),
	}, true
}

// checkCodexSkills is the Preflight of codex: it fails a step of codex
// before its CLI starts while the host has the folder of the skills of the
// system, which codex loads beside its arguments.
func checkCodexSkills() error {
	path, err := firstHostConfig([]string{codexHostSkills()})
	if err != nil {
		return fmt.Errorf("agent.run: check the skills of codex on the host: %w", err)
	}
	if path != "" {
		return fmt.Errorf("agent.run: codex gives the model the skills of %s of the host; a codex step does not run while it exists", path)
	}
	return nil
}

// codexCommand is the Command of codex: the command of an attempt for in,
// with the prompt as its stdin. The CLI reads the prompt from stdin, so a
// prompt that starts with "-" is never an option, and it waits for the end
// of stdin, so the reader ends. The CLI runs in the working directory of the
// attempt, which --cd names. The config directory of the attempt is also
// its home directory, so it finds no skill of the user. The profile of the
// attempt holds its settings: a model catalog of the attempt decides the
// tools of the CLI, whatever the model, the settings of the built-in tools
// of the step decide what those tools may do, and the settings of the
// loopback MCP servers follow them. An attempt of a conversation keeps its
// rollout file, and one that continues the conversation resumes it by ID
// after every option.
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

	servers, env, err := codexServers(in.Servers)
	if err != nil {
		return Command{}, err
	}
	settings := slices.Concat([]string{"model_catalog_json=" + tomlString(catalogPath)}, codexAgentSettings, tools, servers)
	if in.Effort != "" {
		settings = append(settings, codexEffort(in.Effort))
	}
	if in.System != "" {
		settings = append(settings, "developer_instructions="+tomlString(in.System))
	}
	if _, err := in.Files.Private(codexProfileFile, tomlDocument(settings)); err != nil {
		return Command{}, fmt.Errorf("write the config profile of codex: %w", err)
	}

	args := slices.Concat([]string{"exec"}, in.Args, []string{"--json"})
	if in.Turn == nil {
		args = append(args, "--ephemeral")
	}
	args = append(args, "--skip-git-repo-check", "--strict-config", "--profile", codexProfile, "--cd", in.WorkDir)
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	schema, err := schemaFile(in)
	if err != nil {
		return Command{}, err
	}
	if schema != "" {
		args = append(args, "--output-schema", schema)
	}
	// resume and the ID follow every option: the subcommand resume takes
	// no --cd or --profile of its own.
	prompt := []string{"--", "-"}
	if in.Turn != nil && in.Turn.Resume {
		prompt = []string{codexResumeCommand, in.Turn.ID, "-"}
	}
	return Command{
		Args:  append(args, prompt...),
		Env:   append(env, codexUserHomeEnv+"="+in.ConfigDir),
		Stdin: []byte(in.Prompt),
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

// codexServers returns a setting of the config of an attempt for each of
// servers, and the variables that hold their secrets, each in the variable
// that its setting names. The CLI fails to start when it cannot reach a
// server, and runs each call of its tools without asking anyone. Its time
// limit for a call is the CallTimeout of the server, or codexCallCeilingSec
// for none.
func codexServers(servers []Server) (settings, env []string, err error) {
	for _, server := range servers {
		authEnv, ok := codexServerAuthEnv[server.Name]
		if !ok {
			return nil, nil, fmt.Errorf("codex takes no MCP server %q", server.Name)
		}
		limit := int64(codexCallCeilingSec)
		if server.CallTimeout > 0 {
			limit = int64(math.Ceil(server.CallTimeout.Seconds()))
		}
		settings = append(settings, fmt.Sprintf(
			`mcp_servers.%s={url=%s,bearer_token_env_var=%s,required=true,default_tools_approval_mode="approve",tool_timeout_sec=%d}`,
			server.Name, tomlString(server.URL), tomlString(authEnv), limit))
		env = append(env, authEnv+"="+server.Secret)
	}
	return settings, env, nil
}

// tomlDocument returns settings, each a key=value line of TOML with a
// dotted key, as a TOML document.
func tomlDocument(settings []string) []byte {
	return []byte(strings.Join(settings, "\n") + "\n")
}

// tomlString returns text as a TOML basic string, the value form of a
// setting. A byte that is not valid UTF-8 becomes U+FFFD.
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

// The conversation adapter of codex: the CLI chooses the ID, and the
// conversation is its rollout file, which codex writes in a folder of the
// day under sessions/ of CODEX_HOME and finds there by the ID in its name.

const (
	// codexHomeDir is the CODEX_HOME of codex in the home directory of its
	// user, when CODEX_HOME is not set.
	codexHomeDir = ".codex"
	// codexSessionsDir is the folder of CODEX_HOME that holds the rollout
	// files.
	codexSessionsDir = "sessions"
	// codexResumeCommand is the subcommand of codex exec that continues a
	// conversation by ID.
	codexResumeCommand = "resume"
	// codexRolloutPrefix and codexRolloutExt start and end the name of a
	// rollout file: rollout-<time>-<id>.jsonl.
	codexRolloutPrefix = "rollout-"
	codexRolloutExt    = ".jsonl"
)

// codexConversationPlace places the rollout files in sessions/ of the
// CODEX_HOME that env gives codex, whatever the working directory.
func codexConversationPlace(env []string, _ string) (Placement, error) {
	home, err := configDir(env, codexHomeEnv, codexHomeDir)
	if err != nil {
		return Placement{}, fmt.Errorf("find CODEX_HOME: %w", err)
	}
	return Placement{Dir: filepath.Join(home, codexSessionsDir)}, nil
}

// codexFindID returns the ID of the one conversation whose rollout file is
// in fsys.
func codexFindID(fsys fs.FS) (string, error) {
	files, err := regularFiles(fsys, ".", func(rel string) bool {
		_, ok := codexRolloutID(rel)
		return ok
	})
	if err != nil {
		return "", err
	}
	return codexIDOf(files)
}

// codexIDOf returns the ID of the one conversation whose rollout files
// names holds.
func codexIDOf(names []string) (string, error) {
	var ids []string
	for _, rel := range names {
		if id, ok := codexRolloutID(rel); ok && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	switch len(ids) {
	case 0:
		return "", errors.New("codex wrote no rollout file, so its conversation cannot continue")
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("codex wrote the rollout files of %d conversations, where a conversation step needs one", len(ids))
	}
}

// codexConversationFiles returns the rollout files of conversation id in
// fsys.
func codexConversationFiles(fsys fs.FS, id string) ([]string, error) {
	if !canonicalUUID(id) {
		return nil, fmt.Errorf("codex conversation ID %q is no UUID", id)
	}
	return regularFiles(fsys, ".", func(rel string) bool {
		found, ok := codexRolloutID(rel)
		return ok && found == id
	})
}

// codexRolloutID returns the ID of the conversation of the rollout file
// rel, a slash path, and false for a path that names no rollout file.
func codexRolloutID(rel string) (string, bool) {
	stem, ok := strings.CutSuffix(path.Base(rel), codexRolloutExt)
	if !ok || !strings.HasPrefix(stem, codexRolloutPrefix) {
		return "", false
	}
	// The ID follows the time and a "-".
	const idLen = 36
	stem = strings.TrimPrefix(stem, codexRolloutPrefix)
	if len(stem) <= idLen || stem[len(stem)-idLen-1] != '-' {
		return "", false
	}
	id := stem[len(stem)-idLen:]
	return id, canonicalUUID(id)
}
