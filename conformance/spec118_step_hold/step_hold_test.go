// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec118_step_hold_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// The process of a run that waits only for a step on hold exits, and the release
// continues the run in the foreground.
func TestHoldAndRelease(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	const runID, dag = "spec118-hold", "hold.yaml"
	on := func(command, step string) *harness.Result {
		return dagu.RunWithEnv(env, command, "--run-id="+runID, "--step="+step, dag)
	}

	process := dagu.StartWithEnv(env, "start", "--run-id="+runID, dag)
	defer process.Stop()
	dagu.WaitForStatus(env, runID, dag, "Running")
	for _, step := range []string{"deploy", "report"} {
		on("hold", step).ExpectExitCode(0)
	}
	on("release", "report").ExpectExitCode(0)

	dagu.WriteFile("go", "")
	select {
	case <-process.Done():
	case <-time.After(harness.WaitTimeout(t)):
		require.FailNow(t, "the run did not park", "%s", process.Output())
	}
	dagu.WaitForStatus(env, runID, dag, "Waiting")
	dagu.ExpectTextFileContent("report.txt", "reported\n")
	dagu.ExpectNoFile("deploy.txt")

	on("release", "deploy").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, dag, "Succeeded")
	dagu.ExpectTextFileContent("deploy.txt", "deployed\n")
	on("hold", "deploy").ExpectNonZeroExitCode()
}
