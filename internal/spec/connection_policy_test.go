// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// ai.require_connections refuses each place that would use a CLI's own
// sign-in or the provider keys of chat.completion, in steps, foreach bodies,
// handlers, and local DAGs, and the error names the step and the key. A
// custom harness, also one that takes the name of a CLI with an adapter, is
// refused with its connection. The run's snapshot, which holds no harness
// definitions, gives the same errors (Spec 093 "Policy").
func TestMissingModelConnections(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(context.Background(), []byte(`
harnesses:
  codex: {binary: my-agent}
  my-cli: {binary: my-cli}
steps:
  - id: ask
    action: chat.completion
    with: {connection: anthropic-main, model: claude-sonnet-4-6, prompt: Hi.}
  - id: keys
    action: chat.completion
    with: {provider: openai, model: gpt-4o, prompt: Hi.}
  - id: loop
    foreach:
      items: [a, b]
      steps:
        - id: mixed
          action: chat.completion
          with:
            prompt: Hi.
            model:
              - {provider: openai, name: gpt-4o}
              - {connection: anthropic-main, name: claude-sonnet-4-6}
  - id: review
    action: harness.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Review.
      fallback: [{provider: pi, model: gpt-5}]
  - id: signed_in
    action: harness.run
    with: {provider: claude, prompt: Review.}
  - id: override
    action: harness.run
    with: {provider: codex, connection: anthropic-main, prompt: Review.}
  - id: custom
    action: harness.run
    with: {provider: my-cli, connection: anthropic-main, prompt: Review.}
  - id: reference
    action: harness.run
    with: {provider: "${CLI}", prompt: Review.}
  - action: dag.run
    with: {dag: child}
handler_on:
  exit:
    action: chat.completion
    with: {provider: openai, model: gpt-4o, prompt: Bye.}
---
name: child
steps:
  - id: summarize
    action: chat.completion
    with: {provider: openai, model: gpt-4o, prompt: Hi.}
`))
	require.NoError(t, err)
	want := []string{
		`step "keys": field 'llm.connection': connection_required: ai.require_connections is on, and the step would use the provider keys; set connection`,
		`step "mixed": field 'llm.model[0].connection': connection_required: ai.require_connections is on, and the model entry would use the provider keys; set its connection`,
		`step "review": field 'with.fallback[0].connection': connection_required: ai.require_connections is on, and pi would use the CLI's own sign-in; set connection`,
		`step "signed_in": field 'with.connection': connection_required: ai.require_connections is on, and claude would use the CLI's own sign-in; set connection`,
		`step "override": field 'with.connection': connection_required: ai.require_connections is on, and codex has no adapter that runs it on a model connection`,
		`step "custom": field 'with.connection': connection_required: ai.require_connections is on, and my-cli has no adapter that runs it on a model connection`,
		`step "reference": field 'with.connection': connection_required: ai.require_connections is on, and a provider that is a reference cannot use a model connection`,
		`step "onExit": field 'llm.connection': connection_required: ai.require_connections is on, and the step would use the provider keys; set connection`,
		`dag "child": step "summarize": field 'llm.connection': connection_required: ai.require_connections is on, and the step would use the provider keys; set connection`,
	}
	assertMissingConnections(t, want, spec.MissingModelConnections(loaded))

	data, err := json.Marshal(loaded)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))
	assertMissingConnections(t, want, spec.MissingModelConnections(&snapshot))
}

func assertMissingConnections(t *testing.T, want []string, errs []error) {
	t.Helper()
	got := make([]string, 0, len(errs))
	for _, err := range errs {
		assert.ErrorIs(t, err, connection.ErrConnectionRequired)
		got = append(got, err.Error())
	}
	assert.Equal(t, want, got)
}
