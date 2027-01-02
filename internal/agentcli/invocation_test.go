// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// requireHarnessRun checks how harness.run runs the built-in CLI name with
// the prompt "hello" and the script "context", and with the keys options
// above the defaults of the CLI: its binary, its arguments and its stdin.
func requireHarnessRun(t *testing.T, name string, options map[string]any, binary string, args []string, stdin string) {
	t.Helper()
	cli, ok := Lookup(name)
	require.True(t, ok, name)
	attempt := Attempt{Options: map[string]any{}}
	maps.Copy(attempt.Options, cli.Harness.Defaults)
	maps.Copy(attempt.Options, options)
	gotArgs, gotStdin, err := cli.Harness.Args(attempt, "hello", "context")
	require.NoError(t, err)
	assert.Equal(t, binary, cli.Harness.Binary)
	assert.Equal(t, args, gotArgs)
	assert.Equal(t, stdin, string(gotStdin))
}

func TestFlags(t *testing.T) {
	t.Run("reserved_keys_skipped", func(t *testing.T) {
		flags := Invocation{}.Flags(map[string]any{
			"provider": "claude",
			"fallback": []any{
				map[string]any{"provider": "codex"},
			},
			// DAG defaults pass the ACP policy to every step, including CLI ones.
			"acp_permission": "allow",
		})
		assert.Empty(t, flags)
	})

	t.Run("bool_number_and_array", func(t *testing.T) {
		flags := Invocation{}.Flags(map[string]any{
			"bare":           true,
			"max-turns":      20,
			"max-budget-usd": 5.5,
			"allow-tool":     []any{"shell(git:*)", "write"},
		})
		assert.Equal(t, []string{
			"--allow-tool", "shell(git:*)",
			"--allow-tool", "write",
			"--bare",
			"--max-budget-usd", "5.5",
			"--max-turns", "20",
		}, flags)
	})

	t.Run("builtin_flags_normalize_underscores", func(t *testing.T) {
		flags := Invocation{}.Flags(map[string]any{
			"full_auto":           true,
			"max_turns":           20,
			"skip_git_repo_check": true,
		})
		assert.Equal(t, []string{
			"--full-auto",
			"--max-turns", "20",
			"--skip-git-repo-check",
		}, flags)
	})

	t.Run("args_follow_as_written", func(t *testing.T) {
		flags := Invocation{}.Flags(map[string]any{
			"model": "sonnet",
			"args":  []string{"--max-turns", "007", "--model=x y"},
		})
		assert.Equal(t, []string{"--model", "sonnet", "--max-turns", "007", "--model=x y"}, flags)
	})

	// dsh reads its launcher options, such as --patch, only before the
	// first option of the app, such as --model.
	t.Run("args_follow_leading_options", func(t *testing.T) {
		flags := registry["deepseek"].Harness.Flags(map[string]any{
			"model": "m",
			"args":  []string{"--patch", "x.json"},
		})
		assert.Equal(t, []string{"--patch", "x.json", "--model", "m"}, flags)
	})

	t.Run("definition_overrides_flag_tokens", func(t *testing.T) {
		flags := Custom(&ir.HarnessDefinition{
			FlagStyle:   ir.HarnessFlagStyleSingleDash,
			OptionFlags: map[string]string{"allow-tool": "--allowedTool"},
		}).Flags(map[string]any{
			"provider":   "gemini",
			"model":      "gemini-2.5-pro",
			"allow-tool": []any{"shell(git:*)"},
		})
		assert.Equal(t, []string{
			"--allowedTool", "shell(git:*)",
			"-model", "gemini-2.5-pro",
		}, flags)
	})
}

// prompt and stdin are inputs only in the with of a step, which the load
// takes them out of; in a fallback entry or the defaults they are flags.
func TestFlagKeys(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"max_turns", "mcp-servers", "prompt", "stdin"}, FlagKeys(map[string]any{
		"provider": "claude", "prompt": "hi", "stdin": "x", "prompt_files": []any{}, "model": "sonnet",
		"session": "s", "args": []any{}, "mcp_servers": []any{}, "mcp-servers": "x", "max_turns": 5,
	}))
}

// The arguments of args are no options for the checks of a model connection,
// of MCP servers and of skills, except by the names they spell.
func TestArgOptions(t *testing.T) {
	t.Parallel()
	args := []string{"--config=model_provider=x", "--profile", "work", "-cx=y", "--json", "-", "-5", "--", "--cd", "/tmp"}

	codex := ModelConnection{Provider: "codex", Name: "openai"}
	assert.Equal(t, []string{"--config", "--profile", "-c"}, codex.ConflictingArgs(args))
	assert.ErrorContains(t, codex.ArgConflict("-c"), `Dagu cannot tell whether the short option "-c" changes`)
	assert.ErrorContains(t, codex.ArgConflict("--config"), `option_conflict: option "--config" changes`)
	// --provider would replace the provider dagu of the connection.
	assert.Equal(t, []string{"--provider"}, ModelConnection{Provider: "pi", Name: "openai"}.ConflictingArgs([]string{"--provider", "other"}))
	// An adapter that lists no option leaves every argument alone.
	assert.Empty(t, ModelConnection{Provider: "gemini"}.ConflictingArgs(args))

	claude, err := Provider{Name: "claude", CLI: registry["claude"]}.HarnessMCP()
	require.NoError(t, err)
	assert.Equal(t, []string{"--allowed-tools", "-d", "--"}, claude.Refused.Args([]string{"--allowed-tools=Bash", "-d", "--verbose", "--"}))
	assert.Equal(t, []string{"--"}, Refusal(nil).Args([]string{"-d", "--"}))

	codexCLI := registry["codex"].Harness
	assert.ErrorContains(t, codexCLI.WorkDirArgsError([]string{"--json", "--cd=/tmp"}), "args cannot hold --cd")
	// -C is the short form of --cd.
	assert.ErrorContains(t, codexCLI.WorkDirArgsError([]string{"-C", "/tmp"}), `short option "-C"`)
	assert.NoError(t, codexCLI.WorkDirArgsError([]string{"--json", "--cd-x", "-"}))
	assert.NoError(t, registry["claude"].Harness.WorkDirArgsError(args))
}

func TestWorkDirOptions(t *testing.T) {
	t.Parallel()
	for _, provider := range []struct{ name, option string }{
		{"codex", "cd"}, {"cursor", "workspace"}, {"grok", "cwd"}, {"omp", "cwd"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			inv := registry[provider.name].Harness
			key := provider.option + "=../other=private"
			want := "harness: with skills, option --" + provider.option + " is not allowed in this form; use step working_dir"
			for _, value := range []any{true, "private", 0, []string{"private"}, []any{"private"}} {
				assert.EqualError(t, inv.WorkDirOptionsError(map[string]any{key: value}), want)
			}
			for _, value := range []any{nil, false, "", []string{}, []any{}} {
				assert.NoError(t, inv.WorkDirOptionsError(map[string]any{key: value}))
			}
			assert.NoError(t, inv.WorkDirOptionsError(map[string]any{provider.option: ".", provider.option + "-other=x": true}))
			assert.EqualError(t, inv.WorkDirOptionsError(map[string]any{key: true, provider.option + "=anything": true}), want)
		})
	}

	assert.NoError(t, registry["claude"].Harness.WorkDirOptionsError(map[string]any{"cd=../other": true}))
	for _, key := range []string{ir.HarnessArgsKey, "acp_permission"} {
		inv := Invocation{WorkDirOption: optionName(key)}
		assert.NoError(t, inv.WorkDirOptionsError(map[string]any{key: true}))
		assert.ErrorContains(t, inv.WorkDirOptionsError(map[string]any{key + "=private": true}), "step working_dir")
	}
	inv := Invocation{WorkDirOption: "work-dir", LeadingKeys: []string{"work_dir=private"}}
	assert.ErrorContains(t, inv.WorkDirOptionsError(map[string]any{"work_dir=private": true}), "option --work-dir")
	assert.ErrorContains(t, inv.WorkDirOptionsError(map[string]any{"work_dir": "private"}), "option --work-dir")
}

func TestArgsError(t *testing.T) {
	t.Parallel()
	custom := Provider{Name: "mine", Definition: &ir.HarnessDefinition{Binary: "mine", OptionFlags: map[string]string{"model": "--llm"}}}
	acp := Provider{Name: "agent", Definition: &ir.HarnessDefinition{Binary: "agent", Protocol: ir.HarnessProtocolACP}}
	claude := Provider{Name: "claude", CLI: registry["claude"]}
	withArgs := func(keys ...string) map[string]any {
		attempt := map[string]any{"args": []string{}}
		for _, key := range keys {
			attempt[key] = "x"
		}
		return attempt
	}

	for _, ok := range []struct {
		provider Provider
		attempt  map[string]any
	}{
		{custom, map[string]any{"connection": "x", "effort": "x", "session": "x"}},
		{custom, withArgs("model")},
		{acp, withArgs("session", "session_config")},
		{claude, withArgs("connection", "model", "effort")},
		{Provider{Name: "unknown"}, withArgs("session")},
	} {
		assert.NoError(t, ok.provider.ArgsError(ok.attempt))
	}
	assert.ErrorContains(t, custom.ArgsError(withArgs("effort")), `the harnesses entry "mine" maps no flag for effort`)
	assert.ErrorContains(t, custom.ArgsError(withArgs("connection")), "cannot use a model connection")
	assert.ErrorContains(t, custom.ArgsError(withArgs("session_config")), "session_config is an option of an ACP agent")
	assert.ErrorContains(t, claude.ArgsError(withArgs("session")), `session is an option of an ACP agent, which provider "claude" is not`)
	remote := Provider{Name: "remote", Definition: &ir.HarnessDefinition{Protocol: ir.HarnessProtocolACP, Transport: ir.HarnessTransportHTTP}}
	assert.ErrorContains(t, remote.ArgsError(withArgs("session")), `provider "remote" is a remote ACP agent, which takes no args`)
}

// Without args, a provider passes these keys of harness.run to its CLI as
// flags, which dagu validate reports as deprecated.
func TestFlagHarnessKeys(t *testing.T) {
	t.Parallel()
	attempt := map[string]any{"session": "s", "session_config": "c", "connection": "x", "model": "m", "effort": "e", "verbose": true}

	claude := Provider{Name: "claude", CLI: registry["claude"]}
	assert.Equal(t, []string{"session", "session_config"}, claude.FlagHarnessKeys(attempt))
	custom := Provider{Name: "mine", Definition: &ir.HarnessDefinition{Binary: "mine", OptionFlags: map[string]string{"model": "--llm"}}}
	assert.Equal(t, []string{"session", "session_config", "connection", "effort"}, custom.FlagHarnessKeys(attempt))
	acp := Provider{Name: "agent", Definition: &ir.HarnessDefinition{Binary: "agent", Protocol: ir.HarnessProtocolACP}}
	assert.Equal(t, []string{"connection", "model", "effort"}, acp.FlagHarnessKeys(attempt))
	remote := Provider{Name: "remote", Definition: &ir.HarnessDefinition{Protocol: ir.HarnessProtocolACP, Transport: ir.HarnessTransportHTTP}}
	assert.Empty(t, remote.FlagHarnessKeys(attempt))
	assert.Empty(t, Provider{Name: "unknown"}.FlagHarnessKeys(attempt))
}
