// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tool DAG of agent.run is refused, with the path of its entry, when an input
// that the agent sets reaches an env value, a working directory, the artifact
// directory or a redirect, when it has a human task, a step that runs another
// DAG or runs on nodes, or when it would run on a worker. A chat.completion
// step keeps the same tool DAGs.
func TestBuildAgentToolRegistryRefuses(t *testing.T) {
	t.Parallel()

	withStep := func(step ir.Step) func(*ir.DAG) {
		return func(dag *ir.DAG) { dag.Steps = []ir.Step{step} }
	}
	for _, tc := range []struct {
		name   string
		mutate func(*ir.DAG)
		want   string
	}{
		{"dag env", func(dag *ir.DAG) { dag.Env = []string{"PATH=${BIN}"} }, "the field env refers to ${BIN}"},
		{"dag working_dir", func(dag *ir.DAG) { dag.WorkingDir = "/srv/${params.BIN}" }, "the field working_dir refers to ${params.BIN}"},
		{"artifacts", func(dag *ir.DAG) { dag.Artifacts = &ir.ArtifactsConfig{Enabled: true, Dir: "$BIN"} }, "the field artifacts.dir refers to $BIN"},
		{"step env", withStep(ir.Step{Name: "s", Env: []string{"HOME=${BIN}"}}), `the field env of step "s" refers to ${BIN}`},
		{"step working_dir", withStep(ir.Step{Name: "s", Dir: "${BIN}"}), `the field working_dir of step "s"`},
		{"stdout", withStep(ir.Step{Name: "s", Stdout: "${BIN}/out.txt"}), `the field stdout of step "s"`},
		{"stdin", withStep(ir.Step{Name: "s", Stdin: "${DAG_PARAMS_JSON}"}), `the field stdin of step "s"`},
		{"human task", withStep(ir.Step{Name: "s", HumanTask: &ir.HumanTaskConfig{}}), `step "s" is a human task`},
		{"sub DAG", withStep(ir.Step{Name: "s", SubDAG: &ir.SubDAG{Name: "other"}}), `step "s" runs another DAG`},
		{"nodes", withStep(ir.Step{Name: "s", Nodes: &ir.NodeTargets{}}), `step "s" runs on nodes`},
		{"worker", func(dag *ir.DAG) { dag.WorkerSelector = map[string]string{"gpu": "true"} }, "its child run would go to a worker"},
	} {
		dag := toolDAG("tool", "A tool", "BIN")
		tc.mutate(dag)
		ctx := catalogContext(t, map[string]*ir.DAG{"tool": dag})

		_, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{dagEntry("tool")})
		require.Error(t, err, tc.name)
		assert.Contains(t, err.Error(), `with.dags[0]: tool DAG "tool": `, tc.name)
		assert.Contains(t, err.Error(), tc.want, tc.name)

		_, err = BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{dagEntry("tool")}})
		assert.NoError(t, err, "chat.completion keeps %s", tc.name)
	}

	// A fixed input is not set by the agent, and worker_selector: local keeps
	// the child run in the process.
	dag := toolDAG("tool", "A tool", "BIN")
	dag.Env = []string{"PATH=${BIN}"}
	dag.WorkerSelector, dag.ForceLocal = map[string]string{}, true
	ctx := catalogContext(t, map[string]*ir.DAG{"tool": dag})
	_, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{
		{Kind: ir.ToolEntryDAG, Name: "tool", DAG: "tool", Params: map[string]ir.ToolParam{"BIN": {Value: "/usr/bin"}}},
	})
	assert.NoError(t, err)
}
