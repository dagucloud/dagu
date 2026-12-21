// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"bytes"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step's output keeps &, < and > as they are instead of writing them as
// \u0026, \u003c and \u003e.
func TestDAGOutputKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	t.Run("Enqueue", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		e := &enqueueExecutor{stdout: &out}
		require.NoError(t, e.writeOutput([]enqueueRunOutput{
			{Name: "worker", DAGRunID: "run", Params: "q=a&b <x>", Queue: "default", Status: "queued"},
		}, false))

		assert.Contains(t, out.String(), `"params": "q=a&b <x>"`)
	})

	t.Run("Nodes", func(t *testing.T) {
		t.Parallel()

		matched := []executor.NodeRun{{Node: "web01", Run: executor.RunParams{RunID: "a"}}}
		results := map[string]*ir.RunStatus{
			"a": {DAGRunID: "a", Status: ir.Succeeded, Outputs: map[string]string{"URL": "a&b <x>"}},
		}
		var out bytes.Buffer
		e := nodesExecutorWith(4096, matched, results)
		e.SetStdout(&out)
		require.NoError(t, e.outputNodeResults())

		assert.Contains(t, out.String(), `"URL": "a&b <x>"`)
	})

	t.Run("Parallel", func(t *testing.T) {
		t.Parallel()

		var out bytes.Buffer
		e := &parallelExecutor{
			stdout:        &out,
			runParamsList: []executor.RunParams{{RunID: "a"}},
			results: map[string]*ir.RunStatus{
				"a": {DAGRunID: "a", Params: "q=a&b <x>", Status: ir.Succeeded, Outputs: map[string]string{"URL": "a&b <x>"}},
			},
		}
		require.NoError(t, e.outputResults())

		assert.Contains(t, out.String(), `"URL": "a&b <x>"`)
		// Params appears only in the results, which ir.RunStatus encodes.
		assert.Contains(t, out.String(), `"params": "q=a&b <x>"`)
	})
}
