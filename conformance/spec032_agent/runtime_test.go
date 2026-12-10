// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec032_agent_test

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestAgentBasicDecisionLoopSucceeds proves the core decision loop actually
// runs end to end: the model selects a declared step's tool, observes its
// outcome, then settles the one open task with set_task_status, and the run
// concludes succeeded.
func TestAgentBasicDecisionLoopSucceeds(t *testing.T) {
	t.Parallel()

	llm := newFakeLLM(t, []scriptedTurn{
		{tool: "do_work", args: "{}"},
		{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "do_work ran")},
	})

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(llm.env(), "start", "runtime_basic.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("work.out", "run\n")
}

// TestAgentToolErrorsDoNotFailRun proves that a set_task_status call naming
// an unknown task is reported back as a tool error without failing the run,
// per "Naming an unknown task ... is reported back as a tool error and the
// loop continues; none of these fail the run."
func TestAgentToolErrorsDoNotFailRun(t *testing.T) {
	t.Parallel()

	llm := newFakeLLM(t, []scriptedTurn{
		{tool: "set_task_status", args: setTaskStatusArgs("no_such_task", "completed", "oops")},
		{tool: "do_work", args: "{}"},
		{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "do_work ran")},
	})

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(llm.env(), "start", "runtime_basic.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("work.out", "run\n")
}

// TestAgentUndeclaredArgumentIsToolError proves "An argument that names
// neither an offered parameter nor one the step supplies MUST be reported back
// as a tool error, and no child run starts." The second name would otherwise
// set the pinned TARGET. The loop goes on and the run succeeds, but the child
// never writes its file.
func TestAgentUndeclaredArgumentIsToolError(t *testing.T) {
	t.Parallel()

	llm := newFakeLLM(t, []scriptedTurn{
		{tool: "lookup", args: `{"QUERY":"orders","LD_PRELOAD":"/tmp/x.so"}`},
		{tool: "lookup", args: `{"TARGET=evil QUERY":"orders"}`},
		{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "lookup refused")},
	})

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(llm.env(), "start", "runtime_child_args.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectNoFile("child.out")
}

// TestAgentArgumentValuesStayLiteral proves "Each argument value MUST reach
// the child run as the literal value of its own parameter: it cannot add or
// change another parameter, and the parent run expands no variable or secret
// in it." QUERY ends in a backslash and names an env value of the agent run,
// TEXT spells another pair, and an argument for the pinned TARGET is dropped.
func TestAgentArgumentValuesStayLiteral(t *testing.T) {
	t.Parallel()

	llm := newFakeLLM(t, []scriptedTurn{
		{tool: "lookup", args: `{"QUERY":"${API_TOKEN} x\\","TEXT":" TARGET=evil ","TARGET":"evil"}`},
		{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "lookup ran")},
	})

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(llm.env(), "start", "runtime_child_args.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("child.out", `QUERY=${API_TOKEN} x\|TEXT= TARGET=evil |TARGET=prod`)
}

// TestAgentRepetitionLimitRefusesSixthAttempt proves "A single action may run
// at most 5 times per DAG run; beyond that, the request is refused as a tool
// error and the agent must choose differently." The model selects the same
// action 6 times in a row; only 5 real executions must land, the 6th must be
// refused without failing the run, and the run must still be able to
// complete afterward.
func TestAgentRepetitionLimitRefusesSixthAttempt(t *testing.T) {
	t.Parallel()

	turns := make([]scriptedTurn, 0, 7)
	for range 6 {
		turns = append(turns, scriptedTurn{tool: "do_work", args: "{}"})
	}
	turns = append(turns, scriptedTurn{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "enough attempts")})
	llm := newFakeLLM(t, turns)

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(llm.env(), "start", "runtime_basic.yaml")
	result.ExpectExitCode(0)
	// Exactly 5 real executions land; the 6th selection is refused as a tool
	// error rather than actually re-running the step a 6th time.
	dagu.ExpectFileContent("work.out", "run\nrun\nrun\nrun\nrun\n")
}

// TestAgentStallingFailsRun proves "A second consecutive reply without a
// tool call fails the run." The first no-tool-call reply is only a reminder;
// the second, consecutive one must fail the run outright, and the action
// must never have run.
func TestAgentStallingFailsRun(t *testing.T) {
	t.Parallel()

	llm := newFakeLLM(t, []scriptedTurn{
		{content: "Thinking about it..."},
		{content: "Still thinking..."},
	})

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(llm.env(), "start", "runtime_basic.yaml")
	result.ExpectNonZeroExitCode()
	dagu.ExpectNoFile("work.out")
}

// TestAgentPartiallySucceededWhenActionLeftFailed proves terminal-status
// derivation: "no task open and none failed, at least one action left
// failed -> partially succeeded." The agent runs an action that always
// fails, then settles the only task as completed anyway.
func TestAgentPartiallySucceededWhenActionLeftFailed(t *testing.T) {
	t.Parallel()

	llm := newFakeLLM(t, []scriptedTurn{
		{tool: "risky_action", args: "{}"},
		{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "accepted despite failure")},
	})

	dagu := harness.NewRunner(t)
	env := append(llm.env(), "DAGU_HOME="+filepath.Join(t.TempDir(), "dagu"))
	const runID = "spec032-partial"
	result := dagu.RunWithEnv(env, "start", "--run-id="+runID, "runtime_partial_failure.yaml")
	result.ExpectExitCode(0)

	status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "runtime_partial_failure.yaml")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Partially Succeeded")
}

// TestAgentAskUserSuspendsAndResumes proves the hardest-to-verify-by-
// inspection behavior in the spec: an ask_user action opens the agent's own
// synthesized human task (id "ask_user"), the run releases its process and
// reports waiting, completing that human task re-queues the same DAG run,
// and the agent resumes with its conversation and goal progress intact,
// receiving the answer as the next turn's observation.
func TestAgentAskUserSuspendsAndResumes(t *testing.T) {
	llm := newFakeLLM(t, []scriptedTurn{
		{tool: "ask_user", args: askUserArgs("Proceed with the work?")},
		{tool: "do_work", args: "{}"},
		{tool: "set_task_status", args: setTaskStatusArgs("finish", "completed", "user approved and work ran")},
	})

	dagu := harness.NewRunner(t)
	schedulerPort := harness.FreePort(t)
	env := append(llm.env(),
		"DAGU_HOME="+filepath.Join(t.TempDir(), "dagu"),
		"DAGU_SCHEDULER_PORT="+strconv.Itoa(schedulerPort),
	)
	const runID = "spec032-ask-user"

	scheduler := dagu.StartWithEnv(env, "scheduler", "--dags="+dagu.ProjectPath("."))
	select {
	case <-scheduler.Done():
		t.Fatalf("scheduler exited during startup: %s", scheduler.FailureOutput())
	case <-time.After(100 * time.Millisecond):
	}

	start := dagu.RunWithEnv(env, "start", "--run-id="+runID, "runtime_ask_user.yaml")
	start.ExpectExitCode(0)

	waitingStatus := dagu.WaitForStatus(env, runID, "runtime_ask_user.yaml", "Waiting")
	require.Contains(t, waitingStatus.Stdout(), "ask_user")
	require.Contains(t, waitingStatus.Stdout(), "Proceed with the work?")

	complete := dagu.RunWithEnv(env, "human-task", "complete",
		"--run-id="+runID, "--step=ask_user", "--input=answer=yes", "spec032_runtime_ask_user")
	complete.ExpectExitCode(0)

	dagu.WaitForStatus(env, runID, "runtime_ask_user.yaml", "Succeeded")
	harness.WaitForFileContent(t, dagu.ProjectPath("work.out"), "run\n")
}
