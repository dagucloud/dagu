// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cli_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestRetryReexecutesStep proves the basic contract: retrying a previously
// executed run with the same run ID actually re-runs the step, not just
// re-reports the old status. The step appends a marker each time it runs, so
// two attempts leave two marker lines.
func TestRetryReexecutesStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "cli-retry-run"

	first := dagu.RunWithEnv(env, "start", "--run-id="+runID, "failing.yaml")
	first.ExpectNonZeroExitCode()
	dagu.ExpectFileContent("attempts.out", "attempt\n")

	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "failing")
	retry.ExpectNonZeroExitCode()
	dagu.ExpectFileContent("attempts.out", "attempt\nattempt\n")
}

// TestRetryPartialForeach proves retry recovers a partial foreach and keeps
// unrelated successful work complete.
func TestRetryPartialForeach(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "cli-retry-partial-foreach"

	first := dagu.RunWithEnv(env, "start", "--run-id="+runID, "retry_partial_foreach.yaml")
	first.ExpectExitCode(0)
	status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_partial_foreach")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Result: Partially Succeeded")
	dagu.ExpectFileContent("foreach-a.out", "run\n")
	dagu.ExpectFileContent("foreach-b.out", "run\n")
	dagu.ExpectFileContent("independent.out", "independent\n")
	dagu.ExpectFileContent("foreach-downstream.out", "downstream\n")

	dagu.WriteFile("allow-b.txt", "")
	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "retry_partial_foreach")
	retry.ExpectExitCode(0)
	status = dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_partial_foreach")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Result: Succeeded")
	dagu.ExpectFileContent("foreach-a.out", "run\nrun\n")
	dagu.ExpectFileContent("foreach-b.out", "run\nrun\n")
	dagu.ExpectFileContent("independent.out", "independent\n")
	dagu.ExpectFileContent("foreach-downstream.out", "downstream\ndownstream\n")
}

// TestRetryPartialParallel proves retry recovers a partial child DAG and keeps
// unrelated successful work complete.
func TestRetryPartialParallel(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "cli-retry-partial-parallel"

	first := dagu.RunWithEnv(env, "start", "--run-id="+runID, "retry_partial_parallel.yaml")
	first.ExpectExitCode(0)
	status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_partial_parallel")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Result: Partially Succeeded")
	dagu.ExpectFileContent("parallel-child-runs.out", "child\n")
	dagu.ExpectFileContent("parallel-stable-runs.out", "stable\n")
	dagu.ExpectFileContent("independent.out", "independent\n")
	dagu.ExpectFileContent("parallel-downstream.out", "downstream\n")

	dagu.WriteFile("allow-child", "")
	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "retry_partial_parallel")
	retry.ExpectExitCode(0)
	status = dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_partial_parallel")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Result: Succeeded")
	dagu.ExpectFileContent("parallel-child-runs.out", "child\nchild\n")
	dagu.ExpectFileContent("parallel-stable-runs.out", "stable\n")
	dagu.ExpectFileContent("independent.out", "independent\n")
	dagu.ExpectFileContent("parallel-downstream.out", "downstream\ndownstream\n")
}

// TestRetryStepFlagReexecutesOnlyThatStep proves --step scopes the retry to
// one step: an earlier, already-succeeded step must not re-run.
func TestRetryStepFlagReexecutesOnlyThatStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "cli-retry-step"

	first := dagu.RunWithEnv(env, "start", "--run-id="+runID, "multi_step_failing.yaml")
	first.ExpectNonZeroExitCode()
	dagu.ExpectFileContent("steps.out", "first\nsecond\n")

	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "--step=second", "multi_step_failing")
	retry.ExpectNonZeroExitCode()
	dagu.ExpectFileContent("steps.out", "first\nsecond\nsecond\n")
}

// TestRetryStepKeepsOtherFailure proves a step that --step leaves failed still
// decides how the run ends: the run fails, or is partially successful when the
// step's continue_on covers the failure.
func TestRetryStepKeepsOtherFailure(t *testing.T) {
	t.Parallel()

	t.Run("not covered", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "cli-retry-step-kept"

		dagu.RunWithEnv(env, "start", "--run-id="+runID, "retry_step_kept_failure.yaml").ExpectNonZeroExitCode()
		dagu.WriteFile("allow-flaky", "")
		dagu.RunWithEnv(env, "retry", "--run-id="+runID, "--step=flaky", "retry_step_kept_failure").ExpectNonZeroExitCode()

		status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_step_kept_failure")
		require.Contains(t, status.Stdout(), "Result: Failed")
		dagu.ExpectFileContent("kept-handlers.out", "failure bad,flaky\nfailure bad\n")
	})

	t.Run("covered", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "cli-retry-step-covered"

		dagu.RunWithEnv(env, "start", "--run-id="+runID, "retry_step_covered_failure.yaml").ExpectNonZeroExitCode()
		dagu.WriteFile("allow-flaky", "")
		dagu.RunWithEnv(env, "retry", "--run-id="+runID, "--step=flaky", "retry_step_covered_failure").ExpectExitCode(0)

		status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_step_covered_failure")
		require.Contains(t, status.Stdout(), "Result: Partially Succeeded")
		dagu.ExpectFileContent("covered-handlers.out", "failure bad,flaky\nsuccess\n")
	})
}

// TestRetryStepLeavesLaterSteps proves a run does not succeed when --step
// leaves steps that never ran: it ends aborted, and says which steps are left
// and how to run them. A retry of the whole run then runs only those.
func TestRetryStepLeavesLaterSteps(t *testing.T) {
	t.Parallel()

	start := func(t *testing.T, runID string) (*harness.Runner, []string) {
		t.Helper()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		dagu.RunWithEnv(env, "start", "--run-id="+runID, "retry_step_chain.yaml").ExpectNonZeroExitCode()
		dagu.WriteFile("allow-b", "")
		return dagu, env
	}

	t.Run("step only", func(t *testing.T) {
		t.Parallel()
		const runID = "cli-retry-step-unrun"
		dagu, env := start(t, runID)

		retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "--step=b", "retry_step_chain")
		retry.ExpectNonZeroExitCode()
		retry.ExpectStderrContains("steps not completed: c;")
		retry.ExpectStderrContains("--downstream")

		status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "retry_step_chain")
		require.Contains(t, status.Stdout(), "Result: Aborted")
		require.Contains(t, status.Stdout(), "steps not completed: c;")
		dagu.ExpectFileContent("chain-steps.out", "a\nb\n")
		dagu.ExpectFileContent("chain-handlers.out", "failure\nabort\n")

		dagu.RunWithEnv(env, "retry", "--run-id="+runID, "retry_step_chain").ExpectExitCode(0)
		dagu.ExpectFileContent("chain-steps.out", "a\nb\nc\n")
		dagu.ExpectFileContent("chain-handlers.out", "failure\nabort\nsuccess\n")
	})

	t.Run("downstream", func(t *testing.T) {
		t.Parallel()
		const runID = "cli-retry-step-downstream"
		dagu, env := start(t, runID)

		dagu.RunWithEnv(env, "retry", "--run-id="+runID, "--step=b", "--downstream", "retry_step_chain").ExpectExitCode(0)
		dagu.ExpectFileContent("chain-steps.out", "a\nb\nc\n")
		dagu.ExpectFileContent("chain-handlers.out", "failure\nsuccess\n")
	})
}

// TestRetryReplacesStdoutArtifact proves a stdout artifact holds the output of
// the latest attempt, not the output of every attempt of the run.
func TestRetryReplacesStdoutArtifact(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "cli-retry-artifact"
	const artifact = "artifacts/*/*/*/*_artifact_retry_*/report.txt"

	first := dagu.RunWithEnv(env, "start", "--run-id="+runID, "artifact_retry.yaml")
	first.ExpectNonZeroExitCode()
	dagu.ExpectGlobFileContent(artifact, "line\n")

	dagu.WriteFile("ok", "")
	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "artifact_retry")
	retry.ExpectExitCode(0)
	dagu.ExpectGlobFileContent(artifact, "line\n")
}

func TestRetryDownstreamRequiresStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "cli-retry-downstream"

	first := dagu.RunWithEnv(env, "start", "--run-id="+runID, "failing.yaml")
	first.ExpectNonZeroExitCode()

	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, "--downstream", "failing")
	retry.ExpectNonZeroExitCode()
	retry.ExpectStderrContains("--downstream requires --step")
}

func TestRetryMissingRunIDFails(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)

	result := dagu.RunWithEnv(env, "retry", "failing")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("run-id")
}
