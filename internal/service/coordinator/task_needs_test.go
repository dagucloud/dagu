// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
)

// A definition needs a sandbox when a step, a handler, a foreach body step
// or a step of a local DAG is untrusted (Spec 103): by untrusted: true, as
// an agent.run step, or by the default in a DAG with an agent.run step.
func TestTaskNeedsSandbox(t *testing.T) {
	t.Parallel()

	const agentRun = "    action: agent.run\n    with: {prompt: hello, provider: claude}\n"
	for name, tc := range map[string]struct {
		definition string
		want       bool
	}{
		"none":           {"steps:\n  - id: build\n    run: make\n", false},
		"untrusted true": {"steps:\n  - id: verify\n    untrusted: true\n    run: make test\n", true},
		"agent.run":      {"steps:\n  - id: code\n" + agentRun, true},
		"default": {"steps:\n  - id: code\n" + agentRun +
			"  - id: verify\n    depends: [code]\n    run: make test\n", true},
		"handler": {"steps:\n  - id: build\n    run: make\nhandler_on:\n  exit:\n    untrusted: true\n    run: ./collect.sh\n", true},
		// A foreach body cannot have agent.run or the key untrusted, so a
		// body step is untrusted only by the default.
		"foreach body": {"steps:\n  - id: code\n" + agentRun +
			"  - id: each\n    depends: [code]\n    foreach:\n      items: [a, b]\n      steps:\n        - id: verify\n          run: make test\n", true},
		"local DAG": {"steps:\n  - id: child\n    call: child\n---\nname: child\nsteps:\n  - id: verify\n    untrusted: true\n    run: make test\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			task := &coordinatorv1.Task{Target: "needs", Definition: tc.definition}
			assert.Equal(t, tc.want, loadTaskNeeds(t.Context(), task).sandbox)
		})
	}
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

// A run admitted to a queue that overrides one the definition cannot name
// keeps its sandbox need.
func TestTaskNeedsSandboxWithQueueOverride(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{
		Target:    "needs",
		QueueName: "agents",
		Definition: "params:\n  - name: other\n    default: x\nqueue: ${params.lane}\n" +
			"steps:\n  - id: verify\n    untrusted: true\n    run: make test\n",
	}
	assert.True(t, loadTaskNeeds(t.Context(), task).sandbox)
}
