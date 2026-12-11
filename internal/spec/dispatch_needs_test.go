// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentRunStep = "  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude}\n"

// Each case has one place under test. The step there is the only one whose
// trust the case decides; the load must give it the effective trust of
// Spec 103, and the run needs a sandbox only when that step is untrusted.
func TestDispatchNeedsSandbox(t *testing.T) {
	t.Parallel()

	stepOf := func(dag *ir.DAG) *ir.Step { return &dag.Steps[0] }
	for _, tc := range []struct {
		name string
		yaml string
		// step returns the step under test of the loaded DAG.
		step func(*ir.DAG) *ir.Step
		want bool
	}{
		{"step", "steps:\n  - id: verify\n    untrusted: true\n    run: make test\n", stepOf, true},
		{"step trusted", "steps:\n  - id: verify\n    run: make test\n", stepOf, false},
		{"handler", "steps:\n  - id: build\n    untrusted: false\n    run: make\nhandler_on:\n  exit:\n    untrusted: true\n    run: ./collect.sh\n",
			func(dag *ir.DAG) *ir.Step { return dag.HandlerOn.Exit }, true},
		{"handler trusted", "steps:\n  - id: build\n    run: make\nhandler_on:\n  exit:\n    run: ./collect.sh\n",
			func(dag *ir.DAG) *ir.Step { return dag.HandlerOn.Exit }, false},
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

			d := spec.DispatchDefinition{Name: "needs", YAML: []byte(tc.yaml)}
			dag, err := spec.LoadDispatchDefinition(t.Context(), d)
			require.NoError(t, err)
			assert.Equal(t, tc.want, tc.step(dag).Untrusted, "the effective trust of the step")
			assert.Equal(t, tc.want, spec.DispatchNeedsSandbox(t.Context(), d))
		})
	}
}

// The load for the need fetches no schema: a schema whose URL no one serves
// leaves the need of the steps, and the load does not fail.
func TestDispatchNeedsSandboxFetchesNoSchema(t *testing.T) {
	t.Parallel()

	const params = "params:\n  schema: http://127.0.0.1:1/schema.json\n"
	d := spec.DispatchDefinition{Name: "needs", YAML: []byte(params + "steps:\n  - id: build\n    run: make\n")}
	_, err := spec.LoadDispatchDefinition(t.Context(), d)
	require.NoError(t, err)
	assert.False(t, spec.DispatchNeedsSandbox(t.Context(), d))

	d.YAML = []byte(params + "steps:\n  - id: verify\n    untrusted: true\n    run: make test\n")
	assert.True(t, spec.DispatchNeedsSandbox(t.Context(), d))
}

// A definition that does not load, and a node step that the definition does
// not hold, need a sandbox: an unknown need never reads as trusted.
func TestDispatchNeedsSandboxUnknown(t *testing.T) {
	t.Parallel()

	assert.True(t, spec.DispatchNeedsSandbox(t.Context(), spec.DispatchDefinition{Name: "needs", YAML: []byte("steps: [")}))
	assert.True(t, spec.DispatchNeedsSandbox(t.Context(), spec.DispatchDefinition{
		Name: "needs", YAML: []byte("steps:\n  - id: build\n    run: make\n"), NodeStep: "deploy",
	}))
}
