// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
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

func TestStopDuringAttemptHandoff(t *testing.T) {
	for _, mode := range []string{"run", "pending", "named", "stale"} {
		t.Run(mode, func(t *testing.T) {
			th := test.Setup(t)
			ctx := th.Context
			dag := th.DAG(t, "restart_policy: unless-stopped\nrestart_wait_sec: 1\nsteps:\n  - run: echo hold\n")
			const id = "handoff"
			previous := writeAttempt(t, th, dag.DAG, id, time.Now().Add(-time.Minute), false, ir.Failed, 0, 0, func(s *ir.DAGRunStatus) {
				if mode == "pending" {
					s.AutoRetryLimit = 3
				}
			})
			next, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now(), id, persis.DAGRunCreateAttemptOptions{Retry: true})
			require.NoError(t, err)
			reached := serveRunUntilStop(t, th, dag.DAG, id, next.ID())

			// The socket has moved on before the new status is published.
			switch mode {
			case "stale":
				require.NoError(t, th.DAGRunMgr.StopAttempt(ctx, dag.DAG, id, previous.ID()))
				select {
				case <-reached:
					t.Fatal("attempt stop reached the successor")
				default:
				}
				for _, attempt := range []dagrun.Attempt{previous, next} {
					stopped, err := attempt.IsAborting(ctx)
					require.NoError(t, err)
					require.False(t, stopped)
				}
				return
			case "named":
				require.NoError(t, th.DAGRunMgr.StopAttempt(ctx, dag.DAG, id, next.ID()))
			default:
				require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, id))
			}
			select {
			case <-reached:
			default:
				t.Fatal("stop missed the live owner")
			}
			stopped, err := previous.IsAborting(ctx)
			require.NoError(t, err)
			require.False(t, stopped)
			old, err := previous.ReadStatus(ctx)
			require.NoError(t, err)
			require.Equal(t, ir.Failed, old.Status)
			stopped, err = next.IsAborting(ctx)
			require.NoError(t, err)
			require.True(t, stopped)

			endAttempt(t, th, dag.DAG, id, next, time.Now())
			latest, err := next.ReadStatus(ctx)
			require.NoError(t, err)
			state, err := scheduler.DescribeServiceDAG(dag.RestartPolicy, latest, false, func() (bool, error) {
				return scheduler.IsStopRequested(ctx, th.DAGRunRepository, dag.DAG, id)
			})
			require.NoError(t, err)
			require.Equal(t, scheduler.ServiceDAGStateStopped, state)
		})
	}
}

func TestRestartStopVisibleMarker(t *testing.T) {
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const id = "visible-marker"
	attempt := writeAttempt(t, th, dag.DAG, id, time.Now().Add(-time.Minute), false, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, id, attempt.ID())
	require.NoError(t, attempt.Abort(th.Context))
	dir := filepath.Dir(statusFilePath(t, th, attempt.ID()))
	var calls atomic.Int32
	retried := make(chan struct{})
	fileutil.OnSyncDirForTest(t, func(path string) error {
		if path == dir {
			switch calls.Add(1) {
			case 1:
				return os.ErrPermission
			case 2:
				close(retried)
				return os.ErrPermission
			}
		}
		return nil
	})
	stop := startStop(t, th, dag.DAG, attempt)
	select {
	case err := <-stop.done:
		t.Fatalf("restart returned with the old attempt alive: %v", err)
	case <-retried:
	case <-time.After(5 * time.Second):
		t.Fatal("restart did not keep checking the live attempt")
	}
	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(id, ir.Aborted, 0, time.Now(), ir.WithAttemptID(attempt.ID()))))
	require.NoError(t, attempt.Close(th.Context))
	require.NoError(t, handle.Stop(th.Context))
	require.NoError(t, <-stop.done)
}

// A run saves its final status and leaves its socket before it closes its
// status file, and the close replaces the file. On Windows, a read of the
// file at that moment finds no status. A restart that stopped the run must
// not fail on that read while the run still holds its process record.
func TestRestartStopUnreadableStatus(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "unreadable-status"
	// An attempt without a status file reads as one with no status data.
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	serveRunUntilStop(t, th, dag.DAG, runID, attempt.ID())

	require.NoError(t, stopAsRestart(th, dag.DAG, attempt, runningStatus(dag.DAG, runID, attempt.ID())))
}

// The stop restart sends reaches only the attempt it read as running. While
// that attempt's status cannot be read, the run's latest status is an
// earlier attempt's, here one that failed with retries left. A lookup by run
// ID would take the run as stopped, and a stop by run ID would abort that
// attempt and cancel its retry.
func TestRestartStopLeavesEarlierAttempt(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "earlier-attempt"
	startedAt := time.Now().Add(-time.Minute)
	earlier := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Failed, 0, 0,
		func(st *ir.DAGRunStatus) { st.AutoRetryLimit = 3 })
	// The running attempt has no status file, as during a replace.
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt.Add(time.Second), runID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	reached := serveRunUntilStop(t, th, dag.DAG, runID, attempt.ID())

	stopped := make(chan error, 1)
	go func() {
		stopped <- stopAsRestart(th, dag.DAG, attempt, runningStatus(dag.DAG, runID, attempt.ID()))
	}()
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart did not return")
	}
	select {
	case <-reached:
	default:
		require.FailNow(t, "the stop never reached the running attempt")
	}

	st, err := earlier.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, st.Status, "the restart changed the earlier attempt")
}

// serveRunUntilStop holds the attempt's process record and answers on the
// run's socket as running until a stop arrives. It then leaves the socket and
// releases the record, as a run does once it closes its status file. The
// channel closes when the stop arrives.
func serveRunUntilStop(t *testing.T, th test.Helper, dag *ir.DAG, runID, attemptID string) <-chan struct{} {
	t.Helper()

	handle := acquireRunRecord(t, th, dag, runID, attemptID)
	running, err := json.Marshal(runningStatus(dag, runID, attemptID))
	require.NoError(t, err)
	reached := make(chan struct{})
	var once sync.Once
	var server *sock.Server
	server, err = sock.NewServer(th.DAGRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, runID)), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != attemptID {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusOK)
			once.Do(func() {
				close(reached)
				go func() {
					_ = server.Shutdown(context.Background())
					_ = handle.Stop(context.Background())
				}()
			})
			return
		}
		_, _ = w.Write(running)
	})
	require.NoError(t, err)
	listen := make(chan error, 1)
	go func() { _ = server.Serve(th.Context, listen) }()
	require.NoError(t, <-listen)
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	return reached
}

// runningStatus is the status restart reads for a local attempt that runs.
func runningStatus(dag *ir.DAG, runID, attemptID string) *ir.DAGRunStatus {
	return &ir.DAGRunStatus{Name: dag.Name, DAGRunID: runID, AttemptID: attemptID, Status: ir.Running, WorkerID: "local"}
}

// stopAsRestart stops the attempt as restart does once it read status from
// it.
func stopAsRestart(th test.Helper, dag *ir.DAG, attempt dagrun.Attempt, status *ir.DAGRunStatus) error {
	stopper := runStopper{cli: th.DAGRunMgr, procs: th.ProcRepository, attempts: th.DAGRunRepository, dag: dag}
	return stopper.stop(th.Context, stopTarget{attempt: attempt, status: status})
}

// A running local run replaces its status file when it compacts it, and on
// Windows a read during the replace finds no status. The run's latest status
// then belongs to an earlier attempt, or to none. A restart that cannot read
// the attempt's own status keeps waiting while the run holds its process
// record. The stops it sends meanwhile leave an earlier attempt that failed
// with retries left as it is.
func TestRestartStopHeldRecord(t *testing.T) {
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

			stop := startStop(t, th, dag.DAG, attempt)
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
func TestRestartStopStaleHeartbeat(t *testing.T) {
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

	stop := startStop(t, th, dag.DAG, attempt)
	requireWaitsWithoutStatus(t, th, stop, attempt.ID())

	require.NoError(t, attempt.Open(th.Context))
	status := ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Aborted, os.Getpid(), startedAt,
		ir.WithAttemptID(attempt.ID()), ir.WithWorkerID("local"), ir.WithPIDStartedAt(pidStartedAt))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))
	require.NoError(t, <-stop.done)
}

// A retry of the run can start once the stopped attempt ends. The restart
// stops that retry too before it returns, so the run it starts does not run
// beside it.
func TestRestartStopNewerRetry(t *testing.T) {
	t.Parallel()

	// The stopped attempt runs in this process, which outlives it, as in a
	// process that hosts runs in itself.
	pidStartedAt, ok := procutil.StartTime(os.Getpid())
	if !ok {
		t.Skip("the start time of a process cannot be read on this host")
	}
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "newer-retry"
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, os.Getpid(), pidStartedAt)
	handle := acquireRunRecord(t, th, dag.DAG, runID, stopped.ID())
	stop := startStop(t, th, dag.DAG, stopped)

	retryStartedAt := startedAt.Add(time.Second)
	retry := writeAttempt(t, th, dag.DAG, runID, retryStartedAt, true, ir.Running, 0, 0)
	retryHandle := acquireRunRecord(t, th, dag.DAG, runID, retry.ID())
	require.NoError(t, stopped.Open(th.Context))
	require.NoError(t, stopped.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Aborted, os.Getpid(), startedAt,
		ir.WithAttemptID(stopped.ID()), ir.WithWorkerID("local"), ir.WithPIDStartedAt(pidStartedAt))))
	require.NoError(t, stopped.Close(th.Context))
	require.NoError(t, handle.Stop(th.Context))

	require.Eventually(t, func() bool {
		aborting, err := retry.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the retry to stop")
	select {
	case err := <-stop.done:
		require.FailNow(t, "the restart returned while the retry ran", "error: %v", err)
	default:
	}

	require.NoError(t, retry.Open(th.Context))
	require.NoError(t, retry.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Aborted, 0, retryStartedAt,
		ir.WithAttemptID(retry.ID()), ir.WithWorkerID("local"))))
	require.NoError(t, retry.Close(th.Context))
	require.NoError(t, retryHandle.Stop(th.Context))
	require.NoError(t, <-stop.done)
}

// A retry whose status file is missing, as during a replace, reads as the
// attempt before it. Once the stopped attempt ended, the restart keeps
// waiting while the retry holds its process record.
func TestRestartStopUnreadableRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "unreadable-retry"
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, runID, stopped.ID())
	stop := startStop(t, th, dag.DAG, stopped)

	retry, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt.Add(time.Second), runID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	retryHandle := acquireRunRecord(t, th, dag.DAG, runID, retry.ID())
	require.NoError(t, stopped.Open(th.Context))
	require.NoError(t, stopped.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Aborted, 0, startedAt,
		ir.WithAttemptID(stopped.ID()), ir.WithWorkerID("local"))))
	require.NoError(t, stopped.Close(th.Context))
	require.NoError(t, handle.Stop(th.Context))

	requireKeepsWaiting(t, stop)
	require.NoError(t, retryHandle.Stop(th.Context))
	require.NoError(t, <-stop.done)
}

// While the stopped attempt's status file is replaced, the run's latest
// status can belong to an earlier attempt that still reads as running, here
// one whose process lives on. That attempt did not start after the stopped
// one, so the restart does not take it for a retry and leaves it alone.
func TestRestartStopEarlierRunningAttempt(t *testing.T) {
	t.Parallel()

	pidStartedAt, ok := procutil.StartTime(os.Getpid())
	if !ok {
		t.Skip("the start time of a process cannot be read on this host")
	}
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "earlier-running"
	startedAt := time.Now().Add(-time.Minute)
	earlier := writeAttempt(t, th, dag.DAG, runID, startedAt.Add(-time.Minute), false, ir.Running, os.Getpid(), pidStartedAt)
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, true, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, runID, attempt.ID())
	stop := startStop(t, th, dag.DAG, attempt)

	require.NoError(t, fileutil.Remove(statusFilePath(t, th, attempt.ID())))
	require.NoError(t, handle.Stop(th.Context))
	select {
	case err := <-stop.done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart did not return")
	}
	aborting, err := earlier.IsAborting(th.Context)
	require.NoError(t, err)
	require.False(t, aborting, "the restart asked the earlier attempt to stop")
}

// A run on a worker has no process record here, so while its attempt's
// status file is replaced, the restart keeps waiting until the attempt's own
// file reads again. The run's latest status then belongs to an earlier
// attempt, or, for the run's only attempt, to none.
func TestRestartStopWorkerStatusReplaced(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{name: "EarlierAttempt", earlier: true},
		{name: "OnlyAttempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testWorkerStatusReplaced(t, tc.earlier)
		})
	}
}

func testWorkerStatusReplaced(t *testing.T, earlier bool) {
	th := test.Setup(t, test.WithCaptureLoggingOutput())
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-replaced"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	if earlier {
		writeAttempt(t, th, dag.DAG, runID, startedAt.Add(-time.Minute), false, ir.Failed, 0, 0, onWorker)
	}
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, earlier, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, attempt)

	// Each stop the restart sends logs a line, so two more lines show that it
	// kept waiting.
	require.NoError(t, fileutil.Remove(statusFilePath(t, th, attempt.ID())))
	stops := strings.Count(th.LoggingOutput.String(), "Stopping DAG")
	var returned bool
	require.Eventually(t, func() bool {
		select {
		case <-stop.done:
			returned = true
			return true
		default:
		}
		return strings.Count(th.LoggingOutput.String(), "Stopping DAG") >= stops+2
	}, 10*time.Second, 10*time.Millisecond)
	require.False(t, returned, "the restart returned while the attempt's file was replaced")

	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Aborted, 0, startedAt,
		ir.WithAttemptID(attempt.ID()), onWorker)))
	require.NoError(t, attempt.Close(th.Context))
	require.NoError(t, <-stop.done)
}

// A retry that started once the stopped attempt ended can run with a stale
// heartbeat while its process lives. The store created it after the stopped
// attempt, so the restart stops it too.
func TestRestartStopStaleHeartbeatRetry(t *testing.T) {
	t.Parallel()

	pidStartedAt, ok := procutil.StartTime(os.Getpid())
	if !ok {
		t.Skip("the start time of a process cannot be read on this host")
	}
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "stale-retry"
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, runID, stopped.ID())
	stop := startStop(t, th, dag.DAG, stopped)

	// The retry holds no fresh record; only its process tells that it runs.
	retryStartedAt := startedAt.Add(time.Second)
	retry := writeAttempt(t, th, dag.DAG, runID, retryStartedAt, true, ir.Running, os.Getpid(), pidStartedAt)
	endAttempt(t, th, dag.DAG, runID, stopped, startedAt)
	require.NoError(t, handle.Stop(th.Context))

	require.Eventually(t, func() bool {
		aborting, err := retry.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the retry to stop")
	endAttempt(t, th, dag.DAG, runID, retry, retryStartedAt, ir.WithPIDStartedAt(pidStartedAt))
	require.NoError(t, <-stop.done)
}

// A retry on a worker whose status file is being replaced does not read,
// and the run's latest status falls back to the stopped attempt. The store
// created the retry after the stopped attempt, so the restart waits until
// the retry's status reads and then stops it.
func TestRestartStopWorkerRetryReplaced(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-retry-replaced"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, stopped)

	retryStartedAt := startedAt.Add(time.Second)
	retry := writeAttempt(t, th, dag.DAG, runID, retryStartedAt, true, ir.Running, 0, 0, onWorker)
	require.NoError(t, fileutil.Remove(statusFilePath(t, th, retry.ID())))
	endAttempt(t, th, dag.DAG, runID, stopped, startedAt, onWorker)
	requireKeepsWaiting(t, stop)

	require.NoError(t, retry.Open(th.Context))
	require.NoError(t, retry.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Running, 0, retryStartedAt,
		ir.WithAttemptID(retry.ID()), onWorker)))
	require.NoError(t, retry.Close(th.Context))
	require.Eventually(t, func() bool {
		aborting, err := retry.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the retry to stop")
	endAttempt(t, th, dag.DAG, runID, retry, retryStartedAt, onWorker)
	require.NoError(t, <-stop.done)
}

// A local run creates an attempt and then takes its process record, both
// under the process group's lock. A restart that finds the attempt without a
// status in between waits for the lock, so it sees the record and stops the
// retry once it runs.
func TestRestartStopRetryBeingAdmitted(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) { cfg.NamespacesEnabled = false }))
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "retry-admitted"
	// The run that admits the retry is another process, with a lock of its
	// own on the same process group.
	admitter := file.NewProcRepository(th.Config)
	// A run that started a minute ago is past the startup grace of a repair.
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, runID, stopped.ID())
	stop := startStop(t, th, dag.DAG, stopped)

	var retry dagrun.Attempt
	require.NoError(t, admitter.WithLock(th.Context, dag.ProcGroup(), func() error {
		var err error
		retry, err = th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt.Add(time.Second), runID, persis.DAGRunCreateAttemptOptions{Retry: true})
		require.NoError(t, err)
		reads := stop.checks.Load()
		endAttempt(t, th, dag.DAG, runID, stopped, startedAt)
		require.NoError(t, handle.Stop(th.Context))
		// The restart has read the retry, which has no status yet.
		require.Eventually(t, func() bool { return stop.checks.Load() > reads }, 10*time.Second, 10*time.Millisecond)
		acquireRunRecord(t, th, dag.DAG, runID, retry.ID())
		return nil
	}))

	endAttemptAs(t, th, dag.DAG, runID, retry, startedAt.Add(time.Second), ir.Running)
	require.Eventually(t, func() bool {
		aborting, err := retry.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the retry to stop")
	endAttempt(t, th, dag.DAG, runID, retry, startedAt.Add(time.Second))
	require.NoError(t, <-stop.done)
}

// A worker attempt that a newer attempt superseded keeps its running status,
// as the coordinator rejects its final report. The restart takes it as ended
// once the store lists the newer attempt.
func TestRestartStopSupersededWorkerAttempt(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-superseded"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, stopped)

	writeAttempt(t, th, dag.DAG, runID, startedAt.Add(time.Second), true, ir.Aborted, 0, 0, onWorker)
	requireStopReturns(t, stop)
}

// A run removed while a restart waits on its worker attempt leaves no status
// to read, and the restart stops waiting.
func TestRestartStopRemovedWorkerRun(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-removed"
	attempt := writeAttempt(t, th, dag.DAG, runID, time.Now().Add(-time.Minute), false, ir.Running, 0, 0, ir.WithWorkerID("worker-1"))
	stop := startStop(t, th, dag.DAG, attempt)

	removeRun(t, th, attempt.ID())
	requireStopReturns(t, stop)
}

// A worker attempt's status file that cannot be parsed is not a file being
// replaced, so the restart fails on it instead of waiting.
func TestRestartStopCorruptWorkerStatus(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-corrupt"
	attempt := writeAttempt(t, th, dag.DAG, runID, time.Now().Add(-time.Minute), false, ir.Running, 0, 0, ir.WithWorkerID("worker-1"))
	stop := startStop(t, th, dag.DAG, attempt)

	require.NoError(t, os.WriteFile(statusFilePath(t, th, attempt.ID()), []byte("not a status\n"), 0o600))
	select {
	case err := <-stop.done:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart kept waiting on a status that cannot be parsed")
	}
}

// A newer worker attempt's status file whose records cannot be parsed is not
// one before its first write, so the restart fails on it instead of waiting.
func TestRestartStopCorruptWorkerRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-corrupt-retry"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, stopped)

	retry, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt.Add(time.Second), runID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, retry.Open(th.Context))
	require.NoError(t, retry.Close(th.Context))
	require.NoError(t, os.WriteFile(statusFilePath(t, th, retry.ID()), []byte("not a status\n"), 0o600))
	endAttempt(t, th, dag.DAG, runID, stopped, startedAt, onWorker)
	select {
	case err := <-stop.done:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart kept waiting on a status that cannot be parsed")
	}
}

// While a worker attempt reads as the run's latest, the restart polls it
// without listing the run's attempts, which walks the run history.
func TestRestartStopWorkerPollListsNoAttempts(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithCaptureLoggingOutput())
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-poll"
	startedAt := time.Now().Add(-time.Minute)
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0, ir.WithWorkerID("worker-1"))
	read, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)

	lister := &countingListCalls{attemptLister: th.DAGRunRepository}
	stopper := runStopper{cli: th.DAGRunMgr, procs: th.ProcRepository, attempts: lister, dag: dag.DAG}
	stopped := make(chan error, 1)
	go func() { stopped <- stopper.stop(th.Context, stopTarget{attempt: attempt, status: read}) }()
	// Each stop the restart sends logs a line.
	require.Eventually(t, func() bool {
		return strings.Count(th.LoggingOutput.String(), "Stopping DAG") >= 3
	}, 10*time.Second, 10*time.Millisecond)
	require.Zero(t, lister.calls.Load(), "the restart listed the run's attempts while it polled")

	endAttempt(t, th, dag.DAG, runID, attempt, startedAt, ir.WithWorkerID("worker-1"))
	require.NoError(t, <-stopped)
}

// countingListCalls counts the listings of a run's attempts.
type countingListCalls struct {
	attemptLister
	calls atomic.Int32
}

func (l *countingListCalls) ListAttempts(ctx context.Context, ref ir.DAGRunRef) ([]dagrun.Attempt, error) {
	l.calls.Add(1)
	return l.attemptLister.ListAttempts(ctx, ref)
}

// A new worker attempt's status file is created empty and holds no status
// until its first write. The restart waits for that write instead of
// failing, and then stops the attempt.
func TestRestartStopEmptyWorkerRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-empty-retry"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, stopped)

	retryStartedAt := startedAt.Add(time.Second)
	retry, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, retryStartedAt, runID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, retry.Open(th.Context))
	endAttempt(t, th, dag.DAG, runID, stopped, startedAt, onWorker)
	requireKeepsWaiting(t, stop)

	require.NoError(t, retry.Write(th.Context, ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Running, 0, retryStartedAt,
		ir.WithAttemptID(retry.ID()), onWorker)))
	require.NoError(t, retry.Close(th.Context))
	require.Eventually(t, func() bool {
		aborting, err := retry.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the retry to stop")
	endAttempt(t, th, dag.DAG, runID, retry, retryStartedAt, onWorker)
	require.NoError(t, <-stop.done)
}

// A run removed while a restart waits on its local attempt leaves no status
// and no process record. The process that hosted the attempt outlives it, so
// its identity does not keep the restart waiting.
func TestRestartStopRemovedHostedRun(t *testing.T) {
	t.Parallel()

	pidStartedAt, ok := procutil.StartTime(os.Getpid())
	if !ok {
		t.Skip("the start time of a process cannot be read on this host")
	}
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "hosted-removed"
	attempt := writeAttempt(t, th, dag.DAG, runID, time.Now().Add(-time.Minute), false, ir.Running, os.Getpid(), pidStartedAt)
	handle := acquireRunRecord(t, th, dag.DAG, runID, attempt.ID())
	stop := startStop(t, th, dag.DAG, attempt)

	require.NoError(t, handle.Stop(th.Context))
	removeRun(t, th, attempt.ID())
	requireStopReturns(t, stop)
}

// A dequeue hides a worker attempt's directory, so the attempt's status no
// longer reads while an earlier attempt keeps the run. The attempt is no
// longer listed, and the restart stops waiting on it.
func TestRestartStopHiddenWorkerAttempt(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "worker-hidden"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	writeAttempt(t, th, dag.DAG, runID, startedAt.Add(-time.Minute), false, ir.Failed, 0, 0, onWorker)
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, true, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, attempt)

	// The dequeue holds an attempt of its own, so the restart's keeps the
	// path it had.
	dequeued, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)
	require.Equal(t, attempt.ID(), dequeued.ID())
	require.NoError(t, dequeued.Hide(th.Context))
	requireStopReturns(t, stop)
}

// An attempt that a dequeue hid has no place in the run's order, so the
// restart stops every attempt of the run that still runs, here an earlier
// one.
func TestRestartStopHiddenAttemptRunningOther(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "hidden-running-other"
	onWorker := ir.WithWorkerID("worker-1")
	startedAt := time.Now().Add(-time.Minute)
	other := writeAttempt(t, th, dag.DAG, runID, startedAt.Add(-time.Minute), false, ir.Running, 0, 0, onWorker)
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, true, ir.Running, 0, 0, onWorker)
	stop := startStop(t, th, dag.DAG, attempt)

	dequeued, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)
	require.Equal(t, attempt.ID(), dequeued.ID())
	require.NoError(t, dequeued.Hide(th.Context))

	require.Eventually(t, func() bool {
		aborting, err := other.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the running attempt to stop")
	endAttempt(t, th, dag.DAG, runID, other, startedAt.Add(-time.Minute), onWorker)
	requireStopReturns(t, stop)
}

// A newer local attempt whose status cannot be parsed while it holds a fresh
// process record still takes a stop.
func TestRestartStopCorruptLocalRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "corrupt-local-retry"
	startedAt := time.Now().Add(-time.Minute)
	stopped := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Running, 0, 0)
	handle := acquireRunRecord(t, th, dag.DAG, runID, stopped.ID())
	stop := startStop(t, th, dag.DAG, stopped)

	retry, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt.Add(time.Second), runID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, retry.Open(th.Context))
	require.NoError(t, retry.Close(th.Context))
	require.NoError(t, os.WriteFile(statusFilePath(t, th, retry.ID()), []byte("not a status\n"), 0o600))
	retryHandle := acquireRunRecord(t, th, dag.DAG, runID, retry.ID())
	endAttempt(t, th, dag.DAG, runID, stopped, startedAt)
	require.NoError(t, handle.Stop(th.Context))

	require.Eventually(t, func() bool {
		aborting, err := retry.IsAborting(th.Context)
		return err == nil && aborting
	}, 10*time.Second, 10*time.Millisecond, "the restart did not ask the retry to stop")
	require.NoError(t, retryHandle.Stop(th.Context))
	requireStopReturns(t, stop)
}

// A local attempt hosted in a long-lived process whose status cannot be
// parsed once it released its record fails the restart, instead of keeping
// it waiting on the host's identity.
func TestRestartStopCorruptHostedStatus(t *testing.T) {
	t.Parallel()

	pidStartedAt, ok := procutil.StartTime(os.Getpid())
	if !ok {
		t.Skip("the start time of a process cannot be read on this host")
	}
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "hosted-corrupt"
	attempt := writeAttempt(t, th, dag.DAG, runID, time.Now().Add(-time.Minute), false, ir.Running, os.Getpid(), pidStartedAt)
	handle := acquireRunRecord(t, th, dag.DAG, runID, attempt.ID())
	stop := startStop(t, th, dag.DAG, attempt)

	require.NoError(t, os.WriteFile(statusFilePath(t, th, attempt.ID()), []byte("not a status\n"), 0o600))
	require.NoError(t, handle.Stop(th.Context))
	select {
	case err := <-stop.done:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart kept waiting on a status that cannot be parsed")
	}
}

// requireStopReturns requires the restart's stop to return without an error.
func requireStopReturns(t *testing.T, stop *backgroundStop) {
	t.Helper()

	select {
	case err := <-stop.done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart kept waiting")
	}
}

// endAttempt records that the attempt was aborted.
func endAttempt(t *testing.T, th test.Helper, dag *ir.DAG, runID string, attempt dagrun.Attempt, startedAt time.Time, opts ...ir.StatusOption) {
	t.Helper()
	endAttemptAs(t, th, dag, runID, attempt, startedAt, ir.Aborted, opts...)
}

// endAttemptAs records the status given for the attempt.
func endAttemptAs(t *testing.T, th test.Helper, dag *ir.DAG, runID string, attempt dagrun.Attempt, startedAt time.Time, st ir.Status, opts ...ir.StatusOption) {
	t.Helper()

	opts = append([]ir.StatusOption{ir.WithAttemptID(attempt.ID()), ir.WithWorkerID("local")}, opts...)
	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, ir.NewStatusBuilder(dag).Create(runID, st, 0, startedAt, opts...)))
	require.NoError(t, attempt.Close(th.Context))
}

// A restart stops waiting once its context ends, here while a newer attempt
// that has no status yet holds its process record.
func TestRestartStopHonorsContext(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const runID = "honors-context"
	startedAt := time.Now().Add(-time.Minute)
	attempt := writeAttempt(t, th, dag.DAG, runID, startedAt, false, ir.Aborted, 0, 0)
	read := runningStatus(dag.DAG, runID, attempt.ID())
	newer, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, startedAt.Add(time.Second), runID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	acquireRunRecord(t, th, dag.DAG, runID, newer.ID())

	ctx, cancel := context.WithCancel(th.Context)
	var checks atomic.Int32
	stopper := countingStopper(th, dag.DAG, &checks)
	stopped := make(chan error, 1)
	go func() { stopped <- stopper.stop(ctx, stopTarget{attempt: attempt, status: read}) }()
	require.Eventually(t, func() bool { return checks.Load() > 0 }, 10*time.Second, 10*time.Millisecond,
		"the restart did not wait on the newer attempt")
	cancel()
	select {
	case err := <-stopped:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the restart kept waiting after its context ended")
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
	checks *atomic.Int32
}

func (l countingLiveness) IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error) {
	l.checks.Add(1)
	return l.attemptLiveness.IsAttemptAlive(ctx, groupName, dagRun, attemptID)
}

// countingLister counts the status reads a restart makes of the attempts it
// lists.
type countingLister struct {
	attemptLister
	checks *atomic.Int32
}

func (l countingLister) ListAttempts(ctx context.Context, ref ir.DAGRunRef) ([]dagrun.Attempt, error) {
	attempts, err := l.attemptLister.ListAttempts(ctx, ref)
	for i, attempt := range attempts {
		attempts[i] = countingAttempt{Attempt: attempt, checks: l.checks}
	}
	return attempts, err
}

// countingAttempt counts the reads of its status.
type countingAttempt struct {
	dagrun.Attempt
	checks *atomic.Int32
}

func (a countingAttempt) ReadStatus(ctx context.Context) (*ir.DAGRunStatus, error) {
	a.checks.Add(1)
	return a.Attempt.ReadStatus(ctx)
}

// backgroundStop is a restart's stop of a run that runs in the background.
// checks counts the process record checks and the reads of listed attempts
// it makes while it waits.
type backgroundStop struct {
	done   chan error
	checks atomic.Int32
}

// countingStopper is the stopper restart uses, counting its waits in checks.
func countingStopper(th test.Helper, dag *ir.DAG, checks *atomic.Int32) runStopper {
	return runStopper{
		cli:      th.DAGRunMgr,
		procs:    countingLiveness{attemptLiveness: th.ProcRepository, checks: checks},
		attempts: countingLister{attemptLister: th.DAGRunRepository, checks: checks},
		dag:      dag,
	}
}

// startStop stops the attempt in the background, from the status restart
// reads, and returns once the restart has asked the attempt to stop.
func startStop(t *testing.T, th test.Helper, dag *ir.DAG, attempt dagrun.Attempt) *backgroundStop {
	t.Helper()

	read, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	stop := &backgroundStop{done: make(chan error, 1)}
	stopper := countingStopper(th, dag, &stop.checks)
	go func() {
		stop.done <- stopper.stop(th.Context, stopTarget{attempt: attempt, status: read})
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

	require.NoError(t, fileutil.Remove(statusFilePath(t, th, attemptID)))
	requireKeepsWaiting(t, stop)
}

// requireKeepsWaiting requires the restart to check the run's process
// records twice more without returning.
func requireKeepsWaiting(t *testing.T, stop *backgroundStop) {
	t.Helper()

	checks := stop.checks.Load()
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
		return stop.checks.Load() >= checks+2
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

// removeRun takes the attempt's run out of the store in one step by moving
// its directory away. A restart that stops the run can write its cancel
// request into the attempt's directory at any moment, so deleting the files
// one by one could fail on a file written after they were listed.
func removeRun(t *testing.T, th test.Helper, attemptID string) {
	t.Helper()

	// The status file sits in the attempt's directory, which sits in the run's.
	runDir := filepath.Dir(filepath.Dir(statusFilePath(t, th, attemptID)))
	require.NoError(t, fileutil.Rename(runDir, filepath.Join(t.TempDir(), filepath.Base(runDir))))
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
