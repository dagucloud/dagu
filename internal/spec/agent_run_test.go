// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentRunLLM gives the agent.run steps of a DAG the model connection that
// each one needs (Spec 093 "Policy").
const agentRunLLM = "llm: { connection: anthropic-main, model: claude-sonnet-4-6 }\n"

// topLevelLLM matches the key llm of a DAG.
var topLevelLLM = regexp.MustCompile(`(?m)^llm:`)

// loadAgentRun loads the DAG with its build errors attached, so that a test
// can read the compiled form of a step with an error. A DAG with an agent.run step
// and no key llm gets agentRunLLM. It returns the build errors, or nil when
// there is none.
func loadAgentRun(t *testing.T, dir, yamlText string) (*ir.DAG, error) {
	t.Helper()
	if strings.Contains(yamlText, "agent.run") && !topLevelLLM.MatchString(yamlText) {
		yamlText = agentRunLLM + yamlText
	}
	dag, err := spec.LoadYAML(t.Context(), []byte(yamlText), spec.WithDAGsDir(dir), spec.WithAllowBuildErrors())
	if err != nil {
		return nil, err
	}
	if len(dag.BuildErrors) == 0 {
		return dag, nil
	}
	return dag, errors.Join(dag.BuildErrors...)
}

// loadAgentRunStep loads a DAG with one agent.run step whose with is the text.
func loadAgentRunStep(t *testing.T, dir, with string) (*ir.DAG, error) {
	t.Helper()
	return loadAgentRun(t, dir, "steps:\n  - id: s\n    action: agent.run\n    with:\n      "+with+"\n")
}

// An agent.run step compiles to harness.run and keeps its compiled form.
func TestAgentRunCompilesToHarness(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
params: [PATCH_ID]
steps:
  - id: review
    action: agent.run
    timeout_sec: 120
    with:
      provider: claude
      prompt: "Review the patch ${PATCH_ID}."
      system: Report only real defects.
      max_tool_iterations: 20
      max_tool_calls: 7
`)
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	step := dag.Steps[0]

	require.NotNil(t, step.AgentRun)
	assert.Equal(t, "claude", step.AgentRun.Provider)
	assert.Equal(t, "Review the patch ${PATCH_ID}.", step.AgentRun.Prompt)
	assert.Equal(t, "Report only real defects.", step.AgentRun.System)
	assert.Equal(t, 20, *step.AgentRun.MaxToolIterations)
	assert.Equal(t, 7, step.AgentRun.MaxToolCalls)
	assert.Equal(t, "harness", step.ExecutorConfig.Type)
	assert.Equal(t, "claude", step.ExecutorConfig.Config["provider"])
	assert.Equal(t, int64(120_000_000_000), int64(step.Timeout))
	assert.Nil(t, step.LLM, "the step is not a chat step")
}

// A step with no key for the limits sets none: the tool bridge applies its
// default, and the CLI has no limit of turns.
func TestAgentRunDefaults(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, prompt: hello }")
	require.NoError(t, err)
	run := dag.Steps[0].AgentRun
	assert.Zero(t, run.MaxToolCalls)
	assert.Nil(t, run.MaxToolIterations)
}

// The provider is a built-in CLI or an entry of harnesses, which takes the
// name before a CLI does, as harness.run selects it (Spec 091, "Provider").
// The step keeps the agent that the provider selects. Any other name, no
// provider and a value reference are validation errors of with.provider.
// The error of an unknown name does not print the name.
func TestAgentRunProvider(t *testing.T) {
	t.Parallel()

	const unknown = `Step "1": field 'with.provider': the provider is neither a built-in CLI`
	const harnesses = "harnesses:\n  acp-agent:\n    protocol: acp\n    binary: codex-acp\n  my-cli:\n    binary: my-agent\n"
	for _, tc := range []struct {
		name, head, with string
		agent            ir.AgentType
		want             string
	}{
		{"claude", "", "provider: claude", ir.AgentDriven, ""},
		{"codex", "", "provider: codex", ir.AgentDriven, ""},
		{"CLI with no driver", "", "provider: cursor", ir.AgentText, ""},
		{"harnesses entry", harnesses, "provider: my-cli", ir.AgentCustom, ""},
		{"ACP entry", harnesses, "provider: acp-agent", ir.AgentACP, ""},
		{"harnesses entry named claude", "harnesses:\n  claude:\n    binary: my-claude\n", "provider: claude", ir.AgentCustom, ""},
		{"chat provider", "", "provider: anthropic\n      model: m", "", unknown},
		{"unknown provider", "", "provider: nowhere-x9", "", unknown},
		{"no provider", "", "model: m", "", `Step "1": field 'with.provider': agent.run needs a provider; it names the CLI provider`},
		{"value reference", "", "provider: ${PROVIDER}", "", `Step "1": field 'with.provider': provider must be a literal name, not a reference: Dagu routes the run when it loads the DAG`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := loadAgentRun(t, t.TempDir(), tc.head+"steps:\n  - action: agent.run\n    with:\n      prompt: hello\n      "+tc.with+"\n")
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				assert.NotContains(t, err.Error(), "nowhere-x9")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, dag.Steps[0].AgentRun)
			assert.Equal(t, tc.agent, dag.Steps[0].AgentRun.Agent)
		})
	}
}

// An unknown key and a value out of range fail with a message that names the
// key. An unknown key gets the same error as any other key that is not
// in the closed with, also a key of another action.
func TestAgentRunRejectsWhatTheEngineCannotRun(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		with string
		want []string
	}{
		{"unknown key", "provider: claude\n      bogus: 1", []string{`Step "s" with: unknown field "bogus".`}},
		{"messages is not a key", "provider: claude\n      messages: []", []string{`unknown field "messages"`}},
		{"fallback entry key", "provider: claude\n      fallback: [{ provider: codex, tools: {} }]", []string{`with.fallback[0].tools: unknown field "tools"`}},
		{"fallback without provider", "provider: claude\n      fallback: [{ model: m }]", []string{"with.fallback[0].provider", "agent.run needs a provider"}},
		{"fallback not a list", "provider: claude\n      fallback: { provider: codex }", []string{"with.fallback", "fallback must be a list of entries"}},
		{"max_tools", "provider: claude\n      max_tools: 4", []string{`unknown field "max_tools"`}},
		{"base_url", "provider: claude\n      base_url: http://localhost:1", []string{`unknown field "base_url"`}},
		{"max_tool_calls below 1", "provider: claude\n      max_tool_calls: 0", []string{"with.max_tool_calls", "max_tool_calls must be an integer of at least 1"}},
		{"max_tool_iterations below 1", "provider: claude\n      max_tool_iterations: 0", []string{"with.max_tool_iterations", "at least 1"}},
		{"max_turns is not a key", "provider: claude\n      max_turns: 3", []string{`unknown field "max_turns"`}},
		{"missing prompt", "provider: claude\n      prompt: \"\"", []string{"prompt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			text := "prompt: hello\n      " + tc.with
			if tc.name == "missing prompt" {
				text = tc.with
			}
			_, err := loadAgentRunStep(t, t.TempDir(), text)
			require.Error(t, err)
			for _, part := range tc.want {
				assert.Contains(t, err.Error(), part)
			}
		})
	}
}

// The key max_tool_iterations has the name and the range that chat.completion
// has on main. A chat.completion step keeps it, and a step with an agent key
// fails as on main: the key does not exist on that action.
func TestChatCompletionKeepsMaxToolIterations(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      max_tool_iterations: 3
`)
	require.NoError(t, err)
	require.NotNil(t, dag.Steps[0].LLM.MaxToolIterations)
	assert.Equal(t, 3, *dag.Steps[0].LLM.MaxToolIterations)
	assert.Nil(t, dag.Steps[0].AgentRun, "a chat.completion step is not an agent.run step")

	_, err = loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      agent: support
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent")
}

// A reference to a DAG secret in the prompt or the system text is an error, in
// each form that Dagu expands: an agent.run step gets no secret (Spec 103). The process variable that an env
// secret reads counts as the secret. A dollar escaped with a backslash is not
// a reference.
func TestAgentRunRejectsASecretInThePrompt(t *testing.T) {
	t.Parallel()

	const secrets = `
secrets:
  - name: API_TOKEN
    provider: env
    key: SOME_TOKEN
`
	for _, tc := range []struct{ field, reference, what string }{
		{"prompt", "${API_TOKEN}", `the secret "API_TOKEN"`},
		{"prompt", "$API_TOKEN", `the secret "API_TOKEN"`},
		{"prompt", "${env.API_TOKEN}", `the secret "API_TOKEN"`},
		{"prompt", "${API_TOKEN:-none}", `the secret "API_TOKEN"`},
		{"prompt", "${SOME_TOKEN}", `the variable "SOME_TOKEN", the source of the secret "API_TOKEN"`},
		{"system", "${API_TOKEN}", `the secret "API_TOKEN"`},
		{"system", "$SOME_TOKEN", `the variable "SOME_TOKEN", the source of the secret "API_TOKEN"`},
	} {
		with := "prompt: \"use " + tc.reference + " now\""
		if tc.field == "system" {
			with = "prompt: hello\n      system: \"use " + tc.reference + " now\""
		}
		_, err := loadAgentRun(t, t.TempDir(), secrets+`
steps:
  - id: s
    action: agent.run
    with:
      provider: claude
      `+with+`
`)
		require.Error(t, err, tc.reference)
		assert.Contains(t, err.Error(), "steps[0].with."+tc.field, tc.reference)
		assert.Contains(t, err.Error(), `step "s" refers to `+tc.what+`, which it does not get; an agent.run step gets no secret`, tc.reference)
	}

	_, err := loadAgentRun(t, t.TempDir(), secrets+`
steps:
  - id: s
    action: agent.run
    with:
      provider: claude
      prompt: 'the text \$API_TOKEN is not a reference; nor is $API_TOKEN_ID'
`)
	require.NoError(t, err)
}

// A reference in the prompt or the system text to an output of another step
// makes that step a dependency.
func TestAgentRunPromptReferencesInferDependencies(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: fetch
    run: printf 'TITLE=hello\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: TITLE
  - id: review
    action: agent.run
    with:
      prompt: "Review ${steps.fetch.outputs.TITLE}."
      provider: claude
      system: "Context ${steps.fetch.outputs.TITLE}"
`)
	require.NoError(t, err)
	review := dag.Steps[1]
	require.NotEmpty(t, review.InferredDepends)
	assert.Equal(t, "fetch", review.InferredDepends[0].Step)
}

// An agent.run step does not run in a container.
func TestAgentRunRejectsAContainer(t *testing.T) {
	t.Parallel()

	_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: review
    action: agent.run
    container:
      image: alpine
    with: { provider: claude, prompt: hello }
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "container")
	assert.Contains(t, err.Error(), "does not run in a container")
}

// The closed schema rules are checked at load.
func TestAgentRunOutputSchemaMustBeClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		schema string
		want   string
	}{
		{"open top level", "type: object\n      properties: { a: { type: string } }", "additionalProperties"},
		{"open nested object", "type: object\n      additionalProperties: false\n      properties:\n        a: { type: object, properties: { b: { type: string } } }", "additionalProperties"},
		{"open array item", "type: object\n      additionalProperties: false\n      properties:\n        a: { type: array, items: { type: object, properties: { b: { type: string } } } }", "additionalProperties"},
		{"required not listed", "type: object\n      additionalProperties: false\n      properties: { a: { type: string } }\n      required: [b]", "required"},
		{"tool_calls property", "type: object\n      additionalProperties: false\n      properties: { tool_calls: { type: array } }", "tool_calls"},
		// A later step reads each property by name, and only by name.
		{"name not addressable", "type: object\n      additionalProperties: false\n      properties: { release-id: { type: string } }", `property "release-id" must match`},
		{"top-level $ref", "type: object\n      additionalProperties: false\n      properties: { verdict: { type: string } }\n      $ref: \"#/definitions/other\"\n      definitions: { other: { type: object, additionalProperties: false, properties: { tool_calls: { type: array } } } }", "$ref at the top level"},
		{"top-level patternProperties", "type: object\n      additionalProperties: false\n      properties: {}\n      patternProperties: { \"^t\": { type: array } }", "patternProperties"},
		{"not an object", "type: string", "type: object"},
		// A schema with no type but a keyword of objects describes an object.
		{"open map", "type: object\n      additionalProperties: false\n      properties:\n        a: { additionalProperties: { type: string } }", "output_schema.properties.a is an object schema"},
		{"open pattern map", "type: object\n      additionalProperties: false\n      properties:\n        a: { patternProperties: { \"^x\": { type: string } } }", "output_schema.properties.a is an object schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema:
      `+tc.schema+`
    with: { provider: claude, prompt: hi }
`)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// A closed schema passes the checks, with no property, with nested objects and
// with a $ref to a closed definition, and the step loads with its schema.
func TestAgentRunAcceptsAClosedOutputSchema(t *testing.T) {
	t.Parallel()

	for _, schema := range []string{
		"{ type: object, additionalProperties: false, properties: {} }",
		"{ type: object, additionalProperties: false, required: [verdict], properties: { verdict: { type: string, enum: [accept, reject] } } }",
		"{ type: object, additionalProperties: false, properties: { items: { type: array, items: { $ref: \"#/$defs/item\" } } }, " +
			"$defs: { item: { type: object, additionalProperties: false, properties: { name: { type: string } } } } }",
		// A branch that only restricts the object is not an object schema.
		"{ type: object, additionalProperties: false, properties: { email: { type: string }, phone: { type: string } }, " +
			"anyOf: [{ required: [email] }, { required: [phone] }] }",
	} {
		dag, err := loadAgentRun(t, t.TempDir(),
			"steps:\n  - action: agent.run\n    output_schema: "+schema+"\n    with: { provider: claude, prompt: hello }\n")
		require.NoError(t, err, schema)
		assert.Equal(t, "object", dag.Steps[0].OutputSchema["type"], schema)
	}
}

// An output_schema above 100000 bytes is a validation error.
func TestAgentRunOutputSchemaSizeLimit(t *testing.T) {
	t.Parallel()

	big := "type: object\n      additionalProperties: false\n      properties:\n        a: { type: string, description: \"" + strings.Repeat("x", 100000) + "\" }"
	_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema:
      `+big+`
    with: { provider: claude, prompt: hi }
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "above the limit of 100000 bytes")

	_, err = loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema:
      type: object
      additionalProperties: false
      properties:
        a: { type: string, description: "`+strings.Repeat("x", 90000)+`" }
    with: { provider: claude, prompt: hi }
`)
	require.NoError(t, err, "a schema below the limit passes the checks")
}

// No key of the with becomes a free flag of the CLI.
func TestAgentRunConfigHoldsNoFreeFlags(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRunStep(t, t.TempDir(), "{ provider: codex, model: gpt-x, prompt: hello }")
	require.NoError(t, err)
	config := dag.Steps[0].ExecutorConfig.Config
	assert.Equal(t, "codex", config["provider"])
	assert.Equal(t, "gpt-x", config["model"])
	for _, key := range []string{"max_tool_iterations", "max_tool_calls", "permission_mode", "prompt", "fallback"} {
		assert.NotContains(t, config, key)
	}
}

// The keys connection, model and effort of Spec 093 apply to every agent
// provider. A connection is a literal name and needs a model.
func TestAgentRunModelKeys(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, connection: cle1, model: sonnet, effort: high, prompt: hello }")
	require.NoError(t, err)
	run := dag.Steps[0].AgentRun
	assert.Equal(t, "cle1", run.Connection)
	assert.Equal(t, "sonnet", run.Model)
	assert.Equal(t, "high", run.Effort)
	// The compiled step runs on the connection, which the DAG declares for
	// the CLI.
	assert.Equal(t, "cle1", dag.Steps[0].ExecutorConfig.Config["connection"])
	require.Len(t, dag.Connections, 1)
	assert.Equal(t, []string{"claude"}, dag.Connections[0].Consumers)

	for _, with := range []string{
		"{ provider: codex, connection: openai-team, model: gpt-x, effort: max, prompt: hello }",
		"{ provider: goose, connection: openai-team, model: gpt-x, prompt: hello }",
		"{ provider: claude, model: '${MODEL}', prompt: hello }",
	} {
		_, err := loadAgentRun(t, t.TempDir(), "steps:\n  - action: agent.run\n    with: "+with+"\n")
		require.NoError(t, err, with)
	}

	for _, tc := range []struct {
		with string
		want []string
	}{
		{"{ provider: claude, connection: '${CONN}', model: m, prompt: hello }", []string{"with.connection", "literal name"}},
		{"{ provider: claude, connection: Bad_Name, model: m, prompt: hello }", []string{"with.connection", "lowercase letters"}},
		{"{ provider: claude, connection: cle1, prompt: hello }", []string{"with.model", "needs a model"}},
		{"{ provider: claude, effort: extreme, prompt: hello }", []string{"with.effort", "effort must be one of low, medium, high, xhigh, max"}},
		{"{ provider: claude, effort: High, prompt: hello }", []string{"with.effort", "effort must be one of"}},
		// qwen accepts no effort level on any protocol.
		{"{ provider: qwen, connection: qwen-team, model: m, effort: high, prompt: hello }", []string{"with.effort", `effort_unsupported: the provider "qwen" accepts no effort level`}},
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), tc.with)
		require.Error(t, err, tc.with)
		for _, part := range tc.want {
			assert.Contains(t, err.Error(), part, tc.with)
		}
	}
}

// A provider with an adapter that names no connection takes llm.connection of
// the DAG, and a step on that connection with no model takes llm.model (Spec
// 093 "Keys").
func TestAgentRunInheritedConnection(t *testing.T) {
	t.Parallel()

	const llm = "llm: { connection: openai-team, model: gpt-5 }\n"
	for _, tc := range []struct {
		with       string
		connection string
		model      string
	}{
		{"{ provider: codex, prompt: hello }", "openai-team", "gpt-5"},
		{"{ provider: codex, model: gpt-5-mini, prompt: hello }", "openai-team", "gpt-5-mini"},
		{"{ provider: claude, connection: openai-team, prompt: hello }", "openai-team", "gpt-5"},
	} {
		dag, err := loadAgentRun(t, t.TempDir(), llm+"steps:\n  - action: agent.run\n    with: "+tc.with+"\n")
		require.NoError(t, err, tc.with)
		run := dag.Steps[0].AgentRun
		assert.Equal(t, tc.connection, run.Connection, tc.with)
		assert.Equal(t, tc.model, run.Model, tc.with)
	}

	for _, tc := range []struct {
		llm  string
		with string
		want string
	}{
		{"{ connection: openai-team }", "{ provider: codex, prompt: hello }", `with.model': connection "openai-team" needs a model`},
		{"{ connection: openai-team, model: gpt-5 }", "{ provider: claude, connection: cle1, prompt: hello }", `connection "cle1" needs a model`},
		{"{ connection: openai-team, model: [{ provider: openai, name: gpt-5 }] }", "{ provider: codex, prompt: hello }", "cannot be combined with a model list"},
	} {
		_, err := loadAgentRun(t, t.TempDir(), "llm: "+tc.llm+"\nsteps:\n  - action: agent.run\n    with: "+tc.with+"\n")
		require.ErrorContains(t, err, tc.want, tc.with)
	}
}

// A step or an entry of its fallback that names no connection and gets none
// from llm runs on the sign-in of its CLI, when agent.run can run the CLI on
// it (Spec 093 "The own sign-in with agent.run").
func TestAgentRunOwnSignIn(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - action: agent.run
    with:
      provider: claude
      prompt: hello
      max_tool_iterations: 3
      fallback:
        - { provider: claude, connection: anthropic-main, model: claude-sonnet-4-6 }
handler_on:
  exit:
    action: agent.run
    with: { provider: codex, model: gpt-5, effort: high, prompt: report }
`), spec.WithDAGsDir(t.TempDir()))
	require.NoError(t, err)
	run := dag.Steps[0].AgentRun
	assert.Empty(t, run.Connection)
	assert.Empty(t, run.Model)
	assert.Equal(t, "anthropic-main", run.Fallback[0].Connection)
	assert.Empty(t, dag.HandlerOn.Exit.AgentRun.Connection)
	assert.Equal(t, map[string]any{"provider": "codex", "model": "gpt-5", "effort": "high"}, dag.HandlerOn.Exit.ExecutorConfig.Config)
}

// An attempt that cannot run on the sign-in of its CLI fails to load, at any
// place of a step, so no step of the run starts.
func TestAgentRunNeedsAConnection(t *testing.T) {
	t.Parallel()

	const required = "connection_required: an agent.run step "
	for name, tc := range map[string]struct{ yaml, want string }{
		"other CLI": {
			yaml: "steps:\n  - id: s\n    action: agent.run\n    with: { provider: droid, prompt: hi }\n",
			want: "field 'steps.s.with.connection': " + required + "cannot run droid on its own sign-in; set connection, or llm.connection of the DAG",
		},
		"handler": {
			yaml: "steps:\n  - run: echo\nhandler_on:\n  exit:\n    action: agent.run\n    with: { provider: droid, prompt: hi }\n",
			want: "field 'handler_on.exit.with.connection': " + required,
		},
		"sandbox of the step": {
			yaml: "steps:\n  - id: s\n    action: agent.run\n    sandbox: true\n    with: { provider: claude, prompt: hi }\n",
			want: "field 'steps.s.with.connection': " + required + "in a sandbox cannot use the sign-in of its CLI",
		},
		"sandbox of the DAG": {
			yaml: "sandbox: true\nsteps:\n  - id: s\n    action: agent.run\n    with: { provider: claude, prompt: hi }\n",
			want: "field 'steps.s.with.connection': " + required + "in a sandbox cannot use the sign-in of its CLI",
		},
		"fallback": {
			yaml: "steps:\n  - id: s\n    action: agent.run\n    with: { provider: claude, prompt: hi, fallback: [{ provider: droid, model: m }] }\n",
			want: "field 'steps.s.with.fallback[0].connection': " + required,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(t.Context(), []byte(tc.yaml), spec.WithDAGsDir(t.TempDir()))
			require.ErrorIs(t, err, connection.ErrConnectionRequired)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// On its own sign-in, codex needs a model and keeps no turn limit, in the
// step and in an entry of its fallback. A connection of the step does not
// count for the entry.
func TestAgentRunCodexOwnSignIn(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ with, want string }{
		"no model": {
			with: "{ provider: codex, prompt: hi }",
			want: "field 'steps.s.with.model': codex needs a model on its own sign-in; set model, or set connection",
		},
		"turn limit": {
			with: "{ provider: codex, model: gpt-5, max_tool_iterations: 3, prompt: hi }",
			want: "field 'steps.s.with.max_tool_iterations': max_tool_iterations needs a model connection for codex; set connection, or remove the limit",
		},
		"no model in fallback": {
			with: "{ provider: claude, connection: anthropic-main, model: m, prompt: hi, fallback: [{ provider: codex }] }",
			want: "field 'steps.s.with.fallback[0].model': codex needs a model",
		},
		"turn limit in fallback": {
			with: "{ provider: claude, max_tool_iterations: 3, prompt: hi, fallback: [{ provider: codex, model: gpt-5 }] }",
			want: "field 'steps.s.with.fallback[0]': max_tool_iterations needs a model connection for codex",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(t.Context(), []byte("steps:\n  - id: s\n    action: agent.run\n    with: "+tc.with+"\n"), spec.WithDAGsDir(t.TempDir()))
			require.ErrorContains(t, err, tc.want)
			require.NotErrorIs(t, err, connection.ErrConnectionRequired)
		})
	}
}

// The base config builds its handler before the DAG sets llm.connection, so
// the handler does not take the connection, and must not pass over it to the
// sign-in of its CLI.
func TestAgentRunBaseHandlerConnection(t *testing.T) {
	t.Parallel()

	const base = "handler_on:\n  exit:\n    action: agent.run\n    with: { provider: claude, prompt: report }\n"
	_, err := spec.LoadYAML(t.Context(), []byte(agentRunLLM+"steps:\n  - run: echo\n"),
		spec.WithDAGsDir(t.TempDir()), spec.WithBaseConfigContent([]byte(base)))
	require.ErrorIs(t, err, connection.ErrConnectionRequired)
	require.ErrorContains(t, err, "a step of the base config does not take llm.connection of the DAG; set connection on the step")
}

// No error of the with block prints a value: a mistyped key, a value of the
// wrong type or an unknown provider can hold a secret.
func TestAgentRunErrorsPrintNoValue(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t-value"
	for _, with := range []string{
		"{ provider: claude, prompt: hello, api_kye: " + secret + " }",
		"{ provider: claude, prompt: { text: " + secret + " } }",
		"{ provider: claude, prompt: hello, system: [" + secret + "] }",
		"{ provider: " + secret + ", prompt: hello }",
		"{ provider: claude, prompt: hello, connection: " + secret + "_X, model: m }",
		"{ provider: claude, prompt: hello, effort: " + secret + " }",
		"{ provider: claude, prompt: hello, model: { name: " + secret + " } }",
		"{ provider: claude, prompt: hello, max_tool_calls: " + secret + " }",
		"{ provider: codex, prompt: hello, system: " + secret + ", tools: { builtin: { read: true } } }",
		"{ provider: claude, prompt: hello, tools: " + secret + " }",
		"{ provider: claude, prompt: hello, tools: [" + secret + "] }",
		"{ provider: claude, prompt: hello, tools: { bogus: " + secret + " } }",
		"{ provider: claude, prompt: hello, tools: { builtin: " + secret + " } }",
		"{ provider: claude, prompt: hello, tools: { builtin: { read: " + secret + " } } }",
		"{ provider: claude, prompt: hello, tools: { builtin: { shell: " + secret + " } } }",
		"{ provider: claude, prompt: hello, tools: { builtin: { shell: { allow: " + secret + " } } } }",
		"{ provider: claude, prompt: hello, tools: { builtin: { shell: { allow: [ls], bogus: " + secret + " } } } }",
		"{ provider: claude, prompt: hello, tools: { builtin: { shell: { allow: [{ a: " + secret + " }] } } } }",
		"{ provider: claude, prompt: hello, dags: [{ name: a, bogus: " + secret + " }] }",
		"{ provider: claude, prompt: hello, skills: [{ name: " + secret + " }] }",
		"{ provider: claude, prompt: hello, stdin: [" + secret + "] }",
		"{ provider: claude, prompt: hello, args: " + secret + " }",
		"{ provider: claude, prompt: hello, args: [{ a: " + secret + " }] }",
		"{ provider: claude, prompt_files: [../" + secret + "] }",
		"{ provider: claude, prompt: hello, fallback: [{ provider: " + secret + " }] }",
		"{ provider: claude, prompt: hello, fallback: [{ provider: claude, bogus: " + secret + " }] }",
		"{ provider: claude, prompt: hello, fallback: [{ provider: claude, args: " + secret + " }] }",
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), with)
		require.Error(t, err, with)
		assert.NotContains(t, err.Error(), secret, with)
	}

	for _, yamlText := range []string{
		"steps:\n  - action: agent.run\n    container: { image: " + secret + " }\n    with: { provider: claude, prompt: hello }\n",
		"steps:\n  - action: agent.run\n    with: " + secret + "\n",
		"steps:\n  - action: agent.run\n    output_schema: " + secret + "\n    with: { provider: claude, prompt: hello }\n",
		"steps:\n  - action: agent.run\n    output_schema: { type: " + secret + ", properties: {} }\n    with: { provider: claude, prompt: hello }\n",
		"steps:\n  - action: agent.run\n    output_schema: { type: object, additionalProperties: " + secret + ", properties: { a: {} } }\n    with: { provider: claude, prompt: hello }\n",
		"steps:\n  - action: agent.run\n    output_schema: { type: object, additionalProperties: false, properties: {}, required: [" + secret + "] }\n    with: { provider: claude, prompt: hello }\n",
		// A closed schema that JSON Schema cannot resolve.
		"steps:\n  - action: agent.run\n    output_schema: { type: object, additionalProperties: false, properties: { a: { $ref: \"#/$defs/" + secret + "\" } } }\n    with: { provider: claude, prompt: hello }\n",
		// A reusable build step has no runtime outputs on reuse, and the error
		// of that check names the field, not its text.
		"type: build\nworking_dir: .\nsteps:\n" +
			"  - id: build\n    run: echo build\n    outputs:\n      - name: artifact\n        path: artifact.txt\n" +
			"  - id: review\n    depends: [build]\n    action: agent.run\n" +
			"    with: { provider: claude, prompt: \"Use ${build.stdout}; " + secret + "\", system: \"Use ${build.stdout}; " + secret + "\" }\n",
	} {
		_, err := loadAgentRun(t, t.TempDir(), yamlText)
		require.Error(t, err, yamlText)
		assert.NotContains(t, err.Error(), secret, yamlText)
	}
}

// A claude step reads its skills from the skills directory at load, as a chat
// step does, and the errors of the key are those of chat.completion. The step
// loads with its skills, or with an empty list. The key is valid with every
// agent provider.
func TestAgentRunSkills(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))
	dag, err := loadAgentRunStep(t, dir, "prompt: hello\n      provider: claude\n      skills: [tone, tone]")
	require.NoError(t, err)
	skills := dag.Steps[0].AgentRun.CLI.Skills
	require.Len(t, skills, 1)
	assert.Equal(t, "tone", skills[0].Name)
	assert.Equal(t, "Voice", skills[0].Description)
	assert.NotEmpty(t, skills[0].Hash, "the run names the version of the skill")

	dag, err = loadAgentRunStep(t, dir, "prompt: hello\n      provider: claude\n      skills: []")
	require.NoError(t, err)
	assert.Empty(t, dag.Steps[0].AgentRun.CLI.Skills)

	for _, tc := range []struct{ skills, want string }{
		{"code-style", "field 'with.skills': skills must be a list of skill names, got a string"},
		{"[missing]", "field 'with.skills[0]'"},
		{"[{ name: tone }]", "field 'with.skills[0]': a skill item must be a skill name"},
	} {
		_, err := loadAgentRunStep(t, dir, "prompt: hello\n      provider: claude\n      skills: "+tc.skills)
		require.Error(t, err, tc.skills)
		assert.Contains(t, err.Error(), tc.want, tc.skills)
	}

	_, err = loadAgentRunStep(t, dir, "prompt: hello\n      provider: codex\n      skills: [missing]")
	require.ErrorContains(t, err, "field 'with.skills[0]'")
}

// Every error of the with block shows, not only the first, so that dagu
// validate prints them all.
func TestAgentRunReportsEveryError(t *testing.T) {
	t.Parallel()

	_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    container: { image: alpine }
    with:
      provider: claude
      effort: extreme
      max_tool_calls: 0
      bogus: 1
      dags: [{ name: a, bogus: 1 }]
      tools: { builtin: { read: false } }
`)
	require.Error(t, err)
	for _, part := range []string{
		`Step "s" with: unknown field "bogus".`,
		`with.dags[0]: unknown field "bogus"`,
		"with.tools.builtin.read",
		"agent.run needs a prompt",
		"with.effort",
		"with.max_tool_calls",
		"does not run in a container",
	} {
		assert.Contains(t, err.Error(), part)
	}
}

// A key that needs a capability of the provider fails the step when the
// provider lacks it, whatever its value, null included, with an error that
// names the provider, the capability and the key, not with the
// unknown-field error (Spec 091, "Capabilities"). An error of the value
// does not hide it.
func TestAgentRunNeeds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ provider, with, key, capability string }{
		{"aider", "mcp_servers: [{ connection: tracker }]", "mcp_servers", "an MCP gateway"},
		{"aider", "system: be brief", "system", "a system channel"},
		{"aider", `system: ""`, "system", "a system channel"},
		{"aider", "dags: [{ name: lookup }]", "dags", "a tool bridge"},
		{"aider", "dags: []", "dags", "a tool bridge"},
		{"aider", "tools: {}", "tools", "control of its built-in tools"},
		{"aider", "max_tool_iterations: 3", "max_tool_iterations", "a turn limit"},
		{"aider", "max_tool_iterations: null", "max_tool_iterations", "a turn limit"},
		{"cursor", "connection: openai-team", "connection", "a model adapter"},
		{"aider", "session_config: [{ model: big }]", "session_config", "an ACP session"},
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), "prompt: hello\n      provider: "+tc.provider+"\n      "+tc.with)
		require.ErrorContains(t, err, fmt.Sprintf("with.%s': the provider %q lacks %s, which %s needs", tc.key, tc.provider, tc.capability, tc.key), tc.with)
		assert.NotContains(t, err.Error(), "unknown field", tc.with)
	}

	// An ACP agent takes session_config, and the compiled step carries it.
	const acpAgent = "harnesses:\n  agent: { protocol: acp, binary: adapter }\n"
	dag, err := loadAgentRun(t, t.TempDir(), acpAgent+"steps:\n  - id: s\n    action: agent.run\n    with: { provider: agent, prompt: hello, session_config: [{ model: big }, { effort: high }] }\n")
	require.NoError(t, err)
	assert.Equal(t, []any{map[string]any{"model": "big"}, map[string]any{"effort": "high"}}, dag.Steps[0].ExecutorConfig.Config["session_config"])

	// A local ACP agent takes mcp_servers, as the gateway of its sessions; a
	// remote one cannot reach the gateway.
	dag, err = loadAgentRun(t, t.TempDir(), acpAgent+"steps:\n  - id: s\n    action: agent.run\n    with: { provider: agent, prompt: hello, mcp_servers: [docs] }\n")
	require.NoError(t, err)
	assert.Equal(t, []ir.MCPServer{{Connection: "docs"}}, dag.Steps[0].AgentRun.MCPServers)
	_, err = loadAgentRun(t, t.TempDir(), "harnesses:\n  remote: { protocol: acp, transport: websocket, url: wss://agent.example/acp, cwd: /work }\n"+
		"steps:\n  - id: s\n    action: agent.run\n    with: { provider: remote, prompt: hello, mcp_servers: [docs] }\n")
	require.ErrorContains(t, err, `with.mcp_servers': the provider "remote" lacks an MCP gateway, which mcp_servers needs`)

	// null is rejected, an empty list is valid.
	_, err = loadAgentRun(t, t.TempDir(), acpAgent+"steps:\n  - id: s\n    action: agent.run\n    with: { provider: agent, prompt: hello, session_config: null }\n")
	require.ErrorContains(t, err, "session_config must be a list")
	_, err = loadAgentRun(t, t.TempDir(), acpAgent+"steps:\n  - id: s\n    action: agent.run\n    with: { provider: agent, prompt: hello, session_config: [] }\n")
	require.NoError(t, err)

	// output_schema needs no capability: a provider with no schema input
	// gets a typed reply.
	_, err = loadAgentRun(t, t.TempDir(), "steps:\n  - id: s\n    action: agent.run\n    output_schema: { type: object, additionalProperties: false, properties: {} }\n    with: { provider: cursor, prompt: hello }\n")
	require.NoError(t, err)

	// A remote ACP agent runs on no host where Dagu can put a skill, and
	// has no command line for args.
	const remote = "harnesses:\n  remote: { protocol: acp, transport: websocket, url: wss://agent.example/acp, cwd: /work }\n"
	_, err = loadAgentRun(t, t.TempDir(), remote+"steps:\n  - id: s\n    action: agent.run\n    with: { provider: remote, prompt: hello, args: [-v] }\n")
	require.ErrorContains(t, err, `with.args': the provider "remote" lacks a command line, which args needs`)
	for _, skills := range []string{"[]", "[missing]"} {
		_, err := loadAgentRun(t, t.TempDir(), remote+"steps:\n  - id: s\n    action: agent.run\n    with: { provider: remote, prompt: hello, skills: "+skills+" }\n")
		require.ErrorContains(t, err, `with.skills': the provider "remote" lacks a skill delivery, which skills needs`, skills)
	}
}

// The session key continues an ACP session, so only an ACP provider takes it.
func TestAgentRunSession(t *testing.T) {
	t.Parallel()

	const head = "harnesses:\n  acp-agent: { protocol: acp, binary: codex-acp }\n"
	dag, err := loadAgentRun(t, t.TempDir(), head+"steps:\n  - action: agent.run\n    with: { provider: acp-agent, prompt: hi, session: s1 }\n")
	require.NoError(t, err)
	assert.Equal(t, "s1", dag.Steps[0].AgentRun.Session)
	assert.Equal(t, "s1", dag.Steps[0].ExecutorConfig.Config["session"])

	dag, err = loadAgentRun(t, t.TempDir(), head+"steps:\n  - action: agent.run\n    with: { provider: acp-agent, prompt: hi }\n")
	require.NoError(t, err)
	assert.NotContains(t, dag.Steps[0].ExecutorConfig.Config, "session")

	_, err = loadAgentRun(t, t.TempDir(), "steps:\n  - action: agent.run\n    with: { provider: claude, prompt: hi, session: s1 }\n")
	require.ErrorContains(t, err, `the provider "claude" lacks an ACP session, which session needs`)
}

// The tool map of a claude step keeps the builtin category apart from the DAG
// tools.
func TestAgentRunKeepsTheBuiltinTools(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: ask
    action: agent.run
    with:
      provider: claude
      prompt: hello
      max_tool_calls: 5
      tools:
        builtin:
          read: true
          shell: { allow: ['git diff *'], deny: ['git push *'] }
`)
	require.NoError(t, err)
	run := dag.Steps[0].AgentRun
	assert.Equal(t, 5, run.MaxToolCalls)
	cli := run.CLI
	require.NotNil(t, cli)
	assert.Empty(t, cli.Tools, "the builtin category is not a tool entry")
	builtin := cli.Builtin
	require.NotNil(t, builtin)
	assert.True(t, builtin.Read)
	assert.Equal(t, []string{"git diff *"}, builtin.Shell.Allow)
	assert.Equal(t, []string{"git push *"}, builtin.Shell.Deny)
}

// Each rule of the tool map reports its own error.
func TestAgentRunToolMapErrors(t *testing.T) {
	t.Parallel()

	const pattern = "a command pattern must be a command prefix; an empty pattern and * are not valid"
	for _, tc := range []struct{ tools, want string }{
		{"[lookup]", "field 'with.tools': the list form of tools is valid on chat.completion only"},
		{"lookup", "field 'with.tools': tools must be a map with the category builtin, got a string"},
		{"{ bogus: 1 }", `with.tools: unknown field "bogus".`},
		{"{ builtin: {} }", "field 'with.tools.builtin': builtin selects no tool"},
		{"{ builtin: { read: false } }", "field 'with.tools.builtin.read': read must be true"},
		{"{ builtin: { shell: true } }", "field 'with.tools.builtin.shell': shell must be an object with allow and deny"},
		{"{ builtin: { shell: { deny: [x] } } }", "field 'with.tools.builtin.shell.allow': shell needs allow"},
		{"{ builtin: { shell: { allow: [] } } }", "field 'with.tools.builtin.shell.allow': shell needs allow"},
		{"{ builtin: { shell: { allow: ['*'] } } }", "field 'with.tools.builtin.shell.allow[0]': " + pattern},
		{"{ builtin: { shell: { allow: [' * '] } } }", "field 'with.tools.builtin.shell.allow[0]': " + pattern},
		{"{ builtin: { shell: { allow: [ls], deny: ['  '] } } }", "field 'with.tools.builtin.shell.deny[0]': " + pattern},
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, prompt: hello, tools: "+tc.tools+" }")
		require.Error(t, err, tc.tools)
		assert.Contains(t, err.Error(), tc.want, tc.tools)
	}
}

// Each driven provider has its own built-in tools: claude has all five, and
// codex has write and edit, only together, and shell, but not with them. A
// name that the provider lacks, turns on only with another, or cannot turn
// on with another fails with an error that names it, and a provider that
// cannot turn its tools off takes no tools (Spec 091, "Capabilities").
func TestAgentRunBuiltinToolsOfTheProvider(t *testing.T) {
	t.Parallel()

	const all = "tools: { builtin: { read: true, write: true, edit: true, search: true, shell: { allow: [ls] } } }"
	_, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, prompt: hello, "+all+" }")
	require.NoError(t, err)

	for _, builtin := range []string{"{ write: true, edit: true }", "{ shell: { allow: [ls] } }"} {
		_, err = loadAgentRunStep(t, t.TempDir(), "{ provider: codex, prompt: hello, tools: { builtin: "+builtin+" } }")
		require.NoError(t, err, builtin)
	}
	for builtin, want := range map[string][]string{
		"{ read: true, search: true }": {
			`with.tools.builtin.read': the provider "codex" has no built-in tool "read"`,
			`with.tools.builtin.search': the provider "codex" has no built-in tool "search"`,
		},
		"{ write: true }": {`with.tools.builtin.write': the provider "codex" turns on the built-in tool "write" only with edit`},
		"{ write: true, edit: true, shell: { allow: [ls] } }": {
			`with.tools.builtin.write': the provider "codex" cannot turn on the built-in tool "write" with "shell"`,
			`with.tools.builtin.edit': the provider "codex" cannot turn on the built-in tool "edit" with "shell"`,
		},
	} {
		_, err = loadAgentRunStep(t, t.TempDir(), "{ provider: codex, prompt: hello, tools: { builtin: "+builtin+" } }")
		require.Error(t, err, builtin)
		for _, part := range want {
			assert.Contains(t, err.Error(), part, builtin)
		}
	}

	_, err = loadAgentRunStep(t, t.TempDir(), "{ provider: aider, prompt: hello, tools: { builtin: { read: true } } }")
	require.ErrorContains(t, err, `with.tools': the provider "aider" lacks control of its built-in tools, which tools needs`)
}

// A step of codex cannot name a tool like a tool of the CLI that its stream
// reports under the server of the tool bridge, also in another spelling of
// the same tool name. A step of claude can.
func TestAgentRunReservedToolNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "read.mcp.resource"} {
		_, err := loadAgentRunStep(t, t.TempDir(), "{ provider: codex, prompt: hello, dags: [{ name: lookup }, { name: '"+name+"' }] }")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "field 'with.dags[1]': the tool name \""+strings.ReplaceAll(name, ".", "_")+"\" is reserved for a tool of the provider \"codex\"", name)
	}
	_, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, prompt: hello, dags: [{ name: read_mcp_resource }] }")
	require.NoError(t, err)
}

// A step of codex with a skill cannot name a tool like a tool of its skills,
// which the tool bridge serves. A step of codex with no skill can, and so can
// a step of claude, whose CLI reads the skills itself.
func TestAgentRunSkillToolNames(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))
	for _, name := range []string{"load_skill", "read_skill_file", "load.skill"} {
		_, err := loadAgentRunStep(t, dir, "{ provider: codex, prompt: hello, skills: [tone], dags: [{ name: lookup }, { name: '"+name+"' }] }")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "field 'with.dags[1]': the tool name \""+strings.ReplaceAll(name, ".", "_")+"\" is reserved for a tool of the skills of the step", name)
	}
	for _, with := range []string{
		"{ provider: codex, prompt: hello, skills: [], dags: [{ name: load_skill }] }",
		"{ provider: claude, prompt: hello, skills: [tone], dags: [{ name: load_skill }] }",
	} {
		_, err := loadAgentRunStep(t, dir, with)
		require.NoError(t, err, with)
	}
}

// The entries of dags keep their order and their params.
func TestAgentRunKeepsTheDaguTools(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: ask
    action: agent.run
    with:
      provider: claude
      prompt: hello
      tools:
        builtin: { read: true }
      dags:
        - name: lookup
        - name: refund
          params:
            CUSTOMER_ID: c-42
            AMOUNT: { from_ai: true }
`)
	require.NoError(t, err)
	cli := dag.Steps[0].AgentRun.CLI
	require.NotNil(t, cli)

	require.Len(t, cli.Tools, 2)
	for _, entry := range cli.Tools {
		assert.Equal(t, ir.ToolEntryDAG, entry.Kind)
	}
	assert.True(t, cli.Builtin.Read)
	assert.Equal(t, "lookup", cli.Tools[0].DAG)
	assert.Equal(t, "refund", cli.Tools[1].DAG)
	assert.Equal(t, "c-42", cli.Tools[1].Params["CUSTOMER_ID"].Value)
	assert.True(t, cli.Tools[1].Params["AMOUNT"].FromAI)
}

// A step of claude loads, in the steps and in a handler, also with builtin
// tools, DAG tools and max_tool_calls. A step of codex loads with the keys
// prompt, system, connection, model, effort, dags, tools with no built-in
// tool, max_tool_calls, max_tool_iterations and output_schema, and
// timeout_sec. A step with other errors gets its refusals after them.
func TestAgentRunIsRefused(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
handler_on:
  exit:
    action: agent.run
    with: { provider: claude, connection: cle1, model: sonnet, prompt: report }
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      prompt: review
      system: be brief
      effort: high
      max_tool_iterations: 3
      max_tool_calls: 10
      tools: { builtin: { read: true, shell: { allow: ['git diff *'] } } }
      dags: [{ name: lookup }]
  - id: empty
    action: agent.run
    with: { provider: claude, prompt: review, dags: [] }
`)
	require.NoError(t, err)
	assert.Equal(t, "agent.run", spec.ActionName(&dag.Steps[0]))

	dag, err = loadAgentRun(t, t.TempDir(), `
handler_on:
  exit:
    action: agent.run
    with: { provider: codex, connection: openai-team, model: gpt-5, prompt: report }
steps:
  - id: review
    action: agent.run
    timeout_sec: 60
    with: { provider: codex, connection: openai-team, model: gpt-5, effort: high, prompt: review, system: be brief }
  - id: tools
    action: agent.run
    with:
      provider: codex
      prompt: review
      max_tool_calls: 10
      tools: {}
      dags: [{ name: lookup, params: { TICKET: t-42 } }]
  - id: typed
    action: agent.run
    output_schema: { type: object, additionalProperties: false, properties: { verdict: { type: string } } }
    with: { provider: codex, prompt: review, max_tool_iterations: 3 }
`)
	require.NoError(t, err)
	assert.Equal(t, "high", dag.Steps[0].ExecutorConfig.Config["effort"], "the CLI gets the effort of the step")
	tools := dag.Steps[1].AgentRun
	assert.Equal(t, 10, tools.MaxToolCalls)
	require.Len(t, tools.CLI.Tools, 1)
	assert.Equal(t, "lookup", tools.CLI.Tools[0].DAG)
	assert.Equal(t, "t-42", tools.CLI.Tools[0].Params["TICKET"].Value)
	typed := dag.Steps[2]
	assert.True(t, typed.HasOutputSchema())
	require.NotNil(t, typed.AgentRun.MaxToolIterations)
	assert.Equal(t, 3, *typed.AgentRun.MaxToolIterations)

	// The error of a need follows an error of the with block, an error
	// outside it and an error of the outputs of the step, and does not hide
	// an error of a later check of the step.
	const mcp = `the provider "aider" lacks an MCP gateway, which mcp_servers needs`
	for _, tc := range []struct {
		step string
		want []string
	}{
		{"with: { provider: aider, mcp_servers: [] }", []string{"agent.run needs a prompt", mcp}},
		{"output_schema: { type: string }\n    with: { provider: aider, prompt: hello, mcp_servers: [] }", []string{"output_schema must declare type: object", mcp}},
		{"timeout_sec: -1\n    with: { provider: aider, prompt: hello, mcp_servers: [] }", []string{"timeout_sec must be >= 0", mcp}},
		{"outputs:\n      - name: tool_calls\n    with: { provider: aider, prompt: hello, mcp_servers: [] }", []string{`the output "tool_calls" of an agent.run step`, mcp}},
	} {
		_, err = loadAgentRun(t, t.TempDir(), "steps:\n  - id: s\n    action: agent.run\n    "+tc.step+"\n")
		require.Error(t, err, tc.step)
		last := -1
		for _, part := range tc.want {
			at := strings.Index(err.Error(), part)
			require.Greater(t, at, last, "%q in order in %s: %s", part, tc.step, err)
			last = at
		}
	}
}

// A step or a handler of the base config is checked against the harnesses
// entries of the DAG that inherits it: an entry that takes the name of its
// provider selects another agent than the one that the step was checked for,
// also when neither is driven.
func TestAgentRunChecksAnInheritedProvider(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ provider, entry string }{
		{"claude", "{ binary: my-claude }"},
		{"amp", "{ protocol: acp, binary: amp-acp }"},
	} {
		base := "handler_on:\n  exit:\n    action: agent.run\n    with: { provider: " + tc.provider + ", prompt: report }\n"
		dag, err := spec.LoadYAML(t.Context(),
			[]byte("harnesses:\n  "+tc.provider+": "+tc.entry+"\nsteps:\n  - run: echo hi\n"),
			spec.WithDAGsDir(t.TempDir()), spec.WithBaseConfigContent([]byte(base)), spec.WithAllowBuildErrors())
		require.NoError(t, err)
		require.EqualError(t, errors.Join(dag.BuildErrors...),
			`field 'handler_on.exit.with.provider': the provider "`+tc.provider+`" selects another agent in this DAG than in its base config`)
	}
}

// The output tool_calls of an agent.run step lists the tool calls of its
// agent, so the step cannot declare an output of that name in any form, nor
// publish the keys of its decoded stdout.
func TestAgentRunReservesToolCalls(t *testing.T) {
	t.Parallel()
	for _, outputs := range []string{
		"outputs:\n      - name: tool_calls",
		"output:\n      tool_calls:\n        value: none",
		// stdout.outputs takes precedence at run time, and the structured
		// output still publishes its value.
		"output:\n      tool_calls:\n        value: none\n    stdout:\n      outputs:\n        field: summary",
		"stdout:\n      outputs:\n        field: tool_calls",
		// The keys of the decoded stdout can be any name.
		"stdout:\n      outputs:\n        decode: json",
	} {
		_, err := loadAgentRun(t, t.TempDir(), "steps:\n  - id: s\n    action: agent.run\n    "+outputs+"\n    with: { provider: claude, prompt: hello }\n")
		require.ErrorContains(t, err, `field 'steps.s.outputs': the output "tool_calls" of an agent.run step lists the tool calls of its agent`, outputs)
	}
}

// The properties of output_schema are the named outputs of the step, so no
// other form of named outputs can replace them.
func TestAgentRunSchemaOwnsOutputs(t *testing.T) {
	t.Parallel()
	for _, outputs := range []string{
		"stdout:\n      outputs: verdict",
		"output:\n      verdict:\n        value: accept",
		"outputs:\n      - name: verdict",
	} {
		_, err := loadAgentRun(t, t.TempDir(), "steps:\n  - id: s\n    action: agent.run\n    "+outputs+
			"\n    output_schema: { type: object, additionalProperties: false, properties: { verdict: { type: string } } }"+
			"\n    with: { provider: claude, prompt: hello }\n")
		require.ErrorContains(t, err, `field 'steps.s.outputs': an agent.run step with output_schema publishes each property of its result`, outputs)
	}
}

// prompt_files, stdin and args are keys of the step as in harness.run (Spec
// 091, "The action"). The compiled step reads the prompt files when it
// starts, and the compiled form keeps the stdin and the args as written:
// Dagu does not read an option in args.
func TestAgentRunInputs(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRunStep(t, t.TempDir(), "provider: claude\n      prompt_files: [prompts/review.md]\n"+
		"      stdin: ${DIFF}\n      args: [--dangerously-skip-permissions, '${FLAG}']")
	require.NoError(t, err)
	step := dag.Steps[0]
	assert.Equal(t, []string{"prompts/review.md"}, step.HarnessPromptFiles)
	assert.Empty(t, step.AgentRun.Prompt)
	assert.Equal(t, "${DIFF}", step.AgentRun.Stdin)
	assert.Equal(t, []string{"--dangerously-skip-permissions", "${FLAG}"}, step.AgentRun.Args)
	assert.NotContains(t, step.ExecutorConfig.Config, "args")

	for _, tc := range []struct{ with, want string }{
		{"provider: claude\n      prompt: hi\n      prompt_files: [a.md]", "with.prompt_files': prompt and prompt_files are mutually exclusive"},
		{"provider: claude", "with.prompt': agent.run needs a prompt or prompt_files"},
		{"provider: claude\n      prompt_files: []", "with.prompt_files': prompt_files must be a non-empty list of file paths"},
		{"provider: claude\n      prompt_files: [../a.md]", "with.prompt_files[0]': parent traversal and .git paths are not allowed"},
		{"provider: claude\n      prompt: hi\n      stdin: [x]", "with.stdin': stdin must be a string"},
		{"provider: claude\n      prompt: hi\n      args: --verbose", "with.args': args must be a list of strings"},
		{"provider: claude\n      prompt: hi\n      args: [1]", "with.args': args[0] must be a string; quote it"},
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), tc.with)
		require.ErrorContains(t, err, tc.want, tc.with)
	}

	// The agent gets no secret, in the stdin and the args as elsewhere.
	for _, tc := range []struct{ with, field string }{
		{"stdin: ${GIT_TOKEN}", "with.stdin'"},
		{"args: [--key, '${GIT_TOKEN}']", "with.args[1]'"},
		{"fallback: [{ provider: claude, args: ['${GIT_TOKEN}'] }]", "with.fallback[0].args[0]'"},
	} {
		_, err := loadAgentRun(t, t.TempDir(), trustSecrets+"steps:\n  - id: s\n    action: agent.run\n    with:\n"+
			"      provider: claude\n      prompt: hi\n      "+tc.with+"\n")
		require.ErrorContains(t, err, tc.field, tc.with)
		assert.ErrorContains(t, err, "an agent.run step gets no secret", tc.with)
	}
}

// Each entry of fallback names its provider, its model and its args, and
// runs under the other keys of the step, which its provider must take. An
// error names the entry, and the key for a key of the entry (Spec 091,
// "Fallback").
func TestAgentRunFallback(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRunStep(t, t.TempDir(), "provider: claude\n      prompt: hi\n      args: [--verbose]\n      fallback:\n"+
		"        - { provider: codex, connection: openai-team, model: gpt-5, effort: high, args: [-c, x=1] }\n"+
		"        - { provider: claude, model: haiku }")
	require.NoError(t, err)
	run := dag.Steps[0].AgentRun
	require.Len(t, run.Fallback, 2)
	assert.Equal(t, []string{"codex", "claude"}, []string{run.Fallback[0].Provider, run.Fallback[1].Provider})
	assert.Equal(t, []string{"-c", "x=1"}, run.Fallback[0].Args)
	// An entry takes llm.connection as the step does, and not the args of
	// the step.
	assert.Equal(t, "anthropic-main", run.Fallback[1].Connection)
	assert.Empty(t, run.Fallback[1].Args)
	assert.Equal(t, []any{
		map[string]any{"provider": "codex", "connection": "openai-team", "model": "gpt-5", "effort": "high"},
		map[string]any{"provider": "claude", "connection": "anthropic-main", "model": "haiku"},
	}, dag.Steps[0].ExecutorConfig.Config["fallback"])

	for _, tc := range []struct{ with, want string }{
		{"tools: { builtin: { read: true } }\n      fallback: [{ provider: codex, connection: openai-team, model: m }]",
			`with.fallback[0]': the provider "codex" has no built-in tool "read"`},
		{"system: be brief\n      fallback: [{ provider: deepseek }]",
			`with.fallback[0]': the provider "deepseek" lacks a system channel, which system needs`},
		// An entry that is not a map keeps the index of each later entry.
		{"system: be brief\n      fallback: [false, { provider: deepseek }]",
			`with.fallback[1]': the provider "deepseek" lacks a system channel, which system needs`},
		// A text agent would run with the tools of its own CLI.
		{"fallback: [{ provider: cursor }]",
			`with.fallback[0].provider': a step with a driven provider takes only driven providers in fallback, and "cursor" is not driven`},
		{"fallback: [{ provider: claude, effort: extreme }]", "with.fallback[0].effort"},
		{"chat: true\n      fallback: [{ provider: claude }]", "fallback is not valid in a chat step"},
		{"ask_user: true\n      fallback: [{ provider: claude }]", "fallback is not valid in an ask_user step"},
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), "provider: claude\n      prompt: hi\n      "+tc.with)
		require.ErrorContains(t, err, tc.want, tc.with)
	}

	// A step of a text agent takes any entry; a driven one only adds limits.
	_, err = loadAgentRunStep(t, t.TempDir(), "provider: cursor\n      prompt: hi\n      fallback: [{ provider: codex }, { provider: cursor }]")
	require.NoError(t, err)
	_, err = loadAgentRunStep(t, t.TempDir(), "provider: cursor\n      prompt: hi\n      fallback: [{ provider: cursor, model: m }]")
	require.ErrorContains(t, err, `with.fallback[0].model': the provider "cursor" lacks a model adapter, which model needs`)
}

// A later step can refer to tool_calls only when the step runs a driven CLI,
// since a text or ACP agent publishes none, whatever its fallback names
// (Spec 091, "Fallback"). The step declares its outputs with output_schema
// and outputs, so a reference to another name is a defect. Without outputs,
// its agent could write any name to its output file.
func TestAgentRunToolCallsOutput(t *testing.T) {
	t.Parallel()
	for provider, published := range map[string]bool{"claude": true, "cursor": false} {
		yaml := agentRunLLM + "steps:\n  - id: review\n    action: agent.run\n" +
			"    output_schema: { type: object, additionalProperties: false, properties: { verdict: { type: string } } }\n" +
			"    outputs: [{ name: summary }]\n" +
			"    with: { provider: " + provider + ", prompt: hi, fallback: [{ provider: codex }] }\n" +
			"  - id: report\n    depends: [review]\n    run: echo \"${review.outputs.tool_calls}\"\n"
		result, err := spec.LoadYAMLWithResult(t.Context(), []byte(yaml), spec.WithoutEval())
		require.NoError(t, err, provider)
		var tokens []string
		for _, notice := range result.ValueReferenceNotices {
			tokens = append(tokens, notice.Token)
		}
		if published {
			assert.NotContains(t, tokens, "${review.outputs.tool_calls}", provider)
		} else {
			assert.Contains(t, tokens, "${review.outputs.tool_calls}", provider)
		}
	}
}
