// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
)

func stepScopeDAG() *ir.DAG {
	return &ir.DAG{
		Name: "scope",
		Secrets: []secretref.Ref{
			{Name: "GIT_TOKEN", Provider: "env", Key: "X"},
			{Name: "API_KEY", Provider: "env", Key: "Y"},
		},
		SecretStepScope: true,
		Steps: []ir.Step{
			{Name: "push", Secrets: []string{"GIT_TOKEN"}},
			{Name: "plain"},
			{Name: "verify", Untrusted: true},
		},
	}
}

func newScopeContext(t *testing.T, dag *ir.DAG) runctx.Context {
	t.Helper()
	ctx := runctx.NewContext(context.Background(), dag, "run-1", "",
		runctx.WithSecrets([]string{"GIT_TOKEN=git-value", "API_KEY=api-value"}),
	)
	return runctx.GetContext(ctx)
}

// Spec 103, "Step scope": a step of a DAG with step scope gets only the
// secrets of its list, a step with no list gets none, and an untrusted step
// gets none. Masking still has every secret of the run.
func TestStepContextFiltersSecrets(t *testing.T) {
	t.Parallel()
	dag := stepScopeDAG()
	rCtx := newScopeContext(t, dag)

	push := rCtx.StepContext(dag.Steps[0])
	value, ok := push.EnvScope.Get("GIT_TOKEN")
	assert.True(t, ok)
	assert.Equal(t, "git-value", value)
	_, ok = push.EnvScope.Get("API_KEY")
	assert.False(t, ok, "the step does not list API_KEY")
	assert.NotContains(t, push.EnvScope.Expand("${API_KEY}"), "api-value")

	for _, step := range []ir.Step{dag.Steps[1], dag.Steps[2]} {
		scoped := rCtx.StepContext(step)
		for _, entry := range scoped.EnvScope.ToSlice() {
			assert.NotContains(t, entry, "git-value", step.Name)
			assert.NotContains(t, entry, "api-value", step.Name)
		}
		masked := slices.Collect(maps.Values(scoped.EnvScope.AllSecrets()))
		assert.ElementsMatch(t, []string{"git-value", "api-value"}, masked, "masking keeps every secret")
	}

	// The run context itself keeps each secret.
	assert.Len(t, rCtx.EnvScope.AllSecrets(), 2)
}

// A dropped secret does not fall back to a value that it shadows.
func TestStepContextNoFallback(t *testing.T) {
	t.Parallel()
	dag := stepScopeDAG()
	scope := cmnvalue.NewEnvScope(nil, false).
		WithEntry("GIT_TOKEN", "from-dag-env", cmnvalue.EnvSourceDAGEnv).
		WithEntry("GIT_TOKEN", "secret", cmnvalue.EnvSourceSecret)
	rCtx := runctx.Context{DAG: dag, EnvScope: scope}

	plain := rCtx.StepContext(dag.Steps[1])
	_, ok := plain.EnvScope.Get("GIT_TOKEN")
	assert.False(t, ok)
}

// A DAG without step scope keeps Spec 069, and a step with no name stands for
// the DAG itself.
func TestStepContextWithoutStepScope(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "plain", Steps: []ir.Step{{Name: "a"}}}
	rCtx := newScopeContext(t, dag)

	scoped := rCtx.StepContext(dag.Steps[0])
	assert.Len(t, scoped.EnvScope.AllSecrets(), 2)

	scopeDAG := stepScopeDAG()
	rCtx = newScopeContext(t, scopeDAG)
	dagLevel := rCtx.StepContext(ir.Step{})
	assert.Len(t, dagLevel.EnvScope.AllSecrets(), 2)
}
