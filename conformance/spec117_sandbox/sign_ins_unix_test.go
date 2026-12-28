// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
)

// reviewDAG runs Claude Code in a sandbox, with head before its steps.
func reviewDAG(head string) string {
	return head + `sandbox: true
steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review the last commit.
`
}

// Before a run, the server names each agent CLI that a sandboxed step runs
// on its host without a model connection, a credential of its own, or a
// sign-in, with the host, the step, and whether a connection of that step
// serves it, and none whose key a .env file of the DAG gives. The details
// of the DAG say whether it can name one. On a platform where Dagu never
// starts a sandbox, it names none. No sandbox runs.
func TestSandboxSignInsBeforeRun(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.WriteFile("dags/review.yaml", reviewDAG(""))
	dagu.WriteFile("dags/keyed.yaml", reviewDAG("dotenv: claude.env\n"))
	dagu.WriteFile("dags/claude.env", "ANTHROPIC_API_KEY=sk-ant-test\n")
	port := harness.FreePort(t)
	server := dagu.StartWithEnv([]string{
		"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu"),
		"DAGU_DAGS_DIR=" + dagu.ProjectPath("dags"),
	}, "server", "--host=127.0.0.1", "--port="+strconv.Itoa(port))
	t.Cleanup(server.Stop)
	api := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	host, err := os.Hostname()
	require.NoError(t, err)

	type missing struct {
		CLI, Step  string
		Connection bool
	}
	type signIns struct {
		Host    string
		Missing []missing
	}
	var details struct{ SandboxSignIns bool }
	var review, keyed signIns
	getJSON(t, server, api+"/dags/review", &details)
	getJSON(t, server, api+"/dags/review/sign-ins", &review)
	getJSON(t, server, api+"/dags/keyed/sign-ins", &keyed)

	if !sandboxesRun() {
		require.False(t, details.SandboxSignIns)
		require.Equal(t, signIns{Host: host, Missing: []missing{}}, review)
		require.Equal(t, signIns{Host: host, Missing: []missing{}}, keyed)
		return
	}
	require.True(t, details.SandboxSignIns)
	require.Equal(t, signIns{Host: host, Missing: []missing{{"claude", "review", true}}}, review)
	require.Equal(t, signIns{Host: host, Missing: []missing{}}, keyed)
}

// getJSON decodes the answer of a GET of url from server into v, once the
// server answers. It answers 503 until it has opened its namespaces.
func getJSON(t *testing.T, server *harness.Process, url string, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), harness.WaitTimeout(t))
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		if err == nil && resp.StatusCode == http.StatusServiceUnavailable {
			err = errors.New(resp.Status)
			_ = resp.Body.Close()
		}
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, http.StatusOK, resp.StatusCode, url)
			require.NoError(t, json.NewDecoder(resp.Body).Decode(v))
			return
		}
		select {
		case <-server.Done():
			require.FailNow(t, "the server exited", server.FailureOutput())
		case <-ctx.Done():
			require.FailNow(t, "the server did not answer", "%v\n%s", err, server.Output())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
