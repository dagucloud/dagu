// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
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
