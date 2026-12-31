// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec119_wait_for holds black-box conformance tests for
// Spec 119: Waiting Before an Attempt.
package spec119_wait_for_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestWaitForAnswerWithAnyStatus proves that an HTTP response such as a 404
// counts as an answer, and that the check is a HEAD request.
func TestWaitForAnswerWithAnyStatus(t *testing.T) {
	t.Parallel()

	var heads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			heads.Add(1)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	result := harness.NewRunner(t).Run("start", "answer.yaml", "--", "URL="+server.URL)
	result.ExpectExitCode(0)
	require.Equal(t, int32(1), heads.Load())
}

// TestWaitForTimeoutIsNotRetried proves that a wait that reaches its
// wait_timeout_sec fails the step without running its command, and that the
// retry_policy does not run it again: a retry would first pause for a minute.
func TestWaitForTimeoutIsNotRetried(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	start := time.Now()
	result := dagu.Run("start", "wait_timeout.yaml", "--", "URL="+closed)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("was not available within 1s")
	require.Less(t, time.Since(start), 30*time.Second)
	dagu.ExpectNoFile("published.txt")
}

// TestWaitForUnavailableStatus proves that a 503, which a load balancer
// sends when it cannot reach the service behind it, does not end a wait.
func TestWaitForUnavailableStatus(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	result := harness.NewRunner(t).Run("start", "wait_timeout.yaml", "--", "URL="+server.URL)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("was not available within 1s: got status 503")
}

// TestWaitForInternetUntrustedCertificate proves that the internet check
// asks the addresses of DAGU_INTERNET_CHECK_URLS, and that an address whose
// certificate the host does not trust does not answer, as the login page of
// a Wi-Fi network would in its place.
func TestWaitForInternetUntrustedCertificate(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv([]string{"DAGU_INTERNET_CHECK_URLS=" + server.URL}, "start", "internet.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("the internet was not reachable within 1s", "certificate")
	require.Zero(t, requests.Load())
	dagu.ExpectNoFile("uploaded.txt")
}

// TestWaitForFileAppears proves that a step waits for a relative path in
// its working directory, and runs once another step creates it.
func TestWaitForFileAppears(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "file_appears.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("imported.txt", "imported")
}

// TestWaitForMissingFile proves that a wait for a path that never exists
// ends at its wait_timeout_sec and names the path.
func TestWaitForMissingFile(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "missing_file.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("./missing did not exist within 1s: does not exist")
	dagu.ExpectNoFile("imported.txt")
}

// TestWaitForSkip proves that on_wait_timeout: skip before the first attempt
// skips the step and the step after it, without a retry, and that the run
// succeeds.
func TestWaitForSkip(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	start := time.Now()
	result := dagu.Run("start", "skip.yaml", "--", "URL="+closed)
	result.ExpectExitCode(0)
	require.Less(t, time.Since(start), 30*time.Second)
	dagu.ExpectNoFile("published.txt")
	dagu.ExpectNoFile("announced.txt")
}

// TestWaitForSkipAfterFailedAttempt proves that skip does not hide a failure:
// the service goes away during the first attempt, which fails, so the wait
// before the retry reaches its time and the step stays failed.
func TestWaitForSkipAfterFailedAttempt(t *testing.T) {
	t.Parallel()

	var once sync.Once
	var server *httptest.Server
	server = httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		once.Do(func() { go server.Close() })
	}))
	server.Start()
	t.Cleanup(server.Close)

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "skip_after_failure.yaml", "--", "URL="+server.URL)
	result.ExpectNonZeroExitCode()
	dagu.ExpectFileContent("attempts.txt", "attempt\n")
}

// TestWaitForNoneTurnsOffTheDefault proves that a step with wait_for: none
// runs without the wait of defaults, which the next step still has.
func TestWaitForNoneTurnsOffTheDefault(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	result := dagu.Run("start", "defaults.yaml", "--", "URL="+closed)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("within 1s")
	dagu.ExpectFileContent("built.txt", "built\n")
	dagu.ExpectNoFile("published.txt")
}

// TestWaitForScheduleWarning proves that validation names, in one warning,
// the steps of a scheduled DAG that can wait without limit, and that
// wait_timeout_sec: 0 says that this is intended.
func TestWaitForScheduleWarning(t *testing.T) {
	t.Parallel()

	const warning = "can wait without limit"
	dagu := harness.NewRunner(t)

	result := dagu.Run("validate", "schedule.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrContains("steps fetch and upload " + warning)

	result = dagu.Run("validate", "schedule_intended.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrNotContains(warning)
}

// TestWaitForValid proves that a handler without a longest wait loads, and
// that a human.task step ignores the wait of defaults.
func TestWaitForValid(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"handler_without_limit.yaml", "human_task_defaults.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			harness.NewRunner(t).Run("validate", file).ExpectExitCode(0)
		})
	}
}

// TestWaitForStatusNamesTheWait proves that `dagu status` names what a
// running step waits for, with the reason of its last check.
func TestWaitForStatusNamesTheWait(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	// Each command has a home of its own: status has to read that of the run.
	env := []string{"DAGU_HOME=" + t.TempDir()}
	address := fmt.Sprintf("127.0.0.1:%d", harness.FreePort(t))
	const runID = "wait-status"
	run := dagu.StartWithEnv(env, "start", "--run-id="+runID, "answer.yaml", "--", "URL=tcp://"+address)
	t.Cleanup(run.Stop)

	want := "[running, waiting for " + address + ": dial tcp " + address + ": "
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		result := dagu.RunWithEnv(env, "status", "--run-id="+runID, "answer")
		if strings.Contains(result.Stdout(), want) {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("dagu status did not name the wait\nstdout:\n%s\nstderr:\n%s\nrun:\n%s", result.Stdout(), result.Stderr(), run.Output())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestWaitForDryRunDoesNotWait proves that a dry run does not wait for a
// service that never answers.
func TestWaitForDryRunDoesNotWait(t *testing.T) {
	t.Parallel()

	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	result := harness.NewRunner(t).Run("dry", "answer.yaml", "--", "URL="+closed)
	result.ExpectExitCode(0)
}

func TestWaitForInvalid(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ file, message string }{
		{"tcp_without_port.yaml", "needs a port after tcp://"},
		{"typo.yaml", "must be internet, none, a URL, or a path"},
		{"empty_list.yaml", "names nothing to wait for"},
		{"object.yaml", "must be a text or a list of texts"},
		{"skip_without_limit.yaml", "needs wait_timeout_sec"},
		{"human_task.yaml", "does not support wait_for"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).Run("validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.message)
		})
	}
}

// stoppedWait ends the text of a handler whose wait a stop ended.
const stoppedWait = "when the run was stopped"

// TestWaitForStopEndsHandlerWait proves that a stop ends the wait of an exit
// handler at once, which would otherwise last five minutes.
func TestWaitForStopEndsHandlerWait(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	const runID, file = "spec119-stop-exit", "exit_handler_wait.yaml"
	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	run := dagu.StartWithEnv(env, "start", "--run-id="+runID, file, "--", "URL="+closed)
	waitForStep(t, dagu, env, runID, file, "onExit", func(_, stderr string) bool {
		return strings.Contains(stderr, "wait_for: waiting for")
	})

	dagu.RunWithEnv(env, "stop", "--run-id="+runID, file).ExpectExitCode(0)
	expectEnd(t, run)
	require.Contains(t, run.Output(), stoppedWait)
}

// TestWaitForAbortHandlerChecksOnce proves that an abort handler, which starts
// after the stop, checks its service once and fails.
func TestWaitForAbortHandlerChecksOnce(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	const runID, file = "spec119-stop-abort", "abort_handler_wait.yaml"
	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	run := dagu.StartWithEnv(env, "start", "--run-id="+runID, file, "--", "URL="+closed)
	waitForStep(t, dagu, env, runID, file, "build", func(status, _ string) bool {
		return status == "running"
	})

	dagu.RunWithEnv(env, "stop", "--run-id="+runID, file).ExpectExitCode(0)
	expectEnd(t, run)
	require.Contains(t, run.Output(), stoppedWait)
}

// TestWaitForDAGTimeoutAbortsStep proves that the timeout of the DAG aborts a
// waiting step, also one with a timeout_sec of its own.
func TestWaitForDAGTimeoutAbortsStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	const runID, file = "spec119-dag-timeout", "dag_timeout_wait.yaml"
	closed := fmt.Sprintf("tcp://127.0.0.1:%d", harness.FreePort(t))
	dagu.RunWithEnv(env, "start", "--run-id="+runID, file, "--", "URL="+closed).ExpectNonZeroExitCode()

	status := dagu.RunWithEnv(env, "status", "--run-id="+runID, file)
	require.Regexp(t, `(?m)publish \[aborted\]`, status.Stdout())
}

// waitForStep waits until ready accepts the status of the named step or
// handler of the run, and what it wrote to its standard error.
func waitForStep(t *testing.T, dagu *harness.Runner, env []string, runID, file, name string, ready func(status, stderr string) bool) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		result := dagu.RunWithEnv(env, "status", "--format=json", "--run-id="+runID, file)
		var run struct {
			Steps []struct{ Name, Status, Stderr string }
		}
		if json.Unmarshal([]byte(result.Stdout()), &run) == nil {
			for _, step := range run.Steps {
				if step.Name != name {
					continue
				}
				log, _ := os.ReadFile(step.Stderr) // #nosec G304 -- the path is in the status of the test's run.
				if ready(step.Status, string(log)) {
					return
				}
			}
		}
		require.True(t, time.Now().Before(deadline), "%s did not get ready", name)
		time.Sleep(100 * time.Millisecond)
	}
}

// expectEnd fails the test unless the run ends well before the longest time of
// its waits.
func expectEnd(t *testing.T, run *harness.Process) {
	t.Helper()
	select {
	case <-run.Done():
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the run did not end after the stop")
	}
}
