// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec103_agent_sandbox_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
)

// Spec 103, "The restricted user": an invalid block sandbox stops the process
// at start. The error names the keys and the value.
func TestSandboxConfigErrorsStopTheProcess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message []string
	}{
		{"sandbox_mode_bad_config.yaml", []string{`config: key "sandbox.mode": expected "user", got "maybe"`}},
		{"sandbox_off_config.yaml", []string{`config: key "sandbox.mode": expected "user", got "off"`}},
		{"sandbox_gid_config.yaml", []string{`key "sandbox.gid" is gone: the group ID of each restricted user is its user ID; remove the key`}},
		{"sandbox_uid_without_mode_config.yaml", []string{`"sandbox.mode" is required with "sandbox.uid"`}},
		{"sandbox_without_mode_config.yaml", []string{`config: key "sandbox.mode" is required in the block sandbox: set it to "user", or remove the block`}},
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
	rangeErr := fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d, sandbox.size 128) holds %d, a user ID of the process", own, own+127, own, own)
	dagu := harness.NewRunner(t)
	dagu.WriteFile("own_uid_config.yaml", fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", own))

	for _, args := range [][]string{
		{"config", "--config", "own_uid_config.yaml"},
		{"validate", "--config", "own_uid_config.yaml", "push.yaml"},
		{"dry", "--config", "own_uid_config.yaml", "push.yaml"},
	} {
		dagu.Run(args...).ExpectExitCode(0)
	}

	start := dagu.Run("start", "--config", "own_uid_config.yaml", "push.yaml")
	start.ExpectNonZeroExitCode()
	start.ExpectStderrContains(rangeErr)
	assert.NotContains(t, start.Stdout()+start.Stderr(), "push:done", "no step ran")

	check := dagu.Run("sandbox", "check", "--config", "own_uid_config.yaml")
	check.ExpectExitCode(1)
	assert.Contains(t, check.Stdout(), "Sandbox: user, check failed (")
	assert.Contains(t, check.Stdout(), rangeErr)
}

// dagu sandbox check on a host without a sandbox has nothing to check and
// says what an agent step with sandbox: true does.
func TestSandboxCheckWithoutUser(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("sandbox", "check")
	result.ExpectExitCode(0)
	result.ExpectStdout("Sandbox: none, an agent step with sandbox: true fails before it starts\n")
}

// Spec 103, "Host configuration": dagu sandbox check fails with exit code 1
// on a block sandbox without a mode, which is no host without a sandbox.
func TestSandboxCheckRejectsBlockWithoutMode(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("sandbox", "check", "--config", "sandbox_without_mode_config.yaml")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(`config: key "sandbox.mode" is required in the block sandbox: set it to "user", or remove the block`)
}

// Spec 103, "Default and errors": dagu validate rejects a value of
// with.sandbox other than a literal true or false.
func TestValidateRejectsNonLiteralSandbox(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("validate", "sandbox_reference.yaml")
	result.ExpectExitCode(1)
	result.ExpectStderrContains("with.sandbox", "sandbox must be a literal true or false, not a reference")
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

// Spec 104: dagu validate rejects an output of an agent.run step in a command
// or in a condition that runs as a command.
func TestValidateRejectsAgentOutput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message []string
	}{
		{"agent_output_in_run.yaml", []string{`step "gate" refers to ${steps.verify.outputs.verdict}, data of the agent.run step "verify"`}},
		{"agent_output_in_precondition.yaml", []string{"steps[1].preconditions[0].condition", `step "push" refers to ${steps.verify.outputs.verdict}, data of the agent.run step "verify"`}},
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
