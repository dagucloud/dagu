// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"golang.org/x/text/unicode/norm"
)

// The provider claude runs Claude Code.
func init() {
	define(CLI{
		Name:       "claude",
		Harness:    claudeHarness,
		SkillAgent: &SkillAgent{ID: "claude-code", Root: ".claude", DirOption: "--add-dir"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolAnthropicMessages},
			Aliases:   []string{"fable", "haiku", "opus", "sonnet"},
			Conflicts: []string{"settings", claudeSettingSourcesFlag},
			Use:       useClaudeConnection,
			Environ:   claudeEnvironment,
		},
		Telemetry: &Telemetry{Environ: claudeTelemetryEnviron, Usage: claudeRequestUsage},
		Live: &Live{
			Args:       claudeStreamArgs,
			Format:     Refusal{"outputformat"},
			Activities: claudeActivities,
			Text:       claudeText,
		},
		MCP: &MCP{
			Prefix:      mcpToolPrefix,
			MaxToolName: 64,
			Deliver:     claudeMCPConfig,
			Harness: &MCPHarness{
				Refused: []string{"mcpconfig", "strictmcpconfig", "allowedtools", "disallowedtools", "permissionprompttool"},
				Approve: claudeApprove,
			},
		},
		Agent: &Driver{
			// The managed settings, MCP servers and memory of the system.
			SystemDir:     "/etc/claude-code",
			Build:         claudeCommand,
			Read:          parseClaudeStream,
			Watch:         claudeWatch,
			Activities:    claudeActivities,
			System:        true,
			SignIn:        &HostSignIn{Command: "claude auth login", folderEnv: claudeSignInFolderEnv, Environ: claudeSignInEnvironment},
			Tools:         &claudeTools,
			Skills:        SkillFiles{Dir: claudeSkillsDir},
			Schema:        true,
			Turns:         CLITurns{},
			BridgeMissed:  claudeBridgeMissed,
			GatewayMissed: claudeGatewayMissed,
			ToolCalls:     streamCalls,
		},
		Conversation: &Conversation{
			NewID:       derivedConversationID,
			Place:       claudeConversationPlace,
			RealWorkDir: true,
			Files:       claudeConversationFiles,
			Discard:     claudeSessionState,
			Args:        claudeTurnArgs,
			// --resume-session-at rewinds the session, --from-pr and
			// --teleport resume another one, and --cloud,
			// --environment, and --bg run one away from the files of the
			// conversation.
			Refused: Refusal{
				"resume", "resumesessionat", "continue", "sessionid", "forksession", "nosessionpersistence", "worktree",
				"frompr", "teleport", "cloud", "environment", "bg", "background",
			},
			Env: claudeSessionEnv,
		},
		Sandbox: &Sandbox{
			// Claude Code takes the option as root only beside IS_SANDBOX=1,
			// which each command of a sandbox has. --restricted refuses
			// it, and --settings can set the permission mode, which it
			// would replace.
			Unattended: map[string]any{"dangerously-skip-permissions": true},
			Permission: Refusal{
				"dangerouslyskippermissions", "allowdangerouslyskippermissions", "permissionmode", "allowedtools",
				"restricted", "permissionprompts", "permissionprompttool", "settings",
			},
			Release:     &claudeRelease,
			NotSignedIn: "Not logged in · Please run /login",
			KeyEnv:      "ANTHROPIC_API_KEY",
			// Each wins over a sign-in in the order of credentials of
			// Claude Code: a token, a profile, workload identity
			// federation, or another provider.
			CredentialEnv: []string{
				"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_PROFILE", "ANTHROPIC_FEDERATION_RULE_ID",
				"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
				"CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
			},
			// Claude Code 2.1.144 and later find the credential store in
			// the folder of this variable, and the rest in
			// CLAUDE_CONFIG_DIR. An earlier one ignores it.
			SignIn: &SignIn{
				Files: []string{".credentials.json"},
				Env:   claudeSignInDirEnv,
				Args:  []string{"auth", "login"},
			},
		},
	})
}

// claudeRelease is the native Linux build of Claude Code that Anthropic
// publishes, with the digests of its manifest.
var claudeRelease = Release{
	Version: claudeVersion,
	Builds: []Build{
		{Arch: "amd64", Libc: LibcGNU, URL: claudeBuildURL + "linux-x64/claude", SHA256: "6c8bbf41f69362e84ab62bfc261cd6d191de8c8c004fe4c4a93774e4c08df399"},
		{Arch: "amd64", Libc: LibcMusl, URL: claudeBuildURL + "linux-x64-musl/claude", SHA256: "c9d8ec0b92b337fa34e2ee6a4baebb2f4bef29b0f9ba414ae0257765842a4482"},
		{Arch: "arm64", Libc: LibcGNU, URL: claudeBuildURL + "linux-arm64/claude", SHA256: "c0a351036fc325af165946ea617f801764388bfa24adf211f778fcbcefb5b75c"},
		{Arch: "arm64", Libc: LibcMusl, URL: claudeBuildURL + "linux-arm64-musl/claude", SHA256: "1a7a3e4d4031ab7509dc022bb997682e517eb7ec98ea66e5bfc78ef7c63f8e49"},
	},
}

const (
	// claudeVersion is the version of claudeRelease.
	claudeVersion = "2.1.353"
	// claudeBuildURL is the address of the folder of the builds of
	// claudeRelease, by platform.
	claudeBuildURL = "https://downloads.claude.ai/claude-code-releases/" + claudeVersion + "/"
)

// claudeHarness is how harness.run runs claude. The prompt goes on stdin,
// where claude -p reads it to its end, so a prompt is never read as an
// option or a subcommand.
var claudeHarness = Invocation{
	Binary:   "claude",
	Prompt:   claudeStdinPrompt,
	promptOf: claudePrompt,
}

// claudeStdinPrompt is the prompt of claude on stdin, after -p.
var claudeStdinPrompt = Prompt{Mode: ir.HarnessPromptModeStdin, Flag: "-p"}

// claudePrompt is where claude, which inv runs, takes the prompt of
// attempt a. With --input-format other than text among the flags of the
// attempt, claude reads stdin as stream-json messages and ignores the
// prompt, so the prompt follows -p and the script of the step is the stdin,
// as the messages.
func claudePrompt(inv Invocation, a Attempt) Prompt {
	option := claudeInputOption(inv.Flags(a.Options))
	if option == "" {
		return claudeStdinPrompt
	}
	return Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p", NotText: option}
}

// claudeInputOption returns the option among flags, the arguments of the
// options of an attempt, whose last value sets --input-format to other than
// text, or "".
func claudeInputOption(flags []string) string {
	var option, format string
	for i, arg := range flags {
		name, ok := argOption(arg)
		if !ok || isShortOption(name) || optionKey(name) != claudeInputFormatOption {
			continue
		}
		option, format = name, ""
		if _, value, joined := strings.Cut(arg, "="); joined {
			format = value
		} else if i+1 < len(flags) {
			format = flags[i+1]
		}
	}
	if option == "" || format == claudeTextInput {
		return ""
	}
	return option
}

const (
	// claudeInputFormatOption is the option that sets the format of the
	// stdin of claude -p, as optionKey names it.
	claudeInputFormatOption = "inputformat"
	// claudeTextInput is the input format in which claude reads its stdin
	// as the text of the prompt.
	claudeTextInput = "text"
	// claudeConfigDirEnv names the config directory of Claude Code, which
	// holds its settings, its login, and its state.
	claudeConfigDirEnv = "CLAUDE_CONFIG_DIR"
	// claudeSignInDirEnv names the folder of the sign-in of Claude Code when
	// it is not the config directory. An empty value is the folder of a user
	// who sets no config directory.
	claudeSignInDirEnv = "CLAUDE_SECURESTORAGE_CONFIG_DIR"
	// claudeHostRoutingEnv makes Claude Code ignore the provider, endpoint,
	// and credential variables of its settings files, so no settings file,
	// managed ones included, routes the CLI past the relay.
	claudeHostRoutingEnv = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"
	// claudeSettingSourcesFlag selects the settings files that Claude Code
	// loads. Only "user", the empty config directory, is passed, so no
	// project or local settings file sets a variable or a credential.
	claudeSettingSourcesFlag = "setting-sources"
	// claudeEffortFlag is the effort level of the model.
	claudeEffortFlag = "effort"
)

// useClaudeConnection sets the options of an attempt of claude on route:
// the model ID and the effort level pass as written, and only the settings
// of the empty config directory load.
func useClaudeConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options["model"] = route.Model
	}
	if route.Effort != "" {
		a.Options[claudeEffortFlag] = route.Effort
	}
	a.Options[claudeSettingSourcesFlag] = "user"
}

// claudeEnvironment returns env with the relay of route as the only route
// and credential of claude, routing that no settings file overrides, and
// configDir as its config directory.
func claudeEnvironment(env []string, route Route, secret, configDir string) []string {
	return append(claudeAttemptEnvironment(env, configDir),
		"ANTHROPIC_BASE_URL="+route.BaseURL,
		"ANTHROPIC_API_KEY="+secret,
		claudeHostRoutingEnv+"=1",
	)
}

// claudeSignInFolderEnv are the variables that can name the folder of the
// sign-in, in the order in which claude takes them.
var claudeSignInFolderEnv = []string{claudeSignInDirEnv, claudeConfigDirEnv}

// claudeSignInEnvironment returns env with the sign-in that claude has with
// env in workDir as its only credential, and configDir as its config
// directory. On macOS, the value as written names the entry of the keychain:
// the sign-in of a user who sets no config directory is only under the empty
// value, not under the path of the default folder.
func claudeSignInEnvironment(env []string, workDir, configDir string) ([]string, error) {
	_, signInDir := firstEnv(env, claudeSignInFolderEnv...)
	if signInDir != "" && runtime.GOOS != "darwin" {
		// The CLI can run in another folder than that of the step.
		var err error
		if signInDir, err = inDir(workDir, signInDir); err != nil {
			return nil, fmt.Errorf("find the sign-in of claude: %w", err)
		}
	}
	return append(claudeAttemptEnvironment(env, configDir), claudeSignInDirEnv+"="+signInDir), nil
}

// claudeAttemptEnvironment returns env with configDir as the config
// directory of claude, and 127.0.0.1 and localhost in NO_PROXY, so that a
// proxy of the deployment never gets a request for a loopback server of the
// attempt. It drops each variable that can pick the CLI's model, route, key,
// effort, permissions, or what it loads, in any letter case, as Windows
// reads them: every ANTHROPIC_ and CLAUDE_CODE_ variable but those of
// telemetry, which stay the operator's choice, and each of claudeLoneEnv.
func claudeAttemptEnvironment(env []string, configDir string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "ANTHROPIC_") || (strings.HasPrefix(key, "CLAUDE_CODE_") && !claudeTelemetry(key)) ||
			slices.Contains(claudeLoneEnv, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(LoopbackNoProxy(out), claudeConfigDirEnv+"="+configDir)
}

// claudeLoneEnv are the variables outside the ANTHROPIC_ and CLAUDE_CODE_
// families that claudeAttemptEnvironment drops: the config directory and the
// folder of the sign-in, which the attempt sets, the thinking budget, a script
// that runs before each shell command, and the switch that removes the
// built-in subagents.
var claudeLoneEnv = []string{claudeConfigDirEnv, claudeSignInDirEnv, "MAX_THINKING_TOKENS", "CLAUDE_ENV_FILE", "CLAUDE_AGENT_SDK_DISABLE_BUILTIN_AGENTS"}

// claudeTelemetryEnv are the CLAUDE_CODE_ variables of the telemetry of the
// CLI, beside those that start with CLAUDE_CODE_OTEL_: whether it exports
// metrics, logs, and traces and passes on the trace context, whether it
// sends Anthropic telemetry and feature-flag requests, and the client
// certificate of an OTLP exporter over HTTP. The relay is a loopback HTTP
// address, so that certificate reaches no model route.
var claudeTelemetryEnv = []string{
	"CLAUDE_CODE_ENABLE_TELEMETRY",
	"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA",
	"CLAUDE_CODE_PROPAGATE_TRACEPARENT",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	"CLAUDE_CODE_DISABLE_FEATURE_FLAGS",
	"CLAUDE_CODE_CLIENT_CERT",
	"CLAUDE_CODE_CLIENT_KEY",
	"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",
}

// claudeTelemetry reports whether the CLAUDE_CODE_ variable key, in upper
// case, sets the telemetry of the CLI.
func claudeTelemetry(key string) bool {
	return strings.HasPrefix(key, "CLAUDE_CODE_OTEL_") || slices.Contains(claudeTelemetryEnv, key)
}

// claudeTelemetryEnviron sends the log events of claude to endpoint,
// uncompressed whatever compression the operator set for OTLP, and leaves
// its metrics as the operator set them.
func claudeTelemetryEnviron(endpoint string) []string {
	return []string{
		"CLAUDE_CODE_ENABLE_TELEMETRY=1",
		"OTEL_LOGS_EXPORTER=otlp",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/json",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION=none",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=" + endpoint,
	}
}

// claudeRequestUsage reads the event api_request, which claude exports for
// each model request. Its input_tokens leaves out the tokens that the cache
// read and wrote.
func claudeRequestUsage(event TelemetryEvent) (ir.ModelUsage, bool) {
	if event.Name != "api_request" {
		return ir.ModelUsage{}, false
	}
	read, written := event.Tokens("cache_read_tokens"), event.Tokens("cache_creation_tokens")
	return ir.ModelUsage{
		Model: event.Attrs["model"], Calls: 1,
		InputTokens: event.Tokens("input_tokens") + read + written, CachedInputTokens: read, CacheWriteTokens: written,
		OutputTokens: event.Tokens("output_tokens"),
	}, true
}

// claudeMCPServer is a server of the MCP config of an attempt.
type claudeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// claudeMCPConfig writes the MCP config of an attempt with servers, in the
// order of their names, and returns the arguments that make them the only
// MCP servers of the CLI. A header carries a secret of the attempt, so the
// config goes to its file and nowhere else.
func claudeMCPConfig(servers []Server, files Files) (Delivery, error) {
	config := make(map[string]claudeMCPServer, len(servers))
	for _, server := range servers {
		config[server.Name] = claudeMCPServer{
			Type:    "http",
			URL:     server.URL,
			Headers: map[string]string{"Authorization": "Bearer " + server.Secret},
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
	return Delivery{Args: []string{"--strict-mcp-config", "--mcp-config", path}}, nil
}

// claudeApprove returns the allow rule of each tool of gateway, with the
// flag that takes them, or nil when it offers none.
func claudeApprove(gateway Server) []string {
	if len(gateway.Tools) == 0 {
		return nil
	}
	args := []string{"--allowedTools"}
	for _, name := range gateway.Tools {
		args = append(args, mcpToolPrefix(gateway.Name)+name)
	}
	return args
}

// claudeTools are the built-in tools of the CLI for each tool of Spec 090.
var claudeTools = ToolControl{
	Builtin: map[string][]string{
		"read": {"Read"}, "write": {"Write"}, "edit": {"Edit"}, "search": {"Grep", "Glob"}, "shell": {claudeShellTool},
	},
}

const (
	// claudeShellTool is the shell tool of the CLI, which the shell patterns
	// of a step allow and deny.
	claudeShellTool = "Bash"
	// claudeSkillTool is the tool of the CLI that reads a mounted skill.
	claudeSkillTool = "Skill"
)

// claudeSkillsDir is the folder of the agent directory where the CLI finds
// the skills. The agent directory is the config directory of the CLI, whose
// skills load under the setting source "user". The CLI loads the skills of
// a folder of --add-dir only under the setting source "project", which
// would also load the settings of the working directory.
const claudeSkillsDir = "skills"

// claudeCommand is the Command of claude: the arguments of an attempt for
// in, in the order of Spec 091, "Flags of the claude provider". A flag is
// absent when its key is absent, and no key of the step becomes a free
// flag. The CLI gets only the built-in tools of the step, and loads only the
// settings of the empty config directory of its attempt (Spec 093, "CLIs"),
// or of the agent directory when a skill is mounted. The prompt is the whole
// stdin, so a prompt is never read as an option or a subcommand. An attempt
// of a conversation keeps its session, with the arguments of its turn in
// place of --no-session-persistence.
func claudeCommand(in Input) (Command, error) {
	args := slices.Concat(in.Args, []string{"-p"}, claudeStreamArgs)
	if in.Turn != nil {
		args = append(args, claudeTurnArgs(*in.Turn)...)
	} else {
		args = append(args, "--no-session-persistence")
	}
	args = append(args, "--permission-mode", "dontAsk")
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--"+claudeEffortFlag, in.Effort)
	}
	if in.System != "" {
		args = append(args, "--append-system-prompt", in.System)
	}
	args = append(args, claudeToolArgs(in)...)
	args = append(args, in.MCP.Args...)
	if in.MaxTurns != nil {
		args = append(args, "--max-turns", strconv.Itoa(*in.MaxTurns))
	}
	if in.SchemaJSON != "" {
		args = append(args, "--json-schema", in.SchemaJSON)
	}
	command := Command{Args: append(args, "--"+claudeSettingSourcesFlag, "user"), Stdin: []byte(in.Prompt)}
	if in.AgentDir != "" {
		command.Env = []string{claudeConfigDirEnv + "=" + in.AgentDir}
	}
	return command, nil
}

// claudeToolArgs returns --tools with the built-in tools of the step of in,
// then the allow rules of those tools and of the loopback MCP servers, and
// the deny rules (Spec 091, "Flags of the claude provider"). Each rule is
// one argument. The shell tool is allowed only through its patterns.
func claudeToolArgs(in Input) []string {
	var names, allow, deny []string
	if in.Tools != nil && in.Tools.Builtin != nil {
		b := in.Tools.Builtin
		names = claudeTools.Settings(b)
		allow = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == claudeShellTool })
		if b.Shell != nil {
			for _, pattern := range b.Shell.Allow {
				allow = append(allow, claudeShellTool+"("+pattern+")")
			}
			for _, pattern := range b.Shell.Deny {
				deny = append(deny, claudeShellTool+"("+pattern+")")
			}
		}
	}
	// The tool Skill reads the mounted skills, which --tools would remove.
	if in.AgentDir != "" {
		names = append(names, claudeSkillTool)
		allow = append(allow, claudeSkillTool)
	}
	for _, server := range in.Servers {
		for _, tool := range server.Tools {
			allow = append(allow, mcpToolPrefix(server.Name)+tool)
		}
	}
	args := []string{"--tools", strings.Join(names, ",")}
	if len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if len(deny) > 0 {
		args = append(append(args, "--disallowedTools"), deny...)
	}
	return args
}

// The conversation adapter of claude: Dagu chooses the session ID, and the
// session is the transcript <id>.jsonl with the folder <id>/ of its
// subagents and tool results, in the folder of the working directory under
// projects/ of the config directory.

const (
	// claudeProjectDirNameEnv names, in place of the working directory,
	// the folder of the sessions under projects/.
	claudeProjectDirNameEnv = "CLAUDE_CODE_PROJECT_DIR_NAME"
	// claudeMaxProjectDirName is the longest CLAUDE_CODE_PROJECT_DIR_NAME
	// that claude takes.
	claudeMaxProjectDirName = 64
	// claudeHomeConfigDir is the config directory of claude in the home
	// directory of its user, when CLAUDE_CONFIG_DIR is not set.
	claudeHomeConfigDir = ".claude"
	// claudeProjectsDir is the folder of the config directory that holds a
	// folder of sessions for each working directory.
	claudeProjectsDir = "projects"
	// claudeTranscriptExt ends the name of the transcript of a session.
	claudeTranscriptExt = ".jsonl"
	// claudeMaxProjectFolder is the longest name of the folder of a working
	// directory that claude keeps whole.
	claudeMaxProjectFolder = 200
)

// claudeSessionEnv are the variables of Claude Code 2.1.353 that, by their
// names, resume another session, its transcript, or its interrupted turn,
// fork each message into a new session, keep the task list in a shared
// list, run the session remotely, or move it to another working directory.
// The list is best-effort: Claude Code does not document them.
var claudeSessionEnv = []string{
	"CLAUDE_CODE_RESUME_FROM_SESSION", "CLAUDE_CODE_RESUME_TRANSCRIPT_PATH", "CLAUDE_CODE_RESUME_INTERRUPTED_TURN",
	"CLAUDE_CODE_FORK_EACH_MESSAGE", "CLAUDE_CODE_TASK_LIST_ID",
	"CLAUDE_CODE_REMOTE", "CLAUDE_CODE_REMOTE_SESSION_ID", "CLAUDE_CODE_TELEPORT_MOVE",
	"CLAUDE_CODE_HOST_WORKTREE", "CLAUDE_CODE_LAZY_WORKTREE",
}

// claudeSessionStateDirs are the folders of the config directory in which
// Claude Code keeps state of a session outside its transcript, each in a
// folder named by the session ID: the environment that hooks give the
// session, the copies of files from before the agent edited them, and the
// task list. A resumed session needs none of them: the transcript holds
// every message, and the copies serve only an interactive rewind. They hold
// content of the working directory, so no turn keeps them.
var claudeSessionStateDirs = []string{"session-env", "file-history", "tasks"}

// claudeSessionState returns the folders of the state of session id that
// no turn keeps.
func claudeSessionState(id string) []string {
	dirs := make([]string, len(claudeSessionStateDirs))
	for i, dir := range claudeSessionStateDirs {
		dirs[i] = dir + "/" + id
	}
	return dirs
}

// claudeTurnArgs returns the arguments of turn: --session-id for the turn
// that starts the conversation, and --resume for one that continues it.
func claudeTurnArgs(turn Turn) []string {
	if turn.Resume {
		return []string{"--resume", turn.ID}
	}
	return []string{"--session-id", turn.ID}
}

// claudeConversationPlace places the sessions in the config directory that
// env gives claude, CLAUDE_CONFIG_DIR or .claude in the home directory,
// under projects/ in the folder that CLAUDE_CODE_PROJECT_DIR_NAME of env
// names, or else in the folder of workDir.
func claudeConversationPlace(env []string, workDir string) (Placement, error) {
	config, err := configDir(env, claudeConfigDirEnv, claudeHomeConfigDir)
	if err != nil {
		return Placement{}, fmt.Errorf("find the config directory of claude: %w", err)
	}
	// claude reads a relative path from workDir. A Windows path such as \config or
	// C:config is not absolute, but does not start at workDir either.
	if !filepath.IsAbs(config) && filepath.VolumeName(config) == "" && !os.IsPathSeparator(config[0]) {
		config = filepath.Join(workDir, config)
	}
	folder := envValue(env, claudeProjectDirNameEnv)
	if !claudeProjectDirName(folder) {
		folder = claudeProjectFolder(workDir)
	}
	return Placement{Dir: filepath.Join(config, claudeProjectsDir, folder), StateDir: config}, nil
}

// claudeProjectDirName reports whether claude takes name, the value of
// CLAUDE_CODE_PROJECT_DIR_NAME, as the folder of the sessions: a name of
// ASCII letters, digits, "-", and "_", at most claudeMaxProjectDirName
// long. claude ignores any other value.
func claudeProjectDirName(name string) bool {
	return name != "" && len(name) <= claudeMaxProjectDirName && strings.IndexFunc(name, func(r rune) bool {
		return r >= utf8.RuneSelf || !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
	}) < 0
}

// claudeProjectFolder returns the name that claude gives the folder of the
// sessions of dir, an absolute path with no symbolic link: dir in Unicode
// NFC with each UTF-16 code unit that is no ASCII letter or digit as "-". A
// longer name than claudeMaxProjectFolder keeps that many characters, then
// "-" and claudePathHash of dir.
func claudeProjectFolder(dir string) string {
	dir = norm.NFC.String(dir)
	var b strings.Builder
	for _, r := range dir {
		if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
			continue
		}
		b.WriteString(strings.Repeat("-", utf16.RuneLen(r)))
	}
	name := b.String()
	if len(name) <= claudeMaxProjectFolder {
		return name
	}
	return name[:claudeMaxProjectFolder] + "-" + claudePathHash(dir)
}

// claudePathHash returns the djb2 hash of the UTF-16 code units of dir as a
// 32-bit signed integer, without its sign, in base 36.
func claudePathHash(dir string) string {
	var hash int32
	for _, unit := range utf16.Encode([]rune(dir)) {
		hash = hash<<5 - hash + int32(unit)
	}
	return strconv.FormatInt(max(int64(hash), -int64(hash)), 36)
}

// claudeConversationFiles returns the transcript of session id in fsys and
// the files of its folder.
func claudeConversationFiles(fsys fs.FS, id string) ([]string, error) {
	if !canonicalUUID(id) {
		return nil, fmt.Errorf("claude session ID %q is no UUID", id)
	}
	all := func(string) bool { return true }
	transcript, err := regularFiles(fsys, id+claudeTranscriptExt, all)
	if err != nil {
		return nil, err
	}
	folder, err := regularFiles(fsys, id, all)
	if err != nil {
		return nil, err
	}
	// "." sorts before "/", so the transcript comes first.
	return append(transcript, folder...), nil
}
