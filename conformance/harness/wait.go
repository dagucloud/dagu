// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"testing"
	"time"
)

// pollInterval is the delay between two checks of a wait. A status check
// starts a process, so a shorter delay mostly adds load.
const pollInterval = 100 * time.Millisecond

// statusLine matches the line of `dagu status` that names the run's status:
// "Result" once the run ended or waits, "Status" while it runs.
var statusLine = regexp.MustCompile(`(?m)^(?:Result|Status): (.+?)\s*$`)

// WaitForStatus runs `dagu status --run-id=<runID> <dag>` with the extra
// environment entries until the status line of its output names status, and
// returns that result. It fails the test when the run does not reach status
// within WaitTimeout.
func (r *Runner) WaitForStatus(env []string, runID, dag, status string) *Result {
	r.t.Helper()
	deadline := time.Now().Add(WaitTimeout(r.t))
	for {
		result := r.RunWithEnv(env, "status", "--run-id="+runID, dag)
		if result.ExitCode() == 0 && statusOf(result.Stdout()) == status {
			return result
		}
		if !time.Now().Before(deadline) {
			r.t.Fatalf("DAG-run %s did not reach %s\nstdout:\n%s\nstderr:\n%s", runID, status, result.Stdout(), result.Stderr())
			return nil
		}
		time.Sleep(pollInterval)
	}
}

// statusOf returns the status that the status line of `dagu status` output
// names, or "" when there is none.
func statusOf(stdout string) string {
	match := statusLine.FindStringSubmatch(stdout)
	if match == nil {
		return ""
	}
	return match[1]
}

// WaitForFileContent waits until the file at path holds exactly want, and
// fails the test when it does not within WaitTimeout.
func WaitForFileContent(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(WaitTimeout(t))
	for {
		got, err := os.ReadFile(path) // #nosec G304 -- the caller supplies a test-project path.
		if err == nil && string(got) == want {
			return
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("reading %s: %v", path, err)
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("file %s did not contain %q: content=%q err=%v", path, want, got, err)
		}
		time.Sleep(pollInterval)
	}
}
