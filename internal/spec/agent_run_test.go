// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentRunNotYet is the end of an error that refuses a part of an agent.run
// step that this version checks and does not run yet.
const agentRunNotYet = "of agent.run is not supported by this version of Dagu yet"

// loadAgentRun loads the DAG with its build errors attached, so that a test
// can read the compiled form of a refused step. It returns the build errors,
// or nil when there is none.
func loadAgentRun(t *testing.T, dir, yamlText string) (*ir.DAG, error) {
	t.Helper()
	dag, err := spec.LoadYAML(t.Context(), []byte(yamlText), spec.WithDAGsDir(dir), spec.WithAllowBuildErrors())
	if err != nil {
		return nil, err
	}
	if len(dag.BuildErrors) == 0 {
		return dag, nil
	}
	return dag, errors.Join(dag.BuildErrors...)
}

// requireRefusedOnly checks that each agent.run step passed its checks: the
// only errors, when there are any, refuse a part of a step that this version
// does not run yet.
func requireRefusedOnly(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	if err == nil {
		return
	}
	for line := range strings.SplitSeq(err.Error(), "\n") {
		require.Regexp(t, `^field '(steps|handler_on)\.[^']+': .*`+regexp.QuoteMeta(agentRunNotYet), line, msgAndArgs...)
	}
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
	requireRefusedOnly(t, err)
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

// The key sandbox is a literal boolean, false when the step sets none. A
// string or a reference fails dagu validate, since the run is placed on a
// worker when the DAG loads (Spec 103, "Default and errors").
func TestAgentRunSandbox(t *testing.T) {
	t.Parallel()

	const literal = "field 'steps': field 'with.sandbox': sandbox must be a literal true or false, not a reference: Dagu places the run on a worker when it loads the DAG"
	for _, tc := range []struct {
		name, with string
		want       bool
		err        string
	}{
		{"unset", "", false, ""},
		{"true", ", sandbox: true", true, ""},
		{"false", ", sandbox: false", false, ""},
		{"string", ", sandbox: 'true'", false, literal},
		{"reference", ", sandbox: '${SANDBOX}'", false, literal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, prompt: hello"+tc.with+" }")
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, dag.Steps[0].AgentRun.Sandbox)
		})
	}
}

// The provider is an agent provider, claude or codex. Any other name, a
// harnesses entry that takes the name of the agent provider of the step, no
// provider and a value reference are validation errors. The error of a name
// that is not an agent provider is one text that does not print the value.
func TestAgentRunProviderMustBeAnAgentProvider(t *testing.T) {
	t.Parallel()

	const notAgent = `field 'steps': field 'with.provider': agent.run runs the agent providers "claude" and "codex"`
	const harnesses = "harnesses:\n  acp-agent:\n    protocol: acp\n    binary: codex-acp\n  my-cli:\n    binary: my-agent\n"
	for _, tc := range []struct {
		name, head, with string
		want             string
	}{
		{"claude", "", "provider: claude", ""},
		{"codex", "", "provider: codex", ""},
		{"chat provider", "", "provider: anthropic\n      model: m", notAgent},
		{"chat provider and CLI provider", "", "provider: gemini", notAgent},
		{"another CLI provider", "", "provider: copilot", notAgent},
		{"unknown provider", "", "provider: nowhere", notAgent},
		{"harnesses entry", harnesses, "provider: my-cli", notAgent},
		{"ACP entry", harnesses, "provider: acp-agent", notAgent},
		{"harnesses entry named claude", "harnesses:\n  claude:\n    binary: my-claude\n", "provider: claude", notAgent},
		{"ACP entry named codex", "harnesses:\n  codex:\n    protocol: acp\n    binary: codex-acp\n", "provider: codex", notAgent},
		{"no provider", "", "model: m", "field 'steps': field 'with.provider': agent.run needs a provider; it names the CLI provider"},
		{"value reference", "", "provider: ${PROVIDER}", "field 'steps': field 'with.provider': provider must be a literal name, not a reference: Dagu routes the run when it loads the DAG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := loadAgentRun(t, t.TempDir(), tc.head+"steps:\n  - action: agent.run\n    with:\n      prompt: hello\n      "+tc.with+"\n")
			if tc.want != "" {
				require.EqualError(t, err, tc.want)
				return
			}
			requireRefusedOnly(t, err)
			require.NotNil(t, dag.Steps[0].AgentRun)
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
		{"unknown key", "provider: claude\n      bogus: 1", []string{`with.bogus: unknown field "bogus"`}},
		{"messages is not a key", "provider: claude\n      messages: []", []string{`unknown field "messages"`}},
		{"fallback", "provider: claude\n      fallback: [{ provider: codex }]", []string{`unknown field "fallback"`}},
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
	requireRefusedOnly(t, err)
}

// A reference in the prompt or the system text to an output of another step
// makes that step a dependency. The output of a step that is not agent.run is
// no agent data.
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
	requireRefusedOnly(t, err)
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
	requireRefusedOnly(t, err, "a schema below the limit passes the checks")
}

// No key of the with becomes a free flag of the CLI.
func TestAgentRunConfigHoldsNoFreeFlags(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRunStep(t, t.TempDir(), "{ provider: codex, model: gpt-x, prompt: hello }")
	requireRefusedOnly(t, err)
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
	requireRefusedOnly(t, err)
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
		"{ provider: claude, model: '${MODEL}', prompt: hello }",
	} {
		_, err := loadAgentRun(t, t.TempDir(), "steps:\n  - action: agent.run\n    with: "+with+"\n")
		requireRefusedOnly(t, err, with)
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
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), tc.with)
		require.Error(t, err, tc.with)
		for _, part := range tc.want {
			assert.Contains(t, err.Error(), part, tc.with)
		}
	}
}

// An agent node never uses the CLI's own sign-in, so a provider with an
// adapter that names no connection takes llm.connection of the DAG, and a step on that connection
// with no model takes llm.model (Spec 093 "Keys").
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
		requireRefusedOnly(t, err, tc.with)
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
		"{ provider: codex, prompt: hello, system: " + secret + ", max_tool_iterations: 5 }",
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

// The prompt and the system text of an agent.run step take no data of another
// agent.run step (Spec 104): no output of one, and no variable set from one.
// The exit code is not agent data.
func TestAgentRunRejectsAgentDataInThePrompt(t *testing.T) {
	t.Parallel()

	const head = `
steps:
  - id: code
    action: agent.run
    output: CODE_OUT
    with: { provider: claude, prompt: code }
  - id: review
    action: agent.run
    with: { provider: claude, prompt: review }
  - id: judge
    depends: [code, review]
    env:
      - VERDICT: ${steps.review.outputs.verdict}
    action: agent.run
    with:
      provider: claude
`
	for _, tc := range []struct{ with, field, what, source string }{
		{"prompt: \"Judge ${steps.review.outputs.verdict}.\"", "with.prompt", "${steps.review.outputs.verdict}", "review"},
		{"prompt: hello\n      system: \"Context ${steps.code.outputs.diff}\"", "with.system", "${steps.code.outputs.diff}", "code"},
		{"prompt: \"Judge ${CODE_OUT}.\"", "with.prompt", `the variable "CODE_OUT"`, "code"},
		{"prompt: \"Judge $VERDICT.\"", "with.prompt", `the variable "VERDICT"`, "review"},
	} {
		_, err := loadAgentRun(t, t.TempDir(), head+"      "+tc.with+"\n")
		require.Error(t, err, tc.with)
		assert.Contains(t, err.Error(), "steps[2]."+tc.field, tc.with)
		assert.Contains(t, err.Error(),
			`step "judge" refers to `+tc.what+`, data of the agent.run step "`+tc.source+`": the prompt and the system text of agent.run take no data of an agent.run step`, tc.with)
	}

	_, err := loadAgentRun(t, t.TempDir(), head+"      prompt: \"The review ended with ${review.exit_code}.\"\n")
	requireRefusedOnly(t, err)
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
	assert.Equal(t, "Be kind.\n", skills[0].Body)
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

// A fixed input of a DAG tool of an agent.run step takes no data of an
// agent.run step either (Spec 104), whole or deep in an object. An input that
// the model sets is not checked at load.
func TestAgentRunRejectsAgentDataInAToolInput(t *testing.T) {
	t.Parallel()

	const head = `
steps:
  - id: review
    action: agent.run
    with: { provider: claude, prompt: review }
  - id: judge
    depends: [review]
    action: agent.run
    with:
      provider: claude
      prompt: judge
      dags:
        - name: lookup
          params:
`
	for _, tc := range []struct{ params, field string }{
		{"ID: \"${steps.review.outputs.verdict}\"", "with.dags[0].params.ID"},
		{"FILTER: { by: \"${steps.review.outputs.verdict}\" }", "with.dags[0].params.FILTER.by"},
	} {
		_, err := loadAgentRun(t, t.TempDir(), head+"            "+tc.params+"\n")
		require.Error(t, err, tc.params)
		assert.Contains(t, err.Error(), "steps[1]."+tc.field, tc.params)
		assert.Contains(t, err.Error(),
			`step "judge" refers to ${steps.review.outputs.verdict}, data of the agent.run step "review": a fixed input of a DAG tool of agent.run takes no data of an agent.run step`, tc.params)
	}

	_, err := loadAgentRun(t, t.TempDir(), head+"            ID: { from_ai: true }\n")
	requireRefusedOnly(t, err)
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
		`with.bogus: unknown field "bogus"`,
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

// A key of Spec 091 that this version does not read yet fails with an error
// that names it, not with the unknown-field error.
func TestAgentRunKeysOfLaterVersions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ with, field, key string }{
		{"provider: claude\n      mcp_servers: [{ connection: tracker }]", "with.mcp_servers", "mcp_servers"},
		{"provider: codex\n      mcp_servers: [{ connection: tracker }]", "with.mcp_servers", "mcp_servers"},
	} {
		_, err := loadAgentRunStep(t, t.TempDir(), "prompt: hello\n      "+tc.with)
		require.Error(t, err, tc.with)
		assert.Contains(t, err.Error(), tc.field+`': key "`+tc.key+`" of agent.run is not supported by this version of Dagu yet`, tc.with)
		assert.NotContains(t, err.Error(), "unknown field", tc.with)
	}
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
	requireRefusedOnly(t, err)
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

// Each agent provider has its own built-in tools: claude has all five, and
// codex has none. A name that the provider lacks fails with an error that
// names it.
func TestAgentRunBuiltinToolsOfTheProvider(t *testing.T) {
	t.Parallel()

	const all = "tools: { builtin: { read: true, write: true, edit: true, search: true, shell: { allow: [ls] } } }"
	_, err := loadAgentRunStep(t, t.TempDir(), "{ provider: claude, prompt: hello, "+all+" }")
	require.NoError(t, err)

	// An invalid setting of a tool does not hide that the provider lacks it.
	for _, tools := range []string{"{ read: true, shell: { allow: [ls] } }", "{ read: true, shell: true }"} {
		_, err = loadAgentRunStep(t, t.TempDir(), "{ provider: codex, prompt: hello, tools: { builtin: "+tools+" } }")
		require.Error(t, err, tools)
		for _, name := range []string{"read", "shell"} {
			assert.Contains(t, err.Error(), "field 'with.tools.builtin."+name+`': the provider "codex" has no built-in tool "`+name+`"`, tools)
		}
	}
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
	requireRefusedOnly(t, err)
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
// tool and max_tool_calls, and timeout_sec. Each other key of a codex step
// is refused with an error that names the key and the provider, in the
// steps and in a handler. A step with other errors gets its refusals after
// them.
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
`)
	require.NoError(t, err)
	assert.Equal(t, "high", dag.Steps[0].ExecutorConfig.Config["effort"], "the CLI gets the effort of the step")
	tools := dag.Steps[1].AgentRun
	assert.Equal(t, 10, tools.MaxToolCalls)
	require.Len(t, tools.CLI.Tools, 1)
	assert.Equal(t, "lookup", tools.CLI.Tools[0].DAG)
	assert.Equal(t, "t-42", tools.CLI.Tools[0].Params["TICKET"].Value)

	const refused = "of agent.run is not supported by this version of Dagu yet for the provider \"codex\""
	dag, err = loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema: { type: object, additionalProperties: false, properties: {} }
    with:
      provider: codex
      prompt: hello
      system: be brief
      max_tool_calls: 10
      max_tool_iterations: 3
      skills: []
      tools: {}
      dags: [{ name: lookup }]
`)
	require.EqualError(t, err, strings.Join([]string{
		"field 'steps.s.with.max_tool_iterations': key \"max_tool_iterations\" " + refused,
		"field 'steps.s.output_schema': key \"output_schema\" " + refused,
	}, "\n"))
	require.NotNil(t, dag.Steps[0].AgentRun, "the compiled form stays for dagu validate")

	// The key output_schema is refused as written, also with the value null.
	_, err = loadAgentRun(t, t.TempDir(), "steps:\n  - id: s\n    action: agent.run\n    output_schema: null\n    with: { provider: codex, prompt: hello }\n")
	require.EqualError(t, err, "field 'steps.s.output_schema': key \"output_schema\" "+refused)

	_, err = loadAgentRun(t, t.TempDir(), "handler_on:\n  exit:\n    action: agent.run\n    with: { provider: codex, prompt: report, max_tool_iterations: 3 }\n")
	require.EqualError(t, err, "field 'handler_on.exit.with.max_tool_iterations': key \"max_tool_iterations\" "+refused)

	// The refusals also follow an error of the with block, an error outside
	// it and an error of the outputs of the step.
	const codex = `key "max_tool_iterations" ` + refused
	const codexSchema = `key "output_schema" ` + refused
	const mcp = `key "mcp_servers" ` + agentRunNotYet
	const schema = "\n    output_schema: { type: object, additionalProperties: false, properties: { verdict: { type: string } } }"
	for _, tc := range []struct {
		step string
		want []string
	}{
		{"with: { provider: codex, max_tool_iterations: 5 }", []string{"agent.run needs a prompt", codex}},
		{"timeout_sec: -1\n    with: { provider: codex, prompt: hello, max_tool_iterations: 5 }", []string{"timeout_sec must be >= 0", codex}},
		{"stdout:\n      outputs: verdict" + schema + "\n    with: { provider: codex, prompt: hello }", []string{"an agent.run step with output_schema publishes each property", codexSchema}},
		{"outputs:\n      - name: tool_calls\n    with: { provider: codex, prompt: hello, max_tool_iterations: 5 }", []string{`the output "tool_calls" of an agent.run step`, codex}},
		{"output_schema: { type: string }\n    with: { provider: claude, prompt: hello, mcp_servers: [] }", []string{"output_schema must declare type: object", mcp}},
		{"output_schema: { type: string }\n    with: { provider: codex, prompt: hello, mcp_servers: [] }", []string{"output_schema must declare type: object", mcp, codexSchema}},
		// A refusal does not hide an error of a later check of the step.
		{"timeout_sec: -1\n    with: { provider: codex, prompt: hello, mcp_servers: [], max_tool_iterations: 5 }", []string{"timeout_sec must be >= 0", mcp, codex}},
		{"outputs:\n      - name: tool_calls\n    with: { provider: codex, prompt: hello, mcp_servers: [], max_tool_iterations: 5 }", []string{`the output "tool_calls" of an agent.run step`, mcp, codex}},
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
// agent provider is the error of a provider that is not an agent provider.
func TestAgentRunChecksAnInheritedProvider(t *testing.T) {
	t.Parallel()

	base := "handler_on:\n  exit:\n    action: agent.run\n    with: { provider: claude, prompt: report }\n"
	dag, err := spec.LoadYAML(t.Context(),
		[]byte("harnesses:\n  claude:\n    binary: my-claude\nsteps:\n  - run: echo hi\n"),
		spec.WithDAGsDir(t.TempDir()), spec.WithBaseConfigContent([]byte(base)), spec.WithAllowBuildErrors())
	require.NoError(t, err)
	require.EqualError(t, errors.Join(dag.BuildErrors...),
		`field 'handler_on.exit.with.provider': agent.run runs the agent providers "claude" and "codex"`)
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
