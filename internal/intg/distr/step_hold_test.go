// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/rerun"
	dagruntime "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run on a worker takes a hold and a release while a step of it runs. It waits at
// the held step without a process, and the release continues it on a worker.
func TestHoldStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600)) }
	defer touch("go")
	f := newTestFixture(t, fmt.Sprintf(`
type: graph
worker_selector:
  type: test-worker
steps:
  - id: build
    run: touch %[1]s/started; while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: build
    run: echo deploy >> %[1]s/runs
  - id: report
    depends: build
    run: echo report >> %[1]s/runs
`, test.PosixQuote(dir)), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled())
	defer f.cleanup()
	ran := func() []string {
		data, err := os.ReadFile(filepath.Join(dir, "runs"))
		require.NoError(t, err)
		return strings.Fields(string(data))
	}

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(60 * time.Second)
	run := f.waitForStatus(ir.Running, 20*time.Second)
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "started"))
		return err == nil
	}, distrTestTimeout(20*time.Second), 50*time.Millisecond)

	f.runStepCommand(cmd.Hold(), run.DAGRunID, "deploy")
	f.runStepCommand(cmd.Hold(), run.DAGRunID, "report")
	f.runStepCommand(cmd.Release(), run.DAGRunID, "report")
	stored, err := f.latestStoredStatus()
	require.NoError(t, err)
	require.Equal(t, ir.Running, stored.Status)
	require.NotNil(t, stored.Nodes[1].Hold)
	require.Nil(t, stored.Nodes[2].Hold)

	touch("go")
	waiting := f.waitForStatus(ir.Waiting, 20*time.Second)
	require.Equal(t, ir.NodeOnHold, waiting.Nodes[1].Status)
	require.Equal(t, []string{"report"}, ran())

	f.runStepCommand(cmd.Release(), run.DAGRunID, "deploy")
	ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
	f.assertWorkerID(ended, "worker-1")
	require.Nil(t, ended.Nodes[1].Hold)
	require.Equal(t, []string{"report", "deploy"}, ran())
}

// runStepCommand runs a command of the CLI for a step of the run runID.
func (f *testFixture) runStepCommand(command *cobra.Command, runID, step string, args ...string) {
	f.t.Helper()
	root := &cobra.Command{Use: "root"}
	root.AddCommand(command)
	args = append([]string{command.Name(), "--run-id=" + runID, "--step=" + step}, args...)
	root.SetArgs(test.WithConfigFlag(append(args, f.dagWrapper.Name), f.coord.Config))
	f.requireTaken(root.ExecuteContext(f.coord.Context))
}

// requireTaken fails the test when a change of a run was refused. A run on a busy host
// can take longer to answer than its sender waits, and the tests wait for the effect.
func (f *testFixture) requireTaken(err error) {
	f.t.Helper()
	if !errors.Is(err, chatstep.ErrPending) && !errors.Is(err, rerun.ErrPending) {
		require.NoError(f.t, err)
	}
}

// A run on a worker takes a retry of a failed step, another result for one, a push
// back, a completed human task, a chat message, and the end of a chat while a step of it
// runs. The steps that these let start run beside that one, and the log of the retried
// step keeps both executions. The retry of a call step gives its child run a new attempt,
// and the push back starts a new child run.
func TestChangeStepsOfRunningRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600)) }
	defer touch("go")
	f := newTestFixture(t, fmt.Sprintf(`
type: graph
worker_selector:
  type: test-worker
env:
  - PATH=%[2]s:${PATH}
  - CLAUDE_CONFIG_DIR=%[3]s
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: migrate
    run: echo migrate; test -f %[1]s/fixed
  - id: notify
    depends: migrate
    run: touch %[1]s/notified
  - id: fetch
    run: exit 1
  - id: load
    depends: fetch
    run: echo "${steps.fetch.outputs.version}" > %[1]s/loaded
  - id: call
    action: dag.run
    with:
      dag: child
  - id: review
    depends: call
    action: human.task
    with:
      prompt: Review the change
      push_back:
        rewind_to: call
  - id: publish
    depends: review
    run: touch %[1]s/published
  - id: plan
    action: harness.run
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true
  - id: deploy
    depends: plan
    run: touch %[1]s/deployed
---
name: child
steps:
  - id: test
    run: test -f %[1]s/fixed
`, test.PosixQuote(dir), buildFakeClaude(t), t.TempDir()), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled(), withLogPersistence())
	defer f.cleanup()

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(60 * time.Second)
	run := f.waitForStatus(ir.Running, 20*time.Second)
	// waitForSteps returns the running run once its steps have these statuses.
	waitForSteps := func(want map[string]ir.NodeStatus) (stored ir.DAGRunStatus) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			var err error
			stored, err = f.latestStoredStatus()
			require.NoError(c, err)
			require.Equal(c, ir.Running, stored.Status)
			for step, status := range want {
				node, err := stored.NodeByName(step)
				require.NoError(c, err)
				require.Equal(c, status, node.Status, step)
			}
		}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
		return stored
	}
	// attemptOfChild returns the attempt of the child run that ended with status.
	attemptOfChild := func(stored ir.DAGRunStatus, status ir.Status) string {
		t.Helper()
		child := readDistributedSubAttemptStatus(t, f, run.DAGRun(), requireNodeByID(t, stored, "call").SubRuns[0].DAGRunID)
		require.Equal(t, status, child.Status)
		return child.AttemptID
	}
	stored := waitForSteps(map[string]ir.NodeStatus{"migrate": ir.NodeFailed, "fetch": ir.NodeFailed, "call": ir.NodeFailed, "plan": ir.NodeWaiting})
	failed := attemptOfChild(stored, ir.Failed)

	touch("fixed")
	f.runStepCommand(cmd.Retry(), run.DAGRunID, "migrate")
	f.runStepCommand(cmd.Retry(), run.DAGRunID, "call")
	f.requireTaken(rerun.Submit(f.coord.Context, f.coord.DAGRunRepository, f.runOwner(), rerun.Request{
		Root: run.DAGRun(), Step: "fetch", Failure: stored.FailureID(requireNodeByID(t, stored, "fetch")), Actor: "alice",
		Result: &dagrun.StepResult{Status: ir.NodeSucceeded, Outputs: map[string]string{"version": "1.2"}},
	}))
	stored = waitForSteps(map[string]ir.NodeStatus{"review": ir.NodeWaiting})
	require.NotEqual(t, failed, attemptOfChild(stored, ir.Succeeded))
	replaced := requireNodeByID(t, stored, "call").SubRuns
	f.runHumanTaskCommand("push-back", "--run-id="+run.DAGRunID, "--step=review")
	require.Eventually(t, func() bool {
		var err error
		stored, err = f.latestStoredStatus()
		require.NoError(t, err)
		review := requireNodeByID(t, stored, "review")
		return review.Status == ir.NodeWaiting && review.ApprovalIteration == 1
	}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
	call := requireNodeByID(t, stored, "call")
	require.Equal(t, replaced, call.EarlierSubRuns())
	require.NotContains(t, replaced, call.SubRuns[0])
	attemptOfChild(stored, ir.Succeeded)
	f.runHumanTaskCommand("complete", "--run-id="+run.DAGRunID, "--step=review")
	f.runChatCommand("send", run.DAGRunID, "Ship it.")
	stored = waitForSteps(map[string]ir.NodeStatus{
		"notify": ir.NodeSucceeded, "load": ir.NodeSucceeded, "publish": ir.NodeSucceeded, "plan": ir.NodeWaiting,
	})
	loaded, err := os.ReadFile(filepath.Join(dir, "loaded"))
	require.NoError(t, err)
	require.Equal(t, "1.2\n", string(loaded))
	migrate, err := stored.NodeByName("migrate")
	require.NoError(t, err)
	log, err := os.ReadFile(migrate.Stdout)
	require.NoError(t, err)
	require.Equal(t, "migrate\nmigrate\n", string(log))
	require.Contains(t, f.runChatCommand("show", run.DAGRunID), "assistant:\nreply 2\n")
	f.runChatCommand("end", run.DAGRunID)
	waitForSteps(map[string]ir.NodeStatus{"deploy": ir.NodeSucceeded})

	touch("go")
	ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
	f.assertWorkerID(ended, "worker-1")
	require.Equal(t, run.AttemptID, ended.AttemptID)
	require.Len(t, ended.Answers, 7)
}

// A child run that runs on a worker, in the process of its caller or with a task of its
// own, takes a retry, a hold, a release, and a chat message in the attempt that runs. The
// former, which alone can have an approval gate, also takes a push back and an approval.
// A call step that is retried gives its child run a new attempt, and one that a push back
// resets starts a new child run.
func TestChangeStepsOfRunningChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	claude := buildFakeClaude(t)
	for name, tc := range map[string]struct{ selector, review string }{
		"InCallerProcess": {review: `
  - id: review
    depends: check
    run: "true"
    approval:
      rewind_to: check`},
		"Dispatched": {selector: "worker_selector: {type: test-worker}"},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)
			dir := t.TempDir()
			touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600)) }
			defer touch("go")
			f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  type: test-worker
steps:
  - id: release
    action: dag.run
    with:
      dag: service
---
name: service
type: graph
%[4]s
env:
  - PATH=%[2]s:${PATH}
  - CLAUDE_CONFIG_DIR=%[3]s
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: check
    action: dag.run
    with:
      dag: checks
  - id: window
    run: while [ ! -f %[1]s/open ] && [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: verify
    depends: [check, window]
    action: dag.run
    with:
      dag: checks
  - id: plan
    action: harness.run
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true%[5]s
`, test.PosixQuote(dir), claude, t.TempDir(), tc.selector, tc.review), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled(), withLogPersistence())
			defer f.cleanup()
			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "checks", fmt.Appendf(nil, `
steps:
  - id: test
    run: test -f %s/fixed
`, test.PosixQuote(dir)))

			require.NoError(t, f.enqueue())
			f.waitForQueued()
			f.startScheduler(60 * time.Second)
			run := f.waitForStatus(ir.Running, 20*time.Second)
			var childID string
			require.Eventually(t, func() bool {
				stored, err := f.latestStoredStatus()
				require.NoError(t, err)
				if calls := requireNodeByID(t, stored, "release").SubRuns; len(calls) > 0 {
					childID = calls[0].DAGRunID
				}
				return childID != ""
			}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
			// waitForStep returns the running child run once its step is as want tells.
			waitForStep := func(step string, want func(*ir.Node) bool) (child *ir.DAGRunStatus) {
				t.Helper()
				require.Eventually(t, func() bool {
					attempt, err := f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, run.DAGRun(), childID)
					if err != nil {
						return false
					}
					child, err = attempt.ReadStatus(f.coord.Context)
					return err == nil && child.Status == ir.Running && want(requireNodeByID(t, *child, step))
				}, distrTestTimeout(20*time.Second), 50*time.Millisecond, step)
				return child
			}
			is := func(status ir.NodeStatus) func(*ir.Node) bool {
				return func(node *ir.Node) bool { return node.Status == status }
			}
			attemptOfChecks := func(child *ir.DAGRunStatus) string {
				t.Helper()
				return readDistributedSubAttemptStatus(t, f, run.DAGRun(), requireNodeByID(t, *child, "check").SubRuns[0].DAGRunID).AttemptID
			}
			inChild := "--sub-run-id=" + childID

			started := waitForStep("check", is(ir.NodeFailed))
			require.Equal(t, tc.selector == "", started.ClaimKey == run.AttemptKey)
			failed := attemptOfChecks(started)
			touch("fixed")
			f.runStepCommand(cmd.Retry(), run.DAGRunID, "check", inChild)
			require.NotEqual(t, failed, attemptOfChecks(waitForStep("check", is(ir.NodeSucceeded))))
			f.runStepCommand(cmd.Hold(), run.DAGRunID, "verify", inChild)
			answers := 5
			if tc.review != "" {
				answers += 2
				waitForStep("review", is(ir.NodeWaiting))
				f.decideReview(run.DAGRun(), childID, dagrun.OutcomePushedBack)
				reviewed := waitForStep("review", func(node *ir.Node) bool {
					return node.Status == ir.NodeWaiting && node.ApprovalIteration == 1
				})
				check := requireNodeByID(t, *reviewed, "check")
				require.Equal(t, requireNodeByID(t, *started, "check").SubRuns, check.EarlierSubRuns())
				require.NotContains(t, check.EarlierSubRuns(), check.SubRuns[0])
				f.decideReview(run.DAGRun(), childID, dagrun.OutcomeApproved)
			}
			touch("open")
			waitForStep("verify", is(ir.NodeOnHold))
			f.runStepCommand(cmd.Release(), run.DAGRunID, "verify", inChild)
			waitForStep("verify", is(ir.NodeSucceeded))
			waitForStep("plan", is(ir.NodeWaiting))
			f.runChatCommand("send", run.DAGRunID, inChild, "Ship it.")
			waitForStep("plan", func(node *ir.Node) bool {
				return node.Status == ir.NodeWaiting && strings.Contains(f.runChatCommand("show", run.DAGRunID, inChild), "assistant:\nreply 2\n")
			})
			f.runChatCommand("end", run.DAGRunID, inChild)

			touch("go")
			ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
			require.Equal(t, run.AttemptID, ended.AttemptID)
			child := readDistributedSubAttemptStatus(t, f, run.DAGRun(), childID)
			require.Equal(t, started.AttemptID, child.AttemptID)
			require.Len(t, child.Answers, answers)
		})
	}
}

// runOwner reaches the running DAG-runs as the server does.
func (f *testFixture) runOwner() dagruntime.Manager {
	return f.coord.DAGRunMgr.WithWorkerBell(func(ctx context.Context, run *ir.DAGRunStatus, op string) error {
		return coordinator.RingRun(ctx, f.coordinatorClient, run, op)
	})
}

// waitForOwnerEnd waits until the root run, if there is one, has ended or waits, and has
// no process.
func (f *testFixture) waitForOwnerEnd() {
	f.t.Helper()
	require.Eventually(f.t, func() bool {
		stored, err := f.latestStoredStatus()
		if err != nil {
			return true
		}
		alive, err := f.coord.ProcRepository.IsRunAlive(f.coord.Context, f.dagWrapper.ProcGroup(), stored.DAGRun())
		return err == nil && !alive && stored.Status != ir.Running
	}, distrTestTimeout(20*time.Second), 50*time.Millisecond, "the root run ends")
}

// decideReview decides the gate of the step review of a child run as the server does.
func (f *testFixture) decideReview(root ir.DAGRunRef, childID string, outcome dagrun.Outcome) {
	f.t.Helper()
	owner := f.runOwner()
	steps := &chatstep.Service{DAGRunRepository: f.coord.DAGRunRepository, ProcRepository: f.coord.ProcRepository, Owner: &owner}
	target := chatstep.Target{Root: root, SubDAGRunID: childID, Step: "review"}
	_, err := steps.Decide(f.coord.Context, target, dagrun.Decision{Outcome: outcome}, chatstep.Actor{Name: "alice"})
	f.requireTaken(err)
}

// A call with an approval gate of its own, in a child run on a worker, waits for its
// own child run first. While that waits, the call takes no decision, whether the run of
// the call runs another step or waits, and the refusal names the child. Once the child
// has succeeded, the gate of the call opens. Only a child run in the process of its
// caller can have an approval gate.
func TestDecideCallOfWaitingChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600)) }
	defer touch("go")
	defer touch("open")
	f := newTestFixture(t, fmt.Sprintf(`
type: graph
worker_selector:
  type: test-worker
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: release
    action: dag.run
    with:
      dag: service
---
name: service
type: graph
steps:
  - id: window
    run: while [ ! -f %[1]s/open ]; do sleep 0.05; done
  - id: call
    action: dag.run
    with:
      dag: leaf
    approval: {}
  - id: publish
    depends: call
    run: touch %[1]s/published
---
name: leaf
type: graph
steps:
  - id: gate
    run: "true"
    approval: {}
  - id: work
    depends: gate
    run: touch %[1]s/worked
`, test.PosixQuote(dir)), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled())
	defer f.cleanup()

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(60 * time.Second)
	run := f.waitForStatus(ir.Running, 20*time.Second)
	// waitForRun returns the stored status of the child run runID once it has status
	// and its step has stepStatus, while the root run runs.
	waitForRun := func(runID string, status ir.Status, step string, stepStatus ir.NodeStatus) (stored *ir.DAGRunStatus) {
		t.Helper()
		require.Eventually(t, func() bool {
			if root, err := f.latestStoredStatus(); err != nil || root.Status != ir.Running {
				return false
			}
			attempt, err := f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, run.DAGRun(), runID)
			if err != nil {
				return false
			}
			stored, err = attempt.ReadStatus(f.coord.Context)
			return err == nil && stored.Status == status && requireNodeByID(t, *stored, step).Status == stepStatus
		}, distrTestTimeout(20*time.Second), 50*time.Millisecond, runID)
		return stored
	}
	owner := f.runOwner()
	steps := &chatstep.Service{DAGRunRepository: f.coord.DAGRunRepository, ProcRepository: f.coord.ProcRepository, Owner: &owner}
	decide := func(subRunID, step string, outcome dagrun.Outcome) error {
		target := chatstep.Target{Root: run.DAGRun(), SubDAGRunID: subRunID, Step: step}
		_, err := steps.Decide(f.coord.Context, target, dagrun.Decision{Outcome: outcome}, chatstep.Actor{Name: "alice"})
		return err
	}

	var serviceID string
	require.Eventually(t, func() bool {
		stored, err := f.latestStoredStatus()
		require.NoError(t, err)
		if calls := requireNodeByID(t, stored, "release").SubRuns; len(calls) > 0 {
			serviceID = calls[0].DAGRunID
		}
		return serviceID != ""
	}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
	leafID := requireNodeByID(t, *waitForRun(serviceID, ir.Running, "call", ir.NodeWaiting), "call").SubRuns[0].DAGRunID
	waitForRun(leafID, ir.Waiting, "gate", ir.NodeWaiting)
	requireRefused := func() {
		t.Helper()
		for _, outcome := range []dagrun.Outcome{dagrun.OutcomeApproved, dagrun.OutcomeRejected, dagrun.OutcomePushedBack} {
			require.EqualError(t, decide(serviceID, "call", outcome), fmt.Sprintf("step call waits for its child run %s (status: waiting)", leafID))
		}
	}
	requireRefused()
	touch("open")
	waitForRun(serviceID, ir.Waiting, "call", ir.NodeWaiting)
	requireRefused()

	f.requireTaken(decide(leafID, "gate", dagrun.OutcomeApproved))
	waitForRun(leafID, ir.Succeeded, "work", ir.NodeSucceeded)
	waitForRun(serviceID, ir.Waiting, "call", ir.NodeWaiting)
	f.requireTaken(decide(serviceID, "call", dagrun.OutcomeApproved))
	waitForRun(serviceID, ir.Succeeded, "publish", ir.NodeSucceeded)

	touch("go")
	ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
	f.assertWorkerID(ended, "worker-1")
}

// A child run that waits, while the root run goes on, takes a hold, a chat message, an
// approval, the end of the chat, and a release when it or a run above it is on a worker.
// It continues in a new attempt, and the step that calls it takes its end. The calls that
// lead to it do not check their preconditions again. Once the child run has failed, a
// retry of the failed step runs it again, with the step that the failure blocked. Only a
// child run in the process of its caller can have an approval gate.
func TestContinueChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	claude := buildFakeClaude(t)
	const onWorker = "worker_selector: {type: test-worker}"
	for name, tc := range map[string]struct {
		root, middle, leaf string
		nested             bool
	}{
		"InCallerProcess": {root: onWorker},
		"Dispatched":      {root: onWorker, leaf: onWorker},
		"LocalRoot":       {leaf: onWorker},
		"Nested":          {root: onWorker, middle: onWorker, nested: true},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)
			dir := t.TempDir()
			called := "service"
			if tc.nested {
				called = "stage"
			}
			f := newTestFixture(t, fmt.Sprintf(`
type: graph
%[2]s
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: call
    action: dag.run
    with:
      dag: %[3]s
  - id: notify
    depends: call
    run: "true"
`, test.PosixQuote(dir), tc.root, called), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled(), withLogPersistence())
			defer f.cleanup()
			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "stage", []byte(tc.middle+`
steps:
  - id: call
    action: dag.run
    with:
      dag: mid
`))
			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "mid", fmt.Appendf(nil, `
steps:
  - id: call
    preconditions: test ! -f %s/closed
    action: dag.run
    with:
      dag: service
`, test.PosixQuote(dir)))
			review, gated := "", tc.leaf == ""
			if gated {
				review = `
    approval: {}`
			}
			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "service", fmt.Appendf(nil, `
type: graph
%[4]s
env:
  - PATH=%[2]s:${PATH}
  - CLAUDE_CONFIG_DIR=%[3]s
steps:
  - id: plan
    action: harness.run
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true
  - id: review
    run: "true"%[5]s
  - id: deploy
    depends: [plan, review]
    run: test -f %[1]s/fixed && echo deploy >> %[1]s/runs
  - id: verify
    depends: deploy
    run: echo verify >> %[1]s/runs
`, test.PosixQuote(dir), claude, t.TempDir(), tc.leaf, review))

			// A root on this host has a process of its own, which goes on after the test
			// until the file is there.
			defer func() {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
				f.waitForOwnerEnd()
			}()
			require.NoError(t, f.enqueue())
			f.waitForQueued()
			f.startScheduler(90 * time.Second)
			run := f.waitForStatus(ir.Running, 20*time.Second)
			// waitForStep returns the child run runID of root once it has status and its
			// step is as want tells.
			waitForStep := func(runID string, status ir.Status, step string, want func(*ir.Node) bool) (stored *ir.DAGRunStatus) {
				t.Helper()
				require.Eventually(t, func() bool {
					attempt, err := f.coord.DAGRunRepository.FindAttempt(f.coord.Context, run.DAGRun())
					if runID != run.DAGRunID {
						attempt, err = f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, run.DAGRun(), runID)
					}
					if err != nil {
						return false
					}
					stored, err = attempt.ReadStatus(f.coord.Context)
					return err == nil && stored.Status == status && want(requireNodeByID(t, *stored, step))
				}, distrTestTimeout(20*time.Second), 50*time.Millisecond, step)
				return stored
			}
			is := func(status ir.NodeStatus) func(*ir.Node) bool {
				return func(node *ir.Node) bool { return node.Status == status }
			}
			calls := func(node *ir.Node) bool { return len(node.SubRuns) > 0 }
			childID := waitForStep(run.DAGRunID, ir.Running, "call", calls).Nodes[1].SubRuns[0].DAGRunID
			if tc.nested {
				for range 2 {
					childID = waitForStep(childID, ir.Waiting, "call", calls).Nodes[0].SubRuns[0].DAGRunID
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "closed"), nil, 0o600))
			}
			inChild := "--sub-run-id=" + childID

			first := waitForStep(childID, ir.Waiting, "plan", is(ir.NodeWaiting))
			require.Equal(t, "worker-1", first.WorkerID)
			f.runStepCommand(cmd.Hold(), run.DAGRunID, "deploy", inChild)
			f.runChatCommand("send", run.DAGRunID, inChild, "Ship it.")
			second := waitForStep(childID, ir.Waiting, "plan", func(*ir.Node) bool {
				return strings.Contains(f.runChatCommand("show", run.DAGRunID, inChild), "assistant:\nreply 2\n")
			})
			require.NotEqual(t, first.AttemptID, second.AttemptID)
			answers := 5
			if gated {
				answers++
				f.decideReview(run.DAGRun(), childID, dagrun.OutcomeApproved)
			}
			f.runChatCommand("end", run.DAGRunID, inChild)
			waitForStep(childID, ir.Waiting, "deploy", is(ir.NodeOnHold))
			f.runStepCommand(cmd.Release(), run.DAGRunID, "deploy", inChild)
			failed := waitForStep(childID, ir.Failed, "deploy", is(ir.NodeFailed))
			waitForStep(run.DAGRunID, ir.Running, "call", is(ir.NodeFailed))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "fixed"), nil, 0o600))
			// An older coordinator would not run the step verify.
			older := f.coord.DAGRunMgr.WithWorkerBell(func(context.Context, *ir.DAGRunStatus, string) error {
				return dagrun.ErrCommandUnsupported
			})
			retry := rerun.Request{Root: run.DAGRun(), ChildRunID: childID, Step: "deploy", Actor: "alice"}
			retry.BypassPreconditions = tc.nested
			require.ErrorContains(t, rerun.Submit(f.coord.Context, f.coord.DAGRunRepository, older, retry), "older version")
			require.NoError(t, rerun.Submit(f.coord.Context, f.coord.DAGRunRepository, f.runOwner(), retry))
			retried := waitForStep(childID, ir.Succeeded, "verify", is(ir.NodeSucceeded))
			require.NotEqual(t, failed.AttemptID, retried.AttemptID)
			require.Equal(t, "alice", retried.TriggerActor)
			owner := waitForStep(run.DAGRunID, ir.Running, "notify", is(ir.NodeSucceeded))
			require.Equal(t, run.AttemptID, owner.AttemptID)
			require.Len(t, owner.Answers, answers)
			data, err := os.ReadFile(filepath.Join(dir, "runs"))
			require.NoError(t, err)
			require.Equal(t, "deploy\nverify\n", string(data))
		})
	}
}
