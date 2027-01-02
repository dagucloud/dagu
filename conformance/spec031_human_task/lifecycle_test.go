// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec031_human_task_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAcknowledgementCheckpointAndResume(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-ack"

	startWaiting(t, dagu, env, runID, "acknowledgement.yaml")
	status := dagu.WaitForStatus(env, runID, "acknowledgement.yaml", "Waiting")
	status.ExpectStdoutNotContains("form:")
	require.Contains(t, status.Stdout(), "maintenance_started")
	require.Contains(t, status.Stdout(), "Confirm that maintenance has started")

	result := complete(t, dagu, env, runID, "maintenance_started", "acknowledgement.yaml")
	result.ExpectExitCode(0)
	result.ExpectStdout("Completed human task maintenance_started; DAG-run queued for resume.\n")
	result.ExpectStderr("")

	dagu.WaitForStatus(env, runID, "acknowledgement.yaml", "Succeeded")
	harness.WaitForFileContent(t, dagu.ProjectPath("continued.txt"), "continued\n")

	repeat := complete(t, dagu, env, runID, "maintenance_started", "acknowledgement.yaml")
	repeat.ExpectExitCode(0)
	repeat.ExpectStdout("Human task maintenance_started was already completed.\n")
	repeat.ExpectStderr("")
}

// A stopped waiting run ends aborted without running the steps after its
// task, rejects completion, and opens the task again when retried.
func TestStopEndsWaitingRunAborted(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-stop"
	const file = "acknowledgement.yaml"

	startWaiting(t, dagu, env, runID, file)
	dagu.RunWithEnv(env, "stop", "--run-id="+runID, file).ExpectExitCode(0)

	status := dagu.WaitForStatus(env, runID, file, "Aborted")
	require.Regexp(t, `(?m)maintenance_started .*\[aborted\]`, status.Stdout())
	_, err := os.Stat(dagu.ProjectPath("continued.txt"))
	require.True(t, os.IsNotExist(err), "the step after the task ran: %v", err)

	result := complete(t, dagu, env, runID, "maintenance_started", file)
	assertCompletionError(t, result, runID, "not waiting")

	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, fixtureDAGName(file))
	retry.ExpectExitCode(0)
	status = dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Regexp(t, `(?m)maintenance_started .*\[waiting\]`, status.Stdout())
}

// Stage the two persisted publication boundaries with the scheduler stopped,
// then use fresh CLI and scheduler processes to observe recovery end to end.
func TestInterruptedResumeAdmission(t *testing.T) {
	for _, phase := range []string{"before item", "after item"} {
		t.Run(phase, func(t *testing.T) {
			dagu := harness.NewRunner(t)
			env := sharedEnv(t)
			const runID, fixture = "spec031-admission", "admission_recovery.yaml"
			scheduler := startWaitingWithScheduler(t, dagu, env, runID, fixture)
			scheduler.Stop()
			completed := complete(t, dagu, env, runID, "review", fixture)
			completed.ExpectExitCode(0)
			completed.ExpectStdout("Completed human task review; DAG-run queued for resume.\n")
			home := strings.TrimPrefix(env[0], "DAGU_HOME=")
			repository := testutil.NewFileDAGRunRepository(filepath.Join(home, "data", "namespaces", "default", "runs"), persis.DAGRunRepositoryOptions{})
			queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(home, "data", "namespaces", "default", "state", "queue")))
			ref := ir.NewDAGRunRef(fixtureDAGName(fixture), runID)
			attempt, err := repository.FindAttempt(t.Context(), ref)
			require.NoError(t, err)
			status, err := attempt.ReadStatus(t.Context())
			require.NoError(t, err)
			require.NotNil(t, status.ResumeAdmission)
			require.False(t, status.ResumeAdmission.Admitted)
			if phase == "before item" {
				_, err = queueStore.DequeueByDAGRunID(t.Context(), ref.Name, ref)
				require.NoError(t, err)
			} else {
				// Simulate stopping after item creation before updating the queue index.
				require.NoError(t, file.NewCollection(filepath.Join(home, "data", "queue")).Delete(t.Context(), ref.Name+"/.queue-index"))
			}
			dagu.ExpectNoFile("resumed.txt")
			repeated := complete(t, dagu, env, runID, "review", fixture)
			repeated.ExpectExitCode(0)
			repeated.ExpectStderr("")
			if phase == "before item" {
				repeated.ExpectStdout("Human task review was already completed; DAG-run queued for resume.\n")
			} else {
				repeated.ExpectStdout("Human task review was already completed.\n")
			}
			count, err := queueStore.Len(t.Context(), ref.Name)
			require.NoError(t, err)
			require.Equal(t, 1, count)
			unpublished, err := queue.ResumeAdmissionUnpublished(t.Context(), queueStore, nil, status)
			require.NoError(t, err)
			require.False(t, unpublished, "recovery must leave the item both present and indexed before scheduler startup")

			scheduler = startScheduler(dagu, env)
			dagu.WaitForStatus(env, runID, fixture, "Succeeded")
			harness.WaitForFileContent(t, dagu.ProjectPath("resumed.txt"), "resumed\n")
			repeated = complete(t, dagu, env, runID, "review", fixture)
			repeated.ExpectExitCode(0)
			repeated.ExpectStdout("Human task review was already completed.\n")
			scheduler.Stop()
			require.Equal(t, "resumed\n", readFileContent(t, dagu.ProjectPath("resumed.txt")))
		})
	}
}

// A partial foreach can leave an independent human checkpoint waiting while
// completion resumes the newly eligible branch without reopening that gate.
func TestPartialCheckpointResume(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-partial-foreach"
	const file = "partial_foreach_checkpoint.yaml"

	startWaiting(t, dagu, env, runID, file)
	status := dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Contains(t, status.Stdout(), "partial")

	completed := complete(t, dagu, env, runID, "review", file)
	completed.ExpectExitCode(0)
	completed.ExpectStdout("Completed human task review; DAG-run queued for resume.\n")
	completed.ExpectStderr("")
	harness.WaitForFileContent(t, dagu.ProjectPath("resumed.txt"), "resumed\n")
	status = dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Contains(t, status.Stdout(), "other")

	completed = complete(t, dagu, env, runID, "other", file)
	completed.ExpectExitCode(0)
	completed.ExpectStdout("Completed human task other; DAG-run queued for resume.\n")
	completed.ExpectStderr("")
	status = dagu.WaitForStatus(env, runID, file, "Partially Succeeded")
	require.Regexp(t, `(?m)other .*\[succeeded\]`, status.Stdout())
	require.Equal(t, "run\n", readFileContent(t, dagu.ProjectPath("foreach-a.out")))
	require.Equal(t, "run\n", readFileContent(t, dagu.ProjectPath("foreach-b.out")))
	harness.WaitForFileContent(t, dagu.ProjectPath("finished.txt"), "finished\n")

	retry := dagu.RunWithEnv(env, "retry", "--run-id="+runID, fixtureDAGName(file))
	retry.ExpectExitCode(0)
	status = dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Contains(t, status.Stdout(), "review")
	require.Equal(t, "run\nrun\n", readFileContent(t, dagu.ProjectPath("foreach-a.out")))
	require.Equal(t, "run\nrun\n", readFileContent(t, dagu.ProjectPath("foreach-b.out")))
	require.Regexp(t, `(?m)other .*\[succeeded\]`, status.Stdout())
}

func readFileContent(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- the caller supplies a test-project path.
	require.NoError(t, err)
	return string(data)
}

func TestTypedFormDefaultsAndOutputs(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-form"

	startWaiting(t, dagu, env, runID, "typed_form.yaml")
	status := dagu.WaitForStatus(env, runID, "typed_form.yaml", "Waiting")
	require.Contains(t, status.Stdout(), "release_review")
	require.Contains(t, status.Stdout(), "Choose the release target")
	normalizedStatus := collapseStatusLines(status.Stdout())
	require.Contains(t, normalizedStatus, `{"type":"object"`)
	require.Contains(t, normalizedStatus, `"additionalProperties":false`)
	require.Contains(t, normalizedStatus, `"title":"Release review"`)
	require.Contains(t, normalizedStatus, `"environment":{"type":"string","title":"Environment","enum":["staging","production"]}`)
	require.Contains(t, normalizedStatus, `"notify":{"type":"boolean","default":true}`)
	require.Contains(t, normalizedStatus, `"replicas":{"type":"integer","default":2,"minimum":1}`)

	result := complete(t, dagu, env, runID, "release_review", "typed_form.yaml", "--input=environment=production")
	result.ExpectExitCode(0)
	result.ExpectStdout("Completed human task release_review; DAG-run queued for resume.\n")
	result.ExpectStderr("")

	dagu.WaitForStatus(env, runID, "typed_form.yaml", "Succeeded")
	harness.WaitForFileContent(t, dagu.ProjectPath("release.txt"), "production,2,true\n")

	repeat := complete(t, dagu, env, runID, "release_review", "typed_form.yaml", "--inputs-json", `{"notify":true,"environment":"production","replicas":2}`)
	repeat.ExpectExitCode(0)
	repeat.ExpectStdout("Human task release_review was already completed.\n")
	repeat.ExpectStderr("")
}

func TestMultipleAndSequentialCheckpoints(t *testing.T) {
	t.Parallel()
	t.Run("independent ordinary branch", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "spec031-independent"

		startWaiting(t, dagu, env, runID, "independent_branch.yaml")
		harness.WaitForFileContent(t, dagu.ProjectPath("independent.txt"), "independent\n")
		dagu.ExpectNoFile("resumed.txt")

		result := complete(t, dagu, env, runID, "review", "independent_branch.yaml")
		result.ExpectExitCode(0)
		result.ExpectStdout("Completed human task review; DAG-run queued for resume.\n")
		result.ExpectStderr("")
		dagu.WaitForStatus(env, runID, "independent_branch.yaml", "Succeeded")
		harness.WaitForFileContent(t, dagu.ProjectPath("resumed.txt"), "resumed\n")
	})

	t.Run("independent tasks", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "spec031-multiple"

		startWaiting(t, dagu, env, runID, "multiple_waiting.yaml")
		first := complete(t, dagu, env, runID, "review_a", "multiple_waiting.yaml")
		first.ExpectExitCode(0)
		first.ExpectStdout("Completed human task review_a; DAG-run remains waiting.\n")
		first.ExpectStderr("")
		dagu.ExpectNoFile("deployed.txt")

		second := complete(t, dagu, env, runID, "review_b", "multiple_waiting.yaml")
		second.ExpectExitCode(0)
		second.ExpectStdout("Completed human task review_b; DAG-run queued for resume.\n")
		second.ExpectStderr("")
		dagu.WaitForStatus(env, runID, "multiple_waiting.yaml", "Succeeded")
		harness.WaitForFileContent(t, dagu.ProjectPath("deployed.txt"), "deployed\n")
	})

	t.Run("independent task branches", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "spec031-independent-tasks"

		startWaiting(t, dagu, env, runID, "independent_waiting.yaml")
		first := complete(t, dagu, env, runID, "review_a", "independent_waiting.yaml")
		first.ExpectExitCode(0)
		first.ExpectStdout("Completed human task review_a; DAG-run queued for resume.\n")
		first.ExpectStderr("")
		harness.WaitForFileContent(t, dagu.ProjectPath("after_a.txt"), "after_a\n")
		// review_b renders as waiting while the resumed attempt runs; the
		// wait matches the run's result line.
		status := dagu.WaitForStatus(env, runID, "independent_waiting.yaml", "Waiting")
		require.Contains(t, status.Stdout(), "Confirm B in "+runID)
		dagu.ExpectNoFile("finished.txt")

		second := complete(t, dagu, env, runID, "review_b", "independent_waiting.yaml")
		second.ExpectExitCode(0)
		second.ExpectStdout("Completed human task review_b; DAG-run queued for resume.\n")
		second.ExpectStderr("")
		dagu.WaitForStatus(env, runID, "independent_waiting.yaml", "Succeeded")
		harness.WaitForFileContent(t, dagu.ProjectPath("finished.txt"), "finished\n")
	})

	t.Run("sequential tasks", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "spec031-sequential"

		startWaiting(t, dagu, env, runID, "sequential_waiting.yaml")
		first := complete(t, dagu, env, runID, "first_review", "sequential_waiting.yaml")
		first.ExpectExitCode(0)
		first.ExpectStdout("Completed human task first_review; DAG-run queued for resume.\n")
		first.ExpectStderr("")
		status := dagu.WaitForStatus(env, runID, "sequential_waiting.yaml", "Waiting")
		require.Contains(t, status.Stdout(), "second_review")
		harness.WaitForFileContent(t, dagu.ProjectPath("between.txt"), "between\n")

		second := complete(t, dagu, env, runID, "second_review", "sequential_waiting.yaml")
		second.ExpectExitCode(0)
		second.ExpectStdout("Completed human task second_review; DAG-run queued for resume.\n")
		second.ExpectStderr("")
		dagu.WaitForStatus(env, runID, "sequential_waiting.yaml", "Succeeded")
		harness.WaitForFileContent(t, dagu.ProjectPath("finished.txt"), "finished\n")
	})
}

func TestStoredPromptFormAndDAGSnapshot(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-snapshot"

	startWaiting(t, dagu, env, runID, "prompt_snapshot.yaml")
	status := dagu.WaitForStatus(env, runID, "prompt_snapshot.yaml", "Waiting")
	require.Contains(t, status.Stdout(), "Review release for production as operator in "+runID)
	require.Contains(t, status.Stdout(), `${REVIEWER}`)
	require.Contains(t, status.Stdout(), `${params.target}`)

	changed, err := os.ReadFile(dagu.ProjectPath("prompt_snapshot_changed.yaml")) // #nosec G304 -- fixed test fixture path.
	require.NoError(t, err)
	dagu.WriteFile("prompt_snapshot.yaml", string(changed))

	stored := dagu.WaitForStatus(env, runID, "prompt_snapshot.yaml", "Waiting")
	require.Contains(t, stored.Stdout(), "Review release for production as operator in "+runID)
	require.NotContains(t, stored.Stdout(), "This prompt must not replace")
	require.NoError(t, os.Remove(dagu.ProjectPath("prompt_snapshot.yaml")))

	result := complete(t, dagu, env, runID, "review", "prompt_snapshot.yaml", "--input=environment=production")
	result.ExpectExitCode(0)
	result.ExpectStdout("Completed human task review; DAG-run queued for resume.\n")
	result.ExpectStderr("")
	dagu.WaitForStatus(env, runID, "spec031_prompt_snapshot", "Succeeded")
	harness.WaitForFileContent(t, dagu.ProjectPath("snapshot.txt"), "production\n")
}

func TestAdditionalPropertiesDoNotCreateOutputs(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-additional"

	startWaiting(t, dagu, env, runID, "additional_properties.yaml")
	input := `{"metadata":{"team":"platform","flags":[true,null]},"environment":"staging"}`
	result := complete(t, dagu, env, runID, "collect", "additional_properties.yaml", "--inputs-json", input)
	result.ExpectExitCode(0)
	result.ExpectStdout("Completed human task collect; DAG-run queued for resume.\n")
	result.ExpectStderr("")
	dagu.WaitForStatus(env, runID, "additional_properties.yaml", "Succeeded")
	harness.WaitForFileContent(t, dagu.ProjectPath("additional.txt"), "staging\n")

	repeat := complete(t, dagu, env, runID, "collect", "additional_properties.yaml", "--inputs-json", `{"environment":"staging","metadata":{"flags":[true,null],"team":"platform"}}`)
	repeat.ExpectExitCode(0)
	repeat.ExpectStdout("Human task collect was already completed.\n")
	repeat.ExpectStderr("")
}

func TestConcurrentCompletion(t *testing.T) {
	t.Parallel()
	t.Run("same canonical input", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "spec031-concurrent-same"
		scheduler := startWaitingWithScheduler(t, dagu, env, runID, "concurrent.yaml")
		defer scheduler.Stop()

		results := runConcurrentCompletions(t, dagu, env, runID, "blue", "blue")
		for _, result := range results {
			assert.Equal(t, 0, result.ExitCode(), "stdout:\n%s\nstderr:\n%s", result.Stdout(), result.Stderr())
			assert.Empty(t, result.Stderr())
		}
		dagu.WaitForStatus(env, runID, "concurrent.yaml", "Succeeded")
		harness.WaitForFileContent(t, dagu.ProjectPath("concurrent.txt"), "blue\n")
	})

	t.Run("different canonical input", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		env := sharedEnv(t)
		const runID = "spec031-concurrent-different"
		scheduler := startWaitingWithScheduler(t, dagu, env, runID, "concurrent.yaml")
		defer scheduler.Stop()

		results := runConcurrentCompletions(t, dagu, env, runID, "blue", "green")
		successes := 0
		failures := 0
		for _, result := range results {
			if result.ExitCode() == 0 {
				successes++
				assert.Empty(t, result.Stderr())
				continue
			}
			failures++
			assert.Empty(t, result.Stdout())
			assert.Contains(t, result.Stderr(), "different input")
		}
		assert.Equal(t, 1, successes)
		assert.Equal(t, 1, failures)
		dagu.WaitForStatus(env, runID, "concurrent.yaml", "Succeeded")
	})
}

func TestPreconditionSkipAndDryRun(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)

	start := dagu.RunWithEnv(env, "start", "--run-id=spec031-skipped", "precondition_skipped.yaml")
	start.ExpectExitCode(0)
	dagu.WaitForStatus(env, "spec031-skipped", "precondition_skipped.yaml", "Succeeded")
	dagu.ExpectNoFile("precondition.txt")
	rejected := complete(t, dagu, env, "spec031-skipped", "skipped_review", "precondition_skipped.yaml")
	rejected.ExpectNonZeroExitCode()
	rejected.ExpectStdout("")
	rejected.ExpectStderrContains("spec031-skipped", "not waiting")
	rejected.ExpectStderrNotContains("Usage:")

	dry := dagu.RunWithEnv(env, "dry", "prompt_snapshot.yaml")
	dry.ExpectExitCode(0)
	dagu.ExpectNoFile("snapshot.txt")
}

// A push-back re-runs the rewind target with the feedback, reopens the task
// at the next iteration, rejects a request made for the earlier review, and
// lets completion finish the run once.
func TestPushBackReviewLoop(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-review"
	const file = "push_back.yaml"

	startWaiting(t, dagu, env, runID, file)
	harness.WaitForFileContent(t, dagu.ProjectPath("attempts.txt"), ":\n")
	status := dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Contains(t, status.Stdout(), "push back: rewind to implement")
	require.Contains(t, collapseStatusLines(status.Stdout()), `"feedback":{"type":"string"}`)
	status.ExpectStdoutNotContains("push-back iteration")

	result := pushBack(t, dagu, env, runID, "review", file, "--input=feedback=add-tests", "--expected-iteration=0")
	result.ExpectExitCode(0)
	result.ExpectStdout("Pushed back human task review to implement; DAG-run queued for resume.\n")
	result.ExpectStderr("")

	harness.WaitForFileContent(t, dagu.ProjectPath("attempts.txt"), ":\n1:add-tests\n")
	// The resumed attempt wrote the second line, so the next waiting checkpoint
	// is the reopened review. The review line can show the iteration while that
	// attempt is still finalizing, so wait for the run itself to be waiting.
	status = dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Contains(t, status.Stdout(), "push-back iteration: 1")
	dagu.ExpectNoFile("published.txt")

	stale := pushBack(t, dagu, env, runID, "review", file, "--input=feedback=again", "--expected-iteration=0")
	stale.ExpectNonZeroExitCode()
	stale.ExpectStdout("")
	stale.ExpectStderrContains("review", "iteration 1")

	done := complete(t, dagu, env, runID, "review", file)
	done.ExpectExitCode(0)
	done.ExpectStdout("Completed human task review; DAG-run queued for resume.\n")
	done.ExpectStderr("")

	dagu.WaitForStatus(env, runID, file, "Succeeded")
	harness.WaitForFileContent(t, dagu.ProjectPath("published.txt"), "published\n")
	harness.WaitForFileContent(t, dagu.ProjectPath("attempts.txt"), ":\n1:add-tests\n")
}

// Push-back feedback asks a step to revise its earlier work, so a harness step
// that first runs after the push-back keeps its own prompt unchanged.
func TestPushBackFeedbackSkipsPromptOfHarnessStepThatNeverRan(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-harness-first-run"
	const file = "push_back_harness.yaml"

	dagu.WriteExecutable("record_prompt.sh", "#!/bin/sh\nprintf '%s\\n---\\n' \"$1\" >> prompts.txt\n")
	startWaiting(t, dagu, env, runID, file)
	dagu.WaitForStatus(env, runID, file, "Waiting")

	pushBack(t, dagu, env, runID, "review", file, "--input=feedback=add-tests").ExpectExitCode(0)
	status := dagu.WaitForStatus(env, runID, file, "Waiting")
	require.Contains(t, status.Stdout(), "push-back iteration: 1")

	complete(t, dagu, env, runID, "review", file).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, file, "Succeeded")

	prompts, err := os.ReadFile(dagu.ProjectPath("prompts.txt"))
	require.NoError(t, err)
	calls := strings.Split(strings.TrimSuffix(string(prompts), "---\n"), "---\n")
	require.Len(t, calls, 3)
	require.Equal(t, "implement the change\n", calls[0])
	require.Contains(t, calls[1], "implement the change")
	require.Contains(t, calls[1], "feedback: add-tests")
	require.Equal(t, "publish the change\n", calls[2])
}

// An agent.run step that runs again after a push-back gets its earlier output
// and the feedback in its prompt.
func TestPushBackTellsAgentItsEarlierOutput(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-agent-push-back"
	const file = "push_back_agent.yaml"

	dagu.WriteExecutable("record_prompt.sh", "#!/bin/sh\nprintf '%s\\n---\\n' \"$1\" >> prompts.txt\necho first draft\n")
	startWaiting(t, dagu, env, runID, file)
	dagu.WaitForStatus(env, runID, file, "Waiting")

	pushBack(t, dagu, env, runID, "review", file, "--input=feedback=add-tests").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, file, "Waiting")

	harness.WaitForFileContent(t, dagu.ProjectPath("prompts.txt"), "implement the change\n---\n"+
		"implement the change\n\n## Push-back Context\n\nPush-back iteration: 1\n"+
		"Previous output:\n```\nfirst draft\n```\n\n"+
		"Reviewer feedback:\n```\n- feedback: add-tests\n```\n---\n")
}

func collapseStatusLines(stdout string) string {
	var result strings.Builder
	for line := range strings.SplitSeq(stdout, "\n") {
		if index := strings.Index(line, "│     "); index >= 0 {
			line = line[index+len("│     "):]
		}
		result.WriteString(strings.TrimSpace(line))
	}
	return result.String()
}

func runConcurrentCompletions(
	t *testing.T,
	dagu *harness.Runner,
	env []string,
	runID string,
	first string,
	second string,
) []*harness.Result {
	t.Helper()
	values := []string{first, second}
	results := make([]*harness.Result, len(values))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for index, value := range values {
		wg.Go(func() {
			<-start
			results[index] = complete(t, dagu, env, runID, "choose", "concurrent.yaml", "--input=lane="+value)
		})
	}
	close(start)
	wg.Wait()
	return results
}

func TestArtifactReferencesResolveWhenTaskOpens(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-artifacts"

	startWaiting(t, dagu, env, runID, "artifact_snapshot.yaml")
	status := dagu.WaitForStatus(env, runID, "artifact_snapshot.yaml", "Waiting")
	require.Contains(t, status.Stdout(), "reports/production/summary.txt")
	require.Contains(t, status.Stdout(), "reports/release.diff")
	require.NotContains(t, status.Stdout(), "${params.target}")

	// The run writes none of the referenced artifacts, and completion must not
	// care.
	result := complete(t, dagu, env, runID, "review", "artifact_snapshot.yaml")
	result.ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "artifact_snapshot.yaml", "Succeeded")
}

func TestArtifactReferenceEscapingArtifactDirFailsWithoutOpening(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	const runID = "spec031-artifact-escape"

	start := dagu.RunWithEnv(env, "start", "--run-id="+runID,
		"--params=target=../../secret", "artifact_escape.yaml")
	start.ExpectNonZeroExitCode()
	start.ExpectStderrContains("human task artifacts", "parent directory segments")

	status := dagu.WaitForStatus(env, runID, "artifact_escape.yaml", "Failed")
	require.NotContains(t, status.Stdout(), "Waiting")
}
