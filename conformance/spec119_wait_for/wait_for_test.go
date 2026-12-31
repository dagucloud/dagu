// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec119_wait_for holds black-box conformance tests for
// Spec 119: Waiting for a Service.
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

// TestWaitForAnswerWithAnyStatus proves that any HTTP response, here a 503,
// counts as an answer, and that the check is a HEAD request.
func TestWaitForAnswerWithAnyStatus(t *testing.T) {
	t.Parallel()

	var heads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			heads.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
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
	result.ExpectStderrContains("did not answer within 1s")
	require.Less(t, time.Since(start), 30*time.Second)
	dagu.ExpectNoFile("published.txt")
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
