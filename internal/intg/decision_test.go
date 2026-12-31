// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/test"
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
	// A page that still shows the review before the push back decides nothing.
	for _, decision := range []string{"approve", "reject", "push-back"} {
		code, body = run.decide(t, "", "revise", decision+"?expectedIteration=0", nil)
		require.Equal(t, http.StatusConflict, code, decision)
		require.Contains(t, body, "Step revise has changed since you read it: it is at iteration 1, not 0")
	}
	run.await(t, ir.NodeWaiting, "revise")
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
	run.requireDecided(t, "", "revise", "approve?expectedIteration=1", nil)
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

// A child run that runs takes a decision itself. A decision that meets the end of
// the child, and of its root, continues both.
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
	run.awaitIn(t, child, ir.NodeWaiting, "one")
	run.requireDecided(t, child, "one", "approve", nil)
	run.awaitIn(t, child, ir.NodeSucceeded, "after_one")
	run.awaitIn(t, child, ir.NodeRunning, "long")

	dir.touch(t, "go")
	run.awaitIn(t, child, ir.NodeSucceeded, "long")
	run.requireDecided(t, child, "two", "approve", nil)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "after_one", "after_call")
}

// A call with an approval gate of its own waits for its child run first. While the
// child waits, the call takes no decision, whether its root runs another step or
// waits, and the refusal names the child. Once the child has succeeded, the gate of
// the call opens.
func TestDecideCallOfWaitingChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "decide-call", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: call
    action: dag.run
    with:
      dag: decide-call-leaf
    approval: {}
  - id: after_call
    depends: call
    run: echo after_call >> %[1]s/runs
---
name: decide-call-leaf
type: graph
steps:
  - id: gate
    run: "true"
    approval: {}
  - id: after_gate
    depends: gate
    run: echo after_gate >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.await(t, ir.NodeWaiting, "call")
	child := run.child(t, 0, "call")
	run.awaitIn(t, child, ir.NodeWaiting, "gate")
	requireRefused := func() {
		t.Helper()
		for _, decision := range []string{"approve", "reject", "push-back"} {
			code, body := run.decide(t, "", "call", decision, nil)
			require.Equal(t, http.StatusBadRequest, code, body)
			require.Contains(t, body, fmt.Sprintf("step call waits for its child run %s (status: waiting)", child))
		}
	}
	run.await(t, ir.NodeRunning, "long")
	requireRefused()
	dir.touch(t, "go")
	run.awaitEnd(t, ir.Waiting)
	requireRefused()

	run.requireDecided(t, child, "gate", "approve", nil)
	require.Eventually(t, func() bool {
		root, _ := run.read(t, "")
		leaf, _ := run.read(t, child)
		return root.Status == api.Status(ir.Waiting) && leaf.Status == api.Status(ir.Succeeded)
	}, 20*time.Second, 50*time.Millisecond)
	run.await(t, ir.NodeWaiting, "call")
	run.requireDecided(t, "", "call", "approve", nil)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "after_gate", "after_call")
}

// A child run that waits goes on with a decision while its root runs another
// step, and so do the steps after the calls above it: below a call in another
// child run, beside children that still run, and after a sibling was rejected. A
// decision that lets nothing run leaves the child waiting.
func TestDecideWaitingChildRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "long")
	defer dir.touch(t, "busy")
	run := startLiveRun(t, server, "decide-waiting-child", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/long ]; do sleep 0.05; done
  - id: nested
    action: dag.run
    with:
      dag: decide-middle
  - id: after_nested
    depends: nested
    run: echo after_nested >> %[1]s/runs
  - id: group
    action: dag.run
    with:
      dag: decide-item
    parallel:
      items: [ITEM=busy, ITEM=a, ITEM=b]
  - id: after_group
    depends: group
    run: echo after_group >> %[1]s/runs
  - id: pair
    action: dag.run
    with:
      dag: decide-item
    parallel:
      items: [ITEM=c, ITEM=d]
  - id: repeated
    action: dag.run
    with:
      dag: decide-item
      params: ITEM=e
    repeat_policy:
      repeat: while
      limit: 2
---
name: decide-middle
type: graph
steps:
  - id: inner
    preconditions: test ! -f %[1]s/closed
    action: dag.run
    with:
      dag: decide-item
      params: ITEM=deep
  - id: after_inner
    depends: inner
    run: echo after_inner >> %[1]s/runs
---
name: decide-item
type: graph
params:
  - ITEM: none
steps:
  - id: work
    run: |
      echo "work-${params.ITEM}" >> %[1]s/runs
      while [ "${params.ITEM}" = busy ] && [ ! -f %[1]s/busy ]; do sleep 0.05; done
  - id: one
    depends: work
    preconditions: test "${params.ITEM}" != busy
    continue_on: skipped
    run: "true"
    approval:
      rewind_to: work
  - id: two
    preconditions: test "${params.ITEM}" != busy
    continue_on: skipped
    run: "true"
    approval: {}
  - id: after
    depends: [one, two]
    run: echo "after-${params.ITEM}" >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.await(t, ir.NodeWaiting, "nested", "pair", "repeated")
	run.await(t, ir.NodeRunning, "long", "group")
	deep := run.child(t, 0, "nested", "inner")
	a, b := run.child(t, 1, "group"), run.child(t, 2, "group")
	c, d := run.child(t, 0, "pair"), run.child(t, 1, "pair")
	for _, child := range []string{deep, a, b, c, d} {
		run.awaitIn(t, child, ir.NodeWaiting, "one", "two")
	}
	approveAll := func(child string) {
		t.Helper()
		code, body := run.decide(t, child, "one", "approve", nil)
		require.Equal(t, http.StatusOK, code, body)
		require.Contains(t, body, `"resumed":false`)
		run.requireDecided(t, child, "two", "approve", nil)
	}

	// The call in the child run has met its preconditions before.
	dir.touch(t, "closed")
	run.requireDecided(t, deep, "one", "push-back", nil)
	require.Eventually(t, func() bool {
		child, steps := run.read(t, deep)
		return child.Status == api.Status(ir.Waiting) && *steps["one"].ApprovalIteration == 1
	}, 20*time.Second, 50*time.Millisecond)
	approveAll(deep)
	run.await(t, ir.NodeSucceeded, "nested", "after_nested")

	approveAll(a)
	run.awaitIn(t, a, ir.NodeSucceeded, "after")
	run.requireDecided(t, b, "one", "reject", nil)
	code, body := run.decide(t, b, "two", "approve", nil)
	require.Equal(t, http.StatusBadRequest, code, body)
	run.await(t, ir.NodeRunning, "group", "long")

	run.requireDecided(t, c, "one", "reject", nil)
	run.await(t, ir.NodeFailed, "pair")
	approveAll(d)
	run.awaitIn(t, d, ir.NodeSucceeded, "after")

	repeated := run.child(t, 0, "repeated")
	code, body = run.decide(t, repeated, "one", "approve", nil)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body, "only a plain or parallel call can continue a child run that waits")

	dir.touch(t, "busy")
	run.await(t, ir.NodeFailed, "group", "pair")
	run.await(t, ir.NodeRunning, "long")
	dir.requireRan(t, "work-busy", "work-a", "work-b", "work-c", "work-d", "work-e", "work-deep", "work-deep",
		"after-busy", "after-a", "after-d", "after-deep", "after_inner", "after_nested")
}

// A push back runs the whole child runs of the calls that it resets again, however the
// calls are made and with the same feedback too. The earlier ones that wait are stopped,
// also below a call and a child run that failed, and nobody can decide them. Between two
// push backs, a retry goes on from the step of the child run that failed.
func TestPushBackRestartsChildRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	run := startLiveRun(t, server, "restart-children", fmt.Sprintf(`type: graph
steps:
  - id: draft
    run: "true"
  - id: single
    depends: draft
    action: dag.run
    with: {dag: restart-item, params: ITEM=single}
  - id: group
    depends: draft
    action: dag.run
    with: {dag: restart-item}
    parallel:
      items: [ITEM=a, ITEM=b]
  - id: nested
    depends: draft
    action: dag.run
    with: {dag: restart-middle}
  - id: each
    depends: draft
    foreach:
      items: [each]
      steps:
        - id: call
          action: dag.run
          with: {dag: restart-item, params: "ITEM=${foreach.item}"}
  - id: queued
    depends: draft
    action: dag.enqueue
    with: {dag: restart-item, params: ITEM=queued}
  - id: gated
    depends: draft
    action: dag.run
    with: {dag: restart-gated}
  - id: mixed
    depends: draft
    action: dag.run
    with: {dag: restart-mixed}
  - id: review
    depends: [single, group, nested, each, queued]
    run: "true"
    approval:
      rewind_to: draft
---
name: restart-middle
steps:
  - id: inner
    action: dag.run
    with: {dag: restart-item, params: ITEM=nested}
---
name: restart-mixed
steps:
  - id: fan
    action: dag.run
    with: {dag: restart-gated}
    parallel:
      items: [CHECK=false, CHECK=true]
---
name: restart-gated
params:
  - CHECK: "true"
steps:
  - id: gate
    run: ${params.CHECK}
    approval: {}
---
name: restart-item
params:
  - ITEM: none
steps:
  - id: one
    run: echo "one-${params.ITEM}" >> %[1]s/runs
  - id: two
    run: |
      echo "two-${params.ITEM}" >> %[1]s/runs
      [ "${params.ITEM}" != single ] || [ ! -f %[1]s/broken ]
`, test.PosixQuote(string(dir))))
	once := []string{
		"one-single", "two-single", "one-a", "two-a", "one-b", "two-b", "one-nested", "two-nested", "one-each", "two-each",
	}
	run.awaitEnd(t, ir.Waiting)
	dir.requireRan(t, once...)
	_, first := run.read(t, "")
	require.Equal(t, api.NodeStatus(ir.NodeFailed), first["mixed"].Status)
	belowFailed := run.child(t, 1, "mixed", "fan")
	run.awaitIn(t, belowFailed, ir.NodeWaiting, "gate")

	dir.touch(t, "broken")
	run.requireDecided(t, "", "review", "push-back", nil)
	run.await(t, ir.NodeFailed, "single")
	run.awaitEnd(t, ir.Waiting)
	dir.requireRan(t, slices.Repeat(once, 2)...)
	_, second := run.read(t, "")
	for _, call := range []string{"single", "group", "nested", "queued", "gated"} {
		require.Equal(t, first[call].SubRuns, second[call].SubRunsRepeated, call)
		require.Len(t, *second[call].SubRuns, len(*first[call].SubRuns), call)
		require.NotEqual(t, (*first[call].SubRuns)[0].DagRunId, (*second[call].SubRuns)[0].DagRunId, call)
	}
	for _, replaced := range []string{belowFailed, (*first["gated"].SubRuns)[0].DagRunId} {
		code, body := run.decide(t, replaced, "gate", "approve", nil)
		require.Equal(t, http.StatusConflict, code, body)
		require.Contains(t, body, "replaced this child run with a new one")
		run.awaitIn(t, replaced, ir.NodeAborted, "gate")
	}
	run.requireDecided(t, run.child(t, 0, "gated"), "gate", "approve", nil)
	run.awaitEnd(t, ir.Failed)
	body := server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{
		DagRunId: run.id, StepName: new("gate"), SubDAGRunId: &belowFailed,
	}).ExpectStatus(http.StatusConflict).Send(t).Body
	require.Contains(t, body, "replaced this child run with a new one")

	require.NoError(t, os.Remove(filepath.Join(string(dir), "broken")))
	server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{DagRunId: run.id}).ExpectStatus(http.StatusOK).Send(t)
	run.awaitEnd(t, ir.Waiting)
	require.Equal(t, (*second["single"].SubRuns)[0].DagRunId, run.child(t, 0, "single"))
	dir.requireRan(t, append(slices.Repeat(once, 2), "two-single")...)

	run.requireDecided(t, "", "review", "push-back", nil)
	require.Eventually(t, func() bool {
		root, steps := run.read(t, "")
		return root.Status == api.Status(ir.Waiting) && *steps["review"].ApprovalIteration == 2 && len(*steps["single"].SubRunsRepeated) == 2
	}, 20*time.Second, 50*time.Millisecond)
	dir.requireRan(t, append(slices.Repeat(once, 3), "two-single")...)
}

// The first decision resumes a root run that waits. The next one, in a sibling,
// meets the call while it starts again, and waits for it instead of being refused.
func TestDecideSiblingsOfWaitingRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	run := startLiveRun(t, server, "decide-siblings", fmt.Sprintf(`type: graph
steps:
  - id: pair
    preconditions: test ! -f %[1]s/slow || sleep 1
    action: dag.run
    with:
      dag: decide-siblings-leaf
    parallel:
      items: [ITEM=a, ITEM=b]
---
name: decide-siblings-leaf
type: graph
params:
  - ITEM: none
steps:
  - id: gate
    run: "true"
    approval: {}
  - id: after
    depends: gate
    run: echo "after-${params.ITEM}" >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.awaitEnd(t, ir.Waiting)
	a, b := run.child(t, 0, "pair"), run.child(t, 1, "pair")

	dir.touch(t, "slow")
	run.requireDecided(t, a, "gate", "approve", nil)
	run.await(t, ir.NodeRunning, "pair")
	run.requireDecided(t, b, "gate", "approve", nil)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "after-a", "after-b")
}

// No retry_policy runs a rejected child run again, whether the root runs or waits:
// not that of its call, nor of a call further up, nor of the root run. A failed
// child still runs again, and so does a rejected one when a person retries the run.
func TestRejectionIsNotRetried(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	for _, parked := range []bool{false, true} {
		t.Run(fmt.Sprintf("parked=%t", parked), func(t *testing.T) {
			server := test.SetupServer(t, test.WithCaptureLoggingOutput())
			dir := decisionDir(t.TempDir())
			defer dir.touch(t, "go")
			if parked {
				dir.touch(t, "go")
			}
			run := startLiveRun(t, server, "reject-retried", fmt.Sprintf(`type: graph
retry_policy: {limit: 1, interval_sec: 1}
handler_on:
  failure:
    run: echo failure >> %[1]s/runs
steps:
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: plain
    action: dag.run
    with: {dag: reject-item, params: ITEM=plain}
    retry_policy: {limit: 2, interval_sec: 0}
  - id: group
    action: dag.run
    with: {dag: reject-item}
    parallel:
      items: [ITEM=group]
    retry_policy: {limit: 2, interval_sec: 0}
  - id: nested
    action: dag.run
    with: {dag: reject-middle}
    retry_policy: {limit: 2, interval_sec: 0}
  - id: running
    action: dag.run
    with: {dag: reject-item, params: ITEM=running}
    retry_policy: {limit: 2, interval_sec: 0}
  - id: failing
    action: dag.run
    with: {dag: reject-failing}
    retry_policy: {limit: 2, interval_sec: 0}
---
name: reject-middle
steps:
  - id: inner
    action: dag.run
    with: {dag: reject-item, params: ITEM=nested}
    retry_policy: {limit: 2, interval_sec: 0}
---
name: reject-item
type: graph
params:
  - ITEM: none
steps:
  - id: gate
    run: echo "${params.ITEM}" >> %[1]s/runs
    approval: {}
  - id: beside
    run: while [ "${params.ITEM}" = running ] && [ ! -f %[1]s/go ]; do sleep 0.05; done
---
name: reject-failing
steps:
  - id: work
    run: |
      echo failing >> %[1]s/runs
      [ "$(grep -c failing %[1]s/runs)" = 2 ]
`, test.PosixQuote(string(dir))))
			calls := []string{"plain", "group", "nested", "running"}
			run.await(t, ir.NodeWaiting, "plain", "group", "nested")
			run.await(t, ir.NodeSucceeded, "failing")
			if parked {
				run.awaitEnd(t, ir.Waiting)
			}
			children := []string{
				run.child(t, 0, "plain"), run.child(t, 0, "group"), run.child(t, 0, "nested", "inner"), run.child(t, 0, "running"),
			}
			for _, child := range children {
				run.awaitIn(t, child, ir.NodeWaiting, "gate")
				run.requireDecided(t, child, "gate", "reject", nil)
			}
			run.await(t, ir.NodeFailed, "plain", "group", "nested")
			dir.touch(t, "go")
			run.awaitEnd(t, ir.Failed)
			_, steps := run.read(t, "")
			for _, call := range calls {
				require.Equal(t, api.NodeStatus(ir.NodeFailed), steps[call].Status, call)
				require.Zero(t, steps[call].RetryCount, call)
			}
			require.Eventually(t, func() bool {
				data, _ := os.ReadFile(filepath.Join(string(dir), "runs"))
				return strings.Contains(string(data), "failure")
			}, 10*time.Second, 50*time.Millisecond, "the root run waits for an automatic retry")
			ran := append(calls, "failing", "failing", "failure")
			dir.requireRan(t, ran...)

			if parked {
				server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{DagRunId: run.id}).ExpectStatus(http.StatusOK).Send(t)
				run.awaitEnd(t, ir.Waiting)
				dir.requireRan(t, append(ran, calls...)...)
			}
		})
	}
}

// A call that repeats takes the result of the child run that a person decided, and
// only then its policy tells whether it runs another one. A rejection ends it.
func TestDecideChildOfRepeatingCall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	run := startLiveRun(t, server, "decide-repeating", fmt.Sprintf(`type: graph
steps:
  - id: single
    action: dag.run
    with: {dag: repeating-item, params: "ITEM=single-${DAG_RUN_STEP_REPEAT_INDEX}"}
    repeat_policy: {repeat: while, limit: 2}
  - id: after_single
    depends: single
    run: echo after_single >> %[1]s/runs
  - id: pair
    action: dag.run
    with: {dag: repeating-item}
    parallel:
      items: [ITEM=a, ITEM=b]
    repeat_policy: {repeat: while, limit: 3}
---
name: repeating-item
type: graph
params:
  - ITEM: none
steps:
  - id: gate
    run: echo "${params.ITEM}" >> %[1]s/runs
    approval: {}
  - id: after
    depends: gate
    run: echo "after-${params.ITEM}" >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	decide := func(call string, index int, decision string) {
		t.Helper()
		run.awaitEnd(t, ir.Waiting)
		run.requireDecided(t, run.child(t, index, call), "gate", decision, nil)
	}
	run.awaitEnd(t, ir.Waiting)
	dir.requireRan(t, "single-0", "a", "b")

	decide("single", 0, "approve")
	decide("single", 0, "approve")
	decide("pair", 1, "approve")
	decide("pair", 0, "approve")
	decide("pair", 1, "approve")
	decide("pair", 0, "reject")
	run.awaitEnd(t, ir.Failed)
	run.await(t, ir.NodeSucceeded, "single", "after_single")
	run.await(t, ir.NodeFailed, "pair")
	_, steps := run.read(t, "")
	require.Len(t, *steps["single"].SubRuns, 1)
	require.Len(t, *steps["single"].SubRunsRepeated, 1)
	require.Len(t, *steps["pair"].SubRunsRepeated, 2)
	dir.requireRan(t, "single-0", "after-single-0", "single-1", "after-single-1", "after_single",
		"a", "b", "after-a", "after-b", "a", "b", "after-b")
}

// A stop reaches a call whose child run was told to go on before the call gets a
// slot. The decision is kept, and a retry of the root run goes on from it.
func TestStopKeepsDecisionInChildRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "stop-decided-child", fmt.Sprintf(`type: graph
max_active_steps: 1
steps:
  - id: call
    action: dag.run
    with:
      dag: stop-decided-leaf
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: after_call
    depends: call
    run: echo after_call >> %[1]s/runs
---
name: stop-decided-leaf
type: graph
steps:
  - id: gate
    run: echo gate >> %[1]s/runs
    approval: {}
  - id: after_gate
    depends: gate
    run: echo after_gate >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	run.await(t, ir.NodeWaiting, "call")
	run.await(t, ir.NodeRunning, "long")
	child := run.child(t, 0, "call")
	run.requireDecided(t, child, "gate", "approve", nil)
	dir.requireRan(t, "gate")

	server.Client().Post(run.url()+"/stop", nil).ExpectStatus(http.StatusOK).Send(t)
	run.awaitEnd(t, ir.Aborted)
	dir.requireRan(t, "gate")

	dir.touch(t, "go")
	server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{DagRunId: run.id}).ExpectStatus(http.StatusOK).Send(t)
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "gate", "after_gate", "after_call")
}
