// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestConfigQueueAdmitsAcrossProjects proves Spec 102 "Queues": the runs of
// every project that use a queue defined in config.yaml wait in one store
// in <data_dir>/server/, and the queue's one limit holds across projects,
// so with a limit of one the two projects' runs never overlap.
func TestConfigQueueAdmitsAcrossProjects(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "config.yaml"),
		[]byte("queues:\n  enabled: true\n  config:\n    - name: shared\n      max_active_runs: 1\n"), 0o600))
	marks := t.TempDir()
	for _, p := range []string{"intraday", "day-ahead"} {
		path := filepath.Join(in.home, "projects", p, "batch.yaml")
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, "queue: shared\nsteps:\n"+
			"  - run: |\n"+
			"      if [ -e '%[1]s/running' ]; then touch '%[1]s/overlap'; fi\n"+
			"      touch '%[1]s/running'\n"+
			"      sleep 2\n"+
			"      rm '%[1]s/running'\n"+
			"      touch '%[1]s/done-'\"$DAGU_PROJECT\"\n",
			filepath.ToSlash(marks)), 0o600))
		in.run(t, "enqueue", "--project", p, "batch").ExpectExitCode(0)
	}
	items, err := filepath.Glob(filepath.Join(in.home, "data", "server", "queues", "shared", "item_*.json"))
	require.NoError(t, err)
	require.Len(t, items, 2, "both projects' runs wait in the server-wide store")

	env := append(slices.Clone(in.env), fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t)))
	scheduler := in.dagu.StartWithEnv(env, "scheduler")
	t.Cleanup(func() {
		if t.Failed() {
			scheduler.Stop()
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})
	require.Eventually(t, func() bool {
		_, errA := os.Stat(filepath.Join(marks, "done-intraday"))
		_, errB := os.Stat(filepath.Join(marks, "done-day-ahead"))
		return errA == nil && errB == nil
	}, harness.WaitTimeout(t), 100*time.Millisecond, "both queued runs did not finish")
	require.NoFileExists(t, filepath.Join(marks, "overlap"), "the two projects' runs ran at once")
}
