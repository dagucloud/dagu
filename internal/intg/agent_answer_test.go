// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"runtime"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/opencodetest"
	"github.com/stretchr/testify/require"
)

// An agent goes on with its answer, or starts over, while another branch of the run
// runs: in the run, and in a child run that waits. Each answer reaches its session
// once. The questions of an OpenCode server that was replaced are gone, so their answers
// are refused, whether the run runs or waits. A run cannot reach the new server before it
// has resumed with that, so it takes the restart only then. This holds below a call that
// waits, and below one that still runs another child.
func TestAnswerAgentWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	agent := opencodetest.New(t)
	host := opencodehost.New(t.Context(), config.OpenCodeConfig{Executable: agent.Executable})
	t.Cleanup(func() { _ = host.Close(t.Context()) })
	server := test.SetupServer(t, test.WithCaptureLoggingOutput(), test.WithServerOptions(frontend.WithAPIOption(apiv1.WithOpenCodeHost(host))))
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "long")
	defer dir.touch(t, "last")
	const ask = `  - id: ask
    action: harness.run
    with:
      provider: opencode
      prompt: Deploy the service.
`
	run := startLiveRun(t, server, "agent-running", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/long ]; do sleep 0.05; done
%[2]s  - id: after_ask
    depends: ask
    run: echo after_ask >> %[1]s/runs
  - id: call
    action: dag.run
    parallel:
      items: [KIND=first, KIND=second]
    with:
      dag: agent-child
  - id: mixed
    action: dag.run
    parallel:
      items: [KIND=asks, KIND=busy]
    with:
      dag: agent-child
  - id: gate
    run: "true"
    approval: {}
  - id: last
    depends: gate
    run: while [ ! -f %[1]s/last ]; do sleep 0.05; done
---
name: agent-child
type: graph
params:
  - KIND: none
steps:
  - id: busy
    run: while [ "${params.KIND}" = busy ] && [ ! -f %[1]s/long ]; do sleep 0.05; done
%[2]s    preconditions: test "${params.KIND}" != busy
  - id: after
    depends: ask
    run: echo after_child >> %[1]s/runs
`, test.PosixQuote(string(dir)), ask))
	run.await(t, ir.NodeWaiting, "ask", "call")
	run.await(t, ir.NodeRunning, "long", "mixed")

	child, late, beside := run.child(t, 0, "call"), run.child(t, 1, "call"), run.child(t, 0, "mixed")
	for _, id := range []string{child, late, beside} {
		run.awaitIn(t, id, ir.NodeWaiting, "ask")
	}
	session := func(childRunID string) *api.AgentSession {
		_, nodes := run.read(t, childRunID)
		return nodes["ask"].AgentSession
	}
	post := func(childRunID, action string, body any, want int) string {
		t.Helper()
		url := run.url()
		if childRunID != "" {
			url += "/sub-dag-runs/" + childRunID
		}
		return run.server.Client().Post(url+"/steps/ask/"+action, body).ExpectStatus(want).Send(t).Body
	}
	sessions := map[string]string{late: *session(late).SessionId, beside: *session(beside).SessionId}
	restart := func(id string) {
		t.Helper()
		first := session(id).SessionId
		require.Contains(t, post(id, "agent-session/restart", nil, http.StatusOK), `"generation":2`)
		require.Eventually(t, func() bool {
			current := session(id)
			return current.State == api.AgentSessionStateWaiting && *current.SessionId != *first
		}, 20*time.Second, 50*time.Millisecond)
		sessions[id] = *session(id).SessionId
		run.awaitIn(t, id, ir.NodeWaiting, "ask")
	}
	restart("")
	restart(child)

	answer := func(id string, want int) string {
		t.Helper()
		body := map[string]any{"answers": [][]string{{"region of " + sessions[id]}}}
		return post(id, "agent-interactions/ask-"+sessions[id]+"/respond", body, want)
	}
	for _, id := range []string{"", child} {
		require.Contains(t, answer(id, http.StatusOK), `"resumed":true`)
		answer(id, http.StatusBadRequest)
	}
	run.await(t, ir.NodeSucceeded, "after_ask")
	run.awaitIn(t, child, ir.NodeSucceeded, "after")

	first, err := host.Ensure()
	require.NoError(t, err)
	agent.Kill(t)
	require.Eventually(t, func() bool {
		replaced, err := host.Ensure()
		return err == nil && replaced.InstanceID != first.InstanceID
	}, 20*time.Second, 50*time.Millisecond)
	for _, id := range []string{late, beside} {
		require.Contains(t, answer(id, http.StatusConflict), "is gone")
		require.Contains(t, post(id, "agent-session/restart", nil, http.StatusConflict), "cannot reach the agent session")
		require.Equal(t, api.AgentSessionStateWaiting, session(id).State)
	}
	run.await(t, ir.NodeRunning, "long", "mixed")
	dir.touch(t, "long")
	run.awaitEnd(t, ir.Waiting)

	require.Contains(t, answer(late, http.StatusConflict), "is gone")
	run.requireDecided(t, "", "gate", "approve", nil)
	run.await(t, ir.NodeRunning, "last")
	for _, id := range []string{late, beside} {
		require.Contains(t, answer(id, http.StatusConflict), "is gone")
		restart(id)
		answer(id, http.StatusOK)
		run.awaitIn(t, id, ir.NodeSucceeded, "after")
	}
	run.await(t, ir.NodeRunning, "last")
	dir.touch(t, "last")
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "after_ask", "after_child", "after_child", "after_child")
	var want []string
	for _, session := range sessions {
		want = append(want, fmt.Sprintf("%[1]s: [[region of %[1]s]]", session))
	}
	require.ElementsMatch(t, want, agent.Answers())
}
