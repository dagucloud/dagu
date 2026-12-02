// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileproc "github.com/dagucloud/dagu/v2/internal/persis/file/proc"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestManualStartDispatchCarriesTriggerType(t *testing.T) {
	t.Parallel()

	api, dag := setupEditRetryAPI(t, t.TempDir(), `name: gpu-start
worker_selector:
  pool: gpu
steps:
  - name: work
    run: echo ok
`)
	stop := errors.New("stop after dispatch")
	recorder := &retryCoordinatorRecorder{dispatchErr: stop}
	api.coordinatorCli = recorder

	_, err := api.startDAGRun(context.Background(), dag, manualStart{dagRunID: "run-1"})
	require.ErrorIs(t, err, stop)
	require.Len(t, recorder.dispatched, 1)
	require.Equal(t, ir.TriggerTypeManual, recorder.dispatched[0].TriggerType)
}

func TestExecuteDAGSyncWriteDeadlineStartsWithResponse(t *testing.T) {
	t.Parallel()

	const timeout = 25 * time.Millisecond
	handler := resetSyncWriteDeadline(timeout)(
		func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
			time.Sleep(2 * timeout)
			return nil, nil
		},
		"ExecuteDAGSync",
	)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := handler(r.Context(), w, r, nil); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Config.WriteTimeout = timeout
	server.Start()
	t.Cleanup(server.Close)

	resp, err := server.Client().Get(server.URL)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, resp.Body.Close())
	})
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func TestWaitForLocalDAGStartReturnsNilWhenStarterProcessStillAlive(t *testing.T) {
	t.Parallel()

	api := newLocalStartTestAPI(t)
	done := make(chan error)
	started := currentProcessStartResult(t, done)

	err := api.waitForLocalDAGStart(context.Background(), &ir.DAG{Name: "pending"}, "run-1", started, time.Nanosecond)
	require.NoError(t, err)
}

func TestWaitForLocalDAGStartReturnsCanceledWhenContextCanceled(t *testing.T) {
	t.Parallel()

	api := newLocalStartTestAPI(t)
	done := make(chan error)
	started := currentProcessStartResult(t, done)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := api.waitForLocalDAGStart(ctx, &ir.DAG{Name: "pending"}, "run-1", started, time.Second)
	require.Error(t, err)

	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, statusClientClosedRequest, apiErr.HTTPStatus)
	require.Equal(t, openapiv1.ErrorCodeInternalError, apiErr.Code)
	require.Equal(t, "DAG start request canceled", apiErr.Message)
}

func TestWaitForLocalDAGStartReturnsErrorWhenStarterExitedWithoutStatus(t *testing.T) {
	t.Parallel()

	api := newLocalStartTestAPI(t)
	done := make(chan error, 1)
	done <- errors.New("exit status 1")
	close(done)

	err := api.waitForLocalDAGStart(context.Background(), &ir.DAG{Name: "pending"}, "run-1", &launcher.StartResult{
		PID:  1,
		Done: done,
	}, time.Nanosecond)
	require.Error(t, err)

	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusInternalServerError, apiErr.HTTPStatus)
	require.Equal(t, openapiv1.ErrorCodeInternalError, apiErr.Code)
	require.Contains(t, apiErr.Message, "DAG start process exited before publishing status")
	require.Contains(t, apiErr.Message, "exit status 1")
}

// A run's control socket answers before the run's first status is stored.
// The start wait ends only on a stored status, so a read of the run that
// follows the start response finds it.
func TestWaitForDAGStatusChangeWaitsForStoredStatus(t *testing.T) {
	t.Parallel()

	api := newLocalStartTestAPI(t)
	ctx := context.Background()
	dag := &ir.DAG{Name: "pending"}
	const dagRunID = "run-1"
	running := ir.InitialStatus(dag)
	running.DAGRunID = dagRunID
	running.Status = ir.Running
	serveStatusSocket(t, api.dagRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, dagRunID)), running)

	changed, err := api.waitForDAGStatusChange(ctx, dag, dagRunID, 300*time.Millisecond)
	require.NoError(t, err)
	require.False(t, changed, "a status only the socket reports must not end the wait")

	attempt, err := api.dagRunRepository.CreateAttempt(ctx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	running.AttemptID = attempt.ID()
	require.NoError(t, attempt.Write(ctx, running))
	require.NoError(t, attempt.Close(ctx))

	changed, err = api.waitForDAGStatusChange(ctx, dag, dagRunID, 5*time.Second)
	require.NoError(t, err)
	require.True(t, changed)
}

// serveStatusSocket answers status requests at addr with status until the
// test ends.
func serveStatusSocket(t *testing.T, addr string, status ir.DAGRunStatus) {
	t.Helper()

	body, err := json.Marshal(status)
	require.NoError(t, err)
	server, err := sock.NewServer(addr, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	listen := make(chan error, 1)
	go func() {
		_ = server.Serve(ctx, listen)
	}()
	require.NoError(t, <-listen)
	t.Cleanup(func() {
		cancel()
		_ = server.Shutdown(context.Background())
	})
}

func newLocalStartTestAPI(t *testing.T) *API {
	t.Helper()

	tmpDir := t.TempDir()
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	procRepository := newTestProcRepository(filepath.Join(tmpDir, "proc"))
	cfg := &config.Config{}
	cfg.Paths.DataDir = tmpDir
	return &API{
		dagRunRepository: dagRunRepository,
		dagRunMgr:        runtime.NewManager(dagRunRepository, procRepository, cfg),
	}
}

func newTestProcRepository(procDir string) *persis.ProcRepository {
	return persis.NewProcRepository(fileproc.New(procDir))
}

func currentProcessStartResult(t *testing.T, done <-chan error) *launcher.StartResult {
	t.Helper()

	pid := os.Getpid()
	startedAt, _ := procutil.StartTime(pid)
	return &launcher.StartResult{
		PID:          pid,
		PIDStartedAt: startedAt,
		Done:         done,
	}
}
