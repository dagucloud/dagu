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
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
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
// Windows a read during the replace finds no status. The run's latest status
// then belongs to an earlier attempt, or to none. A restart that cannot read
// the attempt's own status keeps waiting while the run holds its process
// record. It sends no stop meanwhile: a stop goes by run ID, and an earlier
// attempt that failed with retries left would be aborted instead.
func TestStopDAGIfRunningHeldRecord(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{name: "NoEarlierAttempt"},
		{name: "EarlierAttempt", earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			th := test.Setup(t)
			dag := th.DAG(t, "steps:\n  - run: echo hold\n")
			const runID = "held-record"
			// A run that started a minute ago is past the startup grace of a
			// repair.
			startedAt := time.Now().Add(-time.Minute)
			var earlier dagrun.Attempt
			if tc.earlier {
				earlier = writeAttempt(t, th, dag.DAG, runID, startedAt.Add(-time.Minute), false, ir.Failed, 0, 0,
					func(st *ir.DAGRunStatus) { st.AutoRetryLimit = 3 })
			}
			attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, tc.earlier, ir.Running, 0, 0)
			handle := acquireRunRecord(t, th, dag.DAG, runID, attempt.ID())

			stop := startStop(t, th, dag.DAG, runID, attempt)
			requireWaitsWithoutStatus(t, th, stop, attempt.ID())

			require.NoError(t, handle.Stop(th.Context))
			require.NoError(t, <-stop.done)
			if earlier != nil {
				st, err := earlier.ReadStatus(th.Context)
				require.NoError(t, err)
				require.Equal(t, ir.Failed, st.Status, "the restart changed the earlier attempt")
			}
		})
	}
}

// A run whose process lives without a socket or a fresh process record reads
// as running through its process identity. A restart asks it to stop and
// waits until it stops, also while its status cannot be read.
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
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, os.Getpid(), pidStartedAt)

	stop := startStop(t, th, dag.DAG, runID, attempt)
	requireWaitsWithoutStatus(t, th, stop, attempt.ID())

	require.NoError(t, attempt.Open(th.Context))
	status := ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Aborted, os.Getpid(), startedAt,
		ir.WithAttemptID(attempt.ID()), ir.WithWorkerID("local"), ir.WithPIDStartedAt(pidStartedAt))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))
	require.NoError(t, <-stop.done)
}

// A retry of the run can start once the stopped attempt ends. The restart
// then reads the retry's status and record, which say nothing of the stopped
// attempt, and returns once that attempt released its own record.
func TestStopDAGIfRunningNewerRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "newer-retry"
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, runID, stopped.ID())
	stop := startStop(t, th, dag.DAG, runID, stopped)

	retry := writeAttempt(t, th, dag.DAG, runID, startedAt.Add(time.Second), true, ir.Running, 0, 0)
	acquireRunRecord(t, th, dag.DAG, runID, retry.ID())
	require.NoError(t, handle.Stop(th.Context))

	select {
	case err := <-stop.done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart kept waiting on the retry")
	}
}

// writeAttempt records an attempt of the run with the status given and
// closes it.
func writeAttempt(t *testing.T, th test.Helper, dag *ir.DAG, runID string, startedAt time.Time, retry bool, st ir.Status, pid int, pidStartedAt int64, opts ...ir.StatusOption) dagrun.Attempt {
	t.Helper()

	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, startedAt, runID, persis.DAGRunCreateAttemptOptions{Retry: retry})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	opts = append([]ir.StatusOption{ir.WithAttemptID(attempt.ID()), ir.WithWorkerID("local"), ir.WithPIDStartedAt(pidStartedAt)}, opts...)
	require.NoError(t, attempt.Write(th.Context, ir.NewStatusBuilder(dag).Create(runID, st, pid, startedAt, opts...)))
	require.NoError(t, attempt.Close(th.Context))
	return attempt
}

// countingLiveness counts the process record checks a restart makes.
type countingLiveness struct {
	attemptLiveness
	checks atomic.Int32
}

func (l *countingLiveness) IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error) {
	l.checks.Add(1)
	return l.attemptLiveness.IsAttemptAlive(ctx, groupName, dagRun, attemptID)
}

// backgroundStop is a restart's stop of a run that runs in the background.
type backgroundStop struct {
	done     chan error
	liveness *countingLiveness
}

// startStop stops the run in the background and returns once the restart has
// asked the attempt to stop.
func startStop(t *testing.T, th test.Helper, dag *ir.DAG, runID string, attempt dagrun.Attempt) *backgroundStop {
	t.Helper()

	stop := &backgroundStop{done: make(chan error, 1), liveness: &countingLiveness{attemptLiveness: th.ProcRepository}}
	go func() {
		stop.done <- stopDAGIfRunning(th.Context, th.DAGRunMgr, stop.liveness, dag, runID)
	}()
	require.Eventually(t, func() bool {
		aborting, err := attempt.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the run to stop")
	return stop
}

// requireWaitsWithoutStatus removes the attempt's status file and requires
// the restart to keep waiting. The restart checks the process record only
// when it cannot read the attempt's status, so two more checks show that it
// read the missing status and did not return.
func requireWaitsWithoutStatus(t *testing.T, th test.Helper, stop *backgroundStop, attemptID string) {
	t.Helper()

	require.NoError(t, os.Remove(statusFilePath(t, th, attemptID)))
	checks := stop.liveness.checks.Load()
	var (
		returned  bool
		returnErr error
	)
	require.Eventually(t, func() bool {
		select {
		case returnErr = <-stop.done:
			returned = true
			return true
		default:
		}
		return stop.liveness.checks.Load() >= checks+2
	}, 10*time.Second, 10*time.Millisecond)
	require.False(t, returned, "the restart returned while the run was alive: %v", returnErr)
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

// statusFilePath returns the path of the attempt's status file.
func statusFilePath(t *testing.T, th test.Helper, attemptID string) string {
	t.Helper()

	var found []string
	require.NoError(t, filepath.WalkDir(th.Config.Paths.DataDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == filedagrun.JSONLStatusFile && strings.Contains(path, attemptID) {
			found = append(found, path)
		}
		return err
	}))
	require.Len(t, found, 1)
	return found[0]
}
