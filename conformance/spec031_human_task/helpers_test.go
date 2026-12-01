// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec031_human_task_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

func sharedEnv(t *testing.T) []string {
	t.Helper()
	return []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
}

func startWaiting(t *testing.T, dagu *harness.Runner, env []string, runID, file string, extraArgs ...string) {
	t.Helper()
	_ = startWaitingWithScheduler(t, dagu, env, runID, file, extraArgs...)
}

func startWaitingWithScheduler(
	t *testing.T,
	dagu *harness.Runner,
	env []string,
	runID string,
	file string,
	extraArgs ...string,
) *harness.Process {
	t.Helper()
	queueProcessor := dagu.StartWithEnv(env, "scheduler", "--dags="+dagu.ProjectPath("."))
	select {
	case <-queueProcessor.Done():
		require.FailNowf(t, "scheduler exited during startup", "%s", queueProcessor.FailureOutput())
	case <-time.After(100 * time.Millisecond):
	}

	args := []string{"start", "--run-id=" + runID}
	args = append(args, extraArgs...)
	args = append(args, file)
	result := dagu.RunWithEnv(env, args...)
	result.ExpectExitCode(0)

	status := dagu.WaitForStatus(env, runID, file, "Waiting")
	status.ExpectStderr("")
	return queueProcessor
}

func complete(t *testing.T, dagu *harness.Runner, env []string, runID, step, file string, inputs ...string) *harness.Result {
	t.Helper()
	args := []string{"human-task", "complete", "--run-id=" + runID, "--step=" + step}
	args = append(args, inputs...)
	args = append(args, fixtureDAGName(file))
	return dagu.RunWithEnv(env, args...)
}

func pushBack(t *testing.T, dagu *harness.Runner, env []string, runID, step, file string, inputs ...string) *harness.Result {
	t.Helper()
	args := []string{"human-task", "push-back", "--run-id=" + runID, "--step=" + step}
	args = append(args, inputs...)
	args = append(args, fixtureDAGName(file))
	return dagu.RunWithEnv(env, args...)
}

func fixtureDAGName(file string) string {
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	return "spec031_" + base
}
