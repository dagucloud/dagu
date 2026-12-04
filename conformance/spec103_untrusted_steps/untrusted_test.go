// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec103_untrusted_steps_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenEnv sets the process variable that the secret TOKEN of the fixtures
// reads.
var tokenEnv = []string{"SPEC103_TOKEN=spec103-token-value"}

// Spec 103, "Without isolation": with no untrusted.uid and no untrusted.gid,
// and untrusted.isolation on (the default), an untrusted step fails before it
// starts with the reason isolation_required. The message names the keys.
func TestUntrustedStepFailsWithoutIsolation(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(tokenEnv, "start", "untrusted_plain.yaml")
	result.ExpectNonZeroExitCode()
	out := result.Stdout() + result.Stderr()
	for _, want := range []string{
		`untrusted step "verify"`, "isolation_required", "untrusted.uid", "untrusted.gid", "untrusted.isolation",
	} {
		require.Contains(t, out, want)
	}
	assert.Contains(t, out, "push:done", "the trusted step before it ran")
	assert.NotContains(t, out, "verify:done", "the untrusted step did not start")
	assert.NotContains(t, out, "after:done", "a step after the failed step did not run")
}

// Spec 103, "Rules in every process" and "Without isolation": with
// untrusted.isolation off, the untrusted step runs as the process user,
// without the secrets and the DAGU_ variables, and its log says that the
// isolation is off. The process warns at start and names the key. The value
// of the secret never shows.
func TestIsolationOffRunsWithAWarning(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(tokenEnv, "start", "--config", "untrusted_off_config.yaml", "untrusted_plain.yaml")
	result.ExpectExitCode(0)
	out := result.Stdout() + result.Stderr()
	for _, want := range []string{
		"push:token", "push:marker", "push:done",
		"verify:done", "after:done",
		// Only the warning at start has this text; the step log does not.
		"use it for development only",
		"untrusted: isolation is off: the key untrusted.isolation is off",
	} {
		require.Contains(t, out, want)
	}
	assert.NotContains(t, out, "verify:token")
	assert.NotContains(t, out, "verify:marker")
	assert.NotContains(t, out, "spec103-token-value")
}

// Spec 103, "The key": a handler step runs a process on the host, so it can
// be untrusted, and it runs as any untrusted step. Without isolation it fails
// with the reason isolation_required. With untrusted.isolation off it runs
// without the secrets and the DAGU_ variables.
func TestUntrustedHandler(t *testing.T) {
	t.Parallel()

	t.Run("without isolation", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.RunWithEnv(tokenEnv, "start", "untrusted_handler.yaml")
		result.ExpectNonZeroExitCode()
		out := result.Stdout() + result.Stderr()
		require.Contains(t, out, "isolation_required")
		assert.Contains(t, out, "build:done", "the step before the handler ran")
		assert.NotContains(t, out, "exit:done", "the untrusted handler did not start")
	})

	t.Run("isolation off", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.RunWithEnv(tokenEnv, "start", "--config", "untrusted_off_config.yaml", "untrusted_handler.yaml")
		result.ExpectExitCode(0)
		out := result.Stdout() + result.Stderr()
		require.Contains(t, out, "exit:done")
		require.Contains(t, out, "untrusted: isolation is off: the key untrusted.isolation is off")
		assert.NotContains(t, out, "exit:token")
		assert.NotContains(t, out, "exit:marker")
		assert.NotContains(t, out, "spec103-token-value")
	})
}

// Spec 103, "The restricted user": an invalid block untrusted stops the
// process at start. The error names the keys and the value.
func TestUntrustedConfigErrorsStopTheProcess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message []string
	}{
		{"untrusted_isolation_bad_config.yaml", []string{`"untrusted.isolation"`, `expected "on" or "off"`, `got "maybe"`}},
		{"untrusted_off_with_uid_config.yaml", []string{`"untrusted.isolation"`, `"untrusted.uid"`, `"untrusted.gid"`, "isolation cannot be off with a restricted user"}},
		{"untrusted_uid_only_config.yaml", []string{`"untrusted.gid" is required with "untrusted.uid"`}},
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

// Spec 103, "The restricted user": the block untrusted is read from the file
// only. The variable DAGU_UNTRUSTED stops the process at start, and the error
// never repeats its value.
func TestUntrustedVariableStopsTheProcess(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv([]string{"DAGU_UNTRUSTED=a-secret-value"}, "config")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("config: the environment variable DAGU_UNTRUSTED is not read: set the block untrusted in the configuration file")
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
