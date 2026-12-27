// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"slices"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentRunStep = "  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}\n"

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
			consumers := loadTaskNeeds(t.Context(), task).connectionConsumers
			assert.Equal(t, want, slices.Contains(consumers, spec.ConnectionConsumerAgentRun), name)
		}
	}
}

// A run that continues with a step on hold goes only to a worker that keeps the
// step from starting.
func TestTaskNeedsHold(t *testing.T) {
	t.Parallel()

	for _, held := range []bool{false, true} {
		node := &ir.Node{Step: ir.Step{Name: "deploy"}}
		if held {
			node.Hold = &ir.StepHold{By: "alice"}
		}
		previous, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{Nodes: []*ir.Node{node}})
		require.NoError(t, err)
		needs := loadTaskNeeds(t.Context(), &coordinatorv1.Task{
			Target: "needs", Definition: "steps:\n  - id: deploy\n    run: make\n", PreviousStatus: previous,
		})
		assert.Equal(t, held, !needs.metByRecord(dispatch.WorkerHeartbeatRecord{}))
		assert.True(t, needs.metByRecord(dispatch.WorkerHeartbeatRecord{ConnectionConsumers: spec.SupportedConnectionConsumers()}))
	}
}

// A retry that a person asked for below a running root run goes only to a worker that
// also runs the steps that the failure blocked.
func TestTaskNeedsLiveRetry(t *testing.T) {
	t.Parallel()

	needs := loadTaskNeeds(t.Context(), &coordinatorv1.Task{
		Target: "needs", Definition: "steps:\n  - id: deploy\n    run: make\n", LiveRetry: true,
	})
	assert.False(t, needs.metByRecord(dispatch.WorkerHeartbeatRecord{ConnectionConsumers: []string{spec.ConnectionConsumerHold}}))
	assert.True(t, needs.metByRecord(dispatch.WorkerHeartbeatRecord{ConnectionConsumers: spec.SupportedConnectionConsumers()}))
}

// A definition with the key identity goes only to a worker that can read the
// key, also when nothing uses the identity. The run of one step with nodes
// needs such a worker too, since the worker loads the whole definition.
func TestTaskNeedsIdentity(t *testing.T) {
	registerCommandExecutorCapsForCoordinatorTest()

	const (
		nodeStep = "  - id: clean\n    nodes: web\n    run: ls\n"
		secret   = "secrets: [{name: A, provider: vault, key: kv/a, options: {identity: vault-ops}}]\nsteps:\n"
	)
	for name, tc := range map[string]struct {
		definition, nodeStep string
		want                 bool
	}{
		"inline":                    {"steps:\n  - identity: {oidc: a}\n    run: ls\n", "", true},
		"connection":                {"identity: backup-s3\nsteps:\n  - run: ls\n", "", true},
		"secret":                    {secret + "  - run: ls\n", "", true},
		"none":                      {"steps:\n  - run: ls\n", "", false},
		"node step":                 {"steps:\n  - identity: {oidc: a}\n    run: ls\n" + nodeStep, "clean", true},
		"unused":                    {"identity: backup-s3\nsteps:\n  - identity: false\n    run: ls\n", "", true},
		"node step, DAG's identity": {"identity: backup-s3\nsteps:\n" + nodeStep, "clean", true},
		"node step, secret":         {secret + nodeStep, "clean", true},
	} {
		task := &coordinatorv1.Task{Target: "needs", Definition: tc.definition, NodeStep: tc.nodeStep}
		_, err := loadNeedsDAG(t.Context(), task)
		require.NoError(t, err, name)
		needs := loadTaskNeeds(t.Context(), task)
		assert.True(t, needs.metByRecord(dispatch.WorkerHeartbeatRecord{ConnectionConsumers: []string{connection.ConsumerIdentity}}), name)
		assert.Equal(t, tc.want, !needs.metByRecord(dispatch.WorkerHeartbeatRecord{}), name)
	}
}

// A definition with a sandboxed step goes only to a worker that can run a
// sandbox, whatever the switch of the coordinator, and needs no connection
// token. The run of a step with nodes that is not sandboxed needs none.
func TestTaskNeedsSandbox(t *testing.T) {
	registerCommandExecutorCapsForCoordinatorTest()

	const definition = "steps:\n  - id: code\n    sandbox: true\n    run: ls\n  - id: clean\n    nodes: web\n    run: ls\n"
	for name, tc := range map[string]struct {
		nodeStep string
		want     bool
	}{
		"run":       {"", true},
		"node step": {"clean", false},
	} {
		task := &coordinatorv1.Task{Target: "needs", Definition: definition, NodeStep: tc.nodeStep}
		_, err := loadNeedsDAG(t.Context(), task)
		require.NoError(t, err, name)
		needs := loadTaskNeeds(t.Context(), task)
		assert.Equal(t, tc.want, slices.Contains(needs.connectionConsumers, spec.ConnectionConsumerSandbox), name)
		needs.apply(task)
		assert.False(t, task.NeedsConnectionTokens, name)
	}
}
