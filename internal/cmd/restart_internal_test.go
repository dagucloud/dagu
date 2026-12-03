// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// workersClient is a coordinator that lists fixed workers.
type workersClient struct {
	coordinator.Client
	workers []*coordinatorv1.WorkerInfo
}

func (c *workersClient) GetWorkers(context.Context) ([]*coordinatorv1.WorkerInfo, error) {
	return c.workers, nil
}

// A restart stops a worker-bound run only while a dispatch can reach the
// worker: the coordinator lists a stale heartbeat until it sweeps it, and
// that worker counts as offline, as it does for the dispatch.
func TestRequireWorkerOnline(t *testing.T) {
	t.Parallel()

	now := time.Now()
	stale := now.Add(-2 * dispatch.DefaultStaleWorkerHeartbeatThreshold)
	client := &workersClient{workers: []*coordinatorv1.WorkerInfo{
		{WorkerId: "gw-1", LastHeartbeatAt: now.Unix()},
		{WorkerId: "gw-2", LastHeartbeatAt: stale.Unix()},
	}}

	require.NoError(t, requireWorkerOnline(context.Background(), client, "gw-1"))
	require.NoError(t, requireWorkerOnline(context.Background(), client, ""), "a run not bound to a worker needs only the coordinator")
	require.EqualError(t, requireWorkerOnline(context.Background(), client, "gw-2"), `worker node "gw-2" is offline`)
	require.EqualError(t, requireWorkerOnline(context.Background(), client, "gw-3"), `worker node "gw-3" is offline`)
}

// A run saves its final status and leaves its socket before it closes its
// status file, and the close replaces the file. On Windows, a read of the
// file at that moment finds no status. A restart that stopped the run must
// not fail on that read while the run still holds its process record.
func TestStopDAGIfRunningUnreadableStatus(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "unreadable-status"
	// An attempt without a status file reads as one with no status data.
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	handle := acquireRunRecord(t, th, dag.DAG, runID, attempt.ID())

	// The run answers on its socket until a stop arrives. It then leaves the
	// socket and releases its process record, as a run does once it closes
	// its status file.
	running, err := json.Marshal(ir.DAGRunStatus{Name: dag.Name, DAGRunID: runID, Status: ir.Running, WorkerID: "local"})
	require.NoError(t, err)
	var server *sock.Server
	server, err = sock.NewServer(th.DAGRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, runID)), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodPost {
			go func() {
				_ = server.Shutdown(context.Background())
				_ = handle.Stop(context.Background())
			}()
			return
		}
		_, _ = w.Write(running)
	})
	require.NoError(t, err)
	listen := make(chan error, 1)
	go func() { _ = server.Serve(th.Context, listen) }()
	require.NoError(t, <-listen)
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })

	require.NoError(t, stopDAGIfRunning(th.Context, th.DAGRunMgr, th.ProcRepository, dag.DAG, runID))
}

// A running local run replaces its status file when it compacts it, and on
// Windows a read during the replace finds no status. A restart that cannot
// read the status keeps waiting while the run holds its process record.
func TestStopDAGIfRunningHeldRecord(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithCaptureLoggingOutput())
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "held-record"
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt, runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	status := ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Running, 0, startedAt,
		ir.WithAttemptID(attempt.ID()), ir.WithWorkerID("local"))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))
	handle := acquireRunRecord(t, th, dag.DAG, runID, attempt.ID())

	stopped := make(chan error, 1)
	go func() { stopped <- stopDAGIfRunning(th.Context, th.DAGRunMgr, th.ProcRepository, dag.DAG, runID) }()
	require.Eventually(t, func() bool {
		aborting, err := attempt.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the run to stop")

	// Each stop the restart sends logs a line, so two more lines show that it
	// read the missing status and kept waiting.
	require.NoError(t, os.Remove(statusFilePath(t, th, runID)))
	stops := strings.Count(th.LoggingOutput.String(), "Stopping DAG")
	var (
		returned  bool
		returnErr error
	)
	require.Eventually(t, func() bool {
		select {
		case returnErr = <-stopped:
			returned = true
			return true
		default:
		}
		return strings.Count(th.LoggingOutput.String(), "Stopping DAG") >= stops+2
	}, 10*time.Second, 10*time.Millisecond)
	require.False(t, returned, "the restart returned while the run held its process record: %v", returnErr)

	require.NoError(t, handle.Stop(th.Context))
	require.NoError(t, <-stopped)
}

// A run whose process lives without a socket or a fresh process record reads
// as running through its process identity. A restart asks it to stop and
// waits until it stops.
func TestStopDAGIfRunningStaleHeartbeat(t *testing.T) {
	t.Parallel()

	pidStartedAt, ok := procutil.StartTime(os.Getpid())
	if !ok {
		t.Skip("the start time of a process cannot be read on this host")
	}
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "stale-heartbeat"
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt, runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	t.Cleanup(func() { _ = attempt.Close(th.Context) })
	status := ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Running, os.Getpid(), startedAt,
		ir.WithAttemptID(attempt.ID()), ir.WithWorkerID("local"), ir.WithPIDStartedAt(pidStartedAt))
	require.NoError(t, attempt.Write(th.Context, status))

	stopped := make(chan error, 1)
	go func() { stopped <- stopDAGIfRunning(th.Context, th.DAGRunMgr, th.ProcRepository, dag.DAG, runID) }()
	require.Eventually(t, func() bool {
		aborting, err := attempt.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the run to stop")
	status.Status = ir.Aborted
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, <-stopped)
}

// acquireRunRecord holds a fresh process record for the run until the test
// ends or the record is stopped.
func acquireRunRecord(t *testing.T, th test.Helper, dag *ir.DAG, runID, attemptID string) proc.ProcHandle {
	t.Helper()

	handle, err := th.ProcRepository.Acquire(th.Context, dag.ProcGroup(), proc.ProcMeta{
		Name:         dag.Name,
		DAGRunID:     runID,
		AttemptID:    attemptID,
		RootName:     dag.Name,
		RootDAGRunID: runID,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = handle.Stop(context.Background()) })
	return handle
}

// statusFilePath returns the path of the run's only status file.
func statusFilePath(t *testing.T, th test.Helper, runID string) string {
	t.Helper()

	var found []string
	require.NoError(t, filepath.WalkDir(th.Config.Paths.DataDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == filedagrun.JSONLStatusFile && strings.Contains(path, runID) {
			found = append(found, path)
		}
		return err
	}))
	require.Len(t, found, 1)
	return found[0]
}
