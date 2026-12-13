// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"maps"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RunOutputs returns the outputs that a run collects in outputs.json, from
// its nodes in run order: each node's published outputs, then its
// string-form output under the camelCase form of its name. A later node wins
// a name that an earlier one set.
func RunOutputs(nodes []NodeData) map[string]string {
	outputs := make(map[string]string)
	for _, node := range nodes {
		maps.Copy(outputs, node.OutputsValueStringMap())
		if value, ok := node.StringFormOutputValue(); ok {
			outputs[stringutil.ScreamingSnakeToCamel(node.Step.Output)] = value
		}
	}
	return outputs
}

// OutputValuesFromNodes extracts typed DAG/action outputs from runtime nodes.
// Payloads that are not objects are skipped; see NodeData.OutputsValueMap.
func OutputValuesFromNodes(nodes []NodeData) map[string]any {
	outputs := make(map[string]any)
	for _, node := range nodes {
		maps.Copy(outputs, node.OutputsValueMap())
	}
	if len(outputs) == 0 {
		return nil
	}
	return outputs
}

// OutputValuesFromExecNodes extracts typed DAG/action outputs from persisted
// nodes. Payloads that are not objects are skipped; see
// NodeData.OutputsValueMap.
func OutputValuesFromExecNodes(nodes []*ir.Node) map[string]any {
	outputs := make(map[string]any)
	for _, node := range nodes {
		if node == nil || node.OutputsValue == nil {
			continue
		}
		var values map[string]any
		if err := decodeOutputJSON(*node.OutputsValue, &values); err != nil {
			continue
		}
		maps.Copy(outputs, values)
	}
	if len(outputs) == 0 {
		return nil
	}
	return outputs
}
