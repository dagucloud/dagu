// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The environment of the deployment can carry a model route of a
// proxy, a credential, and variables that pick the model, effort, or what the
// CLI loads. The step replaces or drops them (Spec 094, "Client settings";
// Spec 093, "Adapters") and keeps the operator's telemetry settings.
func TestClaudeEnvironment(t *testing.T) {
	t.Parallel()

	env := claudeEnvironment([]string{
		"PATH=/usr/bin",
		"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
		"ANTHROPIC_API_KEY=placeholder-of-the-proxy",
		"ANTHROPIC_AUTH_TOKEN=token",
		"CLAUDE_CODE_OAUTH_TOKEN=oauth",
		// Each of these gives the CLI a route that skips the relay.
		"CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_USE_VERTEX=1",
		"ANTHROPIC_BEDROCK_BASE_URL=https://bedrock.example",
		"ANTHROPIC_VERTEX_PROJECT_ID=p",
		// Each of these picks a model, an effort, a request body, a
		// permission, or what the CLI loads or runs.
		"CLAUDE_CODE_SUBAGENT_MODEL=opus",
		"CLAUDE_CODE_EFFORT_LEVEL=max",
		"CLAUDE_CODE_EXTRA_BODY={}",
		"CLAUDE_CODE_PLUGIN_DIRS=/plugins",
		"CLAUDE_CODE_SIMPLE=1",
		"CLAUDE_CODE_SHELL_PREFIX=/wrap",
		"MAX_THINKING_TOKENS=32000",
		"CLAUDE_ENV_FILE=/env.sh",
		"CLAUDE_CONFIG_DIR=/home/user/.claude",
		// Telemetry stays the operator's choice.
		"CLAUDE_CODE_ENABLE_TELEMETRY=1",
		"CLAUDE_CODE_OTEL_FLUSH_TIMEOUT_MS=100",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318",
		// Windows reads a variable in any letter case.
		"Anthropic_Auth_Token=token",
		"Claude_Code_Simple=1",
		"NO_PROXY=10.0.0.0/8, example.org",
		"no_proxy=localhost",
		"No_Proxy=internal.example",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/attempt/config")

	got := map[string][]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		got[key] = append(got[key], value)
	}
	assert.Equal(t, []string{"http://127.0.0.1:4242"}, got["ANTHROPIC_BASE_URL"])
	assert.Equal(t, []string{"the-secret"}, got["ANTHROPIC_API_KEY"])
	assert.Empty(t, got["ANTHROPIC_AUTH_TOKEN"])
	assert.Empty(t, got["Anthropic_Auth_Token"])
	assert.Empty(t, got["CLAUDE_CODE_OAUTH_TOKEN"])
	for _, name := range []string{
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_VERTEX_PROJECT_ID",
		"CLAUDE_CODE_SUBAGENT_MODEL", "CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_EXTRA_BODY", "CLAUDE_CODE_PLUGIN_DIRS",
		"CLAUDE_CODE_SIMPLE", "Claude_Code_Simple", "CLAUDE_CODE_SHELL_PREFIX", "MAX_THINKING_TOKENS", "CLAUDE_ENV_FILE",
	} {
		assert.Empty(t, got[name], name)
	}
	assert.Equal(t, []string{"/attempt/config"}, got["CLAUDE_CONFIG_DIR"])
	assert.Equal(t, []string{"1"}, got["CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"])
	assert.Equal(t, []string{"1"}, got["CLAUDE_CODE_ENABLE_TELEMETRY"])
	assert.Equal(t, []string{"100"}, got["CLAUDE_CODE_OTEL_FLUSH_TIMEOUT_MS"])
	assert.Equal(t, []string{"1"}, got["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"])
	assert.Equal(t, []string{"http://collector:4318"}, got["OTEL_EXPORTER_OTLP_ENDPOINT"])
	assert.Equal(t, []string{"/usr/bin"}, got["PATH"])
	assert.Equal(t, []string{"http://egress-proxy:3128"}, got["HTTPS_PROXY"], "the proxy for other traffic stays")
	assert.Equal(t, []string{"10.0.0.0/8,example.org,localhost,internal.example,127.0.0.1"}, got["NO_PROXY"])
	assert.Empty(t, got["No_Proxy"])
	assert.Equal(t, got["NO_PROXY"], got["no_proxy"])
}

// On the sign-in of the CLI, the attempt keeps its own config directory and
// gets no route or key of the deployment, and only the folder of the sign-in
// is the user's (Spec 093, "The own sign-in with agent.run"). The empty value
// stands for the folder of a user who sets none. A relative folder of the step
// is in its working directory, but on macOS its name is that of the entry of
// the keychain.
func TestClaudeSignInEnvironment(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	config, key, relative := filepath.Join(workDir, "config"), filepath.Join(workDir, "key"), filepath.Join(workDir, "work")
	if runtime.GOOS == "darwin" {
		relative = "work"
	}
	for name, tc := range map[string]struct {
		env  []string
		want string
	}{
		"default folder":    {want: "CLAUDE_SECURESTORAGE_CONFIG_DIR="},
		"config directory":  {env: []string{"CLAUDE_CONFIG_DIR=" + config}, want: "CLAUDE_SECURESTORAGE_CONFIG_DIR=" + config},
		"relative folder":   {env: []string{"CLAUDE_CONFIG_DIR=work"}, want: "CLAUDE_SECURESTORAGE_CONFIG_DIR=" + relative},
		"folder of sign-in": {env: []string{"CLAUDE_CONFIG_DIR=" + config, "CLAUDE_SECURESTORAGE_CONFIG_DIR=" + key}, want: "CLAUDE_SECURESTORAGE_CONFIG_DIR=" + key},
		"default sign-in":   {env: []string{"CLAUDE_CONFIG_DIR=" + config, "CLAUDE_SECURESTORAGE_CONFIG_DIR="}, want: "CLAUDE_SECURESTORAGE_CONFIG_DIR="},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, err := claudeSignInEnvironment(append([]string{
				"PATH=/usr/bin",
				"ANTHROPIC_API_KEY=key",
				"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
				"CLAUDE_CODE_OAUTH_TOKEN=token",
				"CLAUDE_CODE_USE_BEDROCK=1",
				"CLAUDE_CODE_PLUGIN_DIRS=/plugins",
			}, tc.env...), workDir, "/attempt/config")
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{
				"PATH=/usr/bin",
				"NO_PROXY=127.0.0.1,localhost",
				"no_proxy=127.0.0.1,localhost",
				"CLAUDE_CONFIG_DIR=/attempt/config",
				tc.want,
			}, env)
		})
	}
}

// The builtin tools of a step become --tools, --allowedTools and
// --disallowedTools, right before the MCP flags (Spec 091, "Flags of the
// claude provider").
func TestClaudeArgsTools(t *testing.T) {
	t.Parallel()
	shell := &ir.BuiltinShell{Allow: []string{"git diff *", "go test"}, Deny: []string{"git push *"}}
	for _, tc := range []struct {
		name  string
		tools *ir.AgentCLIConfig
		want  []string
	}{
		{"none", nil, []string{"--tools", ""}},
		{"no builtin", &ir.AgentCLIConfig{}, []string{"--tools", ""}},
		{"read", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true}},
			[]string{"--tools", "Read", "--allowedTools", "Read"}},
		{"search", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Search: true}},
			[]string{"--tools", "Grep,Glob", "--allowedTools", "Grep", "Glob"}},
		{"shell", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Shell: &ir.BuiltinShell{Allow: []string{"ls"}}}},
			[]string{"--tools", "Bash", "--allowedTools", "Bash(ls)"}},
		{"all", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Write: true, Edit: true, Search: true, Shell: shell}},
			[]string{
				"--tools", "Read,Write,Edit,Grep,Glob,Bash",
				"--allowedTools", "Read", "Write", "Edit", "Grep", "Glob", "Bash(git diff *)", "Bash(go test)",
				"--disallowedTools", "Bash(git push *)",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			command, err := claudeCommand(Input{Prompt: "Review.", System: "Be brief.", Tools: tc.tools, MCP: Delivery{Args: []string{"--strict-mcp-config", "--mcp-config", "/tmp/mcp.json"}}})
			require.NoError(t, err)
			args := command.Args
			start := slices.Index(args, "--append-system-prompt") + 2
			end := slices.Index(args, "--strict-mcp-config")
			assert.Equal(t, tc.want, args[start:end])
		})
	}
}

// The system text passes as written, its white space included.
func TestClaudeArgsSystem(t *testing.T) {
	t.Parallel()
	command, err := claudeCommand(Input{Prompt: "Review.", System: " Be brief.\n\n"})
	require.NoError(t, err)
	i := slices.Index(command.Args, "--append-system-prompt")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, " Be brief.\n\n", command.Args[i+1])
}

// harness.run gives claude -p and the prompt, then the script, on stdin.
// With stream-json input, claude reads the messages of stdin and ignores
// the prompt argument (Claude Code 2.1.353), so the prompt follows -p and
// the script is the stdin.
func TestClaudeHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "claude", nil, "claude", []string{"-p"}, "hello\n\ncontext")
	requireHarnessRun(t, "claude", map[string]any{"input_format": "text"}, "claude",
		[]string{"-p", "--input-format", "text"}, "hello\n\ncontext")
	requireHarnessRun(t, "claude", map[string]any{"input_format": "stream-json"}, "claude",
		[]string{"-p", "hello", "--input-format", "stream-json"}, "context")
	requireHarnessRun(t, "claude", map[string]any{"args": []string{"--input-format=stream-json"}}, "claude",
		[]string{"-p", "hello", "--input-format=stream-json"}, "context")
}

// agent.run gives claude the prompt as its whole stdin, so a prompt that
// starts with "-" or names a subcommand stays a prompt. Claude Code 2.1.353
// takes both as the prompt there, and reads "- x" as an unknown option
// after -p.
func TestClaudePromptStdin(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{"- Postgres", "mcp"} {
		command, err := claudeCommand(Input{Prompt: prompt})
		require.NoError(t, err)
		assert.Equal(t, prompt, string(command.Stdin))
		assert.NotContains(t, command.Args, prompt)
	}
}

// The args of an agent.run step come before the options that Dagu builds,
// and its stdin follows the prompt after a blank line.
func TestClaudeStepArgsAndStdin(t *testing.T) {
	t.Parallel()
	cli, ok := Lookup("claude")
	require.True(t, ok)
	command, err := cli.Agent.Command(Input{Prompt: "review", Stdin: "the diff", Args: []string{"--verbose", "-p"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"--verbose", "-p", "-p"}, command.Args[:3])
	assert.Equal(t, "review\n\nthe diff", string(command.Stdin))
}

// An attempt of no conversation keeps no session. A conversation starts
// with the session ID that Dagu chose and continues by it, in agent.run and
// in harness.run alike.
func TestClaudeTurnArgs(t *testing.T) {
	t.Parallel()
	const id = "6f1c1f9e-3a52-5e2b-9b8e-0c6c1d1f2a3b"
	conv := registry["claude"].Conversation
	for _, tc := range []struct {
		name string
		turn *Turn
		want []string
	}{
		{"no conversation", nil, []string{"--no-session-persistence"}},
		{"start", &Turn{ID: id}, []string{"--session-id", id}},
		{"resume", &Turn{ID: id, Resume: true}, []string{"--resume", id}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			command, err := claudeCommand(Input{Prompt: "Review.", Turn: tc.turn})
			require.NoError(t, err)
			args := command.Args
			start := slices.Index(args, "--verbose") + 1
			assert.Equal(t, tc.want, args[start:slices.Index(args, "--permission-mode")])
			if tc.turn != nil {
				assert.Equal(t, tc.want, conv.Args(*tc.turn))
			}
		})
	}
}

// claude names the folder of a working directory after its path, with each
// UTF-16 code unit that is no ASCII letter or digit as "-", and cuts a long
// name, adding a hash of the path. The cut names were measured with Claude
// Code 2.1.353.
func TestClaudeProjectFolder(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 120) + "/" + strings.Repeat("y", 100)
	for _, tc := range []struct{ dir, want string }{
		{"/home/dagu/my_repo.v2", "-home-dagu-my-repo-v2"},
		{`C:\Users\dagu\my repo`, "C--Users-dagu-my-repo"},
		{`\\server\share\work`, "--server-share-work"},
		// é is one code unit in NFC, whatever form the path has.
		{"/w/caf\u00e9", "-w-caf-"},
		{"/w/cafe\u0301", "-w-caf-"},
		// An emoji is two code units.
		{"/w/\U0001F600", "-w---"},
		{"/home/dagu/" + long, "-home-dagu-" + strings.Repeat("x", 120) + "-" + strings.Repeat("y", 68) + "-6vjh2k"},
		{`C:\Users\dagu\` + strings.ReplaceAll(long, "/", `\`), "C--Users-dagu-" + strings.Repeat("x", 120) + "-" + strings.Repeat("y", 65) + "-2apkas"},
	} {
		assert.Equal(t, tc.want, claudeProjectFolder(tc.dir), tc.dir)
	}
}

// Claude Code keeps state of a session outside its transcript, in folders
// of the config directory named by the session ID, which no turn keeps.
func TestClaudeSessionState(t *testing.T) {
	t.Parallel()
	const id = "6f1d3c2a-8b4e-5f60-9a7b-1c2d3e4f5a6b"
	assert.Equal(t, []string{"session-env/" + id, "file-history/" + id, "tasks/" + id},
		registry["claude"].Conversation.Discard(id))
}

// The sessions of a working directory are under projects/ of the config
// directory that the environment of the CLI names, or of .claude in its
// home directory, in the folder that CLAUDE_CODE_PROJECT_DIR_NAME names or
// else in that of the directory.
func TestClaudeConversationPlace(t *testing.T) {
	t.Parallel()
	conv := registry["claude"].Conversation
	const work = "/srv/my project"
	want := Placement{Dir: filepath.Join("/config", "projects", "-srv-my-project"), StateDir: "/config"}

	place, err := conv.Place([]string{"CLAUDE_CONFIG_DIR=/old", "CLAUDE_CONFIG_DIR=/config"}, work)
	require.NoError(t, err)
	assert.Equal(t, want, place)

	place, err = conv.Place([]string{homeEnv() + "=/home/dagu"}, work)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/home/dagu", ".claude", "projects", claudeProjectFolder(work)), place.Dir)

	// claude reads a relative path from the directory it runs in.
	for env, config := range map[string]string{"CLAUDE_CONFIG_DIR=conf": "conf", homeEnv() + "=home": "home/.claude"} {
		place, err = conv.Place([]string{env}, work)
		require.NoError(t, err)
		config = filepath.Join(work, config)
		assert.Equal(t, Placement{Dir: filepath.Join(config, "projects", "-srv-my-project"), StateDir: config}, place, env)
	}

	// claude takes a name of up to 64 ASCII letters, digits, "-", and "_",
	// and ignores any other, as measured with Claude Code 2.1.353.
	fallback := claudeProjectFolder(work)
	for name, folder := range map[string]string{
		"Ab-9_x": "Ab-9_x", strings.Repeat("x", 64): strings.Repeat("x", 64),
		strings.Repeat("x", 65): fallback, "a.b": fallback, "..": fallback, "caf\u00e9": fallback,
	} {
		place, err = conv.Place([]string{"CLAUDE_CONFIG_DIR=/config", "CLAUDE_CODE_PROJECT_DIR_NAME=" + name}, work)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join("/config", "projects", folder), place.Dir, name)
	}
}

// A session is its transcript and its folder of subagents and tool
// results. Other sessions of the working directory, the memory of the
// project, and links stay out.
func TestClaudeConversationFiles(t *testing.T) {
	t.Parallel()
	conv := registry["claude"].Conversation
	const id = "6f1c1f9e-3a52-5e2b-9b8e-0c6c1d1f2a3b"
	const other = "0b5d8c1e-7f2a-4c3b-9d4e-5f6a7b8c9d0e"
	file := &fstest.MapFile{Data: []byte("{}\n")}
	fsys := fstest.MapFS{
		id + ".jsonl":                    file,
		id + "/subagents/agent-a.jsonl":  file,
		id + "/tool-results/result.txt":  file,
		id + "/subagents/escape.jsonl":   &fstest.MapFile{Data: []byte("/etc/passwd"), Mode: fs.ModeSymlink},
		other + ".jsonl":                 file,
		other + "/subagents/agent.jsonl": file,
		"memory/MEMORY.md":               file,
	}
	files, err := conv.Files(fsys, id)
	require.NoError(t, err)
	assert.Equal(t, []string{id + ".jsonl", id + "/subagents/agent-a.jsonl", id + "/tool-results/result.txt"}, files)

	files, err = conv.Files(fstest.MapFS{}, id)
	require.NoError(t, err)
	assert.Empty(t, files)

	for _, bad := range []string{"", ".", "memory", strings.ToUpper(id)} {
		_, err = conv.Files(fsys, bad)
		assert.Error(t, err, bad)
	}
}

// A link at the transcript or the folder of a session would let a turn
// keep or remove a file outside the conversation, so it is an error.
func TestClaudeConversationFilesLinks(t *testing.T) {
	t.Parallel()
	conv := registry["claude"].Conversation
	const id = "6f1c1f9e-3a52-5e2b-9b8e-0c6c1d1f2a3b"
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "id_rsa"), []byte("secret"), 0o600))
	for name, link := range map[string]struct{ path, target string }{
		"transcript": {id + ".jsonl", filepath.Join(outside, "id_rsa")},
		"folder":     {id, outside},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.Symlink(link.target, filepath.Join(dir, link.path)); err != nil {
				t.Skipf("symbolic links are unavailable: %v", err)
			}
			_, err := conv.Files(os.DirFS(dir), id)
			assert.ErrorContains(t, err, "is no regular file or folder")
		})
	}
}

// A conversation step refuses the options that select, fork, or turn off a
// session, or move the CLI to another working directory, as keys and in
// args, and each short option in args.
func TestClaudeConversationRefused(t *testing.T) {
	t.Parallel()
	refused := registry["claude"].Conversation.Refused
	assert.Equal(t, []string{"fork_session", "resume", "session-id"}, refused.Keys(map[string]any{
		"resume": "x", "session-id": "x", "fork_session": false, "model": "opus", "session": "acp", "verbose": true,
	}))
	assert.Equal(t, []string{"--continue", "--resume-session-at", "--no-session-persistence", "--worktree", "--from-pr", "-r", "--"},
		refused.Args([]string{"--verbose", "--continue", "--resume-session-at", "m1", "--no-session-persistence", "--worktree=wt", "--from-pr", "12", "-r", "--"}))
}
