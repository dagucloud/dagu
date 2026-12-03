// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/test"
)

func TestSchedulerCommand(t *testing.T) {
	t.Parallel()

	t.Run("StartScheduler", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		cancelWhenLogContains(t, th, "Scheduler started")

		th.RunCommand(t, cmd.Scheduler(), test.CmdTest{
			Args:        []string{"scheduler"},
			ExpectedOut: []string{"Scheduler started", "Scheduler stopped"},
		})
	})
	t.Run("StartSchedulerWithConfig", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		cancelWhenLogContains(t, th, "Scheduler started", "dagu_test")

		// The test's home keeps the scheduler lock apart from other tests.
		th.RunCommand(t, cmd.Scheduler(), test.CmdTest{
			Args:        []string{"scheduler", "--config", test.TestdataPath(t, "cli/config_test.yaml"), "--dagu-home", filepath.Dir(th.Config.Paths.DataDir)},
			ExpectedOut: []string{"dagu_test"},
		})
	})
	t.Run("WarnTestNamedDAG", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		th.CreateDAGFile(t, "smoke.test.yaml", testNamedDAG)
		cancelWhenLogContains(t, th, "Scheduler started")

		th.RunCommand(t, cmd.Scheduler(), test.CmdTest{
			Args:        []string{"scheduler"},
			ExpectedOut: []string{"smoke.test.yaml reads as a DAG"},
		})
	})
}
