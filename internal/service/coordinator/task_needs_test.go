// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The task carries the sandbox need of its definition. A definition that
// does not load needs one. Spec tests cover each place of an untrusted step.
func TestTaskNeedsSandbox(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		definition string
		want       bool
	}{
		"none":           {"steps:\n  - id: build\n    run: make\n", false},
		"untrusted true": {"steps:\n  - id: verify\n    untrusted: true\n    run: make test\n", true},
		"agent.run":      {"steps:\n  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude}\n", true},
		"unloadable":     {"steps: [", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			task := &coordinatorv1.Task{Target: "needs", Definition: tc.definition}
			loadTaskNeeds(t.Context(), task).apply(task)
			require.NotNil(t, task.NeedsSandbox, "the coordinator always states the need")
			assert.Equal(t, tc.want, *task.NeedsSandbox)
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
