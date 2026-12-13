// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec018_parallel_foreach_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// Enqueue accepts every child without a scheduler executing the runs.
func TestParallelEnqueue(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "parallel_dag_enqueue.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContains(
		"parallel-enqueue-results.txt",
		`"total": 2`,
		`"queued": 2`,
		`"name": "child-enqueue-item"`,
		`"queue": "parallel-enqueue-queue"`,
	)
}

// Stop must report an aborted run after the first fan-out item starts.
func TestParallelAbort(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	const runID = "spec018-abort"

	proc := dagu.StartWithEnv(env, "start", "--run-id="+runID, "parallel_timeout_abort.yaml")

	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		// Redirection creates the file before printf writes the marker.
		content, err := os.ReadFile(dagu.ProjectPath("started-one.txt"))
		if err == nil && string(content) == "started\n" {
			break
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("reading start marker: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("item one never started: %s", proc.FailureOutput())
		}
		select {
		case <-proc.Done():
			t.Fatalf("dagu start exited before item one started: %s", proc.FailureOutput())
		case <-time.After(50 * time.Millisecond):
		}
	}
	stopResult := dagu.RunWithEnv(env, "stop", "--run-id="+runID, "parallel_timeout_abort.yaml")
	stopResult.ExpectExitCode(0)

	select {
	case <-proc.Done():
	case <-time.After(harness.WaitTimeout(t)):
		t.Fatal("dagu start did not exit after dagu stop returned")
	}

	status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "parallel_timeout_abort.yaml")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Aborted")
}

// A tolerated child failure propagates partially_succeeded to the parent.
func TestParallelPartial(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	const runID = "spec018-partial"
	result := dagu.RunWithEnv(env, "start", "--run-id="+runID, "parallel_partially_succeeded.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContains(
		"parallel-partial-results.txt",
		`"total": 2`,
		`"succeeded": 2`,
		`"failed": 0`,
	)

	status := dagu.RunWithEnv(env, "status", "--run-id="+runID, "parallel_partially_succeeded.yaml")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "Partially Succeeded")
}

// The step outputs channel carries one entry per successful child DAG run in
// parallel item order, and a failed child contributes no entry, so index N
// addresses the Nth successful child rather than the Nth item.
func TestParallelOutputsChannel(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	// The failing child makes the fan-out report an error, which the parent
	// tolerates through continue_on but still surfaces as a non-zero exit.
	result := dagu.Run("start", "parallel_outputs_channel.yaml")
	result.ExpectExitCode(1)

	dagu.ExpectFileContains(
		"parallel-outputs-channel.txt",
		`[{"RESULT":"alpha"},{"RESULT":"gamma"}]`,
	)
	dagu.ExpectFileContains(
		"parallel-outputs-refs.txt",
		"first=alpha",
		"second=gamma",
	)
}
