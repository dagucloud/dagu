// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentRunStep = "  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, sandbox: true}\n"

// A task needs a sandbox when its definition, or a local DAG of it, has an
// agent.run step with sandbox: true. An agent.run step without it, and a step
// that runs a process beside it, need none.
func TestTaskNeedsSandbox(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		definition string
		want       bool
	}{
		{"agent.run", "steps:\n" + agentRunStep, true},
		{"agent.run without sandbox", "steps:\n  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}\n", false},
		{"agent.run with sandbox: false", "steps:\n  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, sandbox: false}\n", false},
		{"beside agent.run", "steps:\n" + agentRunStep + "  - id: verify\n    depends: [code]\n    run: make test\n", true},
		{"process", "steps:\n  - id: verify\n    run: make test\n", false},
		{"local DAG", "steps:\n  - id: child\n    call: child\n---\nname: child\nsteps:\n" + agentRunStep, true},
		{"local DAG without agent.run", "steps:\n  - id: child\n    call: child\n---\nname: child\nsteps:\n  - id: verify\n    run: make test\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			task := &coordinatorv1.Task{Target: "needs", Definition: tc.definition}
			_, err := loadNeedsDAG(t.Context(), task)
			require.NoError(t, err)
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
// which is never an agent.run step, whatever the other steps of the
// definition are.
func TestTaskNeedsSandboxOfNodeStep(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{
		Target:   "needs",
		NodeStep: "deploy",
		Definition: "steps:\n" + agentRunStep +
			"  - id: deploy\n    nodes: [web-1]\n    run: ./deploy.sh\n",
	}
	assert.False(t, loadTaskNeeds(t.Context(), task).sandbox)

	task.NodeStep = ""
	assert.True(t, loadTaskNeeds(t.Context(), task).sandbox, "the whole definition has an agent.run step")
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
			"steps:\n" + agentRunStep:                true,
			"steps:\n  - id: build\n    run: make\n": false,
		} {
			task := &coordinatorv1.Task{Target: "needs", QueueName: tc.queue, Definition: tc.prefix + steps}
			_, err := loadNeedsDAG(t.Context(), task)
			require.NoError(t, err, name)
			assert.Equal(t, want, loadTaskNeeds(t.Context(), task).sandbox, name)
		}
	}
}
