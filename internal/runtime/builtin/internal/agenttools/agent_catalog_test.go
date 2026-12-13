// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"io"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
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

// On a worker, a tool DAG of agent.run that the worker got by name from the
// coordinator, which sends only its text, is refused, since it lacks the
// base config and the file of a local run, before any other check, such as
// of its inputs or of where its child run would go. A tool DAG with a file
// is kept on a worker, a DAG without one in a local run, and a local DAG of
// a parent loaded from text, which runs as its parent does.
func TestBuildAgentToolRegistryOnWorker(t *testing.T) {
	t.Parallel()

	const fetchedErr = `with.dags[0]: tool DAG "tool": this worker got it by name from the coordinator, without the base config and the file that a local run gives it`
	fetched := toolDAG("tool", "A tool")
	routed := toolDAG("tool", "A tool")
	routed.WorkerSelector = map[string]string{"gpu": "true"}
	withInput := toolDAG("tool", "A tool", "query")
	stored := toolDAG("tool", "A tool")
	stored.Location = "/dags/tool.yaml"
	for _, tc := range []struct {
		name   string
		dag    *ir.DAG
		local  bool
		worker bool
		want   string
	}{
		{"fetched on a worker", fetched, false, true, fetchedErr},
		{"fetched with a selector on a worker", routed, false, true, fetchedErr},
		{"fetched with an unfixed input on a worker", withInput, false, true, fetchedErr},
		{"with a file on a worker", stored, false, true, ""},
		{"without a file in a local run", fetched, false, false, ""},
		{"local DAG of a parent loaded from text on a worker", fetched, true, true, ""},
	} {
		parent := &ir.DAG{Name: "parent"}
		if tc.local {
			parent.LocalDAGs = map[string]*ir.DAG{"tool": tc.dag}
		}
		opts := []runctx.ContextOption{runctx.WithDAGLoader(oneDAGLoader{dag: tc.dag})}
		if tc.worker {
			opts = append(opts, runctx.WithLogWriterFactory(discardLogs{}))
		}
		ctx := runctx.NewContext(context.Background(), parent, "run-1", "/tmp/log", opts...)
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))

		_, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "tool", DAG: "tool"}}, nil)
		if tc.want == "" {
			assert.NoError(t, err, tc.name)
			continue
		}
		require.Error(t, err, tc.name)
		assert.Contains(t, err.Error(), tc.want, tc.name)
	}
}

// oneDAGLoader loads dag for any name.
type oneDAGLoader struct{ dag *ir.DAG }

func (l oneDAGLoader) GetDAG(context.Context, string) (*ir.DAG, error) { return l.dag, nil }

// discardLogs stands in for the log stream of a run on a worker.
type discardLogs struct{}

func (discardLogs) NewStepWriter(context.Context, string, int) io.WriteCloser {
	return nopCloser{io.Discard}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
