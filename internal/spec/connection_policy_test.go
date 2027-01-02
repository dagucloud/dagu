// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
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
  - id: agent
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Review.
      fallback: [{provider: claude}, {provider: claude, connection: anthropic-main, model: claude-opus-4-6}]
  - id: agent_signed_in
    action: agent.run
    with: {provider: claude, prompt: Review.}
  - id: text_agent
    action: agent.run
    with: {provider: cursor, prompt: Review.}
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
		`step "agent": field 'with.fallback[0].connection': connection_required: ai.require_connections is on, and claude would use the CLI's own sign-in; set connection`,
		`step "agent_signed_in": field 'with.connection': connection_required: ai.require_connections is on, and claude would use the CLI's own sign-in; set connection`,
		`step "text_agent": field 'with.connection': connection_required: ai.require_connections is on, and cursor has no adapter that runs it on a model connection`,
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

// cliConnectionsYAML has CLI steps with and without a connection of their
// own, beside llm.connection.
const cliConnectionsYAML = `
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - id: own
    action: harness.run
    with: {provider: claude, connection: anthropic-team, model: claude-opus-4-6, prompt: Review.}
  - id: inherit
    action: harness.run
    with:
      provider: claude
      prompt: Review.
      fallback: [{provider: codex, model: gpt-5}]
`

// A CLI attempt that names no connection can take llm.connection of the
// DAG, with llm.model unless it sets a model, and an own connection wins.
// The load declares llm.connection for each CLI that can take it, apart
// from the consumers that name a connection, whatever the policy of the
// process that loads it, so routing and the coordinator's checks see the
// same declaration as the run, also in the run's snapshot (Spec 093 "Keys").
func TestCLIStepsCanTakeLLMConnection(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(t.Context(), []byte(cliConnectionsYAML))
	require.NoError(t, err)
	data, err := json.Marshal(loaded)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))

	own := agentcli.ModelConnection{Attempt: 0, Provider: "claude", Name: "anthropic-team", Model: "claude-opus-4-6"}
	for _, dag := range []*ir.DAG{loaded, &snapshot} {
		for _, inherit := range []bool{false, true} {
			assert.Equal(t, []agentcli.ModelConnection{own}, agentcli.ModelConnections(dag.Steps[0], dag.Harnesses, dag.LLM, inherit))
		}
		assert.Empty(t, agentcli.ModelConnections(dag.Steps[1], dag.Harnesses, dag.LLM, false))
		assert.Equal(t, []agentcli.ModelConnection{
			{Attempt: 0, Provider: "claude", Name: "anthropic-main", Model: "claude-sonnet-4-6", Inherited: true},
			{Attempt: 1, Provider: "codex", Name: "anthropic-main", Model: "gpt-5", Inherited: true},
		}, agentcli.ModelConnections(dag.Steps[1], dag.Harnesses, dag.LLM, true))
		assert.Equal(t, []ir.ConnectionRef{{Name: "anthropic-team", Consumers: []string{"claude"}}}, dag.Connections)
		assert.Equal(t, []ir.ConnectionRef{{Name: "anthropic-main", Consumers: []string{"claude", "codex"}}}, dag.InheritedConnections)
		assert.Equal(t, []string{
			spec.ConnectionConsumerModel, "model.claude", "model.codex",
		}, spec.ConnectionConsumers(dag))
		assert.Empty(t, spec.MissingModelConnections(dag))
	}
}

// A namespace's base config gives llm.connection to the CLI steps of each DAG,
// as it does to its chat steps (Spec 093 "Keys").
func TestCLIStepsCanTakeBaseConfigLLMConnection(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(t.Context(),
		[]byte("steps:\n  - action: harness.run\n    with: {provider: pi, prompt: Review.}\n"),
		spec.WithBaseConfigContent([]byte("llm: {connection: anthropic-main, model: claude-sonnet-4-6}\n")))
	require.NoError(t, err)
	assert.Empty(t, loaded.Connections)
	assert.Equal(t, []ir.ConnectionRef{{Name: "anthropic-main", Consumers: []string{"pi"}}}, loaded.InheritedConnections)
	assert.Empty(t, spec.MissingModelConnections(loaded))
}

// Under ai.require_connections, a CLI attempt that takes llm.connection
// gets the errors of an own connection: a missing model, an effort its CLI
// does not accept, and an option that conflicts with the connection, also
// in a handler of the base config. The DAG loads, since without the policy
// the attempt keeps the CLI's own sign-in (Spec 093 "Keys", "Errors").
func TestInheritedConnectionAttemptErrors(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(t.Context(), []byte(`
llm: {connection: anthropic-main}
steps:
  - id: review
    action: harness.run
    with: {provider: claude, prompt: Review., settings: ./mine.json}
  - id: code
    action: harness.run
    with: {provider: droid, model: gpt-5, effort: max, prompt: Code.}
  - id: argued
    action: harness.run
    with: {provider: claude, model: sonnet, prompt: Review., args: ["--settings", "mine.json"]}
`), spec.WithBaseConfigContent([]byte(`
handler_on:
  init:
    action: harness.run
    with: {provider: claude, prompt: Prepare.}
`)))
	require.NoError(t, err)
	got := make([]string, 0, 4)
	for _, err := range spec.MissingModelConnections(loaded) {
		got = append(got, err.Error())
	}
	assert.Equal(t, []string{
		`step "review": field 'with.model': connection "anthropic-main" needs a model: set model, or set llm.model in the DAG beside llm.connection: anthropic-main`,
		`step "review": field 'with.settings': option_conflict: option "settings" changes the provider, base URL, credential, or server of claude, which connection "anthropic-main" decides`,
		`step "code": field 'with.effort': effort_unsupported: the provider "droid" accepts the effort levels low, medium, high, xhigh`,
		`step "argued": field 'with.args': option_conflict: option "--settings" changes the provider, base URL, credential, or server of claude, which connection "anthropic-main" decides`,
		`step "onInit": field 'with.model': connection "anthropic-main" needs a model: set model, or set llm.model in the DAG beside llm.connection: anthropic-main`,
	}, got)
}

// An attempt that takes llm.connection that its CLI cannot use fails with
// connection_required, naming the step, the key, and the cause, while an
// attempt with its own connection is left to admission (Spec 093 "Keys").
func TestInheritedConnectionErrors(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(t.Context(), []byte(`
llm: {connection: anthropic-main, model: gpt-5}
steps:
  - id: own
    action: harness.run
    with: {provider: codex, connection: anthropic-main, prompt: Code.}
  - id: inherit
    action: harness.run
    with: {provider: codex, prompt: Code., fallback: [{provider: claude}]}
`))
	require.NoError(t, err)
	var checked []string
	errs := spec.InheritedConnectionErrors(loaded, func(name, cli string) error {
		checked = append(checked, name+" "+cli)
		if cli == "codex" {
			return connection.ErrProtocolMismatch
		}
		return nil
	})
	assert.Equal(t, []string{"anthropic-main codex", "anthropic-main claude"}, checked)
	assertMissingConnections(t, []string{
		`step "inherit": field 'with.connection': connection_required: ai.require_connections is on, and codex cannot take llm.connection "anthropic-main" (protocol_mismatch), so it would use the CLI's own sign-in; set connection`,
	}, errs)
}

// kilo accepts fewer effort levels on gemini-generate-content than on its
// other protocols. An attempt on a model connection whose CLI does not
// accept its level on the protocol of the connection fails with
// effort_unsupported, which names the step, the key, and the protocol
// (Spec 093 "CLIs").
func TestProtocolEffortErrors(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: gemini
    action: harness.run
    with: {provider: kilo, connection: gemini-main, model: gemini-3-pro, effort: xhigh, prompt: Code.}
  - id: openai
    action: harness.run
    with: {provider: kilo, connection: openai-main, model: gpt-5, effort: xhigh, prompt: Code.}
  - id: agent
    action: agent.run
    with: {provider: kilo, connection: gemini-main, model: gemini-3-pro, effort: max, prompt: Code.}
`))
	require.NoError(t, err)
	protocols := map[string]connection.Protocol{
		"gemini-main": connection.ProtocolGeminiGenerateContent,
		"openai-main": connection.ProtocolOpenAIChat,
	}
	errs := spec.ProtocolEffortErrors(loaded, false, func(use agentcli.ModelConnection) (connection.Protocol, error) {
		return protocols[use.Name], nil
	})
	got := make([]string, 0, len(errs))
	for _, err := range errs {
		got = append(got, err.Error())
	}
	assert.Equal(t, []string{
		`step "gemini": field 'with.effort': effort_unsupported: the provider "kilo" accepts the effort levels low, medium, high on gemini-generate-content`,
		`step "agent": field 'with.effort': effort_unsupported: the provider "kilo" accepts the effort levels low, medium, high on gemini-generate-content`,
	}, got)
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
