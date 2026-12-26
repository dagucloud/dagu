// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/require"
)

// The child of a command step with nodes runs that step alone, bound to a
// node. What the parent step applies stays with the parent.
func TestNodeStepChild(t *testing.T) {
	t.Parallel()

	clean := ir.Step{
		Name:          "clean",
		Commands:      []ir.CommandEntry{{CmdWithArgs: "rm -rf /tmp/app-cache"}},
		Nodes:         &ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
		Depends:       []string{"build"},
		Preconditions: []*ir.Condition{{Condition: "true"}},
		ContinueOn:    ir.ContinueOn{Failure: true},
		Output:        "RESULT",
		RetryPolicy:   ir.RetryPolicy{Limit: 2},
	}
	parent := &ir.DAG{
		Name:           "deploy",
		Env:            []string{"APP=web"},
		Steps:          []ir.Step{{Name: "build"}, clean},
		HandlerOn:      ir.HandlerOn{Failure: &ir.Step{Name: "notify"}},
		SSH:            &ir.SSHConfig{Host: "bastion"},
		WorkerSelector: map[string]string{"gpu": "true"},
		Schedule:       []ir.Schedule{{Expression: "0 * * * *"}},
		Outputs:        map[string]ir.DAGOutput{"version": {Step: "build", Output: "version"}},
	}

	child, err := parent.NodeStepChild("clean")
	require.NoError(t, err)
	require.True(t, child.NodeRequired)
	require.Equal(t, "deploy", child.Name)
	require.Equal(t, []string{"APP=web"}, child.Env)
	require.Len(t, child.Steps, 1)

	step := child.Steps[0]
	require.Equal(t, clean.Commands, step.Commands)
	require.Equal(t, clean.RetryPolicy, step.RetryPolicy)
	require.Nil(t, step.Nodes)
	require.Empty(t, step.Depends)
	require.Empty(t, step.Preconditions)
	require.Zero(t, step.ContinueOn)
	require.Empty(t, step.Output)

	require.Nil(t, child.HandlerOn.Failure)
	require.Nil(t, child.SSH)
	require.Nil(t, child.WorkerSelector)
	require.Empty(t, child.Schedule)
	require.Empty(t, child.Outputs)
	require.Len(t, parent.Steps, 2, "the parent keeps its steps")

	_, err = parent.NodeStepChild("build")
	require.ErrorContains(t, err, `step "build" is not a command step with nodes`)
	_, err = parent.NodeStepChild("missing")
	require.ErrorContains(t, err, `step "missing" not found`)
}

// A handler with nodes narrows as a step does, even when a step without nodes
// has its name.
func TestNodeStepChild_Handler(t *testing.T) {
	t.Parallel()

	handler := &ir.Step{
		Name:     "onSuccess",
		Commands: []ir.CommandEntry{{CmdWithArgs: "echo handled"}},
		Nodes:    &ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
	}
	parent := &ir.DAG{
		Name:      "deploy",
		Steps:     []ir.Step{{Name: "onSuccess"}},
		HandlerOn: ir.HandlerOn{Success: handler},
	}

	child, err := parent.NodeStepChild("onSuccess")
	require.NoError(t, err)
	require.Len(t, child.Steps, 1)
	require.Equal(t, handler.Commands, child.Steps[0].Commands)
	require.Nil(t, child.Steps[0].Nodes)
	require.Nil(t, child.HandlerOn.Success)
	require.NotNil(t, parent.HandlerOn.Success.Nodes, "the parent keeps its handler")
}

// The child keeps the DAG's own identity and its secrets, and declares the
// connections that the secrets use as identities alone, without what other
// steps do with them.
func TestNodeStepChild_Identity(t *testing.T) {
	t.Parallel()

	parent := &ir.DAG{
		Name:       "deploy",
		Identities: []ir.Identity{{Connection: "dag-aws"}},
		Secrets: []secretref.Ref{
			{Name: "DB_PASSWORD", Provider: "vault", Key: "kv/db/password", Identity: "secret-vault"},
			{Name: "API_KEY", Provider: "vault", Key: "kv/api/key", Identity: "secret-vault"},
			{Name: "BUCKET", Provider: "aws", Key: "bucket", Identity: secretref.IdentityNone},
			{Name: "REGION", Provider: "aws", Key: "region"},
		},
		Connections: []ir.ConnectionRef{
			{Name: "tracker", Consumers: []string{"http.request"}},
			{Name: "dag-aws", Consumers: []string{"http.request", "identity"}, Origins: []string{"https://api.example.com"}},
			{Name: "step-gcp", Consumers: []string{"identity"}},
			{Name: "secret-vault", Consumers: []string{"identity"}},
		},
		Steps: []ir.Step{
			{Name: "build", Identities: []ir.Identity{{Connection: "step-gcp"}}},
			{Name: "clean", Nodes: &ir.NodeTargets{Selector: "web", MaxConcurrent: 1}},
		},
	}
	child, err := parent.NodeStepChild("clean")
	require.NoError(t, err)
	require.Equal(t, []ir.ConnectionRef{
		{Name: "secret-vault", Consumers: []string{"identity"}},
		{Name: "dag-aws", Consumers: []string{"identity"}},
	}, child.Connections)
	require.True(t, child.UsesIdentity())
	require.Empty(t, child.IdentitiesOf(child.Steps[0]))

	// The step gets no identity, so without the secrets nothing uses one.
	parent.Secrets = nil
	child, err = parent.NodeStepChild("clean")
	require.NoError(t, err)
	require.Empty(t, child.Connections)
	require.False(t, child.UsesIdentity())
}
