// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/spec"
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

// A start dispatched to a worker carries the skills that the start read from
// the DAGs directory.
func TestManualStartDispatchCarriesTheSkills(t *testing.T) {
	t.Parallel()

	api, _ := setupEditRetryAPI(t, t.TempDir(), "name: plain\nsteps:\n  - run: echo ok\n")
	dagsDir := t.TempDir()
	api.config.Paths.DAGsDir = dagsDir
	folder := filepath.Join(dagsDir, spec.SkillsDirName, "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: tone\ndescription: Voice\n---\nBe kind.\n"), 0o600))
	dag, err := spec.LoadYAML(context.Background(), []byte(`name: ask
worker_selector:
  pool: gpu
steps:
  - action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      skills: [tone]
`), spec.WithDAGsDir(dagsDir))
	require.NoError(t, err)
	stop := errors.New("stop after dispatch")
	recorder := &retryCoordinatorRecorder{dispatchErr: stop}
	api.coordinatorCli = recorder

	_, err = api.startDAGRun(context.Background(), dag, manualStart{dagRunID: "run-1"})
	require.ErrorIs(t, err, stop)
	require.Len(t, recorder.dispatched, 1)
	require.Equal(t, dag.Steps[0].LLM.Skills, recorder.dispatched[0].Skills)
}

// The deadline that the server set when it read the request is lifted while
// the handler runs, and the answer gets the whole timeout from the moment
// the handler returns.
func TestExecuteDAGSyncWriteDeadlineStartsWithResponse(t *testing.T) {
	t.Parallel()

	const timeout = time.Minute
	w := &writeDeadlineRecorder{ResponseWriter: httptest.NewRecorder(), deadline: time.Now()}
	var returned time.Time
	handler := resetSyncWriteDeadline(timeout)(
		func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
			require.True(t, w.deadline.IsZero(), "the handler runs without a write deadline")
			returned = time.Now()
			return nil, nil
		},
		"ExecuteDAGSync",
	)

	_, err := handler(context.Background(), w, httptest.NewRequest(http.MethodPost, "/", nil), nil)
	require.NoError(t, err)
	require.WithinRange(t, w.deadline, returned.Add(timeout), time.Now().Add(timeout))
}

// writeDeadlineRecorder holds the write deadline that an
// http.ResponseController sets, in place of a server connection.
type writeDeadlineRecorder struct {
	http.ResponseWriter
	deadline time.Time
}

func (w *writeDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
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

// A run can answer on its control socket before it saves a status, which
// is what a read of the run finds. The start waits for the saved status, so
// that a read right after the start finds the run.
func TestWaitForDAGStatusChangeNeedsTheSavedStatus(t *testing.T) {
	t.Parallel()

	api := newLocalStartTestAPI(t)
	ctx := context.Background()
	dag := &ir.DAG{Name: "socket-first"}
	const runID = "run-1"
	running := ir.NewStatusBuilder(dag).Create(runID, ir.Running, 0, time.Now())
	data, err := json.Marshal(running)
	require.NoError(t, err)
	server, err := sock.NewServer(api.dagRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, runID)), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	})
	require.NoError(t, err)
	listening := make(chan error, 1)
	go func() { _ = server.Serve(ctx, listening) }()
	require.NoError(t, <-listening)
	t.Cleanup(func() { _ = server.Shutdown(ctx) })

	started, err := api.waitForDAGStatusChange(ctx, dag, runID, 300*time.Millisecond)
	require.NoError(t, err)
	require.False(t, started, "a run that saved no status is not started yet")

	attempt, err := api.dagRunRepository.CreateAttempt(ctx, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	running.AttemptID = attempt.ID()
	require.NoError(t, attempt.Write(ctx, running))
	require.NoError(t, attempt.Close(ctx))

	started, err = api.waitForDAGStatusChange(ctx, dag, runID, 10*time.Second)
	require.NoError(t, err)
	require.True(t, started)
}

func newLocalStartTestAPI(t *testing.T) *API {
	t.Helper()

	tmpDir := t.TempDir()
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	procRepository := newTestProcRepository(filepath.Join(tmpDir, "proc"))
	return &API{
		dagRunRepository: dagRunRepository,
		dagRunMgr:        runtime.NewManager(dagRunRepository, procRepository, &config.Config{}),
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
