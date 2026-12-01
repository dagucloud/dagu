// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package cmd_test

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Supervisors must remain alive until signaled runners persist terminal state.
func TestSignalPropagation(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"server", "scheduler", "start-all"} {
		for _, shutdownSignal := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
			t.Run(commandName+"/"+shutdownSignal.String(), func(t *testing.T) {
				t.Parallel()
				run := startSignalRun(t, commandName, 10)
				require.NoError(t, run.command.Process.Signal(shutdownSignal))
				run.waitForFile(t, run.stopped)
				run.assertAlive(t, 200*time.Millisecond)
				releaseHoldFile(t, run.release)
				require.NoError(t, run.wait(t))
				_, err := os.Stat(run.cleaned)
				require.NoError(t, err, "supervisor exited before step cleanup")
				data, err := os.ReadFile(run.stopped)
				require.NoError(t, err)
				want := "TERM"
				if shutdownSignal == syscall.SIGINT {
					want = "INT"
				}
				require.Equal(t, want, string(data))
				run.assertStatus(t, ir.Aborted)
			})
		}
	}
}

// A supervisor with a drain timeout waits for a run to end on its own, and
// sends it no signal.
func TestSignalDrain(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"server", "scheduler", "start-all"} {
		t.Run(commandName, func(t *testing.T) {
			t.Parallel()
			run := startSignalRunWithEnv(t, commandName, 10, []string{"DAGU_SIGNAL_DRAIN_TIMEOUT=60s"}, finishOnRelease)
			require.NoError(t, run.command.Process.Signal(syscall.SIGTERM))
			run.assertAlive(t, 500*time.Millisecond)
			require.NoFileExists(t, run.stopped, "the run was signaled during the drain")
			releaseHoldFile(t, run.release)
			require.NoError(t, run.wait(t))
			require.NoFileExists(t, run.stopped, "the run was signaled")
			run.assertStatus(t, ir.Succeeded)
		})
	}
}

// finishOnRelease makes the probe of startSignalRun end on its own, and
// succeed, once its release file appears.
func finishOnRelease(yaml string) string {
	release := regexp.MustCompile(`while \[ ! -f (\S+) \]`).FindStringSubmatch(yaml)[1]
	return strings.Replace(yaml, "while :; do", "while [ ! -f "+release+" ]; do", 1) + "      exit 0\n"
}

// A supervisor must finish shutdown while a runner's startup secret stays blocked.
func TestSignalDuringStartup(t *testing.T) {
	t.Parallel()
	for _, shutdownSignal := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(shutdownSignal.String(), func(t *testing.T) {
			t.Parallel()
			th := test.SetupCommand(t, test.WithBuiltExecutable())
			dir := t.TempDir()
			fifo := filepath.Join(dir, "secret")
			require.NoError(t, syscall.Mkfifo(fifo, 0600))
			secretFile, err := os.OpenFile(fifo, os.O_RDWR, 0600)
			require.NoError(t, err)
			marker := filepath.Join(dir, "executed")
			dag := th.DAG(t, fmt.Sprintf(`
max_clean_up_time_sec: 1
secrets:
  - name: TOKEN
    provider: file
    key: %q
steps:
  - script: %q
`, fifo, "printf done > "+test.PosixQuote(marker)))
			logFile, err := os.Create(filepath.Join(dir, "supervisor.log"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = logFile.Close() })
			command := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"scheduler"}, th.Config)...) //nolint:gosec // Test executes the repository binary.
			command.Env = append(th.ChildEnv, "DAGU_SIGNAL_PROPAGATION=true", "GOMAXPROCS=1")
			command.Stdout = logFile
			command.Stderr = logFile
			// The scheduler's first queue scan dispatches the queued run.
			enqueue := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"enqueue", dag.Location}, th.Config)...) //nolint:gosec // Test executes the repository binary.
			enqueue.Env = command.Env
			require.NoError(t, enqueue.Run())
			require.NoError(t, command.Start())
			done := make(chan error, 1)
			go func() { done <- command.Wait() }()
			exited := false
			t.Cleanup(func() {
				_, _ = secretFile.Write([]byte("fixture"))
				_ = secretFile.Close()
				if !exited {
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						terminateTestCommand(command, done)
					}
				}
			})
			require.Eventually(t, func() bool {
				data, _ := os.ReadFile(logFile.Name())
				return strings.Contains(string(data), "Scheduler started")
			}, commandLogWaitTimeout(), 20*time.Millisecond)
			require.Eventually(t, func() bool {
				found := false
				_ = filepath.WalkDir(th.Config.Paths.LogDir, func(path string, entry fs.DirEntry, err error) error {
					if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".log") {
						data, _ := os.ReadFile(path)
						found = found || strings.Contains(string(data), "Resolving secrets")
					}
					return nil
				})
				return found
			}, commandLogWaitTimeout(), 20*time.Millisecond)
			require.NoError(t, command.Process.Signal(shutdownSignal))
			select {
			case err := <-done:
				exited = true
				require.NoError(t, err)
			case <-time.After(3 * time.Second):
				t.Fatal("supervisor waited for blocked startup beyond the cleanup deadline")
			}
			dag.AssertLatestStatus(t, ir.Aborted)
			_, err = os.Stat(marker)
			require.ErrorIs(t, err, os.ErrNotExist, "step started after shutdown")
		})
	}
}

// Runner cleanup can outlast start-all's separate service shutdown budget.
func TestSignalCleanupBeyondServiceTimeout(t *testing.T) {
	t.Parallel()
	run := startSignalRun(t, "start-all", 50)
	require.NoError(t, run.command.Process.Signal(syscall.SIGTERM))
	run.waitForFile(t, run.stopped)
	run.assertAlive(t, 31*time.Second)
	releaseHoldFile(t, run.release)
	require.NoError(t, run.wait(t))
	_, err := os.Stat(run.cleaned)
	require.NoError(t, err)
	run.assertStatus(t, ir.Aborted)
}

func TestSignalCleanupTimeout(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"server", "scheduler", "start-all"} {
		for _, scenario := range []string{"Step", "Repeat"} {
			t.Run(commandName+"/"+scenario, func(t *testing.T) {
				t.Parallel()
				run := startSignalRun(t, commandName, 1, func(yaml string) string {
					switch scenario {
					case "Repeat":
						yaml += "    repeat_policy:\n      repeat: while\n      condition: \"true\"\n      expected: \"true\"\n"
					}
					return yaml
				})
				require.NoError(t, run.command.Process.Signal(syscall.SIGTERM))
				// The run finish time includes handlers. Service shutdown has its
				// own budget and can finish later.
				require.Eventually(t, func() bool {
					status, err := run.th.DAGRunMgr.GetLatestStatus(run.th.Context, run.dag.DAG)
					return err == nil && status.Status == ir.Aborted && status.FinishedAt != ""
				}, 5*time.Second, 20*time.Millisecond, "runner exceeded the cleanup deadline: %s", run.output())
				require.NoError(t, run.wait(t))
				_, err := os.Stat(run.cleaned)
				require.ErrorIs(t, err, os.ErrNotExist)
				run.assertStatus(t, ir.Aborted)
			})
		}
	}
}

func TestSignalHandlerBudgets(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"server", "scheduler", "start-all"} {
		t.Run(commandName, func(t *testing.T) {
			t.Parallel()
			marker := filepath.Join(t.TempDir(), "exited")
			run := startSignalRun(t, commandName, 1, func(yaml string) string {
				return yaml + fmt.Sprintf("handler_on:\n  abort:\n    script: sleep 2\n  exit:\n    script: %q\n", "printf done > "+test.PosixQuote(marker))
			})
			releaseHoldFile(t, run.release)
			require.NoError(t, run.command.Process.Signal(syscall.SIGTERM))
			require.NoError(t, run.wait(t))
			data, err := os.ReadFile(marker)
			require.NoError(t, err, "supervisor exited before handlers: %s", run.output())
			require.Equal(t, "done", string(data))
			status, err := run.th.DAGRunMgr.GetLatestStatus(run.th.Context, run.dag.DAG)
			require.NoError(t, err)
			require.Equal(t, ir.Aborted, status.Status)
			require.Equal(t, ir.NodeSucceeded, status.OnAbort.Status)
			require.Equal(t, ir.NodeSucceeded, status.OnExit.Status)
		})
	}
}

// Lifecycle handlers retain their own execution budgets after a CLI stop.
// The abort handler holds until the step cleanup budget has passed and the
// run's cancel poll has redelivered the stop.
func TestStopHandlers(t *testing.T) {
	t.Parallel()
	const cleanupBudget = time.Second
	th := test.SetupCommand(t, test.WithBuiltExecutable())
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	aborting := filepath.Join(dir, "aborting")
	release := newHoldFile(t)
	aborted := filepath.Join(dir, "aborted")
	exited := filepath.Join(dir, "exited")
	dag := th.DAG(t, fmt.Sprintf(`
max_clean_up_time_sec: %d
steps:
  - script: |
      printf ready > %s
      sleep 60
handler_on:
  abort:
    script: |
      printf started > %s
      (%s) && printf done > %s
  exit:
    script: printf done > %s
`, int(cleanupBudget.Seconds()), test.PosixQuote(ready), test.PosixQuote(aborting), holdUntilFileExistsCommand(release), test.PosixQuote(aborted), test.PosixQuote(exited)))
	command := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"start", dag.Location}, th.Config)...) //nolint:gosec // Test executes the repository binary.
	command.Env = append(th.ChildEnv, "DAGU_SIGNAL_PROPAGATION=false")
	logFile, err := os.CreateTemp(dir, "run-*.log")
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	command.Stdout, command.Stderr = logFile, logFile
	require.NoError(t, command.Start())
	waitCh := make(chan error, 1)
	go func() { waitCh <- command.Wait() }()
	run := &signalRun{th: th, dag: dag, command: command, waitCh: waitCh, logFile: logFile}
	t.Cleanup(func() {
		if !run.exited {
			terminateTestCommand(command, waitCh)
		}
	})
	run.waitForFile(t, ready)
	stop := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"stop", dag.Location}, th.Config)...) //nolint:gosec // Test executes the repository binary.
	stop.Env = command.Env
	output, err := stop.CombinedOutput()
	require.NoError(t, err, "output: %s", output)
	run.waitForFile(t, aborting)
	// The stop set its cleanup deadline before the handler started, so a poll
	// logged after this wait falls past that deadline. The output only grows,
	// so a match past the offset is a poll that ran after the wait.
	time.Sleep(cleanupBudget)
	offset := len(run.output())
	// A run that exits first ends the wait, so the checks below name the
	// handler that ended early.
	var exitErr error
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	timeout := time.After(commandLogWaitTimeout())
	for !run.exited && !strings.Contains(run.output()[offset:], "Cancel request found for attempt") {
		select {
		case exitErr = <-waitCh:
			run.exited = true
		case <-timeout:
			t.Fatalf("run did not poll its cancel request; output: %s", run.output())
		case <-poll.C:
		}
	}
	releaseHoldFile(t, release)
	if !run.exited {
		exitErr = run.wait(t)
	}
	for _, marker := range []string{aborted, exited} {
		data, err := os.ReadFile(marker)
		require.NoError(t, err, "handler did not complete: %s", run.output())
		require.Equal(t, "done", string(data))
	}
	require.NoError(t, exitErr)
	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.Aborted, status.Status)
	require.Equal(t, ir.NodeSucceeded, status.OnAbort.Status)
	require.Equal(t, ir.NodeSucceeded, status.OnExit.Status)
}

// A cleanup command must survive automatic resends until the DAG deadline,
// including standalone runs without supervisor signal propagation.
func TestSignalCleanupWithoutPropagation(t *testing.T) {
	t.Parallel()
	th := test.SetupCommand(t, test.WithBuiltExecutable())
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	cleaned := filepath.Join(dir, "cleaned")
	dag := th.DAG(t, fmt.Sprintf(`
max_clean_up_time_sec: 20
steps:
  - id: probe
    run: |
      cleanup() {
        trap - TERM INT
        sleep 8 && printf done > %s
        exit 0
      }
      trap cleanup TERM INT
      printf ready > %s
      while :; do sleep 0.05; done
    with:
      shell: /bin/sh
`, test.PosixQuote(cleaned), test.PosixQuote(ready)))
	command := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"start", dag.Location}, th.Config)...) //nolint:gosec // Test executes the repository binary.
	command.Env = append(th.ChildEnv, "DAGU_SIGNAL_PROPAGATION=false")
	logFile, err := os.CreateTemp(dir, "run-*.log")
	require.NoError(t, err)
	defer func() { _ = logFile.Close() }()
	command.Stdout = logFile
	command.Stderr = logFile
	require.NoError(t, command.Start())
	waitCh := make(chan error, 1)
	go func() { waitCh <- command.Wait() }()
	run := &signalRun{th: th, dag: dag, command: command, waitCh: waitCh, logFile: logFile}
	t.Cleanup(func() {
		_ = th.DAGRunMgr.Stop(th.Context, dag.DAG, "")
		if !run.exited {
			terminateTestCommand(command, waitCh)
		}
	})
	run.waitForFile(t, ready)
	require.NoError(t, command.Process.Signal(syscall.SIGTERM))
	require.NoError(t, run.wait(t))
	_, err = os.Stat(cleaned)
	require.NoError(t, err, "cleanup was interrupted before its deadline: %s", run.output())
	run.assertStatus(t, ir.Aborted)
}

func TestSecondSignalDuringRunCleanup(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"server", "scheduler", "start-all"} {
		t.Run(commandName, func(t *testing.T) {
			t.Parallel()
			run := startSignalRun(t, commandName, 10)
			require.NoError(t, run.command.Process.Signal(syscall.SIGINT))
			run.waitForFile(t, run.stopped)
			run.assertAlive(t, 200*time.Millisecond)
			require.NoError(t, run.command.Process.Signal(syscall.SIGINT))
			var exitErr *exec.ExitError
			require.ErrorAs(t, run.wait(t), &exitErr)
			status, ok := exitErr.Sys().(syscall.WaitStatus)
			require.True(t, ok)
			require.Equal(t, syscall.SIGINT, status.Signal())
		})
	}
}

// Container runtimes and service managers can deliver SIGTERM more than once,
// for example to a whole process group and again through a relay such as
// sudo. Unlike a second SIGINT, a repeated SIGTERM must not cut runner
// cleanup short.
func TestRepeatedTerminateDuringRunCleanup(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"server", "scheduler", "start-all"} {
		t.Run(commandName, func(t *testing.T) {
			t.Parallel()
			run := startSignalRun(t, commandName, 10)
			require.NoError(t, run.command.Process.Signal(syscall.SIGTERM))
			run.waitForFile(t, run.stopped)
			require.NoError(t, run.command.Process.Signal(syscall.SIGTERM))
			run.assertAlive(t, 200*time.Millisecond)
			releaseHoldFile(t, run.release)
			require.NoError(t, run.wait(t))
			_, err := os.Stat(run.cleaned)
			require.NoError(t, err, "supervisor exited before step cleanup")
			run.assertStatus(t, ir.Aborted)
		})
	}
}

// A standalone coordinator must unregister before it exits on a signal.
func TestCoordinatorSignalShutdown(t *testing.T) {
	t.Parallel()
	for _, shutdownSignal := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(shutdownSignal.String(), func(t *testing.T) {
			t.Parallel()
			th := test.SetupCommand(t, test.WithBuiltExecutable())
			args := test.WithConfigFlag([]string{"coordinator", "--coordinator.port=" + findPort(t), "--coordinator.health-port=0"}, th.Config)
			command := exec.Command(th.Config.Paths.Executable, args...) //nolint:gosec // Test executes the repository binary.
			command.Env = th.ChildEnv
			logFile, err := os.CreateTemp(t.TempDir(), "coordinator-*.log")
			require.NoError(t, err)
			t.Cleanup(func() { _ = logFile.Close() })
			command.Stdout, command.Stderr = logFile, logFile
			require.NoError(t, command.Start())
			waitCh := make(chan error, 1)
			go func() { waitCh <- command.Wait() }()
			run := &signalRun{th: th, command: command, waitCh: waitCh, logFile: logFile}
			t.Cleanup(func() {
				if !run.exited {
					terminateTestCommand(command, waitCh)
				}
			})
			require.Eventually(t, func() bool {
				return strings.Contains(run.output(), "Registered with service registry")
			}, commandLogWaitTimeout(), 20*time.Millisecond, "output: %s", run.output())
			require.NoError(t, command.Process.Signal(shutdownSignal))
			require.NoError(t, run.wait(t), "output: %s", run.output())
			entries, err := os.ReadDir(filepath.Join(th.Config.Paths.ServiceRegistryDir, "coordinator"))
			require.NoError(t, err)
			require.Empty(t, entries, "registry entry left behind")
		})
	}
}

// SIGHUP and SIGQUIT end a process that hosts the scheduler without signaling
// its runs. start-all must exit as a whole instead of serving on with a
// stopped scheduler.
func TestSchedulerUnsupportedSignal(t *testing.T) {
	t.Parallel()
	for _, commandName := range []string{"scheduler", "start-all"} {
		for _, shutdownSignal := range []os.Signal{syscall.SIGHUP, syscall.SIGQUIT} {
			t.Run(commandName+"/"+shutdownSignal.String(), func(t *testing.T) {
				t.Parallel()
				run := startSignalRun(t, commandName, 10)
				require.NoError(t, run.command.Process.Signal(shutdownSignal))
				require.NoError(t, run.wait(t))
				before, err := os.Stat(run.progress)
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					after, err := os.Stat(run.progress)
					return err == nil && after.Size() > before.Size()
				}, time.Second, 20*time.Millisecond, "run stopped after unsupported signal")
				run.assertStatus(t, ir.Running)
			})
		}
	}
}

// A standalone worker must stop its poll loop on SIGINT and SIGTERM and exit
// cleanly instead of being killed by the default signal action.
func TestWorkerSignalShutdown(t *testing.T) {
	t.Parallel()
	for _, shutdownSignal := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(shutdownSignal.String(), func(t *testing.T) {
			t.Parallel()
			th := test.SetupCommand(t, test.WithBuiltExecutable())
			port := findPort(t)
			coord := startServiceCommand(t, th, "coordinator", "--coordinator.port="+port, "--coordinator.health-port=0")
			require.Eventually(t, func() bool {
				return strings.Contains(coord.output(), "Registered with service registry")
			}, commandLogWaitTimeout(), 20*time.Millisecond, "output: %s", coord.output())

			run := startServiceCommand(t, th, "worker", "--worker.coordinators=127.0.0.1:"+port, "--worker.health-port=0")
			require.Eventually(t, func() bool {
				return strings.Contains(run.output(), "Starting worker")
			}, commandLogWaitTimeout(), 20*time.Millisecond, "output: %s", run.output())
			require.NoError(t, run.command.Process.Signal(shutdownSignal))
			require.NoError(t, run.wait(t), "output: %s", run.output())
			require.Contains(t, run.output(), "Worker shutting down")
		})
	}
}

func startServiceCommand(t *testing.T, th test.Command, args ...string) *signalRun {
	t.Helper()
	command := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag(args, th.Config)...) //nolint:gosec // Test executes the repository binary.
	command.Env = th.ChildEnv
	logFile, err := os.CreateTemp(t.TempDir(), args[0]+"-*.log")
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	command.Stdout, command.Stderr = logFile, logFile
	require.NoError(t, command.Start())
	waitCh := make(chan error, 1)
	go func() { waitCh <- command.Wait() }()
	run := &signalRun{th: th, command: command, waitCh: waitCh, logFile: logFile}
	t.Cleanup(func() {
		if !run.exited {
			terminateTestCommand(command, waitCh)
		}
	})
	return run
}

var (
	schedulerStartedLog = regexp.MustCompile(`Scheduler started`)
	// serverStartedLog captures the address the server listens on.
	serverStartedLog = regexp.MustCompile(`msg="Server is starting" addr=(\S+)`)
)

type signalRun struct {
	th       test.Command
	dag      test.DAG
	command  *exec.Cmd
	waitCh   <-chan error
	exited   bool
	stopped  string
	cleaned  string
	release  string
	progress string
	// pid holds the process ID of the probe step's shell.
	pid     string
	logFile *os.File
}

func startSignalRun(t *testing.T, commandName string, maxCleanup int, edits ...func(string) string) *signalRun {
	t.Helper()
	return startSignalRunWithEnv(t, commandName, maxCleanup, nil, edits...)
}

// startSignalRunWithEnv starts the supervisor of startSignalRun with env added
// to its environment.
func startSignalRunWithEnv(t *testing.T, commandName string, maxCleanup int, env []string, edits ...func(string) string) *signalRun {
	t.Helper()
	th := test.SetupCommand(t, test.WithBuiltExecutable())
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	run := &signalRun{
		th:       th,
		stopped:  filepath.Join(dir, "signal"),
		cleaned:  filepath.Join(dir, "cleaned"),
		release:  newHoldFile(t),
		progress: filepath.Join(dir, "progress"),
		pid:      filepath.Join(dir, "pid"),
	}
	// The timeout ends a run that outlives the test, as one the server starts
	// after the test gave up, and the probe stays quiet once its directory is
	// gone, so such a run cannot fill the disk with its log.
	yaml := fmt.Sprintf(`
type: graph
timeout_sec: 300
max_clean_up_time_sec: %d
steps:
  - id: probe
    shell: /bin/sh
    script: |
      cleanup() {
        trap '' TERM INT
        printf '%%s' "$1" > %s
        while [ ! -f %s ]; do sleep 0.05; done
        printf done > %s
        exit 0
      }
      trap 'cleanup TERM' TERM
      trap 'cleanup INT' INT
      printf '%%s' "$$" > %s
      printf ready > %s
      while :; do { printf x >> %s; } 2>/dev/null; sleep 0.05; done
`, maxCleanup, test.PosixQuote(run.stopped), test.PosixQuote(run.release), test.PosixQuote(run.cleaned), test.PosixQuote(run.pid), test.PosixQuote(ready), test.PosixQuote(run.progress))
	for _, edit := range edits {
		yaml = edit(yaml)
	}
	run.dag = th.DAG(t, yaml)
	args := []string{commandName}
	startupLog := schedulerStartedLog
	if commandName != "scheduler" {
		// The server picks a free port as it binds. A port picked earlier
		// can be taken by another process before then.
		args = append(args, "--host=127.0.0.1", "--port=0")
		startupLog = serverStartedLog
	}
	run.command = exec.Command(th.Config.Paths.Executable, test.WithConfigFlag(args, th.Config)...) //nolint:gosec // Test executes the repository binary.
	run.command.Env = append(append(th.ChildEnv, "DAGU_SIGNAL_PROPAGATION=true", "GOMAXPROCS=1"), env...)
	if commandName != "server" {
		// The scheduler's first queue scan at startup dispatches a run queued
		// beforehand. A run queued later waits out the scheduler's minimum
		// interval between scans.
		enqueue := exec.Command(th.Config.Paths.Executable, test.WithConfigFlag([]string{"enqueue", run.dag.Location}, th.Config)...) //nolint:gosec // Test executes the repository binary.
		enqueue.Env = run.command.Env
		output, err := enqueue.CombinedOutput()
		require.NoError(t, err, "output: %s", output)
	}
	logFile, err := os.CreateTemp(dir, "supervisor-*.log")
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	run.logFile = logFile
	// A pipe makes exec.Cmd.Wait wait for inherited runner output as well as
	// the supervisor, hiding an early supervisor exit.
	run.command.Stdout = logFile
	run.command.Stderr = logFile
	require.NoError(t, run.command.Start())
	waitCh := make(chan error, 1)
	run.waitCh = waitCh
	go func() { waitCh <- run.command.Wait() }()
	t.Cleanup(func() {
		// Teardown runs first and never stops early. A failed assertion ends
		// a cleanup function, and the supervisor, the runner and the probe,
		// which ignores TERM until the release file appears, would outlive
		// the test once the temporary directories are gone.
		_ = os.WriteFile(run.release, []byte("release"), 0o600)
		_ = th.DAGRunMgr.Stop(th.Context, run.dag.DAG, "")
		if !run.exited {
			terminateTestCommand(run.command, waitCh)
		}
		run.waitForProbeExit()
		if status, err := th.DAGRunMgr.GetLatestStatus(th.Context, run.dag.DAG); err == nil && status.Status.IsActive() {
			run.dag.AssertLatestStatus(t, ir.Aborted)
		}
	})
	startup := run.waitForOutput(t, startupLog)
	if commandName == "server" {
		client := &http.Client{Timeout: time.Second}
		baseURL := "http://" + startup[1] + "/api/v1"
		require.Eventually(t, func() bool {
			resp, err := client.Get(baseURL + "/health")
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}, commandLogWaitTimeout(), 20*time.Millisecond)
		fileName := strings.TrimSuffix(filepath.Base(run.dag.Location), ".yaml")
		// The start request returns once the run has started, which the
		// server waits up to 10 seconds for, so a health probe's timeout is
		// too short for it.
		startClient := &http.Client{Timeout: commandLogWaitTimeout()}
		resp, err := startClient.Post(baseURL+"/dags/"+url.PathEscape(fileName)+"/start", "application/json", strings.NewReader("{}"))
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
	run.waitForFile(t, ready)
	return run
}

// waitForProbeExit waits until the probe step's shell has exited, so it no
// longer writes into the test's temporary directory. An aborted run reports
// its status before its steps finish their cleanup, so the status alone does
// not show that the shell is gone. A shell still alive at the deadline is
// killed.
func (r *signalRun) waitForProbeExit() {
	data, err := os.ReadFile(r.pid)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		return
	}
	exited := func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	waitUntil := func(timeout time.Duration) {
		deadline := time.Now().Add(timeout)
		for !exited() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitUntil(commandLogWaitTimeout())
	if !exited() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		waitUntil(time.Second)
	}
}

func (r *signalRun) waitForFile(t *testing.T, path string) {
	t.Helper()
	if !assert.Eventually(t, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}, commandLogWaitTimeout(), 20*time.Millisecond) {
		t.Fatalf("%s did not appear; output: %s", path, r.output())
	}
}

// waitForOutput waits until the supervisor's output matches pattern and
// returns the match. A failure reports the output at the deadline.
func (r *signalRun) waitForOutput(t *testing.T, pattern *regexp.Regexp) []string {
	t.Helper()
	if !assert.Eventually(t, func() bool {
		return pattern.MatchString(r.output())
	}, commandLogWaitTimeout(), 20*time.Millisecond) {
		t.Fatalf("supervisor did not log %q; output: %s", pattern, r.output())
	}
	// The output only grows, so the match is still there.
	return pattern.FindStringSubmatch(r.output())
}

func (r *signalRun) assertAlive(t *testing.T, duration time.Duration) {
	t.Helper()
	select {
	case err := <-r.waitCh:
		r.exited = true
		t.Fatalf("supervisor exited during runner cleanup: %v; output: %s", err, r.output())
	case <-time.After(duration):
	}
}

func (r *signalRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.waitCh:
		r.exited = true
		return err
	case <-time.After(commandLogWaitTimeout()):
		t.Fatalf("supervisor did not shut down; output: %s", r.output())
		return nil
	}
}

func (r *signalRun) output() string {
	data, _ := os.ReadFile(r.logFile.Name())
	return string(data)
}

func (r *signalRun) assertStatus(t *testing.T, want ir.Status) {
	t.Helper()
	status, err := r.th.DAGRunMgr.GetLatestStatus(r.th.Context, r.dag.DAG)
	require.NoError(t, err)
	require.Equal(t, want, status.Status)
}
