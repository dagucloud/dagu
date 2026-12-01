// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec109_login_shell_path

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

const toolDAG = "login_path_tool.yaml"

// A scheduler started with a minimal PATH gives the runs it launches the PATH
// of the login shell, whose profile adds the only directory with the tool.
func TestSchedulerRunsTakeLoginShellPath(t *testing.T) {
	t.Parallel()
	dagu, env := newScheduler(t, "always")

	dagu.RunWithEnv(env, "enqueue", "--run-id=spec109-always", toolDAG).ExpectExitCode(0)
	dagu.WaitForStatus(env, "spec109-always", toolDAG, "Succeeded")
}

func TestSchedulerRunsKeepProcessPathWithNever(t *testing.T) {
	t.Parallel()
	dagu, env := newScheduler(t, "never")

	dagu.RunWithEnv(env, "enqueue", "--run-id=spec109-never", toolDAG).ExpectExitCode(0)
	dagu.WaitForStatus(env, "spec109-never", toolDAG, "Failed")
}

// newScheduler starts `dagu scheduler` with login_shell_path set to mode, a
// PATH without the tool, and /bin/sh as the login shell of a home whose
// .profile puts the tool on the PATH. It returns the runner and the
// environment that commands of the same Dagu home take.
func newScheduler(t *testing.T, mode string) (*harness.Runner, []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Spec 109 does not apply on Windows")
	}
	dagu := harness.NewRunner(t)
	home := t.TempDir()
	tools := filepath.Join(home, "tools")
	require.NoError(t, os.Mkdir(tools, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(tools, "spec109-tool"), []byte("#!/bin/sh\necho found\n"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".profile"), []byte("export PATH=\""+tools+":$PATH\"\n"), 0o600))

	env := []string{
		"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu"),
		"DAGU_LOGIN_SHELL_PATH=" + mode,
		"HOME=" + home,
		"SHELL=/bin/sh",
		"PATH=/usr/bin:/bin",
	}
	scheduler := dagu.StartWithEnv(env, "scheduler", "--dags="+dagu.ProjectPath("."))
	t.Cleanup(scheduler.Stop)
	return dagu, env
}
