// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// Lines of the log of a step about the setup of its sandbox.
const (
	setupRuns  = "Dagu runs the setup of the sandbox.\n"
	setupEnded = "The setup of the sandbox ended after "
	setupWaits = "Another step runs a setup in the sandbox. This step waits until it ends.\n"
	setupRan   = "Another step ran the same setup.\n"
)

// awaitLogs waits until the error output of a step of the run of file that
// run started holds want.
func (h sandboxHost) awaitLogs(t *testing.T, file string, run *harness.Process, want string) {
	t.Helper()
	awaitText(t, func() string {
		if h.dagu.RunWithEnv(h.env, "status", file).ExitCode() != 0 {
			return "" // the run has not begun
		}
		var logs strings.Builder
		for _, s := range h.steps(t, file) {
			logs.WriteString(s.Stderr)
		}
		return logs.String()
	}, want, run.Done())
}

// The setup of a named sandbox runs once, as root in /root, before the
// command of the first step, and its output is in the log of that step. It
// is literal, and sees no variable of the DAG or the step, and no file of
// the working directory. A stop keeps its record, and dagu sandbox rm
// deletes it.
func TestSandboxSetup(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.WriteFile("marker", "")
	h.dagu.WriteFile("run_setup.yaml", fmt.Sprintf(`type: chain
working_dir: .
env:
  - FROM_DAG: dag-value
sandbox:
  name: conformance-setup
  image: %s
  setup: |
    echo "setup as $(id -un) in $PWD, FROM_DAG=${FROM_DAG:-unset}"
    test ! -e %q && echo "no marker"
    env > /root/setup-env
    echo ran >> /root/setup-runs
steps:
  - id: use
    env:
      - FROM_STEP: step-value
    run: cat /root/setup-runs
  - id: vars
    run: cat /root/setup-env
`, alpine, h.dagu.ProjectPath("marker")))

	steps := h.run(t, 0, "run_setup.yaml")
	use := steps["use"]
	require.Equal(t, "ran\n", use.Stdout, use.Stderr)
	require.Contains(t, use.Stderr, setupRuns+"setup as root in /root, FROM_DAG=unset\nno marker\n"+setupEnded)
	vars := steps["vars"]
	require.NotContains(t, vars.Stderr, "setup")
	require.Contains(t, vars.Stdout, "IS_SANDBOX=1\n")
	for _, name := range []string{"FROM_DAG", "FROM_STEP", "DAG_RUN_ID", "DAGU_"} {
		require.NotContains(t, vars.Stdout, name)
	}

	steps = h.run(t, 0, "run_setup.yaml")
	require.Equal(t, "ran\n", steps["use"].Stdout)
	require.Empty(t, steps["use"].Stderr)

	h.dagu.RunWithEnv(h.env, "sandbox", "stop", "conformance-setup").ExpectExitCode(0)
	steps = h.run(t, 0, "run_setup.yaml")
	require.Equal(t, "ran\n", steps["use"].Stdout)

	h.dagu.RunWithEnv(h.env, "sandbox", "rm", "conformance-setup").ExpectExitCode(0)
	steps = h.run(t, 0, "run_setup.yaml")
	require.Equal(t, "ran\n", steps["use"].Stdout)
	require.Contains(t, steps["use"].Stderr, setupRuns)
}

// DAGs that name one sandbox can have different setups, which add to each
// other, also when they start at once: each runs once.
func TestSandboxSetupTexts(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	for _, text := range []string{"a", "b"} {
		h.dagu.WriteFile("run_setup_"+text+".yaml", fmt.Sprintf(`working_dir: .
sandbox:
  name: conformance-setup
  image: %s
  setup: echo %s >> /root/texts
steps:
  - id: use
    run: sort /root/texts
`, alpine, text))
	}

	a := h.dagu.StartWithEnv(h.env, "start", "run_setup_a.yaml")
	b := h.dagu.StartWithEnv(h.env, "start", "run_setup_b.yaml")
	require.Equal(t, 0, a.ExitCode(), a.FailureOutput())
	require.Equal(t, 0, b.ExitCode(), b.FailureOutput())
	for _, file := range []string{"run_setup_a.yaml", "run_setup_b.yaml"} {
		use := h.run(t, 0, file)["use"]
		require.Equal(t, "a\nb\n", use.Stdout)
		require.NotContains(t, use.Stderr, setupRuns)
	}
}

// Of two steps that need one setup at once, one runs it, and the log of the
// other says that it waits until it ended.
func TestSandboxSetupWaits(t *testing.T) {
	t.Parallel()

	const file = "run_setup_waits.yaml"
	h := newSandboxHost(t)
	run := h.dagu.StartWithEnv(h.env, "start", file)
	h.awaitLogs(t, file, run, setupWaits)
	h.dagu.RunWithEnv(h.env, "sandbox", "shell", "conformance-setup", "--", "touch", "/root/go").ExpectExitCode(0)
	require.Equal(t, 0, run.ExitCode(), run.FailureOutput())

	steps := h.steps(t, file)
	logs := []string{steps["one"].Stderr, steps["two"].Stderr}
	if strings.Contains(logs[0], setupWaits) {
		logs[0], logs[1] = logs[1], logs[0]
	}
	require.Contains(t, logs[0], setupRuns)
	require.NotContains(t, logs[0], setupWaits)
	require.Contains(t, logs[1], setupWaits+setupRan)
	require.NotContains(t, logs[1], setupRuns)
	require.Equal(t, "ran\n", steps["one"].Stdout)
	require.Equal(t, "ran\n", steps["two"].Stdout)
}

// A setup stops at the first command that fails, and fails its step before
// the command of the step. It runs again at the next step, and a repaired
// text runs on top of what the failed one left.
func TestSandboxSetupFails(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	write := func(setup string) {
		h.dagu.WriteFile("run_setup_fails.yaml", fmt.Sprintf(`working_dir: .
sandbox:
  name: conformance-setup
  image: %s
  setup: |
%s
steps:
  - id: use
    run: echo command ran
`, alpine, setup))
	}

	write("    echo broken | tee -a /root/tries\n    false\n    echo not reached")
	for range 2 {
		use := h.run(t, 1, "run_setup_fails.yaml")["use"]
		require.Equal(t, "failed", use.Status)
		require.Contains(t, use.Error, "the setup of the sandbox failed: exit status 1\nrecent output of the setup (tail):\nbroken")
		require.NotContains(t, use.Stderr, "not reached")
		require.Empty(t, use.Stdout)
	}

	write("    wc -l < /root/tries")
	use := h.run(t, 0, "run_setup_fails.yaml")["use"]
	require.Equal(t, "command ran\n", use.Stdout)
	require.Contains(t, use.Stderr, setupRuns+"2\n")
}

// A timeout of a step ends its wait for the setup of another step, and its
// own setup. The error of the step names the setup after the timeout, and
// the text runs again in the next run.
func TestSandboxSetupTimeout(t *testing.T) {
	t.Parallel()

	const file = "run_setup_timeout.yaml"
	h := newSandboxHost(t)
	hold := h.dagu.StartWithEnv(h.env, "start", "run_setup_hold.yaml")
	h.awaitLogs(t, "run_setup_hold.yaml", hold, setupRuns)
	waited := h.run(t, 1, file)["use"]
	require.Equal(t, "failed", waited.Status)
	require.Contains(t, waited.Error, "step timed out after ")
	require.Contains(t, waited.Error, "\nthe setup of the sandbox failed: the step waited for the setup of another step")
	require.Contains(t, waited.Stderr, setupWaits)
	require.NotContains(t, waited.Stderr, setupRuns)
	h.dagu.RunWithEnv(h.env, "sandbox", "shell", "conformance-setup", "--", "touch", "/root/go").ExpectExitCode(0)
	require.Equal(t, 0, hold.ExitCode(), hold.FailureOutput())

	for range 2 {
		use := h.run(t, 1, file)["use"]
		require.Equal(t, "failed", use.Status)
		require.Contains(t, use.Error, "step timed out after ")
		require.Contains(t, use.Error, "\nthe setup of the sandbox failed: signal: SIGKILL\nrecent output of the setup (tail):\nbegan")
		require.Contains(t, use.Stderr, setupRuns+"began\n")
		require.Empty(t, use.Stdout)
	}
}

// A stop of a step ends its setup, and the step stops before its command.
// The text runs again in the next run.
func TestSandboxSetupStop(t *testing.T) {
	t.Parallel()

	const file = "run_setup_stop.yaml"
	h := newSandboxHost(t)
	run := h.dagu.StartWithEnv(h.env, "start", file)
	h.awaitLogs(t, file, run, setupRuns)
	h.dagu.RunWithEnv(h.env, "stop", file).ExpectExitCode(0)
	select {
	case <-run.Done():
	case <-time.After(sandboxCommandTimeout):
		t.Fatal("the run did not end after the stop")
	}
	use := h.steps(t, file)["use"]
	require.Equal(t, "aborted", use.Status)
	require.Empty(t, use.Stdout)

	h.dagu.RunWithEnv(h.env, "sandbox", "shell", "conformance-setup", "--", "touch", "/root/go").ExpectExitCode(0)
	use = h.run(t, 0, file)["use"]
	require.Equal(t, "ran\nran\n", use.Stdout)
	require.Contains(t, use.Stderr, setupRuns)
}

// A sandbox without a name runs its setup in each run.
func TestSandboxSetupOfRun(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	for range 2 {
		look := h.run(t, 0, "run_setup_unnamed.yaml")["look"]
		require.Equal(t, "ran\n", look.Stdout)
		require.Contains(t, look.Stderr, setupRuns)
	}
}
