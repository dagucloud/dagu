// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func structuredOutputTestContext(t *testing.T, dag *ir.DAG, workDir string, envs ...string) context.Context {
	t.Helper()

	if dag == nil {
		dag = &ir.DAG{Name: "structured-output-test"}
	}

	opts := []ContextOption{WithWorkDir(workDir)}
	if len(envs) > 0 {
		opts = append(opts, WithEnvVars(envs...))
	}

	return NewContext(context.Background(), dag, "run-id", filepath.Join(workDir, "dag.log"), opts...)
}

func TestNodeResolveStructuredOutputEntry(t *testing.T) {
	t.Parallel()

	releaseRef := "${RELEASE}"

	tests := []struct {
		name    string
		dag     *ir.DAG
		entry   ir.StepOutputEntry
		prepare func(*testing.T, string, *Node)
		want    any
		wantErr string
	}{
		{
			name: "LiteralValuePreservesShellSyntax",
			entry: ir.StepOutputEntry{
				HasValue: true,
				Value:    "`date +%Y` $HOME " + releaseRef,
			},
			want: "`date +%Y` $HOME v1.2.3",
		},
		{
			name: "LiteralTypedMapRecurses",
			entry: ir.StepOutputEntry{
				HasValue: true,
				Value: map[string]string{
					"version": releaseRef,
				},
			},
			want: map[string]any{
				"version": "v1.2.3",
			},
		},
		{
			name: "LiteralTypedSliceRecurses",
			entry: ir.StepOutputEntry{
				HasValue: true,
				Value:    []string{releaseRef, "stable"},
			},
			want: []any{"v1.2.3", "stable"},
		},
		{
			name: "LiteralPointerRecurses",
			entry: ir.StepOutputEntry{
				HasValue: true,
				Value:    &releaseRef,
			},
			want: "v1.2.3",
		},
		{
			name: "JSONDecodeFailure",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: ir.StepOutputDecodeJSON,
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = "not-json"
			},
			wantErr: "result: failed to decode JSON",
		},
		{
			name: "StdoutWithoutCaptureReturnsEmpty",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceStdout,
			},
			want: "",
		},
		{
			name: "TextFromStdoutIsTrimmed",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceStdout,
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = "  release-ready \n"
			},
			want: "release-ready",
		},
		{
			name: "JSONWithoutSelectReturnsObject",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: ir.StepOutputDecodeJSON,
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = `{"version":"v1.2.3"}`
			},
			want: map[string]any{
				"version": "v1.2.3",
			},
		},
		{
			name: "YAMLDecodeFailure",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: ir.StepOutputDecodeYAML,
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = "foo: [bar"
			},
			wantErr: "result: failed to decode YAML",
		},
		{
			name: "YAMLWithoutSelectReturnsObject",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: ir.StepOutputDecodeYAML,
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = "artifact:\n  path: build/report.md\n"
			},
			want: map[string]any{
				"artifact": map[string]any{
					"path": "build/report.md",
				},
			},
		},
		{
			name: "YAMLSelectSuccess",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: ir.StepOutputDecodeYAML,
				Select: ".artifact.path",
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = "artifact:\n  path: build/report.md\n"
			},
			want: "build/report.md",
		},
		{
			name: "SelectFailure",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: ir.StepOutputDecodeJSON,
				Select: ".artifact[",
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = `{"version":"v1.2.3"}`
			},
			wantErr: `result: failed to resolve select path ".artifact["`,
		},
		{
			name: "TextFromStderrIsTrimmed",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceStderr,
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.stderrOutputCaptured = true
				node.outputs.stderrOutputData = "  retry required \n"
			},
			want: "retry required",
		},
		{
			name: "StderrWithoutCaptureReturnsEmpty",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceStderr,
			},
			want: "",
		},
		{
			name: "JSONFromStderrSelectSuccess",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStderr,
				Decode: ir.StepOutputDecodeJSON,
				Select: ".warning",
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.stderrOutputCaptured = true
				node.outputs.stderrOutputData = `{"warning":"retry required"}`
			},
			want: "retry required",
		},
		{
			name: "UnsupportedDecode",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceStdout,
				Decode: "xml",
			},
			prepare: func(_ *testing.T, _ string, node *Node) {
				node.outputs.outputCaptured = true
				node.outputs.outputData = `{}`
			},
			wantErr: `result: unsupported decode "xml"`,
		},
		{
			name: "FileSourceSuccess",
			entry: ir.StepOutputEntry{
				From:   ir.StepOutputSourceFile,
				Path:   "meta.json",
				Decode: ir.StepOutputDecodeJSON,
				Select: ".artifact.path",
			},
			prepare: func(t *testing.T, workDir string, _ *Node) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(workDir, "meta.json"), []byte(`{"artifact":{"path":"build/report.md"}}`), 0o600))
			},
			want: "build/report.md",
		},
		{
			name: "FileSourceTextTrimmed",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceFile,
				Path: "meta.txt",
			},
			prepare: func(t *testing.T, workDir string, _ *Node) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(workDir, "meta.txt"), []byte("  release-ready \n"), 0o600))
			},
			want: "release-ready",
		},
		{
			name: "FileSourceMissing",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceFile,
				Path: "missing.json",
			},
			wantErr: `result: failed to read file`,
		},
		{
			name: "FileSourceReadError",
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceFile,
				Path: "meta.json",
			},
			prepare: func(t *testing.T, workDir string, _ *Node) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(workDir, "meta.json"), 0o755))
			},
			wantErr: `result: failed to read file`,
		},
		{
			name: "FileSourceAtLimit",
			dag: &ir.DAG{
				Name:          "structured-output-test",
				MaxOutputSize: 8,
			},
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceFile,
				Path: "meta.txt",
			},
			prepare: func(t *testing.T, workDir string, _ *Node) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(workDir, "meta.txt"), []byte("12345678"), 0o600))
			},
			want: "12345678",
		},
		{
			name: "FileSourceTooLarge",
			dag: &ir.DAG{
				Name:          "structured-output-test",
				MaxOutputSize: 8,
			},
			entry: ir.StepOutputEntry{
				From: ir.StepOutputSourceFile,
				Path: "meta.json",
			},
			prepare: func(t *testing.T, workDir string, _ *Node) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(workDir, "meta.json"), []byte("too-large-payload"), 0o600))
			},
			wantErr: "output exceeded maximum size limit",
		},
		{
			name: "UnsupportedSource",
			entry: ir.StepOutputEntry{
				From: "network",
			},
			wantErr: `result: unsupported output source "network"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			workDir := t.TempDir()
			ctx := structuredOutputTestContext(t, tt.dag, workDir, "RELEASE=v1.2.3")
			node := NodeWithData(NodeData{})
			if tt.prepare != nil {
				tt.prepare(t, workDir, node)
			}

			got, err := node.resolveStructuredOutputEntry(ctx, "result", tt.entry, "", false)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNodeEvaluateStructuredLiteral(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	ctx := structuredOutputTestContext(t, nil, workDir, "RELEASE=v1.2.3")
	node := NodeWithData(NodeData{})

	tests := []struct {
		name  string
		value any
		want  any
	}{
		{
			name:  "Nil",
			value: nil,
			want:  nil,
		},
		{
			name:  "Primitive",
			value: true,
			want:  true,
		},
		{
			name:  "NilPointer",
			value: (*string)(nil),
			want:  nil,
		},
		{
			name: "SliceShortcut",
			value: []any{
				"${RELEASE}",
				true,
				nil,
			},
			want: []any{"v1.2.3", true, nil},
		},
		{
			name: "MapShortcut",
			value: map[string]any{
				"version":  "${RELEASE}",
				"approved": true,
			},
			want: map[string]any{
				"version":  "v1.2.3",
				"approved": true,
			},
		},
		{
			name:  "TypedArray",
			value: [2]string{"${RELEASE}", "stable"},
			want:  []any{"v1.2.3", "stable"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := node.evaluateStructuredLiteral(ctx, tt.value)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNodeCaptureOutputSchema(t *testing.T) {
	t.Parallel()

	validSchema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"category", "confidence"},
		"properties": map[string]any{
			"category": map[string]any{"type": "string"},
			"confidence": map[string]any{
				"type":    "number",
				"minimum": float64(0),
				"maximum": float64(1),
			},
		},
	}

	t.Run("PublishesValidatedStdoutWhenNoOutputMapping", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{OutputSchema: validSchema},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"category":"bug","confidence":0.9}`

		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputValue)
		assert.JSONEq(t, `{"category":"bug","confidence":0.9}`, *state.OutputValue)
	})

	t.Run("CanonicalJSON", func(t *testing.T) {
		t.Parallel()
		ctx := structuredOutputTestContext(t, nil, t.TempDir())
		node := NodeWithData(NodeData{Step: ir.Step{OutputSchema: validSchema}})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"category":"old","confidence":0.9000,"category":"bug"}`
		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputValue)
		assert.Equal(t, `{"category":"bug","confidence":0.9}`, *state.OutputValue)
	})

	t.Run("InvalidJSONFails", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{OutputSchema: validSchema},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `not-json secret-value`

		err := node.captureOutput(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to decode stdout JSON for output_schema")
		assert.NotContains(t, err.Error(), "secret-value")
	})

	t.Run("EmptyStdoutFailsWithContractError", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{OutputSchema: validSchema},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = "  \n\t  "

		err := node.captureOutput(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "output_schema requires stdout to contain a JSON value matching the schema")
	})

	t.Run("SchemaMismatchFails", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{OutputSchema: validSchema},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"category":"leak-sentinel-bug","confidence":2}`

		err := node.captureOutput(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "stdout JSON does not match output_schema")
		assert.NotContains(t, err.Error(), "leak-sentinel-bug")
	})

	t.Run("PreservesExecutionErrorOverSchemaError", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{OutputSchema: validSchema},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `not-json`
		execErr := errors.New("executor failed")
		node.SetError(execErr)

		require.NoError(t, node.captureOutput(ctx))
		assert.ErrorIs(t, node.Error(), execErr)
	})

	t.Run("ValidatesBeforeExplicitOutputMapping", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				OutputSchema: validSchema,
				StructuredOutput: map[string]ir.StepOutputEntry{
					"category": {
						From:   ir.StepOutputSourceStdout,
						Decode: ir.StepOutputDecodeJSON,
						Select: ".category",
					},
				},
			},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"category":"bug","confidence":0.9}`

		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputValue)
		assert.JSONEq(t, `{"category":"bug"}`, *state.OutputValue)
	})

	t.Run("LegacyOutputVariableDoesNotOverrideSchemaOutput", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				Output:       "CLASSIFY_RAW",
				OutputSchema: validSchema,
			},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"category":"bug","confidence":0.9}`

		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputValue)
		assert.JSONEq(t, `{"category":"bug","confidence":0.9}`, *state.OutputValue)
		assert.Equal(t, `{"category":"bug","confidence":0.9}`, node.OutputVariablesMap()["CLASSIFY_RAW"])
	})
}

func TestNodeCaptureStdoutOutputs(t *testing.T) {
	t.Parallel()

	t.Run("StringFieldCapturesTrimmedStdout", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				StdoutOutputs: &ir.StepOutputsConfig{Field: "messageId"},
			},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = " msg-123 \n"

		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputsValue)
		assert.JSONEq(t, `{"messageId":"msg-123"}`, *state.OutputsValue)
	})

	t.Run("DecodeJSONPublishesObject", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				StdoutOutputs: &ir.StepOutputsConfig{Decode: ir.StepOutputDecodeJSON},
			},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"messageId":"msg-123","accepted":true}`

		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputsValue)
		assert.JSONEq(t, `{"messageId":"msg-123","accepted":true}`, *state.OutputsValue)
	})

	t.Run("FieldsMapFromStdout", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				StdoutOutputs: &ir.StepOutputsConfig{
					Fields: map[string]ir.StepOutputEntry{
						"messageId": {
							From:   ir.StepOutputSourceStdout,
							Decode: ir.StepOutputDecodeJSON,
							Select: ".id",
						},
						"status": {
							HasValue: true,
							Value:    "accepted",
						},
					},
				},
			},
		})
		node.outputs.outputCaptured = true
		node.outputs.outputData = `{"id":"msg-123"}`

		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.OutputsValue)
		assert.JSONEq(t, `{"messageId":"msg-123","status":"accepted"}`, *state.OutputsValue)
	})
}

func TestNodeEvaluateStructuredOutput(t *testing.T) {
	t.Parallel()

	t.Run("PublishesCompactJSON", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir, "CHANNEL=stable")
		node := NodeWithData(NodeData{
			Step: ir.Step{
				StructuredOutput: map[string]ir.StepOutputEntry{
					"version": {
						HasValue: true,
						Value:    "v1.2.3",
					},
					"meta": {
						HasValue: true,
						Value: map[string]any{
							"channel":  "${CHANNEL}",
							"approved": true,
						},
					},
				},
			},
		})

		got, err := node.evaluateStructuredOutput(ctx, "", false)
		require.NoError(t, err)
		assert.JSONEq(t, `{"version":"v1.2.3","meta":{"channel":"stable","approved":true}}`, got)
	})

	t.Run("EnforcesMaxOutputSize", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, &ir.DAG{
			Name:          "structured-output-test",
			MaxOutputSize: 32,
		}, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				StructuredOutput: map[string]ir.StepOutputEntry{
					"payload": {
						HasValue: true,
						Value:    strings.Repeat("x", 64),
					},
				},
			},
		})

		_, err := node.evaluateStructuredOutput(ctx, "", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "output exceeded maximum size limit")
	})

	t.Run("ReturnsEntryError", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		ctx := structuredOutputTestContext(t, nil, workDir)
		node := NodeWithData(NodeData{
			Step: ir.Step{
				StructuredOutput: map[string]ir.StepOutputEntry{
					"payload": {
						From: "network",
					},
				},
			},
		})

		_, err := node.evaluateStructuredOutput(ctx, "", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `payload: unsupported output source "network"`)
	})
}

// Capture-published outputs must reach the strict ${steps.<id>.outputs.<name>}
// channel, which reads StepOutputsValue, not just the legacy output channels.
func TestNodeCaptureOutputPublishesStrictStepOutputs(t *testing.T) {
	t.Parallel()

	schema := map[string]any{
		"type":     "object",
		"required": []any{"value"},
		"properties": map[string]any{
			"value": map[string]any{"type": "string"},
		},
	}

	cases := []struct {
		name   string
		step   ir.Step
		stdout string
	}{
		{
			name:   "OutputSchema",
			step:   ir.Step{OutputSchema: schema},
			stdout: `{"value":"hello"}`,
		},
		{
			name: "StructuredOutput",
			step: ir.Step{StructuredOutput: map[string]ir.StepOutputEntry{
				"value": {From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON, Select: ".value"},
			}},
			stdout: `{"value":"hello"}`,
		},
		{
			name: "StdoutOutputs",
			step: ir.Step{StdoutOutputs: &ir.StepOutputsConfig{
				Fields: map[string]ir.StepOutputEntry{
					"value": {From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON, Select: ".value"},
				},
			}},
			stdout: `{"value":"hello"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			workDir := t.TempDir()
			ctx := structuredOutputTestContext(t, nil, workDir)
			node := NodeWithData(NodeData{Step: tc.step})
			node.outputs.outputCaptured = true
			node.outputs.outputData = tc.stdout

			require.NoError(t, node.captureOutput(ctx))
			state := node.State()
			require.NotNil(t, state.StepOutputsValue)
			assert.JSONEq(t, `{"value":"hello"}`, *state.StepOutputsValue)
		})
	}
}

// A name already published by the step's own output contract keeps its value,
// so the contract derived at build time and the run agree on where it came from.
func TestNodeCaptureOutputKeepsPublishedStepOutputs(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	ctx := structuredOutputTestContext(t, nil, workDir)
	node := NodeWithData(NodeData{
		Step: ir.Step{
			Outputs: []ir.StepOutputDeclaration{{Name: "value"}},
			OutputSchema: map[string]any{
				"type":       "object",
				"required":   []any{"value", "extra"},
				"properties": map[string]any{"value": map[string]any{"type": "string"}, "extra": map[string]any{"type": "string"}},
			},
		},
	})
	node.setStepOutputsValue(`{"value":"from-output-file"}`)
	node.outputs.outputCaptured = true
	node.outputs.outputData = `{"value":"from-stdout","extra":"captured"}`

	require.NoError(t, node.captureOutput(ctx))
	state := node.State()
	require.NotNil(t, state.StepOutputsValue)
	assert.JSONEq(t, `{"value":"from-output-file","extra":"captured"}`, *state.StepOutputsValue)
}

// An unconstrained output schema accepts any JSON. A payload that is not an
// object carries no addressable names, so the step still succeeds.
func TestNodeCaptureOutputAcceptsNonObjectSchemaOutput(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	ctx := structuredOutputTestContext(t, nil, workDir)
	node := NodeWithData(NodeData{Step: ir.Step{OutputSchema: map[string]any{}}})
	node.outputs.outputCaptured = true
	node.outputs.outputData = `[1,2,3]`

	require.NoError(t, node.captureOutput(ctx))
	state := node.State()
	require.NotNil(t, state.OutputValue)
	assert.JSONEq(t, `[1,2,3]`, *state.OutputValue)
	assert.Nil(t, state.StepOutputsValue)
}

// A published output may be typed, so rendering the map must not drop entries
// the way a string-only decode would.
func TestStepOutputsValueMapRendersTypedValues(t *testing.T) {
	t.Parallel()

	value := `{"name":"api","count":3,"ready":true,"meta":{"tag":"v1"}}`
	data := NodeData{State: NodeState{StepOutputsValue: &value}}

	assert.Equal(t, map[string]string{
		"name":  "api",
		"count": "3",
		"ready": "true",
		"meta":  `{"tag":"v1"}`,
	}, data.StepOutputsValueMap())
}

func TestOutputNumbers(t *testing.T) {
	t.Parallel()
	const payload = `{"cost":0.0000042,"sequence":9007199254740993,"estimate":1.2300e+19}`
	for _, step := range []ir.Step{
		{OutputSchema: map[string]any{"type": "object"}},
		{StructuredOutput: map[string]ir.StepOutputEntry{"metadata": {From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON}}},
		{StdoutOutputs: &ir.StepOutputsConfig{Decode: ir.StepOutputDecodeJSON}},
	} {
		ctx := structuredOutputTestContext(t, nil, t.TempDir())
		node := NodeWithData(NodeData{Step: step})
		node.outputs.outputCaptured = true
		node.outputs.outputData = payload
		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.StepOutputsValue)
		for _, token := range []string{"0.0000042", "9007199254740993", "12300000000000000000"} {
			assert.Contains(t, *state.StepOutputsValue, token)
		}
		values := NodeData{State: state}.StepOutputsValueMap()
		if step.HasStructuredOutput() {
			assert.Contains(t, values["metadata"], "9007199254740993")
		} else {
			assert.Equal(t, "0.0000042", values["cost"])
			assert.Equal(t, "9007199254740993", values["sequence"])
			assert.Equal(t, "12300000000000000000", values["estimate"])
		}
	}
}

// Captured output keeps the characters a step produced rather than escaping
// them as JSON escape sequences.
func TestOutputLiterals(t *testing.T) {
	t.Parallel()
	const payload = `{"note":"a < b & c > d"}`
	for _, step := range []ir.Step{
		{OutputSchema: map[string]any{"type": "object"}},
		{StructuredOutput: map[string]ir.StepOutputEntry{"metadata": {From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON}}},
		{StdoutOutputs: &ir.StepOutputsConfig{Decode: ir.StepOutputDecodeJSON}},
	} {
		ctx := structuredOutputTestContext(t, nil, t.TempDir())
		node := NodeWithData(NodeData{Step: step})
		node.outputs.outputCaptured = true
		node.outputs.outputData = payload
		require.NoError(t, node.captureOutput(ctx))
		state := node.State()
		require.NotNil(t, state.StepOutputsValue)
		assert.Contains(t, *state.StepOutputsValue, "a < b & c > d")
		if state.OutputValue != nil {
			assert.Contains(t, *state.OutputValue, "a < b & c > d")
		}
	}
}

func TestFailedCapture(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"structured", "stdout"} {
		for _, data := range []string{"", "not-json", `{"value":1}`} {
			t.Run(kind+"/"+data, func(t *testing.T) {
				t.Parallel()
				step := ir.Step{Output: "RAW"}
				fields := map[string]ir.StepOutputEntry{"value": {From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON}}
				if kind == "structured" {
					step.StructuredOutput = fields
				} else {
					step.StdoutOutputs = &ir.StepOutputsConfig{Fields: fields}
				}
				node := NodeWithData(NodeData{Step: step})
				node.outputs.outputCaptured = true
				node.outputs.outputData = data
				execErr := errors.New("jq parse failed")
				node.SetError(execErr)
				require.NoError(t, node.captureOutput(structuredOutputTestContext(t, nil, t.TempDir())))
				assert.ErrorIs(t, node.Error(), execErr)
				assert.Equal(t, data, node.OutputVariablesMap()["RAW"])
				assert.Nil(t, node.State().OutputValue)
				assert.Nil(t, node.State().OutputsValue)
				assert.Nil(t, node.State().StepOutputsValue)
			})
		}
	}
}

// A failed attempt does not read what it captured, and the next attempt must
// not start from it.
func TestRetryDropsFailedAttemptOutput(t *testing.T) {
	t.Parallel()
	fields := func(source string) map[string]ir.StepOutputEntry {
		return map[string]ir.StepOutputEntry{"attempt": {
			From: source, Decode: ir.StepOutputDecodeJSON, Select: ".attempt",
		}}
	}
	stdout := func(cmd *outputTestExecutor) io.Writer { return cmd.stdout }
	stderr := func(cmd *outputTestExecutor) io.Writer { return cmd.stderr }
	for _, tc := range []struct {
		name   string
		step   ir.Step
		stream func(*outputTestExecutor) io.Writer
	}{
		{"Stdout", ir.Step{StructuredOutput: fields(ir.StepOutputSourceStdout)}, stdout},
		{"StdoutOutputs", ir.Step{StdoutOutputs: &ir.StepOutputsConfig{Fields: fields(ir.StepOutputSourceStdout)}}, stdout},
		{"Stderr", ir.Step{StructuredOutput: fields(ir.StepOutputSourceStderr)}, stderr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			node := NodeWithData(NodeData{Step: tc.step})
			node.outputs.stdoutWriter = io.Discard
			node.outputs.stderrWriter = io.Discard
			t.Cleanup(func() { require.NoError(t, node.outputs.closeResources()) })
			ctx := structuredOutputTestContext(t, nil, t.TempDir())
			cmd := &outputTestExecutor{}

			for attempt, failure := range []error{errors.New("exit status 1"), nil} {
				require.NoError(t, node.outputs.setupExecutorIO(ctx, cmd, node.NodeData()))
				_, err := fmt.Fprintf(tc.stream(cmd), "{\"attempt\":\"%d\"}\n", attempt+1)
				require.NoError(t, err)
				node.SetError(failure)
				require.NoError(t, node.captureOutput(ctx))
			}

			require.NoError(t, node.Error())
			require.NotNil(t, node.State().OutputsValue)
			assert.JSONEq(t, `{"attempt":"2"}`, *node.State().OutputsValue)
		})
	}
}
