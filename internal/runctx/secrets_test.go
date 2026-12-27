// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
			{Name: "verify", AgentRun: &ir.AgentRun{Provider: "claude"}},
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
// secrets of its list, a step with no list gets none, and an agent.run step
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

// An agent.run step gets no secret, and it gives the DAG no step scope: a
// step with no list still gets each secret (Spec 103).
func TestStepContextAgentRunWithoutStepScope(t *testing.T) {
	t.Parallel()
	dag := stepScopeDAG()
	dag.SecretStepScope = false
	dag.Steps = []ir.Step{{Name: "plain"}, {Name: "review", AgentRun: &ir.AgentRun{Provider: "claude"}}}
	rCtx := newScopeContext(t, dag)

	value, ok := rCtx.StepContext(dag.Steps[0]).EnvScope.Get("GIT_TOKEN")
	assert.True(t, ok)
	assert.Equal(t, "git-value", value)
	// A DAG-level value that reaches every step, such as working_dir, reaches
	// the agent.run step too.
	for _, scoped := range []runctx.Context{rCtx.StepContext(dag.Steps[1]), rCtx.SharedContext()} {
		for _, entry := range scoped.EnvScope.ToSlice() {
			assert.NotContains(t, entry, "git-value")
			assert.NotContains(t, entry, "api-value")
		}
	}
}

// A dropped secret does not fall back to a value that it shadows. A deferred
// secret, which has no entry before its step fetches it, does not either.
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

	dag = deferredSecretDAG()
	rCtx = runctx.Context{
		DAG: dag,
		EnvScope: cmnvalue.NewEnvScope(nil, false).
			WithEntry("REG", "from-dag-env", cmnvalue.EnvSourceDAGEnv).
			WithEntry("REG", "from-host", cmnvalue.EnvSourceOS),
		RunSecrets: runctx.NewRunSecrets([]secretref.Ref{{Name: "REG", Ref: "prod/reg"}}, &fakeStepResolver{}, nil),
	}
	for _, scoped := range []runctx.Context{rCtx.StepContext(dag.Steps[1]), rCtx.SharedContext()} {
		_, ok = scoped.EnvScope.Get("REG")
		assert.False(t, ok)
	}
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

// The DAG env reaches every step, so in a DAG with step scope it does not
// read a secret of a runtime profile, which no step can list. Without step
// scope it still does, as in Spec 069.
func TestStepContextDAGEnvAlias(t *testing.T) {
	t.Parallel()
	newAliasContext := func(dag *ir.DAG) runctx.Context {
		dag.Env = []string{"ALIAS=${PROFILE_TOKEN}"}
		ctx := runctx.NewContext(context.Background(), dag, "run-1", "",
			runctx.WithRuntimeProfileValues(nil, []string{"PROFILE_TOKEN=profile-value"}, nil, nil),
		)
		return runctx.GetContext(ctx)
	}

	dag := stepScopeDAG()
	rCtx := newAliasContext(dag)
	for _, step := range dag.Steps {
		for _, entry := range rCtx.StepContext(step).EnvScope.ToSlice() {
			assert.NotContains(t, entry, "profile-value", step.Name)
		}
	}

	plain := &ir.DAG{Name: "plain", Steps: []ir.Step{{Name: "a"}}}
	alias, _ := newAliasContext(plain).StepContext(plain.Steps[0]).EnvScope.Get("ALIAS")
	assert.Equal(t, "profile-value", alias)
}

// Spec 103, "Step scope": a DAG-level value that reaches every step resolves
// with no secret in a DAG with step scope, and with every secret otherwise.
func TestSharedContext(t *testing.T) {
	t.Parallel()

	shared := newScopeContext(t, stepScopeDAG()).SharedContext()
	for _, entry := range shared.EnvScope.ToSlice() {
		assert.NotContains(t, entry, "git-value")
		assert.NotContains(t, entry, "api-value")
	}
	assert.Len(t, shared.EnvScope.AllSecrets(), 2, "masking keeps every secret")

	plain := &ir.DAG{Name: "plain", Steps: []ir.Step{{Name: "a"}}}
	value, ok := newScopeContext(t, plain).SharedContext().EnvScope.Get("GIT_TOKEN")
	assert.True(t, ok)
	assert.Equal(t, "git-value", value)
}

// A value that only Dagu reads gets back each secret that the step scope
// withheld, while a variable of the step keeps its value.
func TestWithWithheldSecrets(t *testing.T) {
	t.Parallel()
	dag := stepScopeDAG()
	push := newScopeContext(t, dag).StepContext(dag.Steps[0])
	scope := push.EnvScope.WithEntry("GIT_TOKEN", "step-value", cmnvalue.EnvSourceStepEnv)

	restored := runctx.WithWithheldSecrets(scope)
	api, _ := restored.Get("API_KEY")
	assert.Equal(t, "api-value", api)
	git, _ := restored.Get("GIT_TOKEN")
	assert.Equal(t, "step-value", git)
}

type fakeStepResolver struct {
	calls  []string
	values map[string]string
	err    error
}

func (r *fakeStepResolver) ResolveStepReference(_ context.Context, step string, ref secretref.Ref) (string, error) {
	r.calls = append(r.calls, step+"/"+ref.Name)
	if r.err != nil {
		return "", r.err
	}
	return r.values[ref.Name], nil
}

func deferredSecretDAG() *ir.DAG {
	dag := stepScopeDAG()
	dag.Secrets = append(dag.Secrets, secretref.Ref{Name: "REG", Ref: "prod/reg"})
	dag.Steps[0].Secrets = []string{"GIT_TOKEN", "REG"}
	return dag
}

func newDeferredContext(t *testing.T, dag *ir.DAG, resolver runctx.StepSecretResolver) runctx.Context {
	t.Helper()
	runSecrets := runctx.NewRunSecrets([]secretref.Ref{{Name: "REG", Ref: "prod/reg"}}, resolver, nil)
	ctx := runctx.NewContext(context.Background(), dag, "run-1", "",
		runctx.WithSecrets([]string{"GIT_TOKEN=git-value", "API_KEY=api-value"}),
		runctx.WithRunSecrets(runSecrets),
	)
	return runctx.GetContext(ctx)
}

// Spec 103, "Resolution": a step fetches each deferred registry secret of its
// list when it starts. The context of a retry or a repeat holds the value and
// asks for none; a new start asks again, so no stored value is reused. A step
// that does not list the secret makes no request and gets no value, which
// still joins its masked set. A refusal fails with an error that names the
// step and the secret.
func TestFetchStepSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dag := deferredSecretDAG()
	resolver := &fakeStepResolver{values: map[string]string{"REG": "reg-value"}}
	rCtx := newDeferredContext(t, dag, resolver)

	push, err := rCtx.FetchStepSecrets(ctx, dag.Steps[0])
	require.NoError(t, err)
	value, ok := push.EnvScope.Get("REG")
	require.True(t, ok)
	assert.Equal(t, "reg-value", value)
	assert.Equal(t, []string{"push/REG"}, resolver.calls)
	_, ok = rCtx.EnvScope.Get("REG")
	assert.False(t, ok, "the run context never holds the value")

	again, err := push.FetchStepSecrets(ctx, dag.Steps[0])
	require.NoError(t, err)
	value, _ = again.EnvScope.Get("REG")
	assert.Equal(t, "reg-value", value)
	assert.Len(t, resolver.calls, 1, "a retry or a repeat asks for no value")

	_, err = rCtx.FetchStepSecrets(ctx, dag.Steps[0])
	require.NoError(t, err)
	assert.Len(t, resolver.calls, 2, "a new start of the step asks again")

	plain, err := rCtx.FetchStepSecrets(ctx, dag.Steps[1])
	require.NoError(t, err)
	assert.Len(t, resolver.calls, 2, "a step without the list makes no request")
	_, ok = plain.EnvScope.Get("REG")
	assert.False(t, ok, "the step does not list REG")
	assert.Contains(t, slices.Collect(maps.Values(plain.EnvScope.AllSecrets())), "reg-value", "masking keeps the fetched value")

	denied := &fakeStepResolver{err: errors.New("rpc error: code = PermissionDenied")}
	rCtx = newDeferredContext(t, deferredSecretDAG(), denied)
	_, err = rCtx.FetchStepSecrets(ctx, dag.Steps[0])
	require.Error(t, err)
	assert.Contains(t, err.Error(), `step "push": secret "REG"`)
	assert.ErrorContains(t, err, "PermissionDenied")
}
