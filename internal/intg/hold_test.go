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
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// setHold holds or releases a step of the run, or of a child run of it, and
// returns the reply.
func (r liveRun) setHold(t *testing.T, childRunID, step string, held bool, want int) string {
	t.Helper()
	body := api.SetStepHoldRequest{Hold: &held}
	if childRunID != "" {
		body.SubDAGRunId = &childRunID
	}
	return r.server.Client().Put(r.url()+"/steps/"+step+"/hold", body).ExpectStatus(want).Send(t).Body
}

// A step on hold and the steps after it wait while other branches go on. A
// release before the run gets there leaves no trace. The run then waits without
// a process, more steps can be held, and each release continues it. The retry of
// an earlier step keeps the hold.
func TestHoldStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	defer touch("go")
	run := startLiveRun(t, server, "hold-step", fmt.Sprintf(`type: graph
steps:
  - id: flaky
    run: test -f %[1]s/fixed
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: [build, flaky]
    run: echo deploy >> %[1]s/runs
  - id: verify
    depends: deploy
    run: echo verify >> %[1]s/runs
  - id: report
    depends: build
    run: echo report >> %[1]s/runs
`, test.PosixQuote(dir)))
	ran := func(want ...string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "runs"))
		require.NoError(t, err)
		require.ElementsMatch(t, want, strings.Fields(string(data)))
	}
	run.await(t, ir.NodeRunning, "build")
	run.await(t, ir.NodeFailed, "flaky")

	require.Contains(t, run.setHold(t, "", "build", true, http.StatusConflict), "cannot be held")
	for range 2 {
		run.setHold(t, "", "deploy", true, http.StatusOK)
	}
	touch("fixed")
	flaky := "flaky"
	server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{DagRunId: run.id, StepName: &flaky}).ExpectStatus(http.StatusOK).Send(t)
	run.await(t, ir.NodeSucceeded, "flaky")
	run.setHold(t, "", "report", true, http.StatusOK)
	run.setHold(t, "", "report", false, http.StatusOK)
	_, steps := run.read(t, "")
	require.Equal(t, api.NodeStatus(ir.NodeNotStarted), steps["deploy"].Status)
	require.NotNil(t, steps["deploy"].Hold)
	require.Nil(t, steps["report"].Hold)

	touch("go")
	run.awaitEnd(t, ir.Waiting)
	ran("report")
	_, steps = run.read(t, "")
	require.Equal(t, api.NodeStatus(ir.NodeWaiting), steps["deploy"].Status)
	require.NotNil(t, steps["deploy"].Hold)
	require.Equal(t, api.NodeStatus(ir.NodeNotStarted), steps["verify"].Status)

	run.setHold(t, "", "verify", true, http.StatusOK)
	run.setHold(t, "", "deploy", false, http.StatusOK)
	run.await(t, ir.NodeWaiting, "verify")
	run.awaitEnd(t, ir.Waiting)
	ran("report", "deploy")

	command := func(command *cobra.Command) error {
		return th.RunCommandWithError(t, command, test.CmdTest{Args: []string{command.Name(), "--run-id=" + run.id, "--step=verify", run.name}})
	}
	require.NoError(t, command(cmd.Hold()))
	require.NoError(t, command(cmd.Release()))
	run.awaitEnd(t, ir.Succeeded)
	ran("report", "deploy", "verify")
	_, steps = run.read(t, "")
	require.Nil(t, steps["verify"].Hold)
	require.Error(t, command(cmd.Hold()))
}

// A step of a child run is held by the ID of that run. The calling step then
// waits, the release continues both runs, and a stop ends both without the hold.
func TestHoldChildStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop_%t", stop), func(t *testing.T) {
			dir := t.TempDir()
			touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
			defer touch("go")
			name := fmt.Sprintf("hold-child-%t", stop)
			run := startLiveRun(t, server, name, fmt.Sprintf(`type: graph
steps:
  - id: call
    action: dag.run
    with:
      dag: %[2]s-leaf
  - id: after
    depends: call
    run: touch %[1]s/after
---
name: %[2]s-leaf
type: graph
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: build
    run: touch %[1]s/deployed
`, test.PosixQuote(dir), name))
			run.await(t, ir.NodeRunning, "call")
			var child string
			require.Eventually(t, func() bool {
				_, steps := run.read(t, "")
				if calls := steps["call"].SubRuns; calls == nil || len(*calls) == 0 {
					return false
				}
				child = run.child(t, 0, "call")
				_, steps = run.read(t, child)
				return steps["build"].Status == api.NodeStatus(ir.NodeRunning)
			}, 20*time.Second, 50*time.Millisecond)
			run.setHold(t, child, "deploy", true, http.StatusOK)
			touch("go")
			run.awaitEnd(t, ir.Waiting)
			_, steps := run.read(t, "")
			require.Equal(t, api.NodeStatus(ir.NodeWaiting), steps["call"].Status)
			require.Nil(t, steps["call"].Hold)
			require.NoFileExists(t, filepath.Join(dir, "deployed"))

			if stop {
				server.Client().Post(run.url()+"/stop", nil).ExpectStatus(http.StatusOK).Send(t)
				run.awaitEnd(t, ir.Aborted)
				ended, steps := run.read(t, child)
				require.Equal(t, api.Status(ir.Aborted), ended.Status)
				require.Nil(t, steps["deploy"].Hold)
				require.NoFileExists(t, filepath.Join(dir, "deployed"))
				return
			}
			run.setHold(t, child, "deploy", false, http.StatusOK)
			run.awaitEnd(t, ir.Succeeded)
			require.FileExists(t, filepath.Join(dir, "deployed"))
			require.FileExists(t, filepath.Join(dir, "after"))
		})
	}
}
