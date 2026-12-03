// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/stretchr/testify/require"
)

func TestAPITerminateLocalRun_DoesNotRequireCoordinator(t *testing.T) {
	parallelUnlessWindows(t)

	server := test.SetupServer(t)
	h := intgharness.New(t, server.Helper)

	const dagName = "intg_local_stop_regression"
	dir := t.TempDir()
	started := h.Marker(dir + "/started")
	release := h.Marker(dir + "/release")
	t.Cleanup(func() {
		release.Write("ok")
	})
	spec := fmt.Sprintf(`steps:
  - name: hold
    run: |
%s
`, indentTestScript(test.JoinLines(started.TouchCommand(), release.WaitCommand()), 6))

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dags/%s/start", dagName),
		api.ExecuteDAGJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	waitForAPIRunStatus(t, server, dagName, startBody.DagRunId, []ir.Status{ir.Running}, intgTestTimeout(10*time.Second), false)
	// Once its step runs, the run takes a stop at once; before, it reads the
	// stop from its attempt every few seconds.
	started.RequireExists(10 * time.Second)

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/stop", dagName, startBody.DagRunId),
		nil,
	).ExpectStatus(http.StatusOK).Send(t)

	waitForAPIRunStatus(t, server, dagName, startBody.DagRunId, []ir.Status{ir.Aborted, ir.Failed}, intgTestTimeout(30*time.Second), true)
}

func waitForAPIRunStatus(
	t *testing.T,
	server test.Server,
	dagName, runID string,
	expected []ir.Status,
	timeout time.Duration,
	allowNotFound bool,
) {
	t.Helper()

	h := intgharness.New(t, server.Helper)
	h.Wait.EventuallyEveryWithin(fmt.Sprintf("run %s should reach one of %v", runID, expected), timeout, 200*time.Millisecond, func() bool {
		resp := server.Client().Get(
			fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, runID),
		).Send(t)

		switch resp.Response.StatusCode() {
		case http.StatusOK:
		case http.StatusNotFound:
			return allowNotFound
		default:
			return false
		}

		var body api.GetDAGRunDetails200JSONResponse
		resp.Unmarshal(t, &body)
		for _, status := range expected {
			if body.DagRunDetails.Status == api.Status(status) {
				return true
			}
		}
		return false
	})
}
