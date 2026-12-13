// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// notAgentProvider is the error of a provider that is not an agent provider
// (Spec 091 §Provider).
const notAgentProvider = `field 'with.provider': agent.run runs the agent providers "claude" and "codex"`

// codexRefused ends the refusal of a key that codex does not run yet.
const codexRefused = `of agent.run is not supported by this version of Dagu yet for the provider "codex"`

// dagu validate rejects an agent.run step with an error that names the key,
// and prints no value of the with (Spec 091 §Errors).
func TestValidateRejects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		message []string
	}{
		{"invalid_no_provider.yaml", []string{"field 'with.provider': agent.run needs a provider; it names the CLI provider"}},
		{"invalid_chat_provider.yaml", []string{notAgentProvider}},
		{"invalid_unknown_provider.yaml", []string{notAgentProvider}},
		{"invalid_acp_provider.yaml", []string{notAgentProvider}},
		{"invalid_harness_provider.yaml", []string{notAgentProvider}},
		{"invalid_harness_named_claude.yaml", []string{notAgentProvider}},
		{"invalid_provider_reference.yaml", []string{"field 'with.provider': provider must be a literal name, not a reference"}},
		{"invalid_codex_builtin.yaml", []string{`field 'with.tools.builtin.read': the provider "codex" has no built-in tool "read"`}},
		{"invalid_mcp_servers.yaml", []string{`field 'steps.review.with.mcp_servers': key "mcp_servers" of agent.run is not supported by this version of Dagu yet`}},
		// Each key that codex does not run yet is refused, after the keys
		// that no provider runs yet.
		{"invalid_codex_keys.yaml", []string{
			`field 'steps.review.with.mcp_servers': key "mcp_servers" of agent.run is not supported by this version of Dagu yet`,
			`field 'steps.review.with.skills': key "skills" ` + codexRefused,
			`field 'steps.review.with.max_tool_iterations': key "max_tool_iterations" ` + codexRefused,
			`field 'steps.review.output_schema': key "output_schema" ` + codexRefused,
		}},
		{"invalid_tools_list.yaml", []string{"field 'with.tools': the list form of tools is valid on chat.completion only, and it is deprecated; an agent.run step lists its DAG tools in the key dags"}},
		{"invalid_unknown_key.yaml", []string{`with.api_tokn: unknown field "api_tokn"`}},
		{"invalid_no_prompt.yaml", []string{"field 'with.prompt': agent.run needs a prompt"}},
		// Every error of the step is printed.
		{"invalid_limits.yaml", []string{
			"field 'with.max_tool_iterations': max_tool_iterations must be an integer of at least 1",
			"field 'with.max_tool_calls': max_tool_calls must be an integer of at least 1",
		}},
		{"invalid_effort.yaml", []string{"field 'with.effort': effort must be one of low, medium, high, xhigh, max"}},
		{"invalid_connection_reference.yaml", []string{"field 'with.connection': connection must be a literal name, not a reference"}},
		{"invalid_no_model.yaml", []string{`field 'with.model': connection "anthropic-main" needs a model`}},
		{"invalid_secret_in_prompt.yaml", []string{`step "review" refers to the secret "API_TOKEN", which it does not get`}},
		{"invalid_secrets_on_step.yaml", []string{`agent.run step "review" gets no secret, so it cannot have the key secrets`}},
		// The DAG env reaches the agent.run step too, which gets no secret.
		{"invalid_secret_in_dag_env.yaml", []string{`the field reaches every step, so in a DAG with an agent.run step it cannot refer to the secret "API_TOKEN"`}},
		{"invalid_open_schema.yaml", []string{"output_schema.properties.item is an object schema and must set additionalProperties: false"}},
		{"invalid_tool_calls_property.yaml", []string{"output_schema must not have a property named tool_calls"}},
		{"invalid_schema_beside_outputs.yaml", []string{"an agent.run step with output_schema publishes each property of its result"}},
		{"invalid_unknown_skill.yaml", []string{`field 'with.skills[0]': skill "nothing" does not exist`}},
		{"invalid_shell.yaml", []string{"field 'with.tools.builtin.shell.allow[0]': a command pattern must be a command prefix"}},
		{"invalid_container.yaml", []string{"field 'container': an agent.run step does not run in a container"}},
		{"invalid_dag_container.yaml", []string{`field 'steps[0].action': agent.run step "review" cannot run in the container of the DAG`}},
		{"invalid_foreach.yaml", []string{"field 'steps[0].foreach.steps[0].action': agent.run is not supported in a step of foreach.steps"}},
		{"invalid_agent_dag.yaml", []string{"field 'steps[0].action': agent.run is not supported in a DAG of type: agent"}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			result := harness.NewRunner(t).Run("validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			output := result.Stdout() + result.Stderr()
			last := -1
			for _, message := range tc.message {
				at := strings.Index(output, message)
				require.Greater(t, at, last, "%q in order in:\n%s", message, output)
				last = at
			}
			require.NotContains(t, output, "sk-leaked-value", "no error prints a value of the with")
		})
	}
}

// dagu validate accepts the agent.run steps that the other tests run.
func TestValidateAccepts(t *testing.T) {
	t.Parallel()
	for _, fixture := range []string{"flags.yaml", "minimal.yaml", "text.yaml", "bridge.yaml", "skills.yaml", "codex_text.yaml", "codex_minimal.yaml", "codex_bridge.yaml"} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			dagu := harness.NewRunner(t)
			// The skills directory is the folder skills of the DAGs directory.
			dagu.RunWithEnv([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath(".")}, "validate", fixture).ExpectExitCode(0)
		})
	}
}
