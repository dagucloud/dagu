// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

const switchOn = "DAGU_EXPERIMENTAL_SANDBOX=true"

func TestSandboxErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		file  string
		parts []string
	}{
		{"invalid_true.yaml", []string{"sandbox", "must be an object with an image, or the name of a sandbox"}},
		{"invalid_null.yaml", []string{"sandbox", "must be an object with an image, or the name of a sandbox"}},
		{"invalid_no_image.yaml", []string{"sandbox", "image is required"}},
		{"invalid_unknown_key.yaml", []string{"sandbox.img", "unknown key"}},
		{"invalid_name.yaml", []string{"sandbox.name", `"Dev_1"`}},
		{"invalid_undescribed.yaml", []string{"steps[0].sandbox", `no sandbox "dev" is described`}},
		{"invalid_described_twice.yaml", []string{`the sandbox "dev" is described two times`}},
		{"invalid_exclude.yaml", []string{"sandbox.exclude", `"../other"`}},
		{"invalid_network.yaml", []string{"sandbox.network", `"https://example.com"`}},
		{"invalid_network_port.yaml", []string{"sandbox.network", "from 1 to 65535"}},
		{"invalid_memory.yaml", []string{"sandbox.memory", "MiB or GiB"}},
		{"invalid_cpus.yaml", []string{"sandbox.cpus", "at least 1"}},
		{"invalid_dag_false.yaml", []string{"sandbox", "false is valid only on a step"}},
		{"invalid_http.yaml", []string{`step "a"`, "only run and harness.run steps can"}},
		{"invalid_agent_run.yaml", []string{`step "a"`, "agent.run does not support it yet"}},
		{"invalid_dag_agent_run.yaml", []string{`step "a"`, "agent.run does not support it yet", "set sandbox: false"}},
		{"invalid_step_container.yaml", []string{`step "a"`, "it has a container"}},
		{"invalid_dag_step_container.yaml", []string{`step "a"`, "it has a container", "set sandbox: false"}},
		{"invalid_dag_container.yaml", []string{"a DAG cannot have both sandbox and container"}},
		{"invalid_step_in_dag_container.yaml", []string{`step "a"`, "it has a container"}},
		{"invalid_handler.yaml", []string{"handler_on.exit.sandbox", `no sandbox "dev" is described`}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.parts...)
		})
	}
}

func TestSandboxForms(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"valid_forms.yaml", "valid_dag.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", file).ExpectExitCode(0)
		})
	}
}

func TestSandboxInBaseConfig(t *testing.T) {
	t.Parallel()

	base, err := filepath.Abs("testdata/base/base.yaml")
	require.NoError(t, err)
	result := harness.NewRunner(t).RunWithEnv([]string{switchOn, "DAGU_BASE_CONFIG=" + base}, "validate", "base/plain.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("a base config cannot have a sandbox")
}

// A host that cannot start a sandbox never runs the command.
func TestSandboxFailsClosed(t *testing.T) {
	t.Parallel()

	trace := filepath.Join(t.TempDir(), "trace")
	result := harness.NewRunner(t).RunWithEnv([]string{switchOn, "TRACE=" + trace, "DAGU_ENV_PASSTHROUGH=TRACE"}, "start", "fails_closed.yaml")
	result.ExpectNonZeroExitCode()
	require.NoFileExists(t, trace)
}

// The switch hides the key.
func TestSwitchOff(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).Run("validate", "valid_forms.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`unknown field "sandbox"`)
}
