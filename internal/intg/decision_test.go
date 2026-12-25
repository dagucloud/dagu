// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decide sends a decision about a step of the run, or of a child run of it, and
// returns the status code and the body of the reply.
func (r liveRun) decide(t *testing.T, childRunID, step, decision string, inputs map[string]string) (int, string) {
	t.Helper()
	url := r.url()
	if childRunID != "" {
		url += "/sub-dag-runs/" + childRunID
	}
	response := r.server.Client().Post(url+"/steps/"+step+"/"+decision, map[string]any{"inputs": inputs}).Send(t)
	return response.Response.StatusCode(), response.Body
}

func (r liveRun) requireDecided(t *testing.T, childRunID, step, decision string, inputs map[string]string) {
	t.Helper()
	code, body := r.decide(t, childRunID, step, decision, inputs)
	require.Equal(t, http.StatusOK, code, body)
	if decision != "reject" {
		require.Contains(t, body, `"resumed":true`)
	}
}

// decisionDir is where the steps of a test record that they ran.
type decisionDir string

func (d decisionDir) touch(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(string(d), name), nil, 0600))
}

func (d decisionDir) requireRan(t *testing.T, want ...string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(string(d), "runs"))
	if err != nil {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	require.ElementsMatch(t, want, strings.Fields(string(data)))
}

// A decision takes effect at once while another branch runs, and a decision
// about the last waiting step after the run parked ends the run the same way.
func TestDecideWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "decide-running", fmt.Sprintf(`type: graph
steps:
  - id: base
    run: echo base >> %[1]s/runs
  - id: long
    depends: base
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: gate
    run: "true"
    approval:
      input: [TOKEN]
      required: [TOKEN]
  - id: after_gate
    depends: gate
    run: echo "token-$TOKEN" >> %[1]s/runs
  - id: draft
    run: echo "draft-$FEEDBACK" >> %[1]s/runs
  - id: revise
    depends: draft
    run: "true"
    approval:
      input: [FEEDBACK]
      rewind_to: draft
  - id: wide
    depends: base
    run: "true"
    approval:
      rewind_to: base
  - id: review
    action: human.task
    with:
      prompt: Review it
      form:
        type: object
        properties:
          count:
            type: integer
        required: [count]
  - id: after_review
    depends: review
    run: echo "count-${steps.review.outputs.count}" >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.await(t, ir.NodeWaiting, "gate", "revise", "wide", "review")
	run.await(t, ir.NodeRunning, "long")

	code, body := run.decide(t, "", "gate", "approve", nil)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body, "missing required inputs: [TOKEN]")
	run.requireDecided(t, "", "gate", "approve", map[string]string{"TOKEN": "real"})
	run.await(t, ir.NodeSucceeded, "gate", "after_gate")
	code, body = run.decide(t, "", "gate", "approve", map[string]string{"TOKEN": "late"})
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body, "step gate is not waiting for approval (status: succeeded)")

	// Only what the push back rewinds runs again, and then waits again.
	run.requireDecided(t, "", "revise", "push-back", map[string]string{"FEEDBACK": "shorter"})
	require.Eventually(t, func() bool {
		_, steps := run.read(t, "")
		iteration := steps["revise"].ApprovalIteration
		return iteration != nil && *iteration == 1 && steps["revise"].Status == api.NodeStatus(ir.NodeWaiting)
	}, 20*time.Second, 50*time.Millisecond)
	code, body = run.decide(t, "", "wide", "push-back", nil)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body, "step wide cannot be pushed back before step long ends")

	complete := func(count int) string {
		return server.Client().Post(run.url()+"/human-tasks/review/complete", map[string]any{"count": count}).
			ExpectStatus(http.StatusOK).Send(t).Body
	}
	complete(3)
	run.await(t, ir.NodeSucceeded, "review", "after_review")
	require.Contains(t, complete(3), `"alreadyCompleted":true`)

	run.await(t, ir.NodeRunning, "long")
	run.requireDecided(t, "", "revise", "approve", nil)
	want := []string{"base", "token-real", "draft-", "draft-shorter", "count-3"}
	dir.requireRan(t, want...)

	dir.touch(t, "go")
	run.awaitEnd(t, ir.Waiting)
	run.requireDecided(t, "", "wide", "approve", nil)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, want...)
}

// A rejection while another branch runs lets that branch finish. The run then
// ends as rejected, with its handlers.
func TestRejectWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "reject-running", fmt.Sprintf(`type: graph
handler_on:
  exit:
    run: echo exit >> %[1]s/runs
steps:
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: after_long
    depends: long
    run: echo after_long >> %[1]s/runs
  - id: gate
    run: "true"
    approval: {}
  - id: after_gate
    depends: gate
    run: echo after_gate >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.await(t, ir.NodeWaiting, "gate")
	run.await(t, ir.NodeRunning, "long")

	run.requireDecided(t, "", "gate", "reject", nil)
	run.await(t, ir.NodeRejected, "gate")
	run.await(t, ir.NodeAborted, "after_gate")
	run.await(t, ir.NodeRunning, "long")

	dir.touch(t, "go")
	run.awaitEnd(t, ir.Rejected)
	require.Eventually(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(string(dir), "runs"))
		return len(strings.Fields(string(data))) == 2
	}, 10*time.Second, 50*time.Millisecond)
	dir.requireRan(t, "after_long", "exit")
}

// Each branch of a parked run goes on with its own decision (#2839), also when
// people decide at the same moment. A step gets one of two decisions, and a
// failed branch runs again only by a retry.
func TestDecideBranchesOfWaitingRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	run := startLiveRun(t, server, "decide-branches", fmt.Sprintf(`type: graph
steps:
  - id: broken
    run: echo broken >> %[1]s/runs; test -f %[1]s/fixed
  - id: after_broken
    depends: broken
    run: echo after_broken >> %[1]s/runs
  - id: one
    run: "true"
    approval: {}
  - id: after_one
    depends: one
    run: echo after_one >> %[1]s/runs
  - id: two
    run: "true"
    approval: {}
  - id: after_two
    depends: two
    run: echo after_two >> %[1]s/runs
  - id: three
    run: "true"
    approval: {}
  - id: after_three
    depends: three
    run: echo after_three >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.awaitEnd(t, ir.Waiting)

	run.requireDecided(t, "", "one", "approve", nil)
	run.await(t, ir.NodeSucceeded, "after_one")
	run.await(t, ir.NodeWaiting, "two", "three")

	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i, step := range []string{"two", "three", "three"} {
		wg.Go(func() {
			var body string
			codes[i], body = run.decide(t, "", step, "approve", nil)
			if codes[i] != http.StatusOK {
				assert.Contains(t, body, "is not waiting for approval")
			}
		})
	}
	wg.Wait()
	require.Equal(t, http.StatusOK, codes[0])
	require.ElementsMatch(t, []int{http.StatusOK, http.StatusBadRequest}, codes[1:])
	run.awaitEnd(t, ir.Failed)
	dir.requireRan(t, "broken", "after_one", "after_two", "after_three")

	dir.touch(t, "fixed")
	server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{DagRunId: run.id}).ExpectStatus(http.StatusOK).Send(t)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "broken", "after_one", "after_two", "after_three", "broken", "after_broken")
}

// Decisions leave a step on hold as it is: a push back that rewinds it keeps
// the hold, and an approval continues the run beside it. A run with nothing left
// but the held step stays parked.
func TestDecideBesideHeldStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	defer dir.touch(t, "end")
	run := startLiveRun(t, server, "decide-held", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/end ]; do sleep 0.05; done
  - id: draft
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done; echo "draft-$FEEDBACK" >> %[1]s/runs
  - id: deploy
    depends: draft
    run: echo deploy >> %[1]s/runs
  - id: review
    depends: draft
    run: "true"
    approval:
      input: [FEEDBACK]
      rewind_to: draft
  - id: publish
    depends: review
    run: echo publish >> %[1]s/runs
  - id: sign
    run: "true"
    approval: {}
`, test.PosixQuote(string(dir))))
	run.await(t, ir.NodeRunning, "draft")
	run.setHold(t, "", "deploy", true, http.StatusOK)
	dir.touch(t, "go")
	run.await(t, ir.NodeOnHold, "deploy")
	run.await(t, ir.NodeWaiting, "review")

	run.requireDecided(t, "", "review", "push-back", map[string]string{"FEEDBACK": "shorter"})
	dir.touch(t, "end")
	run.awaitEnd(t, ir.Waiting)
	run.await(t, ir.NodeOnHold, "deploy")
	dir.requireRan(t, "draft-", "draft-shorter")

	run.requireDecided(t, "", "review", "approve", nil)
	run.await(t, ir.NodeSucceeded, "publish")
	run.awaitEnd(t, ir.Waiting)
	run.await(t, ir.NodeOnHold, "deploy")

	code, body := run.decide(t, "", "sign", "approve", nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"resumed":false`)

	run.setHold(t, "", "deploy", false, http.StatusOK)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "draft-", "draft-shorter", "publish", "deploy")
}

// A child run that runs takes a decision itself. One that waits takes it once
// its root waits too.
func TestDecideInChildRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "decide-child", fmt.Sprintf(`type: graph
steps:
  - id: call
    action: dag.run
    with:
      dag: decide-leaf
  - id: after_call
    depends: call
    run: echo after_call >> %[1]s/runs
---
name: decide-leaf
type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: one
    run: "true"
    approval: {}
  - id: after_one
    depends: one
    run: echo after_one >> %[1]s/runs
  - id: two
    run: "true"
    approval: {}
`, test.PosixQuote(string(dir))))
	child := run.awaitChild(t, "call", "long")
	awaitChildStep := func(step string, want ir.NodeStatus) {
		t.Helper()
		require.Eventually(t, func() bool {
			_, steps := run.read(t, child)
			return steps[step].Status == api.NodeStatus(want)
		}, 20*time.Second, 50*time.Millisecond)
	}
	awaitChildStep("one", ir.NodeWaiting)
	run.requireDecided(t, child, "one", "approve", nil)
	awaitChildStep("after_one", ir.NodeSucceeded)
	awaitChildStep("long", ir.NodeRunning)

	dir.touch(t, "go")
	awaitChildStep("long", ir.NodeSucceeded)
	run.requireDecided(t, child, "two", "approve", nil)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "after_one", "after_call")
}
