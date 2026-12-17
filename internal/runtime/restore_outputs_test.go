// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestRestoreStepOutputsLegacyVariableWhitespace(t *testing.T) {
	t.Parallel()

	const value = `{"artifact":"recovered"}`
	stdout := " \t" + value + "\r\n"
	captured := &ir.Node{Step: ir.Step{Output: "RESULT", OutputSchema: map[string]any{"type": "object"}}}
	require.NoError(t, RestoreStepOutputs(t.Context(), &ir.DAG{}, captured, nil, &stdout))
	got, ok := captured.OutputVariables.Load("RESULT")
	require.True(t, ok)
	require.Equal(t, "RESULT="+value, got)

	explicit := &ir.Node{Step: ir.Step{Output: "RESULT"}}
	require.NoError(t, RestoreStepOutputs(t.Context(), &ir.DAG{}, explicit, map[string]string{"RESULT": stdout}, nil))
	got, ok = explicit.OutputVariables.Load("RESULT")
	require.True(t, ok)
	require.Equal(t, "RESULT="+stdout, got)
	require.Equal(t, stdout, *explicit.OutputValue)
}

func TestRestoreLegacyOutputLimit(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{MaxOutputSize: 8}
	node := &ir.Node{Step: ir.Step{Output: "RESULT"}}
	require.NoError(t, RestoreStepOutputs(t.Context(), dag, node, map[string]string{"RESULT": "hello"}, nil))
	require.Equal(t, "hello", *node.OutputValue)
	require.Error(t, RestoreStepOutputs(t.Context(), dag, node, map[string]string{"RESULT": "123456789"}, nil))
	named := &ir.Node{Step: ir.Step{Outputs: []ir.StepOutputDeclaration{{Name: "x"}}}}
	require.Error(t, RestoreStepOutputs(t.Context(), dag, named, map[string]string{"x": "hello"}, nil))
}

func TestRestoreStepOutputs(t *testing.T) {
	t.Parallel()
	node := &ir.Node{Step: ir.Step{
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"artifact": map[string]any{"type": "string"},
		}, "required": []string{"artifact"}},
		Outputs: []ir.StepOutputDeclaration{{Name: "metadata", Type: ir.StepDeclaredOutputTypeJSON}},
	}}
	stdout := `{"artifact":"recovered"}`
	values := map[string]string{"metadata": `{"count":3}`}
	require.NoError(t, RestoreStepOutputs(t.Context(), &ir.DAG{}, node, values, &stdout))
	require.Equal(t, stdout, *node.OutputValue)
	require.JSONEq(t, `{"artifact":"recovered","metadata":"{\"count\":3}"}`, *node.StepOutputsValue)
	original := *node.StepOutputsValue

	badSchema := `{"artifact":false}`
	require.Error(t, RestoreStepOutputs(t.Context(), &ir.DAG{}, node, values, &badSchema))
	require.Error(t, RestoreStepOutputs(t.Context(), &ir.DAG{}, node, map[string]string{"metadata": "invalid"}, &stdout))
	require.Error(t, RestoreStepOutputs(t.Context(), &ir.DAG{}, node, nil, &stdout))
	require.Error(t, RestoreStepOutputs(t.Context(), &ir.DAG{MaxOutputSize: 8}, node, values, &stdout))
	require.Equal(t, original, *node.StepOutputsValue)
}
