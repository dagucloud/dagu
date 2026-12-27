// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"runtime"
	"testing"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// setStatus sets the status of a step of the run, or of a child run of it, and returns
// the body of the reply.
func (r liveRun) setStatus(t *testing.T, childRunID, step string, body api.UpdateStepStatusRequest, want int) string {
	t.Helper()
	url := r.url()
	if childRunID != "" {
		url += "/sub-dag-runs/" + childRunID
	}
	return r.server.Client().Patch(url+"/steps/"+step+"/status", body).ExpectStatus(want).Send(t).Body
}

// While a run or a child run is running, the status and the outputs that a person gives
// a failed step let the steps that the failure blocked go on. Any other change is refused
// with its reason, and the run keeps the result that it has.
func TestSetStepStatusWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "set-status", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: fetch
    run: exit 1
  - id: load
    depends: fetch
    run: echo "load-${steps.fetch.outputs.version}" >> %[1]s/runs
  - id: optional
    continue_on: failed
    run: exit 1
  - id: report
    depends: optional
    run: echo report >> %[1]s/runs
  - id: call
    action: dag.run
    with:
      dag: set-status-child
  - id: broken
    action: dag.run
    with:
      dag: set-status-broken
  - id: route
    action: router.route
    with:
      value: none
      routes:
        "num:>=1": [routed]
  - id: routed
    run: echo routed >> %[1]s/runs
---
name: set-status-child
type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: fetch
    run: exit 1
  - id: load
    depends: fetch
    run: echo "child-${steps.fetch.outputs.version}" >> %[1]s/runs
---
name: set-status-broken
steps:
  - id: fetch
    run: exit 1
`, test.PosixQuote(string(dir))))
	child := run.awaitChild(t, "call", "long")
	run.awaitIn(t, child, ir.NodeFailed, "fetch")
	run.await(t, ir.NodeSucceeded, "report")
	run.await(t, ir.NodeFailed, "fetch", "optional", "broken", "route")
	request := func(childRunID, step string, status api.NodeStatus) api.UpdateStepStatusRequest {
		_, nodes := run.read(t, childRunID)
		return api.UpdateStepStatusRequest{Status: status, FailureId: nodes[step].FailureId}
	}

	const success = api.NodeStatusSuccess
	broken := run.child(t, 0, "broken")
	for _, tc := range []struct {
		child, step string
		status      api.NodeStatus
		want        string
	}{
		{"", "optional", success, `Later step \"report\" already used this result.`},
		{"", "report", api.NodeStatusFailed, "Only a failed step can be retried or set by hand while its run is running."},
		{"", "fetch", api.NodeStatusAborted, "a failed step can only be set to succeeded, partially succeeded, or skipped."},
		{"", "route", success, "This router failed to choose its next steps"},
		{broken, "fetch", success, "The child run is not running"},
	} {
		require.Contains(t, run.setStatus(t, tc.child, tc.step, request(tc.child, tc.step, tc.status), http.StatusConflict), tc.want)
	}
	require.Contains(t, run.setStatus(t, "", "fetch", api.UpdateStepStatusRequest{Status: success}, http.StatusConflict), "needs its failureId")

	fetched := request("", "fetch", success)
	for childRunID, version := range map[string]string{"": "1", child: "2"} {
		body := request(childRunID, "fetch", success)
		body.Outputs = &map[string]string{"version": version}
		run.setStatus(t, childRunID, "fetch", body, http.StatusOK)
		run.awaitIn(t, childRunID, ir.NodeSucceeded, "fetch", "load")
		require.Contains(t, run.setStatus(t, childRunID, "fetch", body, http.StatusConflict), "Only a failed step")
	}
	run.setStatus(t, "", "broken", request("", "broken", api.NodeStatusSkipped), http.StatusOK)
	run.await(t, ir.NodeRunning, "long")

	dir.touch(t, "go")
	run.awaitEnd(t, ir.Failed)
	dir.requireRan(t, "report", "load-1", "child-2")
	require.Contains(t, run.setStatus(t, "", "fetch", fetched, http.StatusConflict), "no longer the latest result")
	run.setStatus(t, "", "route", request("", "route", success), http.StatusOK)
	run.await(t, ir.NodeSucceeded, "route")
}
