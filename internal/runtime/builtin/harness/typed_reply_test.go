// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// typedAgent is an agent whose run n records its prompt in prompt.n and
// replies with the file reply.n.
const typedAgent = `#!/bin/sh
cd "$(dirname "$0")" || exit 1
n=1
while [ -e "prompt.$n" ]; do n=$((n + 1)); done
printf '%s' "$1" > "prompt.$n"
[ -e "reply.$n" ] || exit 3
cat "reply.$n"
`

func runTypedAgent(t *testing.T, args []string, replies ...string) (stdout, stderr string, prompts []string) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("Skipping shell-based test on Windows")
	}
	binary := writeHarnessTestBinary(t, "agent", typedAgent)
	dir := filepath.Dir(binary)
	for i, reply := range replies {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "reply."+string(rune('1'+i))), []byte(reply), 0o600))
	}
	var out, errOut strings.Builder
	exec := &harnessExecutor{
		stdout: &out,
		stderr: &errOut,
		prompt: "Triage the bug",
		script: "bug report",
		step: ir.Step{OutputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"severity": map[string]any{"type": "string", "enum": []any{"low", "high"}}},
			"required":   []any{"severity"},
		}},
		configs: []providerConfig{{
			name: "agent",
			args: args,
			definition: &ir.HarnessDefinition{
				Binary: binary, PromptMode: ir.HarnessPromptModeArg, FlagStyle: ir.HarnessFlagStyleGNULong,
			},
		}},
	}
	require.NoError(t, exec.Run(t.Context()))
	assert.Equal(t, 0, exec.ExitCode())
	files, err := filepath.Glob(filepath.Join(dir, "prompt.*"))
	require.NoError(t, err)
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		prompts = append(prompts, string(data))
	}
	return out.String(), errOut.String(), prompts
}

// The agent gets the schema with its task, and a reply that matches is the
// output of the step, without a code fence around it.
func TestTypedReply(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ reply, want string }{
		"JSON":  {"{\"severity\": \"high\"}\n", "{\"severity\": \"high\"}\n"},
		"Fence": {"```json\n{\"severity\": \"high\"}\n```\n", "{\"severity\": \"high\"}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stdout, _, prompts := runTypedAgent(t, nil, tc.reply)
			assert.Equal(t, tc.want, stdout)
			require.Len(t, prompts, 1)
			assert.True(t, strings.HasPrefix(prompts[0], "Triage the bug\n"))
			assert.Contains(t, prompts[0], `"enum":["low","high"]`)
		})
	}
}

// A correction holds the rejected reply and not the task, which would run
// again.
func TestTypedReplyCorrection(t *testing.T) {
	t.Parallel()
	stdout, stderr, prompts := runTypedAgent(t, nil, "It is severe.", `{"severity":"high"}`)
	assert.Equal(t, "{\"severity\":\"high\"}\n", stdout)
	assert.Contains(t, stderr, "does not match output_schema")
	require.Len(t, prompts, 2)
	assert.Contains(t, prompts[1], "It is severe.")
	assert.NotContains(t, prompts[1], "Triage the bug")
}

// A reply that stays unusable is written as it is, for the output_schema
// check of the step to refuse, after one correction.
func TestTypedReplyUnusable(t *testing.T) {
	t.Parallel()
	for name, replies := range map[string][]string{
		"Mismatch":         {"It is severe.", `{"severity":"extreme"}`, `{"severity":"high"}`},
		"CorrectionFailed": {"It is severe."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, prompts := runTypedAgent(t, nil, replies...)
			assert.Equal(t, "It is severe.", stdout)
			assert.Contains(t, stderr, "gave no usable reply")
			assert.Len(t, prompts, 2)
		})
	}
}

func TestWritesJSON(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg  providerConfig
		want bool
	}{
		"Plain":     {providerConfig{args: []string{"--output-format", "text", "--verbose"}}, false},
		"Args":      {providerConfig{args: []string{"--output-format", "stream-json"}}, true},
		"Equals":    {providerConfig{args: []string{"--output-format=json"}}, true},
		"Option":    {providerConfig{args: []string{"--json"}}, true},
		"Flag":      {providerConfig{flags: map[string]any{"output-format": "json"}}, true},
		"FlagOff":   {providerConfig{flags: map[string]any{"json": false}}, false},
		"PrefixArg": {providerConfig{definition: &ir.HarnessDefinition{PrefixArgs: []string{"run", "--json"}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.cfg.writesJSON())
		})
	}
}

func TestWritesJSONWithArgs(t *testing.T) {
	t.Parallel()
	defs := ir.HarnessDefinitions{"sample": {Binary: "sample-cli", PromptMode: ir.HarnessPromptModeArg}}
	for name, tc := range map[string]struct {
		args []any
		want bool
	}{
		"Separate": {[]any{"--output-format", "json"}, true},
		"Equals":   {[]any{"--output-format=json"}, true},
		"Text":     {[]any{"--output-format", "text"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			configs, err := buildProviderConfigs(normalizeConfigMap(map[string]any{
				"provider": "sample",
				"args":     tc.args,
			}), defs)
			require.NoError(t, err)
			require.Len(t, configs, 1)
			assert.Equal(t, tc.want, configs[0].writesJSON())
		})
	}
}
