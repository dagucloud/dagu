// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// A child DAG called by a relative path is looked up beside the file of the DAG
// that calls it, however the run starts, and never in the working directory of
// the process, which holds another DAG of that name here.
func TestChildBesideParentFile(t *testing.T) {
	const (
		callKid = "steps:\n  - {id: kid, action: dag.run, with: {dag: ./kid}}\n"
		runID   = "run"
	)
	setup := func(t *testing.T, parent string) (test.Command, string) {
		t.Helper()
		th := test.SetupCommand(t)
		file := th.CreateDAGFile(t, filepath.Join("team", "parent.yaml"), parent)
		th.CreateDAGFile(t, filepath.Join("team", "kid.yaml"), "steps:\n  - {id: beside_parent, run: \"true\"}\n")
		workDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "kid.yaml"), []byte("steps:\n  - {id: in_work_dir, run: \"true\"}\n"), 0o600))
		t.Chdir(workDir)
		return th, file
	}
	enqueue := func(t *testing.T, th test.Command, file string) {
		t.Helper()
		th.RunCommand(t, cmd.Enqueue(), test.CmdTest{Args: []string{"enqueue", "--run-id=" + runID, file}})
	}
	// A queued run starts as a retry of its record.
	retry := test.CmdTest{Args: []string{"retry", "--run-id=" + runID, "parent"}}
	// ranKid returns the ID of the step that the child of the finished run ran.
	ranKid := func(t *testing.T, th test.Command) string {
		t.Helper()
		statuses, err := th.DAGRunRepository.RecentStatuses(th.Context, "parent", 2)
		require.NoError(t, err)
		for _, parent := range statuses {
			if parent.Status != ir.Succeeded {
				continue
			}
			call := parent.Nodes[len(parent.Nodes)-1]
			require.Len(t, call.SubRuns, 1)
			child, err := th.DAGRunRepository.FindSubAttempt(th.Context, parent.DAGRun(), call.SubRuns[0].DAGRunID)
			require.NoError(t, err)
			status, err := child.ReadStatus(th.Context)
			require.NoError(t, err)
			return status.Nodes[0].Step.ID
		}
		require.Fail(t, "no run of the parent succeeded")
		return ""
	}

	t.Run("QueuedRun", func(t *testing.T) {
		th, file := setup(t, callKid)
		enqueue(t, th, file)
		th.RunCommand(t, cmd.Retry(), retry)
		assert.Equal(t, "beside_parent", ranKid(t, th))
	})

	t.Run("QueuedRunWithoutChild", func(t *testing.T) {
		th, file := setup(t, callKid)
		require.NoError(t, os.Remove(filepath.Join(filepath.Dir(file), "kid.yaml")))
		enqueue(t, th, file)
		require.ErrorIs(t, th.RunCommandWithError(t, cmd.Retry(), retry), persis.ErrDAGNotFound)
	})

	t.Run("RestartOfQueuedRun", func(t *testing.T) {
		release := newHoldFile(t)
		th, file := setup(t, fmt.Sprintf(
			"steps:\n  - {id: hold, run: %q}\n  - {id: kid, depends: hold, action: dag.run, with: {dag: ./kid}}\n",
			holdUntilFileExistsCommand(release),
		))
		enqueue(t, th, file)
		retried := make(chan struct{})
		go func() {
			defer close(retried)
			// The restart stops this run.
			_ = th.ExecuteCommand(cmd.Retry(), retry)
		}()
		require.Eventually(t, func() bool {
			statuses, err := th.DAGRunRepository.RecentStatuses(th.Context, "parent", 1)
			return err == nil && len(statuses) == 1 && statuses[0].Status == ir.Running &&
				statuses[0].Nodes[0].Status == ir.NodeRunning
		}, commandLogWaitTimeout(), 50*time.Millisecond)
		released := releaseHoldFileWhenRecentStatusCountAtLeast(t, th, "parent", 2, release)
		th.RunCommand(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", "parent"}})
		require.NoError(t, <-released)
		<-retried
		assert.Equal(t, "beside_parent", ranKid(t, th))
	})

	t.Run("StartOfCopy", func(t *testing.T) {
		th, file := setup(t, callKid)
		copied := filepath.Join(t.TempDir(), "parent.yaml")
		require.NoError(t, os.WriteFile(copied, []byte(callKid), 0o600))
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--source-file=" + file, copied}})
		assert.Equal(t, "beside_parent", ranKid(t, th))
	})
}
