// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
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
	command := func(command *cobra.Command, step string) {
		t.Helper()
		root := &cobra.Command{Use: "root"}
		root.AddCommand(command)
		root.SetArgs(test.WithConfigFlag([]string{command.Name(), "--run-id=" + run.DAGRunID, "--step=" + step, run.Name}, f.coord.Config))
		require.NoError(t, root.ExecuteContext(f.coord.Context))
	}

	command(cmd.Hold(), "deploy")
	command(cmd.Hold(), "report")
	command(cmd.Release(), "report")
	stored, err := f.latestStoredStatus()
	require.NoError(t, err)
	require.Equal(t, ir.Running, stored.Status)
	require.NotNil(t, stored.Nodes[1].Hold)
	require.Nil(t, stored.Nodes[2].Hold)

	touch("go")
	waiting := f.waitForStatus(ir.Waiting, 20*time.Second)
	require.Equal(t, ir.NodeOnHold, waiting.Nodes[1].Status)
	require.Equal(t, []string{"report"}, ran())

	command(cmd.Release(), "deploy")
	ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
	f.assertWorkerID(ended, "worker-1")
	require.Nil(t, ended.Nodes[1].Hold)
	require.Equal(t, []string{"report", "deploy"}, ran())
}
