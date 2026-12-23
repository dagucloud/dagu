// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package jq

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJQExecutor_RawOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		query          string
		script         string
		raw            bool
		expectedOutput string
		compareJSON    bool
	}{
		{
			name:           "SingleStringWithRawTrue",
			query:          ".foo",
			script:         `{"foo": "bar"}`,
			raw:            true,
			expectedOutput: "bar\n",
		},
		{
			name:           "SingleStringWithRawFalse",
			query:          ".foo",
			script:         `{"foo": "bar"}`,
			raw:            false,
			expectedOutput: "\"bar\"\n",
		},
		{
			name:           "SingleNumberWithRawTrue",
			query:          ".number",
			script:         `{"number": 42}`,
			raw:            true,
			expectedOutput: "42\n",
		},
		{
			name:           "SingleNumberWithRawFalse",
			query:          ".number",
			script:         `{"number": 42}`,
			raw:            false,
			expectedOutput: "42\n",
		},
		{
			name:           "SingleBooleanTrueWithRawTrue",
			query:          ".flag",
			script:         `{"flag": true}`,
			raw:            true,
			expectedOutput: "true\n",
		},
		{
			name:           "SingleBooleanFalseWithRawTrue",
			query:          ".flag",
			script:         `{"flag": false}`,
			raw:            true,
			expectedOutput: "false\n",
		},
		{
			name:           "NullValueWithRawTrue",
			query:          ".null_value",
			script:         `{"null_value": null}`,
			raw:            true,
			expectedOutput: "\n",
		},
		{
			name:           "ObjectWithRawTrue",
			query:          ".",
			script:         `{"foo": "bar", "baz": 123}`,
			raw:            true,
			expectedOutput: `{"foo":"bar","baz":123}`,
			compareJSON:    true,
		},
		{
			name:           "ObjectWithRawFalse",
			query:          ".",
			script:         `{"foo": "bar", "baz": 123}`,
			raw:            false,
			expectedOutput: `{"foo":"bar","baz":123}`,
			compareJSON:    true,
		},
		{
			name:           "ArrayFromObjectWithRawTrue",
			query:          ".items",
			script:         `{"items": [1, 2, 3]}`,
			raw:            true,
			expectedOutput: "[1,2,3]\n",
		},
		{
			name:           "ArrayFromObjectWithRawFalse",
			query:          ".items",
			script:         `{"items": [1, 2, 3]}`,
			raw:            false,
			expectedOutput: "[\n    1,\n    2,\n    3\n]\n",
		},
		{
			name:           "TopLevelArrayWithRawTrue",
			query:          ".",
			script:         `["foo", "bar"]`,
			raw:            true,
			expectedOutput: "[\"foo\",\"bar\"]\n",
		},
		{
			name:           "TopLevelArrayWithRawFalse",
			query:          ".",
			script:         `["foo", "bar"]`,
			raw:            false,
			expectedOutput: "[\n    \"foo\",\n    \"bar\"\n]\n",
		},
		{
			name:           "TopLevelStringWithRawTrue",
			query:          ".",
			script:         `"bar"`,
			raw:            true,
			expectedOutput: "bar\n",
		},
		{
			name:           "TopLevelStringWithRawFalse",
			query:          ".",
			script:         `"bar"`,
			raw:            false,
			expectedOutput: "\"bar\"\n",
		},
		{
			name:           "StringWithSpecialCharsWithRawTrue",
			query:          ".message",
			script:         `{"message": "hello\nworld"}`,
			raw:            true,
			expectedOutput: "hello\nworld\n",
		},
		{
			name:           "StringWithTabsWithRawTrue",
			query:          ".data",
			script:         `{"data": "a\tb\tc"}`,
			raw:            true,
			expectedOutput: "a\tb\tc\n",
		},
		{
			name:           "FloatNumberWithRawTrue",
			query:          ".pi",
			script:         `{"pi": 3.14159}`,
			raw:            true,
			expectedOutput: "3.14159\n",
		},
		{
			name:           "NegativeNumberWithRawTrue",
			query:          ".temp",
			script:         `{"temp": -10}`,
			raw:            true,
			expectedOutput: "-10\n",
		},
		{
			name:           "LargeFloatWithRawTrue",
			query:          ".big",
			script:         `{"big": 13786123706}`,
			raw:            true,
			expectedOutput: "13786123706\n",
		},
		{
			name:           "LargeFloatWithRawTrue",
			query:          ".big",
			script:         `{"big": 13786123706.101}`,
			raw:            true,
			expectedOutput: "13786123706.101\n",
		},
		// &, < and > stay literal, as jq prints them, not \u0026 and the like.
		{
			name:           "HTMLCharsStringWithRawFalse",
			query:          ".url",
			script:         `{"url": "https://example.test/?a=1&b=2"}`,
			raw:            false,
			expectedOutput: "\"https://example.test/?a=1&b=2\"\n",
		},
		{
			name:           "HTMLCharsObjectWithRawFalse",
			query:          ".",
			script:         `{"tag": "<b>"}`,
			raw:            false,
			expectedOutput: "{\n    \"tag\": \"<b>\"\n}\n",
		},
		{
			name:           "HTMLCharsObjectWithRawTrue",
			query:          ".",
			script:         `{"tag": "<b>"}`,
			raw:            true,
			expectedOutput: "{\"tag\":\"<b>\"}\n",
		},
		{
			name:           "HTMLCharsArrayWithRawTrue",
			query:          ".",
			script:         `["https://example.test/?a=1&b=2"]`,
			raw:            true,
			expectedOutput: "[\"https://example.test/?a=1&b=2\"]\n",
		},
		{
			name:           "IntegerAbove2Pow53WithRawTrue",
			query:          ".id",
			script:         `{"id": 1234567890123456789, "n": 1.5}`,
			raw:            true,
			expectedOutput: "1234567890123456789\n",
		},
		{
			name:           "IntegerAbove2Pow53WithRawFalse",
			query:          ".",
			script:         `{"id": 1234567890123456789, "n": 1.5}`,
			raw:            false,
			expectedOutput: "{\n    \"id\": 1234567890123456789,\n    \"n\": 1.5\n}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			step := ir.Step{
				Commands: []ir.CommandEntry{{CmdWithArgs: tt.query}},
				Script:   tt.script,
				ExecutorConfig: ir.ExecutorConfig{
					Type: "jq",
					Config: map[string]any{
						"raw": tt.raw,
					},
				},
			}

			ctx := context.Background()
			executor, err := newJQ(ctx, step)
			require.NoError(t, err)

			executor.SetStdout(&stdout)
			executor.SetStderr(&stderr)

			err = executor.Run(ctx)
			require.NoError(t, err)

			output := stdout.String()
			if tt.compareJSON {
				require.JSONEq(t, tt.expectedOutput, strings.TrimSpace(output))
				return
			}
			assert.Equal(t, tt.expectedOutput, output)
		})
	}
}

func TestJQExecutor_MultipleOutputs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		query          string
		script         string
		raw            bool
		expectedOutput string
	}{
		{
			name:           "MultipleStringsWithRawTrue",
			query:          ".items[]",
			script:         `{"items": ["foo", "bar", "baz"]}`,
			raw:            true,
			expectedOutput: "foo\nbar\nbaz\n",
		},
		{
			name:           "MultipleStringsWithRawFalse",
			query:          ".items[]",
			script:         `{"items": ["foo", "bar", "baz"]}`,
			raw:            false,
			expectedOutput: "\"foo\"\n\"bar\"\n\"baz\"\n",
		},
		{
			name:           "MultipleNumbersWithRawTrue",
			query:          ".numbers[]",
			script:         `{"numbers": [1, 2, 3]}`,
			raw:            true,
			expectedOutput: "1\n2\n3\n",
		},
		{
			name:           "MixedTypesWithRawTrue",
			query:          ".values[]",
			script:         `{"values": ["text", 42, true, null]}`,
			raw:            true,
			expectedOutput: "text\n42\ntrue\n\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			step := ir.Step{
				Commands: []ir.CommandEntry{{CmdWithArgs: tt.query}},
				Script:   tt.script,
				ExecutorConfig: ir.ExecutorConfig{
					Type: "jq",
					Config: map[string]any{
						"raw": tt.raw,
					},
				},
			}

			ctx := context.Background()
			executor, err := newJQ(ctx, step)
			require.NoError(t, err)

			executor.SetStdout(&stdout)
			executor.SetStderr(&stderr)

			err = executor.Run(ctx)
			require.NoError(t, err)

			assert.Equal(t, tt.expectedOutput, stdout.String())
		})
	}
}

func TestJQExecutor_InvalidQuery(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "invalid jq syntax {"}},
		Script:   `{"foo": "bar"}`,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"raw": true,
			},
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	executor.SetStdout(&stdout)
	executor.SetStderr(&stderr)

	err = executor.Run(ctx)
	assert.Error(t, err)
}

func TestJQExecutor_InvalidJSON(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: ".foo"}},
		Script:   `invalid json`,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"raw": true,
			},
		},
	}

	ctx := context.Background()
	_, err := newJQ(ctx, step)
	assert.Error(t, err)
}

func TestJQExecutor_NoConfig(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: ".foo"}},
		Script:   `{"foo": "bar"}`,
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "jq",
			Config: nil, // No config, should default to raw: false
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	executor.SetStdout(&stdout)

	err = executor.Run(ctx)
	require.NoError(t, err)

	// Without raw config, should output JSON formatted
	assert.Contains(t, stdout.String(), "\"bar\"")
}

func TestJQExecutor_Kill(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: ".foo"}},
		Script:   `{"foo": "bar"}`,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	// Kill should return nil (jq executor doesn't need cleanup)
	err = executor.Kill(nil)
	assert.NoError(t, err)
}

func TestJQExecutor_InputFromFile(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	// Write valid JSON to a temp file
	dir := t.TempDir()
	filePath := filepath.Join(dir, "input.json")
	err := os.WriteFile(filePath, []byte(`{"items": [{"name": "a"}, {"name": "b"}]}`), 0o600)
	require.NoError(t, err)

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: `.items[] | .name`}},
		Script:   "file://" + filePath,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"raw": true,
			},
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	executor.SetStdout(&stdout)
	executor.SetStderr(&stderr)

	err = executor.Run(ctx)
	require.NoError(t, err)

	assert.Equal(t, "a\nb\n", stdout.String())
}

func TestJQExecutor_ConfigInput(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	dir := t.TempDir()
	filePath := filepath.Join(dir, "input.json")
	err := os.WriteFile(filePath, []byte(`{"items": [{"name": "a"}, {"name": "b"}]}`), 0o600)
	require.NoError(t, err)

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: `.items[] | .name`}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"raw":   true,
				"input": filePath,
			},
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	executor.SetStdout(&stdout)
	executor.SetStderr(&stderr)

	err = executor.Run(ctx)
	require.NoError(t, err)

	assert.Equal(t, "a\nb\n", stdout.String())
}

// The with object resolves before the executor runs, so the input path is used
// as given and a backslash before $ in it is not read as an escape again.
func TestJQExecutor_ConfigInputUsesResolvedPath(t *testing.T) {
	t.Parallel()

	filePath := filepath.Join(t.TempDir(), `in\$x.json`)
	require.NoError(t, os.MkdirAll(filepath.Dir(filePath), 0o750))
	require.NoError(t, os.WriteFile(filePath, []byte(`{"name": "a"}`), 0o600))

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: `.name`}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "jq",
			Config: map[string]any{"raw": true, "input": filePath},
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	var stdout bytes.Buffer
	executor.SetStdout(&stdout)
	require.NoError(t, executor.Run(ctx))
	assert.Equal(t, "a\n", stdout.String())
}

func TestJQExecutor_ConfigInputWithRawFalse(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	dir := t.TempDir()
	filePath := filepath.Join(dir, "input.json")
	err := os.WriteFile(filePath, []byte(`{"items": [{"name": "a"}, {"name": "b"}]}`), 0o600)
	require.NoError(t, err)

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: `.items[] | .name`}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"raw":   false,
				"input": filePath,
			},
		},
	}

	ctx := context.Background()
	executor, err := newJQ(ctx, step)
	require.NoError(t, err)

	executor.SetStdout(&stdout)
	executor.SetStderr(&stderr)

	err = executor.Run(ctx)
	require.NoError(t, err)

	assert.Equal(t, "\"a\"\n\"b\"\n", stdout.String())
}

func TestJQExecutor_ConfigInputMutualExclusion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	filePath := filepath.Join(dir, "input.json")
	err := os.WriteFile(filePath, []byte(`{"foo": "bar"}`), 0o600)
	require.NoError(t, err)

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: ".foo"}},
		Script:   `{"foo": "bar"}`,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"input": filePath,
			},
		},
	}

	ctx := context.Background()
	_, err = newJQ(ctx, step)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
}

func TestJQExecutor_ConfigInputFileNotFound(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "."}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"input": "/nonexistent/path/input.json",
			},
		},
	}

	ctx := context.Background()
	_, err := newJQ(ctx, step)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "reading input file")
	assert.Contains(t, err.Error(), "/nonexistent/path/input.json")
}

func TestJQExecutor_ConfigInputInvalidJSON(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	filePath := filepath.Join(dir, "bad.json")
	err := os.WriteFile(filePath, []byte(`not valid json`), 0o600)
	require.NoError(t, err)

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "."}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"input": filePath,
			},
		},
	}

	ctx := context.Background()
	_, err = newJQ(ctx, step)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "parsing JSON from input file")
}

func TestJQExecutor_InputFromFile_InvalidJSON(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	filePath := filepath.Join(dir, "bad.json")
	err := os.WriteFile(filePath, []byte(`not valid json`), 0o600)
	require.NoError(t, err)

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "."}},
		Script:   "file://" + filePath,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
		},
	}

	ctx := context.Background()
	_, err = newJQ(ctx, step)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "parsing JSON from file")
}

func TestJQExecutor_InputFromFile_NotFound(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "."}},
		Script:   "file:///nonexistent/path/input.json",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
		},
	}

	ctx := context.Background()
	_, err := newJQ(ctx, step)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "reading input file")
}

func TestJQExecutor_NoInput(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "."}},
		Script:   "",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
		},
	}

	ctx := context.Background()
	_, err := newJQ(ctx, step)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no input provided")
}

func TestDecodeJqConfig_WithInput(t *testing.T) {
	t.Parallel()

	cfg := map[string]any{
		"raw":   true,
		"input": "/some/path.json",
	}

	var jqCfg jqConfig
	err := decodeJqConfig(cfg, &jqCfg)
	require.NoError(t, err)
	assert.True(t, jqCfg.Raw)
	assert.Equal(t, "/some/path.json", jqCfg.Input)
}

func TestDecodeJqConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		config   map[string]any
		expected jqConfig
	}{
		{
			name: "RawTrue",
			config: map[string]any{
				"raw": true,
			},
			expected: jqConfig{
				Raw: true,
			},
		},
		{
			name: "RawFalse",
			config: map[string]any{
				"raw": false,
			},
			expected: jqConfig{
				Raw: false,
			},
		},
		{
			name: "RawAsString",
			config: map[string]any{
				"raw": "true",
			},
			expected: jqConfig{
				Raw: true,
			},
		},
		{
			name:     "EmptyConfig",
			config:   map[string]any{},
			expected: jqConfig{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var cfg jqConfig
			err := decodeJqConfig(tt.config, &cfg)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestJQExecutor_Args(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		query          string
		script         string
		args           map[string]any
		raw            bool
		expectedOutput string
		expectErr      bool
	}{
		{
			name:           "StringVariable",
			query:          `$greeting + " " + .name`,
			script:         `{"name": "World"}`,
			args:           map[string]any{"greeting": "Hello"},
			raw:            true,
			expectedOutput: "Hello World\n",
		},
		{
			name:           "MultipleVariablesKeepSortedOrder",
			query:          `[$b, $a, $c] | join("-")`,
			script:         `{}`,
			args:           map[string]any{"a": "first", "b": "second", "c": "third"},
			raw:            true,
			expectedOutput: "second-first-third\n",
		},
		{
			name:           "NumberVariable",
			query:          `.items[] | select(. > $threshold)`,
			script:         `{"items": [1, 5, 10]}`,
			args:           map[string]any{"threshold": 4},
			raw:            true,
			expectedOutput: "5\n10\n",
		},
		{
			name:           "BooleanVariable",
			query:          `if $enabled then "on" else "off" end`,
			script:         `{}`,
			args:           map[string]any{"enabled": true},
			raw:            true,
			expectedOutput: "on\n",
		},
		{
			name:           "DollarPrefixedName",
			query:          `$who`,
			script:         `{}`,
			args:           map[string]any{"$who": "dagu"},
			raw:            true,
			expectedOutput: "dagu\n",
		},
		{
			name:           "ObjectVariable",
			query:          `$cfg.name`,
			script:         `{}`,
			args:           map[string]any{"cfg": map[string]any{"name": "nested"}},
			raw:            true,
			expectedOutput: "nested\n",
		},
		{
			name:           "LargeUint64VariableKeepsPrecision",
			query:          `$big`,
			script:         `{}`,
			args:           map[string]any{"big": uint64(math.MaxUint64)},
			raw:            true,
			expectedOutput: "18446744073709551615\n",
		},
		{
			name:   "SignedIntegerBounds",
			query:  `$numbers[]`,
			script: `{}`,
			args: map[string]any{"numbers": []any{
				int64(math.MinInt32), int64(math.MinInt32) - 1,
				int64(math.MaxInt32), int64(math.MaxInt32) + 1,
				int64(math.MinInt64), int64(math.MaxInt64),
			}},
			raw:            true,
			expectedOutput: "-2147483648\n-2147483649\n2147483647\n2147483648\n-9223372036854775808\n9223372036854775807\n",
		},
		{
			name:           "Uint32KeepsPrecision",
			query:          `$n`,
			script:         `{}`,
			args:           map[string]any{"n": uint32(math.MaxUint32)},
			raw:            true,
			expectedOutput: "4294967295\n",
		},
		{
			name:      "UndeclaredVariableFails",
			query:     `$missing`,
			script:    `{}`,
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			step := ir.Step{
				Commands: []ir.CommandEntry{{CmdWithArgs: tt.query}},
				Script:   tt.script,
				ExecutorConfig: ir.ExecutorConfig{
					Type: "jq",
					Config: map[string]any{
						"raw":  tt.raw,
						"args": tt.args,
					},
				},
			}

			ctx := context.Background()
			executor, err := newJQ(ctx, step)
			require.NoError(t, err)

			executor.SetStdout(&stdout)
			executor.SetStderr(&stderr)

			err = executor.Run(ctx)
			if tt.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expectedOutput, stdout.String())
		})
	}
}

func TestJQExecutor_ArgsDuplicateName(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: "$name"}},
		Script:   `{}`,
		ExecutorConfig: ir.ExecutorConfig{
			Type: "jq",
			Config: map[string]any{
				"args": map[string]any{"name": "a", "$name": "b"},
			},
		},
	}

	_, err := newJQ(context.Background(), step)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicates variable $name")
}

// A bare halt stops successfully; any non-zero halt_error fails the step,
// even when its value is null.
func TestJQErrors(t *testing.T) {
	t.Parallel()
	for _, raw := range []bool{false, true} {
		for _, tc := range []struct{ name, query, data, wantErr, wantStdout string }{
			{"type", ".amount + 1.1", `{"amount":"bad"}`, "cannot add", ""},
			{"after value", `.[] | if . == 2 then error("bad row") else . end`, `[1,2,3]`, "bad row", "1\n"},
			{"syntax", `{税: .x}`, `{"x":1}`, "unexpected token", ""},
			{"empty", `empty`, `{}`, "", ""},
			{"success", `.amount * 2`, `{"amount":3}`, "", "6\n"},
			{"halt", `1, halt, 2`, `{}`, "", "1\n"},
			{"halt error", `1, ("stop" | halt_error(5)), 2`, `{}`, "stop", "1\n"},
			{"null halt error", `null | halt_error(1)`, `{}`, "halt error", ""},
		} {
			t.Run(fmt.Sprintf("%s/raw=%v", tc.name, raw), func(t *testing.T) {
				t.Parallel()
				step := ir.Step{Script: tc.data, Commands: []ir.CommandEntry{{CmdWithArgs: tc.query}}, ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"raw": raw}}}
				exec, err := newJQ(context.Background(), step)
				require.NoError(t, err)
				var stdout, stderr bytes.Buffer
				exec.SetStdout(&stdout)
				exec.SetStderr(&stderr)
				err = exec.Run(context.Background())
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
				} else {
					require.NoError(t, err)
				}
				assert.Equal(t, tc.wantStdout, stdout.String())
			})
		}
	}
}

// A relative with.input, or a relative file:// path in the data, names a file
// under the step working directory, not the Dagu process directory.
func TestJQExecutor_RelativeInputUsesWorkingDir(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "in.json"), []byte(`{"name":"dagu"}`), 0o600))

	for name, step := range map[string]ir.Step{
		"input": {
			Commands:       []ir.CommandEntry{{CmdWithArgs: ".name"}},
			ExecutorConfig: ir.ExecutorConfig{Type: "jq", Config: map[string]any{"input": "in.json", "raw": true}},
		},
		"file data": {
			Commands:       []ir.CommandEntry{{CmdWithArgs: ".name"}},
			Script:         "file://in.json",
			ExecutorConfig: ir.ExecutorConfig{Type: "jq", Config: map[string]any{"raw": true}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag := &ir.DAG{Name: "jq-test", WorkingDir: workDir, WorkingDirExplicit: true}
			ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
			ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

			executor, err := newJQ(ctx, step)
			require.NoError(t, err)
			var stdout bytes.Buffer
			executor.SetStdout(&stdout)
			executor.SetStderr(&bytes.Buffer{})
			require.NoError(t, executor.Run(ctx))
			assert.Equal(t, "dagu\n", stdout.String())
		})
	}
}

// TestJQRejectsUnknownWithKey verifies that the closed executor config schema
// rejects an unknown `with` key at validation time instead of silently dropping
// it. jq.filter folds filter and data into the step before validation, so the
// schema sees them only from `type: jq`, where the executor ignores them.
func TestJQRejectsUnknownWithKey(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"inpout", "filter", "data"} {
		err := registry.ValidateExecutorConfig("jq", map[string]any{"raw": true, key: "x"})
		require.ErrorContains(t, err, key)
	}

	require.NoError(t, registry.ValidateExecutorConfig("jq", map[string]any{
		"raw": true, "input": "x.json", "args": map[string]any{"name": "dagu"},
	}))
}

func TestJQExecutor_RespectsContextCancellation(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands:       []ir.CommandEntry{{CmdWithArgs: "while(. < 10000; . + 1)"}},
		Script:         `0`,
		ExecutorConfig: ir.ExecutorConfig{Type: "jq", Config: map[string]any{"raw": true}},
	}
	exec, err := newJQ(context.Background(), step)
	require.NoError(t, err)
	exec.SetStdout(io.Discard)
	exec.SetStderr(io.Discard)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = exec.Run(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

// cancelOnWrite cancels a context on its first write, so a query is canceled
// after it has started producing output.
type cancelOnWrite struct{ cancel context.CancelFunc }

func (w cancelOnWrite) Write(p []byte) (int, error) {
	w.cancel()
	return len(p), nil
}

// Cancels after the first output, so the running query and not the check
// before it must observe the context.
func TestJQExecutor_StopsWhenCanceledMidRun(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands:       []ir.CommandEntry{{CmdWithArgs: "range(10000)"}},
		Script:         `null`,
		ExecutorConfig: ir.ExecutorConfig{Type: "jq", Config: map[string]any{"raw": true}},
	}
	exec, err := newJQ(context.Background(), step)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec.SetStdout(cancelOnWrite{cancel: cancel})
	exec.SetStderr(io.Discard)

	require.ErrorIs(t, exec.Run(ctx), context.Canceled)
}

func TestJQExecutor_DefaultStderrDoesNotPanicOnMarshalError(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Commands:       []ir.CommandEntry{{CmdWithArgs: "nan"}},
		Script:         `null`,
		ExecutorConfig: ir.ExecutorConfig{Type: "jq"},
	}
	exec, err := newJQ(context.Background(), step)
	require.NoError(t, err)
	jqExec, ok := exec.(*jq)
	require.True(t, ok)
	assert.Equal(t, os.Stderr, jqExec.stderr)
	exec.SetStdout(io.Discard)

	require.NotPanics(t, func() {
		require.NoError(t, exec.Run(context.Background()))
	})

	var stderr bytes.Buffer
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(context.Background()))
	assert.Contains(t, stderr.String(), "failed to marshal jq output:")
	assert.True(t, strings.HasSuffix(stderr.String(), "\n"))

	exec.SetStderr(nil)
	require.NotPanics(t, func() {
		require.NoError(t, exec.Run(context.Background()))
	})
}
