// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

const (
	switchOn = "DAGU_EXPERIMENTAL_SANDBOX=true"
	// refusal is how a host that cannot start a sandbox refuses a step.
	refusal = "this version of Dagu cannot start a sandbox"
	// inheritHint ends the refusal of a step that would run in the sandbox
	// of the DAG.
	inheritHint = "set sandbox: false on the step to run it without the sandbox of the DAG"
)

func TestSandboxErrors(t *testing.T) {
	t.Parallel()

	const remote = "its provider or a fallback entry is a remote agent, which runs on another host"
	const onlyParamsAndEnv = "can refer only to params that the DAG declares by name and to the env of the DAG"
	const undefined = "is neither a declared param nor in the env of the DAG"
	const daguVariable = "a variable that Dagu sets or reserves"
	for _, tc := range []struct {
		file  string
		parts []string
	}{
		{"invalid_true.yaml", []string{"sandbox", "must be an object with an image, or the name of a sandbox"}},
		{"invalid_null.yaml", []string{"sandbox", "must be an object with an image, or the name of a sandbox"}},
		{"invalid_no_image.yaml", []string{"sandbox", "image is required"}},
		{"invalid_unknown_key.yaml", []string{"sandbox.img", "unknown key"}},
		{"invalid_name.yaml", []string{"sandbox.name", `"Dev_1"`}},
		{"invalid_image_reference.yaml", []string{"sandbox.image", `"${steps.tag.outputs.IMAGE}"`, onlyParamsAndEnv}},
		{"invalid_name_reference.yaml", []string{"sandbox.name", `"${tag.stdout}" refers to the step tag`, onlyParamsAndEnv}},
		{"invalid_undescribed.yaml", []string{"steps[0].sandbox", `no sandbox "dev" is described`}},
		{"invalid_described_twice.yaml", []string{`the sandbox "dev" is described two times`}},
		{"invalid_exclude.yaml", []string{"sandbox.exclude", `"../other"`}},
		{"invalid_exclude_absolute.yaml", []string{"sandbox.exclude", `"/etc"`, "relative path"}},
		{"invalid_network.yaml", []string{"sandbox.network", `"https://example.com"`}},
		{"invalid_network_list.yaml", []string{"sandbox.network", `"a.com,b.com"`, "expected a host name"}},
		{"invalid_network_reference.yaml", []string{"sandbox.network", `"${params.host}"`, "network takes no reference"}},
		{"invalid_network_port.yaml", []string{"sandbox.network", "from 1 to 65535"}},
		{"invalid_memory.yaml", []string{"sandbox.memory", "MiB or GiB"}},
		{"invalid_cpus.yaml", []string{"sandbox.cpus", "must be at least 1, got 0"}},
		{"invalid_cpus_text.yaml", []string{"sandbox.cpus", `must be a whole number, got "2" of type string`}},
		{"invalid_cpus_large.yaml", []string{"sandbox.cpus", "2147483648 is too large"}},
		{"invalid_disk_large.yaml", []string{"sandbox.disk", "4294967297GiB is too large"}},
		{"invalid_dag_false.yaml", []string{"sandbox", "false is valid only on a step"}},
		// image and name take their values when the run starts, which a
		// variable that a step sets does not have.
		{"invalid_output_reference.yaml", []string{
			"steps[1].sandbox.image", `"node:${IMAGE_TAG}" refers to IMAGE_TAG, which ` + undefined, onlyParamsAndEnv,
			"steps[1].sandbox.name", `"dev-$IMAGE_TAG" refers to IMAGE_TAG`,
		}},
		{"invalid_env_reference.yaml", []string{
			"steps[1].sandbox.image", `"${IMG}" refers to IMG, which ` + undefined,
			"steps[1].sandbox.name", `"dev-${env.IMG}" refers to IMG`,
		}},
		// A dotenv file in the working directory, which the sandbox can
		// write, could give such a name its value.
		{"invalid_undefined_reference.yaml", []string{
			"steps[0].sandbox.image", `"${NOT_DEFINED}" refers to NOT_DEFINED, which ` + undefined, onlyParamsAndEnv,
		}},
		// A positional param has no name, and a params reference other than
		// ${params.NAME} reads no declared param.
		{"invalid_param_references.yaml", []string{
			"steps[0].sandbox.image", `"node:${params.nope}" refers to ${params.nope}, which the DAG does not declare`,
			"steps[0].sandbox.name", `"dev-$1" refers to $1;`,
			"steps[1].sandbox.image", `"node:${9}" refers to ${9};`,
			"steps[1].sandbox.name", `"dev-${params.CFG.image}" refers to ${params.CFG.image}, which is not of the form ${params.NAME}`,
			"steps[2].sandbox.image", `"node:$@" has a $ that starts no reference`,
			"steps[2].sandbox.name", `"dev-${params}" refers to ${params}, which is not of the form ${params.NAME}`,
		}},
		// An entry of env that image or name reads follows the same rules.
		{"invalid_env_scopes.yaml", []string{
			"steps[1].sandbox.image", `"node:${RID}" refers to RID, whose value in env refers to ${context.run.id};`,
			"steps[1].sandbox.name", `"dev-${OUT}" refers to OUT, whose value in env refers to ${steps.tag.outputs.v};`,
			"steps[2].sandbox.image", `"node:${UND}" refers to UND, whose value in env refers to ${params.nope}, which the DAG does not declare`,
			"steps[2].sandbox.name", `"dev-${STD}" refers to STD, whose value in env refers to the step tag`,
			"steps[3].sandbox.image", `"node:${CMD}" refers to CMD, whose value in env runs a command`,
			"steps[3].sandbox.name", `"dev-${CON}" refers to CON, whose value in env refers to ${consts.nope}, which the DAG does not declare`,
			// A variable of the host can hold no path that the load can tell
			// from a scope.
			"steps[4].sandbox.image", `"node:${JSN}" refers to JSN, whose value in env refers to ${HOSTCFG.tag}, a path in a variable that ` + undefined,
		}},
		// Dagu replaces an entry of env named PWD with the working directory
		// of the step, and a webhook run gets WEBHOOK_PAYLOAD from its
		// trigger.
		{"invalid_run_variable.yaml", []string{
			"steps[0].sandbox.image", `"${PWD}" refers to PWD, ` + daguVariable,
			"steps[0].sandbox.name", `"dev-${STEP}" refers to STEP, whose value in env refers to DAG_RUN_STEP_NAME, ` + daguVariable,
			"steps[1].sandbox.image", `"node:${PAYLOAD}" refers to PAYLOAD, whose value in env refers to WEBHOOK_PAYLOAD_FILE, ` + daguVariable,
			"steps[1].sandbox.name", `"dev-${DAGU_NAMESPACE}" refers to DAGU_NAMESPACE, ` + daguVariable,
			"steps[2].sandbox.image", `"node:${WEBHOOK_PAYLOAD}" refers to WEBHOOK_PAYLOAD, ` + daguVariable,
			"steps[2].sandbox.name", `"dev-${DAGU_PROJECT}" refers to DAGU_PROJECT, ` + daguVariable,
		}},
		// A dollar that starts no reference is a character of the name.
		{"invalid_name_dollar.yaml", []string{"sandbox.name", `"Bad Name_$"`}},
		{"invalid_string_name_dollar.yaml", []string{"field 'sandbox'", `"bad_$"`}},
		// The text around a reference must fit the rule whatever its value.
		{"invalid_name_around_reference.yaml", []string{"sandbox.name", `"Dev_${params.env}"`}},
		{"invalid_http.yaml", []string{`step "a"`, `only run and harness.run steps can, not action "http.request"`}},
		{"invalid_human_task.yaml", []string{`step "a"`, `only run and harness.run steps can, not action "human.task"`}},
		{"invalid_agent_run.yaml", []string{`step "a"`, "agent.run does not support it yet"}},
		{"invalid_dag_agent_run.yaml", []string{`step "a"`, "agent.run does not support it yet", inheritHint}},
		{"invalid_dag_remote_agent_run.yaml", []string{`step "a"`, "agent.run does not support it yet", inheritHint}},
		{"invalid_step_container.yaml", []string{`step "a"`, "it has a container"}},
		{"invalid_dag_step_container.yaml", []string{`step "a"`, "it has a container", inheritHint}},
		{"invalid_dag_container.yaml", []string{"a DAG cannot have both sandbox and container"}},
		{"invalid_step_in_dag_container.yaml", []string{`step "a"`, "it runs in the container of the DAG"}},
		{"invalid_ssh.yaml", []string{`step "a"`, "it runs its command over SSH on another host"}},
		{"invalid_nodes.yaml", []string{`step "a"`, "a step with nodes runs on other hosts"}},
		{"invalid_node_required.yaml", []string{`step "a"`, "it runs on the node that the run is bound to"}},
		{"invalid_chat.yaml", []string{`step "a"`, "chat, ask_user, and conversation do not support it yet"}},
		{"invalid_ask_user.yaml", []string{`step "a"`, "chat, ask_user, and conversation do not support it yet"}},
		{"invalid_conversation.yaml", []string{`step "a"`, "chat, ask_user, and conversation do not support it yet"}},
		{"invalid_mcp_servers.yaml", []string{`step "a"`, "mcp_servers does not support it yet"}},
		{"invalid_model_connection.yaml", []string{`step "a"`, "a model connection does not support it yet"}},
		{"invalid_remote_agent.yaml", []string{`step "a"`, remote}},
		{"invalid_remote_fallback.yaml", []string{`step "a"`, remote}},
		{"invalid_dag_remote_fallback.yaml", []string{`step "a"`, remote, inheritHint}},
		{"invalid_handler.yaml", []string{"handler_on.exit.sandbox", `no sandbox "dev" is described`}},
		// The key of the handler in another letter case still names it.
		{"invalid_handler_letter_case.yaml", []string{"handler_on.exit.sandbox", `no sandbox "dev" is described`}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.parts...)
		})
	}
}

// The sandbox of the DAG skips the steps it is not meant for: an action
// other than run and harness.run, human.task included, a harness.run step
// whose agents all run on another host, a step with nodes, and a run step of
// a DAG with ssh or node: required. An image can read a variable of env as
// $NAME followed by a dot, as a registry host does, and a path in its value.
// An entry of env that it reads can refer to consts and to the host.
func TestSandboxForms(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"valid_forms.yaml", "valid_dag.yaml", "valid_node_required.yaml", "valid_ssh.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", file).ExpectExitCode(0)
		})
	}
}

// Under ai.require_connections, a harness.run step without a connection of
// its own takes llm.connection, which a sandbox does not support yet.
func TestSandboxInheritedConnection(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.RunWithEnv([]string{switchOn}, "validate", "inherited_connection.yaml").ExpectExitCode(0)

	config := dagu.ProjectPath("config_require_connections.yaml")
	result := dagu.RunWithEnv([]string{switchOn}, "validate", "--config", config, "inherited_connection.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`step "a"`, "a model connection does not support it yet", inheritHint)
}

// A base config cannot have the key: not on the DAG, a step, or a handler.
// sandbox: false is refused too, since it takes a step of a sandboxed DAG out
// of the sandbox without a word in the DAG.
func TestSandboxInBaseConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ base, field string }{
		{"dag.yaml", "sandbox"},
		{"step.yaml", "steps[0].sandbox"},
		{"step_off.yaml", "steps[0].sandbox"},
		{"handler.yaml", "handler_on.exit.sandbox"},
		{"handler_off.yaml", "handler_on.exit.sandbox"},
	} {
		t.Run(tc.base, func(t *testing.T) {
			t.Parallel()

			result := validateWithBase(t, tc.base, "plain.yaml")
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.field, "a base config cannot have a sandbox")
		})
	}
}

// A step that a template of the base config expands gets sandbox only from
// the keys that the DAG writes on it. The template cannot set it, also not in
// a step of a foreach body or from its input, defaults included, and neither
// can a template of the DAG that the step uses there.
func TestSandboxFromBaseTemplate(t *testing.T) {
	t.Parallel()

	const action = `custom action "escape" of the base config cannot set sandbox`
	const stepType = `legacy step_types definition "escape" of the base config cannot set sandbox`
	const local = `custom action "local" cannot set sandbox in a step that `
	for _, tc := range []struct{ base, dag, field, message string }{
		{"action.yaml", "escape.yaml", "field 'sandbox'", action},
		{"action_off.yaml", "escape.yaml", "field 'sandbox'", action},
		{"step_type_body_off.yaml", "escape_type.yaml", "field 'foreach.steps[0].sandbox'", stepType},
		{"step_type_default.yaml", "escape_type.yaml", "field 'sandbox'", stepType},
		{"step_type_body_default.yaml", "escape_type.yaml", "field 'foreach.steps[0].sandbox'", stepType},
		{"step_type_item_default.yaml", "escape_type.yaml", "field 'foreach.steps[0].sandbox'", stepType},
		{"step_type_input.yaml", "escape_input.yaml", "field 'sandbox'", stepType},
		{"action_local.yaml", "escape.yaml", "field 'sandbox'", local + `custom action "escape" of the base config expands`},
		{"step_type_body_local.yaml", "escape_type.yaml", "field 'sandbox'", local + `legacy step_types definition "escape" of the base config expands`},
	} {
		t.Run(tc.base, func(t *testing.T) {
			t.Parallel()

			result := validateWithBase(t, tc.base, tc.dag)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.field, tc.message)
		})
	}

	t.Run("call site", func(t *testing.T) {
		t.Parallel()

		validateWithBase(t, "action_plain.yaml", "call_site.yaml").ExpectExitCode(0)
	})
}

// validateWithBase validates the DAG file dag of testdata/base with the base
// config file base of that folder.
func validateWithBase(t *testing.T, base, dag string) *harness.Result {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", "base", base))
	require.NoError(t, err)
	return harness.NewRunner(t).RunWithEnv([]string{switchOn, "DAGU_BASE_CONFIG=" + path}, "validate", filepath.Join("base", dag))
}

// A host that cannot start a sandbox refuses each sandboxed step, a step of a
// foreach body and a handler included, and runs none of their commands.
func TestSandboxFailsClosed(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	trace := t.TempDir()
	env := []string{switchOn, "TRACE=" + trace, "DAGU_ENV_PASSTHROUGH=TRACE",
		"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	dagu.RunWithEnv(env, "start", "fails_closed.yaml").ExpectExitCode(1)

	status := dagu.RunWithEnv(env, "status", "--format", "json", "fails_closed.yaml")
	status.ExpectExitCode(0)
	var run struct {
		Steps []struct{ Name, Status, Error string }
	}
	require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
	errs := map[string]string{}
	for _, step := range run.Steps {
		require.Equal(t, "failed", step.Status, step.Name)
		errs[step.Name] = step.Error
	}
	require.Len(t, errs, 3)
	require.Contains(t, errs["write"], `step "write": `+refusal)
	require.Contains(t, errs["each"], `step "body": `+refusal)
	require.Contains(t, errs["onExit"], `step "onExit": `+refusal)

	entries, err := os.ReadDir(trace)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// dagu dry reports a sandboxed step as one that cannot run on this host. A
// foreach step reports a sandboxed step of its body, which fails it.
func TestSandboxDryRun(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).RunWithEnv([]string{switchOn}, "dry", "--format", "json", "fails_closed.yaml")
	result.ExpectExitCode(0)
	var report struct {
		Checks []struct{ Step, Field, Message string }
	}
	require.NoError(t, json.Unmarshal([]byte(result.Stdout()), &report))
	require.Equal(t, []struct{ Step, Field, Message string }{
		{"write", "sandbox", refusal},
		{"each", "sandbox", `step "body": ` + refusal},
		{"onExit", "sandbox", refusal},
	}, report.Checks)
}

// The switch hides the key, also on an action that cannot have it.
func TestSwitchOff(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"valid_forms.yaml", "invalid_human_task.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).Run("validate", file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(`unknown field "sandbox"`)
		})
	}
}
