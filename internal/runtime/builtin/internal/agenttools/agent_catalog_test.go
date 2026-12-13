// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tool DAG of agent.run is refused, with the path of its entry, when the
// entry leaves an input to the agent, when a step of it is not a command step
// that runs on this host, or when its child run would go to a worker. A
// chat.completion step keeps the same tool DAGs.
func TestBuildAgentToolRegistryRefuses(t *testing.T) {
	t.Parallel()

	withStep := func(step ir.Step) func(*ir.DAG) {
		return func(dag *ir.DAG) { dag.Steps = []ir.Step{step} }
	}
	notCommand := `step "s" is not a command step that runs on this host`
	for _, tc := range []struct {
		name   string
		mutate func(*ir.DAG)
		want   string
	}{
		{"agent input", func(dag *ir.DAG) {
			dag.ParamDefs = append(dag.ParamDefs, ir.ParamDef{Name: "Q", Type: ir.ParamDefTypeString})
		},
			`the entry does not fix the input "Q", which the agent would set`},
		{"chat step", withStep(ir.Step{Name: "s", ExecutorConfig: ir.ExecutorConfig{Type: "chat"}}), notCommand},
		{"human task", withStep(ir.Step{Name: "s", HumanTask: &ir.HumanTaskConfig{}}), notCommand},
		{"sub DAG", withStep(ir.Step{Name: "s", SubDAG: &ir.SubDAG{Name: "other"}}), notCommand},
		{"nodes", withStep(ir.Step{Name: "s", Nodes: &ir.NodeTargets{}}), notCommand},
		{"container step", withStep(ir.Step{Name: "s", Container: &ir.Container{}}), notCommand},
		{"handler", func(dag *ir.DAG) {
			dag.HandlerOn.Exit = &ir.Step{Name: "s", ExecutorConfig: ir.ExecutorConfig{Type: "http"}}
		}, notCommand},
		{"foreach body", withStep(ir.Step{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{{Name: "s", SubDAG: &ir.SubDAG{Name: "x"}}}}}), notCommand},
		{"approval", withStep(ir.Step{Name: "s", Approval: &ir.ApprovalConfig{}}), `step "s" has approval`},
		{"foreach approval", withStep(ir.Step{Name: "s", Approval: &ir.ApprovalConfig{}, Foreach: &ir.ForeachConfig{Steps: []ir.Step{{Name: "b"}}}}), `step "s" has approval`},
		{"more DAGs in the file", func(dag *ir.DAG) { dag.LocalDAGs = map[string]*ir.DAG{"other": {Name: "other"}} }, "its file holds more than one DAG"},
		{"agent DAG", func(dag *ir.DAG) { dag.Type = ir.TypeAgent }, "a DAG of type agent"},
		{"dag container", func(dag *ir.DAG) { dag.Container = &ir.Container{} }, "it runs its steps in a container or over SSH"},
		{"worker", func(dag *ir.DAG) { dag.WorkerSelector = map[string]string{"gpu": "true"} }, "its child run would go to a worker"},
	} {
		dag := toolDAG("tool", "A tool", "ID")
		tc.mutate(dag)
		ctx := catalogContext(t, map[string]*ir.DAG{"tool": dag})
		entry := ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: "tool", DAG: "tool", Params: map[string]ir.ToolParam{"ID": {Value: "c-42"}}}

		_, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{entry}, nil)
		require.Error(t, err, tc.name)
		assert.Contains(t, err.Error(), `with.dags[0]: tool DAG "tool": `+tc.want, tc.name)

		_, err = BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{entry}})
		assert.NoError(t, err, "chat.completion keeps %s", tc.name)
	}

	// Command steps, also in a foreach body, with every input fixed, and
	// worker_selector: local, which keeps the child run in the process.
	dag := toolDAG("tool", "A tool", "ID")
	dag.Steps = []ir.Step{{Name: "a"}, {Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{{Name: "b"}}}}}
	dag.WorkerSelector, dag.ForceLocal = map[string]string{"local": "true"}, true
	ctx := catalogContext(t, map[string]*ir.DAG{"tool": dag})
	_, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{
		{Kind: ir.ToolEntryDAG, Name: "tool", DAG: "tool", Params: map[string]ir.ToolParam{"ID": {Value: "c-42"}}},
	}, nil)
	assert.NoError(t, err)
}
