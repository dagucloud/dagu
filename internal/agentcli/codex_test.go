// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// The environment of the deployment can hold a route and a credential of
// codex in any letter case. The step drops them.
func TestCodexEnvironment(t *testing.T) {
	t.Parallel()
	env := codexEnvironment([]string{
		"PATH=/usr/bin",
		"OPENAI_API_KEY=key",
		"OPENAI_BASE_URL=http://egress-proxy:8080",
		"CODEX_API_KEY=key",
		"CODEX_HOME=/home/user/.codex",
		"openai_api_key=key",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"CODEX_HOME=/tmp/home",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// On the sign-in of the CLI, the CODEX_HOME of the attempt holds only a link
// to the file of the sign-in, and no key or route of the deployment reaches
// the CLI (Spec 093, "The own sign-in with agent.run"). A relative CODEX_HOME
// of the step is in its working directory.
func TestCodexSignInEnvironment(t *testing.T) {
	home := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Chdir(root)
	if runtime.GOOS == "windows" {
		if err := os.Symlink(root, filepath.Join(t.TempDir(), "link")); err != nil {
			t.Skipf("the system does not let the test create a link: %v", err)
		}
	}
	userHome := filepath.Join(root, "repo", "codex")
	require.NoError(t, os.MkdirAll(userHome, 0o700))
	file := filepath.Join(userHome, "auth.json")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(userHome, "config.toml"), nil, 0o600))

	env, err := codexSignInEnvironment([]string{
		"PATH=/usr/bin", "CODEX_HOME=codex", "OPENAI_API_KEY=key", "CODEX_API_KEY=key", "OPENAI_BASE_URL=http://egress-proxy:8080",
	}, "repo", home)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"CODEX_HOME=" + home,
	}, env)
	target, err := os.Readlink(filepath.Join(home, "auth.json"))
	require.NoError(t, err)
	assert.Equal(t, file, target)
	entries, err := os.ReadDir(home)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

// In a working directory that is a link, ".." of a relative CODEX_HOME is the
// parent of the folder that the link leads to, as for a CLI that runs there.
func TestCodexSignInEnvironmentLinkedWorkDir(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows takes .. from the path as written")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	release, login := filepath.Join(root, "releases", "v1"), filepath.Join(root, "releases", "login")
	require.NoError(t, os.MkdirAll(release, 0o700))
	require.NoError(t, os.Mkdir(login, 0o700))
	file := filepath.Join(login, "auth.json")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	workDir, home := filepath.Join(root, "current"), t.TempDir()
	require.NoError(t, os.Symlink(release, workDir))

	_, err = codexSignInEnvironment([]string{"CODEX_HOME=../login"}, workDir, home)
	require.NoError(t, err)
	target, err := os.Readlink(filepath.Join(home, "auth.json"))
	require.NoError(t, err)
	assert.Equal(t, file, target)
}

// Without the file of the sign-in, which is also so when the user keeps the
// sign-in in the system keychain, the error names both ways out.
func TestCodexSignInEnvironmentMissing(t *testing.T) {
	t.Parallel()
	_, err := codexSignInEnvironment([]string{"CODEX_HOME=" + t.TempDir()}, t.TempDir(), t.TempDir())
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, "run `codex login` as the user that runs Dagu, or set connection")
	require.ErrorContains(t, err, "keychain")
}

// codex has no flag for the effort, so the profile of an attempt sets it.
func TestCodexCommandEffort(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	_, err := codexCommand(Input{Model: "gpt-5", Effort: "high", ConfigDir: home, WorkDir: t.TempDir(), Files: attemptFiles{home: home, root: t.TempDir()}})
	require.NoError(t, err)
	assert.Contains(t, codexProfileSettings(t, home), `model_reasoning_effort="high"`)
}

// The config of CODEX_HOME points the provider dagu at the relay with the
// relay secret from a variable, gives the effort of the step, and turns
// off the retries of the CLI, so the relay and the step decide them.
func TestCodexConfig(t *testing.T) {
	t.Parallel()
	files := codexConfig(Route{BaseURL: "http://127.0.0.1:4242", Model: "gpt-5", Effort: "high"})
	assert.Equal(t, map[string][]byte{"config.toml": []byte(`model_reasoning_effort="high"
model_provider="dagu"
model_providers.dagu={name="dagu",base_url="http://127.0.0.1:4242",env_key="MODEL_RELAY_API_KEY",wire_api="responses",request_max_retries=0,stream_max_retries=0}
`)}, files)
}

// codexProfileSettings returns the settings of the config profile of an
// attempt in home, one per line.
func codexProfileSettings(t *testing.T, home string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "dagu.config.toml"))
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// attemptFiles is the Files of a test attempt: Private writes to home, and
// ReadOnly to a new folder of root.
type attemptFiles struct{ home, root string }

func (f attemptFiles) Private(name string, content []byte) (string, error) {
	path := filepath.Join(f.home, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, content, 0o600)
}

func (f attemptFiles) ReadOnly(name string, content []byte) (string, error) {
	dir, err := os.MkdirTemp(f.root, "file-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, content, 0o400)
}

// The built-in tools of a step decide the tools of the model catalog of the
// attempt, whatever the model, and the approval and the sandbox of the CLI.
func TestCodexCommandTools(t *testing.T) {
	t.Parallel()
	freeform := "freeform"
	for name, tc := range map[string]struct {
		builtin    *ir.BuiltinTools
		shell      string
		applyPatch *string
		settings   []string
	}{
		"none": {
			shell:    "disabled",
			settings: []string{`approval_policy="never"`, `permissions.dagu.filesystem={":root"="deny"}`},
		},
		"write and edit": {
			builtin: &ir.BuiltinTools{Write: true, Edit: true}, shell: "disabled", applyPatch: &freeform,
			settings: []string{`approval_policy="never"`, `sandbox_mode="danger-full-access"`},
		},
		"shell": {
			builtin: &ir.BuiltinTools{Shell: &ir.BuiltinShell{Allow: []string{"git status"}}}, shell: "unified_exec",
			settings: []string{`sandbox_mode="read-only"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, work := t.TempDir(), t.TempDir()
			command, err := codexCommand(Input{
				Attempt: Attempt{Options: map[string]any{}}, ConfigDir: home, WorkDir: work,
				Files: attemptFiles{home: home, root: t.TempDir()}, Prompt: "p", Model: "gpt-5",
				Tools: &ir.AgentCLIConfig{Builtin: tc.builtin},
			})
			require.NoError(t, err)
			args := command.Args
			assert.Equal(t, work, args[slices.Index(args, "--cd")+1])
			assert.Equal(t, "dagu", args[slices.Index(args, "--profile")+1])
			settings := codexProfileSettings(t, home)
			for _, setting := range tc.settings {
				assert.Contains(t, settings, setting)
			}

			catalogSetting := settings[slices.IndexFunc(settings, func(s string) bool { return strings.HasPrefix(s, "model_catalog_json=") })]
			path, err := strconv.Unquote(strings.TrimPrefix(catalogSetting, "model_catalog_json="))
			require.NoError(t, err)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var catalog struct {
				Models []struct {
					Slug               string  `json:"slug"`
					ToolMode           string  `json:"tool_mode"`
					ShellType          string  `json:"shell_type"`
					ApplyPatchToolType *string `json:"apply_patch_tool_type"`
				} `json:"models"`
			}
			require.NoError(t, json.Unmarshal(data, &catalog))
			require.Len(t, catalog.Models, 1)
			model := catalog.Models[0]
			assert.Equal(t, "gpt-5", model.Slug)
			assert.Equal(t, "direct", model.ToolMode)
			assert.Equal(t, tc.shell, model.ShellType)
			assert.Equal(t, tc.applyPatch, model.ApplyPatchToolType)
		})
	}
}

// The shell tool makes its working directory an untrusted project of codex,
// as --cd names it, and writes the rules of its patterns to CODEX_HOME.
func TestCodexCommandShell(t *testing.T) {
	t.Parallel()
	home, work := t.TempDir(), t.TempDir()
	_, err := codexCommand(Input{
		Attempt: Attempt{Options: map[string]any{}}, ConfigDir: home, WorkDir: work,
		Files: attemptFiles{home: home, root: t.TempDir()}, Prompt: "p", Model: "gpt-5",
		Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Shell: &ir.BuiltinShell{Allow: []string{"git status"}, Deny: []string{"git push *"}}}},
	})
	require.NoError(t, err)
	assert.Contains(t, codexProfileSettings(t, home), "projects={"+tomlString(work)+`={trust_level="untrusted"}}`)
	rules, err := os.ReadFile(filepath.Join(home, "rules", "dagu.rules"))
	require.NoError(t, err)
	assert.Equal(t, `prefix_rule(pattern=["git","status"], decision="allow")
prefix_rule(pattern=["git","push"], decision="forbidden")
`, string(rules))
}

// A shell pattern becomes a prefix rule of its words, without a final "*". A
// pattern that codex would not match as written, with a wildcard elsewhere
// or with quotes, is an error.
func TestCodexRules(t *testing.T) {
	t.Parallel()
	rules, err := codexRules(&ir.BuiltinShell{Allow: []string{"git  diff *", "café"}, Deny: []string{"git diff --cached *"}})
	require.NoError(t, err)
	assert.Equal(t, `prefix_rule(pattern=["git","diff"], decision="allow")
prefix_rule(pattern=["café"], decision="allow")
prefix_rule(pattern=["git","diff","--cached"], decision="forbidden")
`, string(rules))

	for _, pattern := range []string{"git * --force", "git log --format=*", `echo "a b"`, `echo it's`, `echo a\ b`} {
		_, err := codexRules(&ir.BuiltinShell{Allow: []string{"ls"}, Deny: []string{pattern}})
		assert.ErrorContains(t, err, "shell pattern", pattern)
	}
}

// codexTurnBody returns the body of a Responses request of codex whose turn
// metadata names kind.
func codexTurnBody(t *testing.T, kind string) string {
	t.Helper()
	metadata, err := json.Marshal(map[string]any{"turn_id": "t-1", "request_kind": kind})
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{
		"model": "gpt-5", "stream": true,
		"client_metadata": map[string]string{"session_id": "s-1", codexTurnMetadataKey: string(metadata)},
	})
	require.NoError(t, err)
	return string(body)
}

// A request of codex counts as a model turn unless its turn metadata names
// a kind that asks for no turn, so an unknown kind and a body that Dagu
// cannot read count.
func TestCodexTurnRequest(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body string
		turn bool
	}{
		"turn":                {codexTurnBody(t, "turn"), true},
		"compaction":          {codexTurnBody(t, "compaction"), false},
		"prewarm":             {codexTurnBody(t, "prewarm"), false},
		"memory":              {codexTurnBody(t, "memory"), false},
		"unknown kind":        {codexTurnBody(t, "review"), true},
		"no kind":             {codexTurnBody(t, ""), true},
		"no client metadata":  {`{"model":"gpt-5"}`, true},
		"no turn metadata":    {`{"model":"gpt-5","client_metadata":{"session_id":"s-1"}}`, true},
		"metadata not JSON":   {`{"client_metadata":{"x-codex-turn-metadata":"{"}}`, true},
		"metadata not a text": {`{"client_metadata":{"x-codex-turn-metadata":{"request_kind":"compaction"}}}`, true},
		"body not JSON":       {`{`, true},
	} {
		assert.Equal(t, tc.turn, codexTurnRequest(nil, []byte(tc.body)), name)
	}
}

// harness.run runs codex exec with the prompt as an argument, outside a git
// repository too, and the script on stdin.
func TestCodexHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "codex", nil, "codex", []string{"exec", "hello", "--skip-git-repo-check"}, "context")
}

// An attempt of no conversation is ephemeral. A conversation keeps its
// rollout file, and a turn that continues it names it after every option,
// since the subcommand resume takes none of them.
func TestCodexTurnArgs(t *testing.T) {
	t.Parallel()
	const id = "01a292e6-1867-7d20-ba6a-f92e1ad13074"
	for _, tc := range []struct {
		name      string
		turn      *Turn
		ephemeral bool
		tail      []string
	}{
		{"no conversation", nil, true, []string{"--", "-"}},
		{"start", &Turn{}, false, []string{"--", "-"}},
		{"resume", &Turn{ID: id, Resume: true}, false, []string{"resume", id, "-"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			command, err := codexCommand(Input{
				Attempt: Attempt{Options: map[string]any{}}, ConfigDir: home, WorkDir: t.TempDir(),
				Files: attemptFiles{home: home, root: t.TempDir()}, Prompt: "p", Model: "gpt-5", Turn: tc.turn,
			})
			require.NoError(t, err)
			args := command.Args
			assert.Equal(t, tc.ephemeral, slices.Contains(args, "--ephemeral"))
			assert.Equal(t, tc.tail, args[len(args)-len(tc.tail):])
			assert.Equal(t, "--model", args[len(args)-len(tc.tail)-2])
			assert.Equal(t, []byte("p"), command.Stdin)
		})
	}
}

// The rollout files are under sessions/ of the CODEX_HOME that the
// environment of the CLI names, wherever the CLI runs.
func TestCodexConversationPlace(t *testing.T) {
	t.Parallel()
	conv := registry["codex"].Conversation
	place, err := conv.Place([]string{"CODEX_HOME=/attempt/home"}, "/any/work")
	require.NoError(t, err)
	assert.Equal(t, Placement{Dir: filepath.Join("/attempt/home", "sessions")}, place)

	place, err = conv.Place([]string{homeEnv() + "=/home/dagu"}, "/any/work")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/home/dagu", ".codex", "sessions"), place.Dir)
}

// The first turn learns the ID from the name of the one rollout file that
// codex wrote in its folder of the day. Later turns take that file.
func TestCodexConversationFiles(t *testing.T) {
	t.Parallel()
	conv := registry["codex"].Conversation
	const id = "01a292e6-1867-7d20-ba6a-f92e1ad13074"
	const other = "01a282c2-5a0d-7111-8776-c249956b4a68"
	file := &fstest.MapFile{Data: []byte("{}\n")}
	rollout := "2026/12/20/rollout-2026-12-20T19-01-22-" + id + ".jsonl"
	fsys := fstest.MapFS{
		rollout:                               file,
		"2026/12/20/format.jsonl":             file,
		"2026/12/20/rollout-" + id + ".jsonl": file,
		"2026/12/20/rollout-2026-12-20T19-01-22-" + id + ".json":  file,
		"2026/12/20/rollout-2026-12-20T19-01-22-" + other + ".jl": file,
	}
	found, err := conv.FindID(fsys)
	require.NoError(t, err)
	assert.Equal(t, id, found)
	files, err := conv.Files(fsys, id)
	require.NoError(t, err)
	assert.Equal(t, []string{rollout}, files)
	found, err = conv.IDOf(files)
	require.NoError(t, err)
	assert.Equal(t, id, found, "the names of the files of a conversation name its ID")

	_, err = conv.FindID(fstest.MapFS{"2026/12/20/format.jsonl": file})
	assert.ErrorContains(t, err, "no rollout file")
	fsys["2026/12/21/rollout-2026-12-21T08-00-00-"+other+".jsonl"] = file
	_, err = conv.FindID(fsys)
	assert.ErrorContains(t, err, "2 conversations")
	_, err = conv.Files(fsys, "..")
	assert.Error(t, err)
}

// A conversation step refuses the options that turn off the session or run
// it away from its rollout file, and each short option in args.
func TestCodexConversationRefused(t *testing.T) {
	t.Parallel()
	refused := registry["codex"].Conversation.Refused
	assert.Equal(t, []string{"ephemeral"}, refused.Keys(map[string]any{"ephemeral": true, "json": true}))
	assert.Equal(t, []string{"--worktree", "--cloud", "--remote", "-C"},
		refused.Args([]string{"--json", "--worktree", "--cloud", "--remote=ws://x", "-C", "/tmp"}))
}
