// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec103_untrusted_steps_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenEnv sets the process variable that the secret TOKEN of the fixtures
// reads.
var tokenEnv = []string{"SPEC103_TOKEN=spec103-token-value"}

// Spec 103, "Without isolation": with no sandbox.mode, an untrusted step fails
// before it starts with the reason sandbox_required. The message names the
// line to add and the configuration file to add it to.
func TestUntrustedStepFailsWithoutSandbox(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(tokenEnv, "start", "untrusted_plain.yaml")
	result.ExpectNonZeroExitCode()
	out := result.Stdout() + result.Stderr()
	require.Contains(t, out, `untrusted step "verify": sandbox_required: this step needs a sandbox. `+
		`To run it as the Dagu user, add the line "sandbox: {mode: off}" to `)
	require.Contains(t, out, "config.yaml; to isolate it as a restricted user, run Dagu in a container with mode: user instead.")
	assert.Contains(t, out, "push:done", "the trusted step before it ran")
	assert.NotContains(t, out, "verify:done", "the untrusted step did not start")
	assert.NotContains(t, out, "after:done", "a step after the failed step did not run")
}

// Spec 103, "Rules in every process" and "Without isolation": with
// sandbox.mode: off, the untrusted step runs as the process user, without the
// secrets and the DAGU_ variables, and its log says that the sandbox is off.
// The process warns at start and names the key. The value of the secret never
// shows.
func TestSandboxOffRunsWithAWarning(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(tokenEnv, "start", "--config", "sandbox_off_config.yaml", "untrusted_plain.yaml")
	result.ExpectExitCode(0)
	out := result.Stdout() + result.Stderr()
	for _, want := range []string{
		"push:token", "push:marker", "push:done",
		"verify:done", "after:done",
		// Only the warning at start has this text; the step log does not.
		"an untrusted step runs as the Dagu user",
		"sandbox: off (this step runs as the Dagu user)",
	} {
		require.Contains(t, out, want)
	}
	assert.NotContains(t, out, "verify:token")
	assert.NotContains(t, out, "verify:marker")
	assert.NotContains(t, out, "spec103-token-value")
}

// Spec 103, "The key": a handler step runs a process on the host, so it can
// be untrusted, and it runs as any untrusted step. Without a sandbox it fails
// with the reason sandbox_required. With sandbox.mode: off it runs without the
// secrets and the DAGU_ variables.
func TestUntrustedHandler(t *testing.T) {
	t.Parallel()

	t.Run("without sandbox", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.RunWithEnv(tokenEnv, "start", "untrusted_handler.yaml")
		result.ExpectNonZeroExitCode()
		out := result.Stdout() + result.Stderr()
		require.Contains(t, out, "sandbox_required")
		assert.Contains(t, out, "build:done", "the step before the handler ran")
		assert.NotContains(t, out, "exit:done", "the untrusted handler did not start")
	})

	t.Run("sandbox off", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.RunWithEnv(tokenEnv, "start", "--config", "sandbox_off_config.yaml", "untrusted_handler.yaml")
		result.ExpectExitCode(0)
		out := result.Stdout() + result.Stderr()
		require.Contains(t, out, "exit:done")
		require.Contains(t, out, "sandbox: off (this step runs as the Dagu user)")
		assert.NotContains(t, out, "exit:token")
		assert.NotContains(t, out, "exit:marker")
		assert.NotContains(t, out, "spec103-token-value")
	})
}

// Spec 103, "The restricted user": an invalid block sandbox stops the process
// at start. The error names the keys and the value.
func TestSandboxConfigErrorsStopTheProcess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message []string
	}{
		{"sandbox_mode_bad_config.yaml", []string{`"sandbox.mode"`, `expected "user" or "off"`, `got "maybe"`}},
		{"sandbox_off_with_uid_config.yaml", []string{`"sandbox.mode" is "off" with "sandbox.uid": the mode off has no restricted user`}},
		{"sandbox_gid_config.yaml", []string{`key "sandbox.gid" is gone: the group ID of each restricted user is its user ID; remove the key`}},
		{"sandbox_uid_without_mode_config.yaml", []string{`"sandbox.mode" is required with "sandbox.uid"`}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("config", "--config", tc.fixture)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.message...)
		})
	}
}

// Spec 103, "The restricted user": a process checks its range of restricted
// users before it runs steps itself, not when it loads the configuration.
// With sandbox.uid equal to the user ID of the process, config, validate and
// dry run, and start stops with the range error. dagu sandbox check reports
// the same error and exits nonzero.
func TestSandboxRangeCheckedAtExecution(t *testing.T) {
	t.Parallel()

	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	rangeErr := fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d) holds %d, a user ID of the process", own, own, own, own)
	dagu := harness.NewRunner(t)
	dagu.WriteFile("own_uid_config.yaml", fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", own))

	for _, args := range [][]string{
		{"config", "--config", "own_uid_config.yaml"},
		{"validate", "--config", "own_uid_config.yaml", "untrusted_plain.yaml"},
		{"dry", "--config", "own_uid_config.yaml", "untrusted_plain.yaml"},
	} {
		dagu.RunWithEnv(tokenEnv, args...).ExpectExitCode(0)
	}

	start := dagu.RunWithEnv(tokenEnv, "start", "--config", "own_uid_config.yaml", "untrusted_plain.yaml")
	start.ExpectNonZeroExitCode()
	start.ExpectStderrContains(rangeErr)
	assert.NotContains(t, start.Stdout()+start.Stderr(), "push:done", "no step ran")

	check := dagu.Run("sandbox", "check", "--config", "own_uid_config.yaml")
	check.ExpectExitCode(1)
	assert.Contains(t, check.Stdout(), "Sandbox: user, check failed (")
	assert.Contains(t, check.Stdout(), rangeErr)
}

// dagu sandbox check without sandbox.mode, or with off, has nothing to check
// and says what an untrusted step does.
func TestSandboxCheckWithoutUser(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("sandbox", "check")
	result.ExpectExitCode(0)
	result.ExpectStdout("Sandbox: none, an untrusted step fails with sandbox_required\n")

	result = dagu.Run("sandbox", "check", "--config", "sandbox_off_config.yaml")
	result.ExpectExitCode(0)
	result.ExpectStdout("Sandbox: off, an untrusted step runs as the Dagu user\n")
}

// Spec 103, "The restricted user": the block sandbox is read from the file
// only. The variable DAGU_SANDBOX stops the process at start, and the error
// never repeats its value.
func TestSandboxVariableStopsTheProcess(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv([]string{"DAGU_SANDBOX=a-secret-value"}, "config")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("config: the environment variable DAGU_SANDBOX is not read: set the block sandbox in the configuration file")
	assert.NotContains(t, result.Stdout()+result.Stderr(), "a-secret-value")
}

// Spec 103, "Errors": dagu validate rejects the key untrusted where it is not
// valid, secrets on an untrusted step, and (Spec 104) an output of an
// untrusted step in a command or in a condition that runs as a command.
func TestValidateRejectsUntrusted(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message []string
	}{
		{"untrusted_action.yaml", []string{"untrusted is valid only on a step with run, command or script, or with the action harness.run"}},
		{"untrusted_container.yaml", []string{"untrusted is not valid on a step with container"}},
		{"untrusted_defaults.yaml", []string{"defaults.untrusted", `the key "untrusted" is not valid in defaults; set it on each step`}},
		{"untrusted_foreach_body.yaml", []string{"foreach.steps[0].untrusted", `the key "untrusted" is not valid in a step of foreach.steps`}},
		{"untrusted_secrets.yaml", []string{`untrusted step "verify" cannot have the key secrets`}},
		{"untrusted_output_in_run.yaml", []string{`step "gate" refers to ${steps.verify.outputs.verdict}, data of the untrusted step "verify"`}},
		{"untrusted_output_in_precondition.yaml", []string{"steps[1].preconditions[0].condition", `step "push" refers to ${steps.verify.outputs.verdict}, data of the untrusted step "verify"`}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.fixture)
			result.ExpectExitCode(1)
			result.ExpectStderrContains(tc.message...)
		})
	}
}
