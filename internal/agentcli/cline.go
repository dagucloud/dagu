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
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider cline runs the Cline CLI.
func init() {
	define(CLI{
		Name:       "cline",
		Harness:    clineHarness,
		SkillAgent: &SkillAgent{ID: "cline"},
		Model: &ModelAdapter{
			// The Responses API is left out: the provider openai-native adds a
			// hosted image tool that no setting removes, and the CLI sends no
			// effort through openai-compatible on that API.
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat, connection.ProtocolGeminiGenerateContent,
			},
			Efforts:   []string{"low", "medium", "high", "xhigh"},
			Conflicts: []string{"key", "config", "data-dir", "zen"},
			Use:       useClineConnection,
			Environ:   clineEnvironment,
			Files:     clineConfig,
		},
		MCP: &MCP{
			Prefix: clineToolPrefix,
			// cline cuts a tool name of more than 64 characters and adds a
			// hash to it.
			MaxToolName: 64,
			Deliver:     clineDeliver,
		},
		Agent: &Driver{
			Build:  clineCommand,
			Read:   parseClineStream,
			System: true,
			Tools:  &clineTools,
			Skills: SkillFiles{Dir: clineSkillsDir},
			// The CLI has no limit of turns for one prompt.
			Turns: RelayTurns{IsTurn: clineTurnRequest},
			// The CLI connects to its MCP servers before its first model
			// request and runs on without one that it cannot reach.
			BridgeMissed:  bridgeUnreached,
			GatewayMissed: gatewayUnreached,
			ToolCalls:     streamCalls,
		},
	})
}

// clineHarness is how harness.run runs cline. The CLI reads its prompt from
// stdin, so a prompt of one word, which the CLI refuses as an argument, and a
// prompt that starts with "-" both reach it as written. It still needs a
// prompt argument to read stdin, and " " adds nothing to the prompt.
var clineHarness = Invocation{
	Binary:     "cline",
	PrefixArgs: []string{" "},
	Prompt:     Prompt{Mode: ir.HarnessPromptModeStdin},
}

// The cline adapter of Spec 093 "Adapters": an attempt of cline on a model
// connection has the config directory of the attempt as its CLINE_DIR,
// whose providers.json holds only the provider of the protocol, pointed at
// the relay of the attempt. The relay secret is the key of that provider in
// its variable.

const (
	// clineDirEnv names the config folder of cline, which holds its data
	// folder.
	clineDirEnv = "CLINE_DIR"
	// clineDataDir is the data folder of the config folder: the settings,
	// the sign-in and the sessions of the CLI.
	clineDataDir = "data"
	// clineProvidersFile is the file of the data folder that selects the
	// provider and holds its base URL, which no flag or variable sets.
	clineProvidersFile = clineDataDir + "/settings/providers.json"
	// clineModelFlag and clineThinkingFlag are the options of the model ID
	// and of the reasoning effort.
	clineModelFlag    = "model"
	clineThinkingFlag = "thinking"
	// clineSettingsTime is the updatedAt of the provider, which
	// providers.json requires. The CLI rewrites it when it runs.
	clineSettingsTime = "1970-01-01T00:00:00.000Z"
)

// clineProvider is the provider of providers.json for a protocol, and the
// path of its base URL below the relay, to which the CLI adds the path of
// each request.
type clineProvider struct {
	id, path string
}

// clineProviders are the providers of the protocols of the adapter (Spec
// 093 "Choosing the Protocol").
var clineProviders = map[connection.Protocol]clineProvider{
	connection.ProtocolAnthropicMessages:     {id: "anthropic", path: "/v1"},
	connection.ProtocolOpenAIChat:            {id: "openai-compatible"},
	connection.ProtocolGeminiGenerateContent: {id: "gemini", path: "/v1beta"},
}

// clineKeyEnvs are the variables from which the providers of clineProviders
// read their key.
var clineKeyEnvs = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY"}

// clineDroppedEnvPrefixes start the names of the variables that can give the
// CLI another config folder, provider, route or key: every variable of
// cline and of the providers of clineProviders.
var clineDroppedEnvPrefixes = []string{"CLINE_", "ANTHROPIC_", "OPENAI_", "GEMINI_", "GOOGLE_GENERATIVE_AI_"}

// clineAttemptEnv are the variables of cline of every attempt on a
// connection: the CLI runs the session in its own process, not in a hub
// daemon that would outlive the attempt with its key, sends no telemetry,
// installs no update, and runs in a folder that its new data folder does
// not list as trusted, which a CLI that asks no one otherwise refuses. The
// user's own values of these variables go with the other variables of
// cline.
var clineAttemptEnv = []string{
	"CLINE_SESSION_BACKEND_MODE=local", "CLINE_TELEMETRY_DISABLED=1", "CLINE_NO_AUTO_UPDATE=1",
	"CLINE_TRUST_WORKSPACE=1",
}

// useClineConnection sets the options of an attempt of cline on route: the
// model ID passes as written, and the effort level becomes the reasoning
// effort.
func useClineConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options[clineModelFlag] = route.Model
	}
	if route.Effort != "" {
		a.Options[clineThinkingFlag] = route.Effort
	}
}

// clineEnvironment returns env with the relay secret as the only key of
// cline. It drops each variable whose name starts with one of
// clineDroppedEnvPrefixes, in any letter case, as Windows reads them, and
// adds clineAttemptEnv and configDir as the config folder of cline, whose
// providers.json holds the relay's address.
func clineEnvironment(env []string, _ Route, secret, configDir string) []string {
	out := make([]string, 0, len(env)+len(clineAttemptEnv)+len(clineKeyEnvs)+3)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if !slices.ContainsFunc(clineDroppedEnvPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) {
			out = append(out, entry)
		}
	}
	out = append(LoopbackNoProxy(out), clineAttemptEnv...)
	out = append(out, clineDirEnv+"="+configDir)
	for _, name := range clineKeyEnvs {
		out = append(out, name+"="+secret)
	}
	return out
}

// clineConfig returns the config of cline in its config folder:
// providers.json with the provider of protocol as its only and last used
// provider, which sends the requests of the CLI to the relay at baseURL.
func clineConfig(route Route) map[string][]byte {
	provider := clineProviders[route.Protocol]
	content, _ := json.Marshal(map[string]any{
		"version":          1,
		"lastUsedProvider": provider.id,
		"providers": map[string]any{provider.id: map[string]any{
			"settings":  map[string]string{"provider": provider.id, "baseUrl": route.BaseURL + provider.path},
			"updatedAt": clineSettingsTime,
		}},
	})
	return map[string][]byte{clineProvidersFile: content}
}

// The cline driver of Spec 091, "The provider cline": `cline --json --act`
// reads the prompt from stdin and writes one JSON object per line. The
// settings of an attempt are files of its data folder, which the CLI also
// writes, and the system text is a rule of the home folder of the CLI.

// clineTools are the built-in tools of the CLI for each tool of Spec 090.
// One tool both writes and edits files: editor, or apply_patch for the
// models that the CLI gives it.
var clineTools = ToolControl{
	Builtin: map[string][]string{
		"read":   {"read_files"},
		"write":  {"editor", "apply_patch"},
		"edit":   {"editor", "apply_patch"},
		"search": {"search_codebase"},
	},
}

// clineBuiltinTools are the tools of cline 3.0.76. The settings of an
// attempt turn off each one that the step does not turn on.
var clineBuiltinTools = []string{
	"read_files", "search_codebase", "run_commands", "fetch_web_content", "editor", "apply_patch",
	clineSkillTool, "ask_question", "submit_and_exit", "spawn_agent", "ux_verifier",
	"team_spawn_teammate", "team_shutdown_teammate", "team_status", "team_task", "team_run_task",
	"team_cancel_run", "team_list_runs", "team_await_runs", "team_send_message", "team_broadcast",
	"team_read_mailbox", "team_mission_log", "team_cleanup", "team_create_outcome",
	"team_attach_outcome_fragment", "team_review_outcome_fragment", "team_finalize_outcome",
	"team_list_outcomes",
}

const (
	// clineSkillTool is the tool of the CLI that reads a skill of its
	// config folder.
	clineSkillTool = "skills"
	// clineSkillsDir is the folder of the config folder, the agent
	// directory of a step with skills, where the CLI finds the skills.
	clineSkillsDir = "skills"
	// clineGlobalSettingsFile is the file of the data folder that turns
	// the tools of the CLI off.
	clineGlobalSettingsFile = clineDataDir + "/settings/global-settings.json"
	// clineMCPSettingsFile is the file of the data folder that names the
	// MCP servers of the CLI.
	clineMCPSettingsFile = clineDataDir + "/settings/cline_mcp_settings.json"
	// clineSystemRuleFile is a rule of the home folder of the CLI, which
	// the CLI adds to its instructions.
	clineSystemRuleFile = "Documents/Cline/Rules/system.md"
	// clineSystemRule is the frontmatter of the rule of the system text,
	// which names the rule. With it, a system text that starts with its own
	// frontmatter passes as written.
	clineSystemRule = "---\nname: system\n---\n"
	// clineMaxCallSec is the longest time limit, in seconds, that the CLI
	// takes for one request to an MCP server.
	clineMaxCallSec = 3600
)

// clineHomeEnv are the variables of the home folder of the CLI, below which
// it finds the rules, the skills and the hooks of the user: HOME, and
// USERPROFILE on Windows.
var clineHomeEnv = []string{"HOME", "USERPROFILE"}

// clineOneDriveEnv are the variables that name the OneDrive folders of
// Windows, whose Documents folders also hold rules of the user. The command
// of an attempt sets each one empty, which the CLI passes over.
var clineOneDriveEnv = []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"}

// clineCommand is the Command of cline: the command of an attempt for in,
// with the prompt as its stdin. The CLI runs the prompt in act mode and
// approves each call of a tool that its settings leave on. Act mode needs
// --act: a prompt with auto-approval and no person otherwise runs in yolo
// mode, which has no skill tool. Its config
// folder is the agent directory of the skills, or the private folder, which
// also holds its data folder and is its home folder, so no setting, rule,
// skill or hook of the user loads.
func clineCommand(in Input) (Command, error) {
	if err := writeClineSettings(in); err != nil {
		return Command{}, err
	}
	config := in.ConfigDir
	if in.AgentDir != "" {
		config = in.AgentDir
	}
	attempt := Attempt{Options: in.Attempt.Options, Args: slices.Concat(in.Args, in.Attempt.Args, []string{
		"--json", "--act", "--auto-approve", "true",
		"--config", config, "--data-dir", filepath.Join(in.ConfigDir, clineDataDir),
	})}
	args, stdin, err := clineHarness.Args(attempt, in.Prompt, "")
	if err != nil {
		return Command{}, err
	}
	var env []string
	for _, name := range clineHomeEnv {
		env = append(env, name+"="+in.ConfigDir)
	}
	for _, name := range clineOneDriveEnv {
		env = append(env, name+"=")
	}
	return Command{Args: args, Env: env, Stdin: stdin}, nil
}

// writeClineSettings writes the settings of the attempt for in: the tools of
// the CLI that stay off, and the rule of the system text. The skill tool is
// on only for a step with skills. The hosted web search, which the CLI gives
// a model that it knows, is off.
func writeClineSettings(in Input) error {
	var builtin *ir.BuiltinTools
	if in.Tools != nil {
		builtin = in.Tools.Builtin
	}
	on := clineTools.Settings(builtin)
	if in.AgentDir != "" {
		on = append(on, clineSkillTool)
	}
	off := slices.DeleteFunc(slices.Clone(clineBuiltinTools), func(tool string) bool { return slices.Contains(on, tool) })
	settings, err := json.Marshal(map[string]any{
		"disabledTools": off,
		"tools":         map[string]any{"web_search": map[string]bool{"enabled": false}},
	})
	if err != nil {
		return err
	}
	if _, err := in.Files.Private(clineGlobalSettingsFile, settings); err != nil {
		return fmt.Errorf("write the settings of cline: %w", err)
	}
	// The CLI refuses a rule with no text.
	if strings.TrimSpace(in.System) == "" {
		return nil
	}
	if _, err := in.Files.Private(clineSystemRuleFile, []byte(clineSystemRule+in.System)); err != nil {
		return fmt.Errorf("write the system rule of cline: %w", err)
	}
	return nil
}

// clineToolPrefix is the Prefix of cline, which names a tool of an MCP
// server <server>__<tool>.
func clineToolPrefix(server string) string {
	return server + "__"
}

// clineMCPServer is a server of the MCP settings of an attempt.
type clineMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	// Timeout is the time limit of one request to the server, in seconds.
	Timeout int64 `json:"timeout"`
}

// clineDeliver is the Deliver of cline: the MCP settings of the data folder,
// with servers as their only servers. The secret of each server is a
// literal header, since the CLI expands no variable in a header, and the
// CLI rewrites the file when it connects, so the file is private, not
// read-only. The CLI runs each call of a tool of the servers without asking
// anyone, with the time limit of clineCallTimeout.
func clineDeliver(servers []Server, files Files) (Delivery, error) {
	entries := make(map[string]clineMCPServer, len(servers))
	for _, server := range servers {
		entries[server.Name] = clineMCPServer{
			Type:    "streamableHttp",
			URL:     server.URL,
			Headers: map[string]string{"Authorization": "Bearer " + server.Secret},
			Timeout: clineCallTimeout(server.CallTimeout),
		}
	}
	content, err := json.Marshal(map[string]any{"mcpServers": entries})
	if err != nil {
		return Delivery{}, err
	}
	if _, err := files.Private(clineMCPSettingsFile, content); err != nil {
		return Delivery{}, fmt.Errorf("write the MCP settings of cline: %w", err)
	}
	return Delivery{}, nil
}

// clineCallTimeout returns the time limit of the CLI for one call of a tool
// of a server whose CallTimeout is callTimeout: callTimeout rounded up to a
// second, and clineMaxCallSec when it is longer or 0.
func clineCallTimeout(callTimeout time.Duration) int64 {
	if callTimeout <= 0 {
		return clineMaxCallSec
	}
	return min(int64(math.Ceil(callTimeout.Seconds())), clineMaxCallSec)
}

// clineTurnRequest is the IsTurn of cline. The CLI marks none of its model
// requests, so each one counts as a turn, a retry and a compaction of the
// history included.
func clineTurnRequest(http.Header, []byte) bool {
	return true
}
