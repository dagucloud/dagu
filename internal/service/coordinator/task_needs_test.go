// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentRunStep = "  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude}\n"

// Each case has one place under test, whose step is the only one the case
// decides. The load gives that step the effective trust of Spec 103, and the
// task needs a sandbox only when the step is untrusted.
func TestTaskNeedsSandbox(t *testing.T) {
	t.Parallel()

	stepOf := func(dag *ir.DAG) *ir.Step { return &dag.Steps[0] }
	exitOf := func(dag *ir.DAG) *ir.Step { return dag.HandlerOn.Exit }
	for _, tc := range []struct {
		name       string
		definition string
		// step returns the step under test of the loaded DAG.
		step func(*ir.DAG) *ir.Step
		want bool
	}{
		{"step", "steps:\n  - id: verify\n    untrusted: true\n    run: make test\n", stepOf, true},
		{"step trusted", "steps:\n  - id: verify\n    run: make test\n", stepOf, false},
		{"agent.run", "steps:\n" + agentRunStep, stepOf, true},
		{"handler", "steps:\n  - id: build\n    run: make\nhandler_on:\n  exit:\n    untrusted: true\n    run: ./collect.sh\n", exitOf, true},
		{"handler trusted", "steps:\n  - id: build\n    run: make\nhandler_on:\n  exit:\n    run: ./collect.sh\n", exitOf, false},
		// The default makes a step untrusted only beside an agent.run step,
		// which needs a sandbox by itself, so these cases check the
		// effective trust of the step.
		{"default", "steps:\n" + agentRunStep + "  - id: verify\n    depends: [code]\n    run: make test\n",
			func(dag *ir.DAG) *ir.Step { return &dag.Steps[1] }, true},
		{"foreach body by default", "steps:\n" + agentRunStep +
			"  - id: each\n    depends: [code]\n    foreach:\n      items: [a, b]\n      steps:\n        - id: verify\n          run: make test\n",
			func(dag *ir.DAG) *ir.Step { return &dag.Steps[1].Foreach.Steps[0] }, true},
		{"foreach body trusted", "steps:\n  - id: each\n    foreach:\n      items: [a, b]\n      steps:\n        - id: verify\n          run: make test\n",
			func(dag *ir.DAG) *ir.Step { return &dag.Steps[0].Foreach.Steps[0] }, false},
		{"local DAG", "steps:\n  - id: child\n    call: child\n---\nname: child\nsteps:\n  - id: verify\n    untrusted: true\n    run: make test\n",
			func(dag *ir.DAG) *ir.Step { return &dag.LocalDAGs["child"].Steps[0] }, true},
		{"local DAG trusted", "steps:\n  - id: child\n    call: child\n---\nname: child\nsteps:\n  - id: verify\n    run: make test\n",
			func(dag *ir.DAG) *ir.Step { return &dag.LocalDAGs["child"].Steps[0] }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			task := &coordinatorv1.Task{Target: "needs", Definition: tc.definition}
			dag, err := loadNeedsDAG(t.Context(), task)
			require.NoError(t, err)
			assert.Equal(t, tc.want, tc.step(dag).Untrusted, "the effective trust of the step")
			loadTaskNeeds(t.Context(), task).apply(task)
			assert.Equal(t, tc.want, task.NeedsSandbox)
		})
	}
}

// A definition that does not load states no need, so its task is matched as
// before.
func TestTaskNeedsSandboxUnloadable(t *testing.T) {
	t.Parallel()

	assert.False(t, loadTaskNeeds(t.Context(), &coordinatorv1.Task{Target: "needs", Definition: "steps: ["}).sandbox)
}

// A run of one command step with nodes needs a sandbox only for that step,
// which is never untrusted, whatever the other steps of the definition are.
func TestTaskNeedsSandboxOfNodeStep(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{
		Target:   "needs",
		NodeStep: "deploy",
		Definition: "steps:\n  - id: verify\n    untrusted: true\n    run: make test\n" +
			"  - id: deploy\n    nodes: [web-1]\n    run: ./deploy.sh\n",
	}
	assert.False(t, loadTaskNeeds(t.Context(), task).sandbox)

	task.NodeStep = ""
	assert.True(t, loadTaskNeeds(t.Context(), task).sandbox, "the whole definition has an untrusted step")
}

// The needs load accepts what admission accepts, with no I/O: a queue
// override in place of a queue field that names an undeclared param, a
// params schema that a URL or a file names, which is not read, repeated
// values of a schema-backed param, and schedule overrides of such params.
func TestTaskNeedsLoadsWhatAdmissionAccepts(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		queue, prefix string
	}{
		"queue override": {"agents", "params:\n  - name: other\n    default: x\nqueue: ${params.lane}\n"},
		"schema URL":     {"", "params:\n  schema: http://127.0.0.1:1/schema.json\n  values: 'lane=first lane=last'\n"},
		// The schedule's overrides are checked against the schema, which the
		// load does not read, so the check is left to admission.
		"schema file with schedule params": {"", "params:\n  schema: ./params.schema.json\n" +
			"schedule:\n  - expression: \"0 5 * * *\"\n    params:\n      lane: fast\n"},
	} {
		for steps, want := range map[string]bool{
			"steps:\n  - id: verify\n    untrusted: true\n    run: make test\n": true,
			"steps:\n  - id: build\n    run: make\n":                            false,
		} {
			task := &coordinatorv1.Task{Target: "needs", QueueName: tc.queue, Definition: tc.prefix + steps}
			_, err := loadNeedsDAG(t.Context(), task)
			require.NoError(t, err, name)
			assert.Equal(t, want, loadTaskNeeds(t.Context(), task).sandbox, name)
		}
	}
}
