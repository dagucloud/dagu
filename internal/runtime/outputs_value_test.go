// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// resultsStatus is a run whose DAG declares total and token. Its step publishes
// both, and secret masking changed token.
func resultsStatus(status ir.Status) *ir.DAGRunStatus {
	published := `{"orders":"[1,2]","token":"*******"}`
	return &ir.DAGRunStatus{
		Status: status,
		DAGOutputs: map[string]ir.DAGOutput{
			"total": {Step: "count", Output: "orders"},
			"token": {Step: "count", Output: "token"},
		},
		Nodes: []*ir.Node{{
			Step: ir.Step{ID: "count", Outputs: []ir.StepOutputDeclaration{
				{Name: "orders", Type: ir.StepDeclaredOutputTypeJSON},
				{Name: "token"},
			}},
			Status:           ir.NodeSucceeded,
			StepOutputsValue: &published,
			MaskedOutputs:    &ir.MaskedOutputs{Published: []string{"token"}},
		}},
	}
}

func TestRunOutputsResults(t *testing.T) {
	t.Parallel()

	published := `{"total":99,"token":"*******","extra":"kept"}`
	nodes := []NodeData{{State: NodeState{OutputsValue: &published}}}

	// A declared name holds its result or nothing, never the value that a
	// step published under the same name.
	require.Equal(t, map[string]string{"total": "[1,2]", "extra": "kept"},
		RunOutputs(nodes, resultsStatus(ir.Succeeded)))

	// A run that did not succeed has no results, so the steps' values stay.
	require.Equal(t, map[string]string{"total": "99", "token": "*******", "extra": "kept"},
		RunOutputs(nodes, resultsStatus(ir.Failed)))
}

func TestSetResults(t *testing.T) {
	t.Parallel()

	outputs := map[string]any{"total": 99, "token": "*******", "extra": "kept"}
	SetResults(outputs, resultsStatus(ir.PartiallySucceeded))
	require.Equal(t, map[string]any{"total": []any{float64(1), float64(2)}, "extra": "kept"}, outputs)
}
