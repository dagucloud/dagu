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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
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
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"CODEX_HOME=/tmp/home",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// A configuration file of the host that codex loads beside its arguments,
// such as one that adds an MCP server or points a provider at another
// model catalog, is found by its path or its pattern, and its absence by
// none.
func TestFirstCodexHostConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	system := filepath.Join(dir, "etc", "config.toml")
	managed := filepath.Join(dir, "etc", "managed_config.toml")
	profile := filepath.Join(dir, "prefs", "user", "com.openai.codex.plist")
	patterns := []string{system, managed, filepath.Join(dir, "prefs", "*", "com.openai.codex.plist")}

	found, err := firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Empty(t, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(profile), 0o750))
	require.NoError(t, os.WriteFile(profile, []byte("<plist/>"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, profile, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o750))
	require.NoError(t, os.WriteFile(managed, []byte("[model_providers.openai]\nmodel_catalog_url = \"http://127.0.0.1:9/catalog\"\n"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, managed, found)

	require.NoError(t, os.WriteFile(system, []byte("[mcp_servers.ambient]\nurl = \"http://127.0.0.1:9/mcp\"\n"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, system, found)
}

// On Windows, a step of codex fails before its CLI starts, whatever the host
// holds (Spec 091, "Status").
func TestCheckCodexHostOnWindows(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "windows" {
		t.Skip("the refusal applies to Windows only")
	}
	require.ErrorIs(t, checkCodexHost(), errCodexOnWindows)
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
			for _, setting := range tc.settings {
				assert.Contains(t, args, setting)
			}

			catalogArg := args[slices.IndexFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "model_catalog_json=") })]
			path, err := strconv.Unquote(strings.TrimPrefix(catalogArg, "model_catalog_json="))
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
	command, err := codexCommand(Input{
		Attempt: Attempt{Options: map[string]any{}}, ConfigDir: home, WorkDir: work,
		Files: attemptFiles{home: home, root: t.TempDir()}, Prompt: "p", Model: "gpt-5",
		Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Shell: &ir.BuiltinShell{Allow: []string{"git status"}, Deny: []string{"git push *"}}}},
	})
	require.NoError(t, err)
	assert.Contains(t, command.Args, "projects={"+tomlString(work)+`={trust_level="untrusted"}}`)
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
