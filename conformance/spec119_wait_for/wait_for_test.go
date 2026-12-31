// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec119_wait_for holds black-box conformance tests for
// Spec 119: Waiting Before an Attempt.
package spec119_wait_for_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
// timeout_sec fails the step without running its command, and that the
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
// ends at its timeout_sec and names the path.
func TestWaitForMissingFile(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "missing_file.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("./missing did not exist within 1s: does not exist")
	dagu.ExpectNoFile("imported.txt")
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
		{"handler_without_timeout.yaml", "is required in a handler"},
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
