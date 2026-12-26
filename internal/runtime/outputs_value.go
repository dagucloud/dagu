// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"maps"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RunOutputs returns the outputs that the run of status collects in
// outputs.json, from its nodes in run order: each node's published outputs,
// then its string-form output under the camelCase form of its name. A later
// node wins a name that an earlier one set, and the results that the DAG
// declares win over every node, as SetResults states.
func RunOutputs(nodes []NodeData, status *ir.DAGRunStatus) map[string]string {
	outputs := make(map[string]string)
	for _, node := range nodes {
		maps.Copy(outputs, node.OutputsValueStringMap())
		if value, ok := node.StringFormOutputValue(); ok {
			outputs[stringutil.ScreamingSnakeToCamel(node.Step.Output)] = value
		}
	}
	setResults(outputs, status, outputValueToString)
	return outputs
}

// SetResults puts the results of a successful run (Spec 106) into outputs, the
// outputs that its steps published. A name that the DAG declares holds only its
// result, so one without a result is removed from outputs.
func SetResults(outputs map[string]any, status *ir.DAGRunStatus) {
	setResults(outputs, status, func(value any) any { return value })
}

func setResults[V any](outputs map[string]V, status *ir.DAGRunStatus, convert func(any) V) {
	if !status.Status.IsSuccess() {
		return
	}
	results := status.Results()
	for name := range status.DAGOutputs {
		var value any
		// A name without a result has no JSON to decode.
		if err := decodeOutputJSON(string(results[name]), &value); err != nil {
			delete(outputs, name)
			continue
		}
		outputs[name] = convert(value)
	}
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
