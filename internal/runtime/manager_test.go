// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	procctrl "github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/testutil"
)

// TestManager exercises DAG run manager status and control behavior.
func TestManager(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithBuiltExecutable())
	// A socket address names the data directory resolved once it exists, so
	// it exists before the parallel subtests compute addresses.
	require.NoError(t, os.MkdirAll(th.Config.Paths.DataDir, 0o750))

	t.Run("Valid", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context

		dagRunID := uuid.Must(uuid.NewV7()).String()
		status := ir.NewStatusBuilder(dag.DAG).Create(
			dagRunID, ir.Running, 0, time.Now(),
		)
		stopSocket := startStatusSocketServer(
			t,
			ctx,
			procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)),
			status,
		)

		require.Eventually(t, func() bool {
			curr, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)
			if err != nil || curr == nil {
				return false
			}
			return curr.Status == ir.Running
		}, platformTestDuration(10*time.Second, 30*time.Second), 100*time.Millisecond)

		stopSocket()

		dag.AssertCurrentStatus(t, ir.NotStarted)
	})
	t.Run("GetLatestStatusUsesCanonicalSocketForQueuedSnapshot", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		queuedDAG := *dag.DAG
		queuedDAG.Location = ""
		attempt := createLiveRootAttempt(t, th, &queuedDAG, dagRunID)

		liveStatus := testNewStatus(&queuedDAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		liveStatus.AttemptID = attempt.ID()
		stopSocket := startStatusSocketServer(
			t,
			ctx,
			procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)),
			liveStatus,
		)
		defer stopSocket()

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)

		require.NoError(t, err)
		require.Equal(t, ir.Waiting, latest.Status)
		require.Equal(t, attempt.ID(), latest.AttemptID)
	})
	// A run of this install that an earlier version started listens at an
	// address that names no data directory, and stays reachable after an
	// upgrade: its stored Running status leads the lookup there.
	t.Run("GetCurrentStatusFallsBackToLegacyRootSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		createLiveRootAttempt(t, th, dag.DAG, dagRunID)
		for _, addr := range []string{sock.LegacyAddr(dag.Name, dagRunID), sock.LegacyAddr(dag.Location, dagRunID)} {
			legacyStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
			legacyStatus.Error = "legacy " + addr
			stopSocket := startStatusSocketServer(t, ctx, addr, legacyStatus)

			current, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)
			running := th.DAGRunMgr.IsRunning(ctx, dag.DAG, dagRunID)
			stopSocket()

			require.NoError(t, err, addr)
			require.Equal(t, "legacy "+addr, current.Error)
			require.True(t, running, addr)
		}
	})
	// Another install on the host, on an earlier version, can run a DAG of
	// the same name under the same run ID at an address that names no data
	// directory. Without a run of its own, this install does not take that
	// run for its own.
	t.Run("LegacySocketOfAnotherInstallIsIgnored", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		otherStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		otherStatus.Error = "other install"
		stopSocket := startStatusSocketServer(t, ctx, sock.LegacyAddr(dag.Name, dagRunID), otherStatus)
		defer stopSocket()

		require.False(t, th.DAGRunMgr.IsRunning(ctx, dag.DAG, dagRunID))
		_, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.Error(t, err)
	})
	// Two installs on one host run a DAG of the same name under the same run ID,
	// as a service DAG does on its first run: neither reaches the other's run.
	t.Run("GetCurrentStatusReachesOnlyItsInstallSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		otherConfig := *th.Config
		otherConfig.Paths.DataDir = filepath.Join(t.TempDir(), "data")
		other := runtime.NewManager(th.DAGRunRepository, th.ProcRepository, &otherConfig)
		otherStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		otherStatus.Error = "other install"
		stopSocket := startStatusSocketServer(t, ctx,
			procctrl.DAGSocketAddr(otherConfig.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)), otherStatus)
		defer stopSocket()

		current, err := other.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.NoError(t, err)
		require.Equal(t, "other install", current.Error)

		_, err = th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.Error(t, err, "a Manager does not reach the run of another install")
		require.False(t, th.DAGRunMgr.IsRunning(ctx, dag.DAG, dagRunID))
	})
	t.Run("GetCurrentStatusReachesOnlyItsNamespaceSocket", func(t *testing.T) {
		t.Parallel()
		// Runs of DAGs of one name in two namespaces, which share a slot seed
		// and so a run ID, listen on two addresses.
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		weather := runtime.NewManager(th.DAGRunRepository, th.ProcRepository, th.Config,
			runtime.WithManagerNamespace("weather"))
		weatherStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		weatherStatus.Error = "weather"
		stopSocket := startStatusSocketServer(t, ctx,
			procctrl.NamespaceDAGSocketAddr(th.Config.Paths.DataDir, "weather", ir.NewDAGRunRef(dag.Name, dagRunID)), weatherStatus)
		defer stopSocket()

		current, err := weather.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.NoError(t, err)
		require.Equal(t, "weather", current.Error)

		_, err = th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.Error(t, err, "the default namespace's Manager does not reach the run of another namespace")

		// The address of an older version belongs to the default namespace.
		stopSocket()
		legacyStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		stopLegacy := startStatusSocketServer(t, ctx, sock.LegacyAddr(dag.Location, dagRunID), legacyStatus)
		defer stopLegacy()
		_, err = weather.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.Error(t, err, "another namespace's Manager does not reach the default namespace's run")
	})
	t.Run("GetCurrentStatusKeepsLibraryRunsApart", func(t *testing.T) {
		t.Parallel()
		// A library run and a namespace run of one DAG name and run ID in one
		// namespace listen on two addresses.
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		for _, name := range []string{"weather", "default"} {
			own := runtime.NewManager(th.DAGRunRepository, th.ProcRepository, th.Config,
				runtime.WithManagerNamespace(name))
			library := runtime.NewManager(th.DAGRunRepository, th.ProcRepository, th.Config,
				runtime.WithManagerNamespace(name), runtime.WithManagerLibrary())
			ref := ir.NewDAGRunRef(dag.Name, dagRunID)
			require.NotEqual(t, own.SocketAddr(ref), library.SocketAddr(ref), name)

			libraryStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
			libraryStatus.Error = "library"
			stopSocket := startStatusSocketServer(t, ctx, library.SocketAddr(ref), libraryStatus)
			current, err := library.GetCurrentStatus(ctx, dag.DAG, dagRunID)
			require.NoError(t, err, name)
			require.Equal(t, "library", current.Error)
			_, err = own.GetCurrentStatus(ctx, dag.DAG, dagRunID)
			require.Error(t, err, "the namespace's Manager does not reach the library run of %s", name)
			stopSocket()
		}

		// No earlier version kept library runs apart, so a library Manager
		// never falls back to the address of one, which another install's
		// run may hold.
		library := runtime.NewManager(th.DAGRunRepository, th.ProcRepository, th.Config,
			runtime.WithManagerNamespace("default"), runtime.WithManagerLibrary())
		legacyStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		stopLegacy := startStatusSocketServer(t, ctx, sock.LegacyAddr(dag.Location, dagRunID), legacyStatus)
		defer stopLegacy()
		_, err := library.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.Error(t, err, "a library Manager does not reach an earlier version's address")
	})
	t.Run("GetCurrentStatusSkipsStaleCanonicalSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		// An earlier version of this install started the run.
		createLiveRootAttempt(t, th, dag.DAG, dagRunID)
		canonicalAddr := procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID))
		require.NoError(t, os.WriteFile(canonicalAddr, nil, 0o600))
		t.Cleanup(func() { _ = os.Remove(canonicalAddr) })

		legacyStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		legacyStatus.Error = "legacy"
		stopSocket := startStatusSocketServer(t, ctx, sock.LegacyAddr(dag.Location, dagRunID), legacyStatus)
		defer stopSocket()

		current, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)

		require.NoError(t, err)
		require.Equal(t, "legacy", current.Error)
	})
	t.Run("GetCurrentStatusPrefersCanonicalSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		canonicalStatus := testNewStatus(dag.DAG, dagRunID, ir.Waiting, ir.NodeWaiting)
		canonicalStatus.Error = "canonical"
		legacyStatus := canonicalStatus
		legacyStatus.Error = "legacy"

		stopCanonical := startStatusSocketServer(
			t,
			ctx,
			procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)),
			canonicalStatus,
		)
		defer stopCanonical()
		stopLegacy := startStatusSocketServer(t, ctx, sock.LegacyAddr(dag.Location, dagRunID), legacyStatus)
		defer stopLegacy()

		current, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)

		require.NoError(t, err)
		require.Equal(t, "canonical", current.Error)
	})
	t.Run("IsRunningDoesNotMaskCanonicalSocketFailureWithLegacyStatus", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		mgr := runtime.NewManager(nil, nil, th.Config)

		for _, tc := range []struct {
			name    string
			handler sock.HTTPHandlerFunc
		}{
			{
				name: "HTTPError",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				},
			},
			{
				name: "MalformedStatus",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("{"))
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dagRunID := uuid.Must(uuid.NewV7()).String()
				legacyStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
				stopCanonical := startSocketServer(
					t,
					ctx,
					procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)),
					tc.handler,
				)
				defer stopCanonical()
				stopLegacy := startStatusSocketServer(t, ctx, sock.LegacyAddr(dag.Location, dagRunID), legacyStatus)
				defer stopLegacy()

				require.False(t, mgr.IsRunning(ctx, dag.DAG, dagRunID))
			})
		}
	})
	t.Run("StopViaSocketRequestsCancel", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt := createLiveRootAttempt(t, th, dag.DAG, dagRunID)

		stopRequested := make(chan struct{}, 1)
		stopSocket := startSocketServer(
			t,
			ctx,
			procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)),
			func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/stop" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				select {
				case stopRequested <- struct{}{}:
				default:
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("OK"))
			},
		)
		defer stopSocket()

		require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, dagRunID))

		select {
		case <-stopRequested:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "socket stop request was not received")
		}
		aborting, err := attempt.IsAborting(ctx)
		require.NoError(t, err)
		require.True(t, aborting)
	})
	t.Run("StopEndsWaitingRunAsAborted", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt := createWaitingRootAttempt(t, th, dag.DAG, dagRunID)

		require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, dagRunID))

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, status.Status)
		require.Equal(t, ir.NodeAborted, status.Nodes[0].Status)
		// The cancel request marks the stop as an operator's.
		aborting, err := attempt.IsAborting(ctx)
		require.NoError(t, err)
		require.True(t, aborting)
	})
	// The process that recorded the checkpoint may still be exiting; its last
	// status write must land before the stop, or it would replace the stop.
	t.Run("StopWaitsForWaitingCheckpointProcessToExit", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt := createWaitingRootAttempt(t, th, dag.DAG, dagRunID)
		procs := newCheckpointProcesses()
		mgr := runtime.NewManager(th.DAGRunRepository, procs, th.Config)

		// A stop that never checks liveness fails here instead of hanging.
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		statusWhileAlive := make(chan ir.Status, 1)
		go func() {
			select {
			case <-procs.observedAlive:
			case <-waitCtx.Done():
				return
			}
			status, err := attempt.ReadStatus(ctx)
			if err != nil {
				statusWhileAlive <- ir.NotStarted
			} else {
				statusWhileAlive <- status.Status
			}
			close(procs.released)
		}()

		require.NoError(t, mgr.Stop(ctx, dag.DAG, dagRunID))
		select {
		case status := <-statusWhileAlive:
			require.Equal(t, ir.Waiting, status)
		case <-waitCtx.Done():
			require.FailNow(t, "stop did not check whether the checkpoint process was alive")
		}

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, status.Status)
	})
	t.Run("StopFallsBackToLegacyRootSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt := createLiveRootAttempt(t, th, dag.DAG, dagRunID)
		stopRequested := make(chan struct{}, 1)
		stopSocket := startSocketServer(t, ctx, sock.LegacyAddr(dag.Location, dagRunID), func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/stop" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			stopRequested <- struct{}{}
			w.WriteHeader(http.StatusOK)
		})
		defer stopSocket()

		require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, dagRunID))

		select {
		case <-stopRequested:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "legacy socket stop request was not received")
		}
		aborting, err := attempt.IsAborting(ctx)
		require.NoError(t, err)
		require.True(t, aborting)
	})
	// An address of an earlier version names no data directory, so another
	// install can listen there: a stop goes to it only when this install's
	// own address is missing.
	t.Run("StopSkipsLegacySocketWhileOwnSocketExists", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		createLiveRootAttempt(t, th, dag.DAG, dagRunID)
		canonicalRequested := make(chan struct{}, 1)
		legacyRequested := make(chan struct{}, 1)

		stopCanonical := startSocketServer(
			t,
			ctx,
			procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)),
			func(w http.ResponseWriter, _ *http.Request) {
				canonicalRequested <- struct{}{}
				w.WriteHeader(http.StatusInternalServerError)
			},
		)
		defer stopCanonical()
		stopLegacy := startSocketServer(t, ctx, sock.LegacyAddr(dag.Name, dagRunID), func(w http.ResponseWriter, _ *http.Request) {
			legacyRequested <- struct{}{}
			w.WriteHeader(http.StatusOK)
		})
		defer stopLegacy()

		require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, dagRunID))

		select {
		case <-canonicalRequested:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "canonical socket stop request was not received")
		}
		select {
		case <-legacyRequested:
			require.FailNow(t, "the stop reached the address of an earlier version")
		default:
		}
	})
	t.Run("StopFallsBackToLegacySocketWithoutOwnSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		createLiveRootAttempt(t, th, dag.DAG, dagRunID)
		legacyRequested := make(chan struct{}, 1)
		stopLegacy := startSocketServer(t, ctx, sock.LegacyAddr(dag.Name, dagRunID), func(w http.ResponseWriter, _ *http.Request) {
			legacyRequested <- struct{}{}
			w.WriteHeader(http.StatusOK)
		})
		defer stopLegacy()

		require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, dagRunID))

		select {
		case <-legacyRequested:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "legacy socket stop request was not received")
		}
	})
	t.Run("UpdateStatus", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context
		cli := th.DAGRunMgr

		// Open the Attempt data and write a status before updating it.
		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)

		err = att.Open(ctx)
		require.NoError(t, err)

		dagRunStatus := testNewStatus(dag.DAG, dagRunID, ir.Succeeded, ir.NodeSucceeded)

		err = att.Write(ctx, dagRunStatus)
		require.NoError(t, err)
		_ = att.Close(ctx)

		// Get the status and check if it is the same as the one we wrote.
		ref := ir.NewDAGRunRef(dag.Name, dagRunID)
		statusToCheck, err := cli.GetSavedStatus(ctx, ref)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded, statusToCheck.Nodes[0].Status)

		// Update the status.
		newStatus := ir.NodeFailed
		dagRunStatus.Nodes[0].Status = newStatus

		root := ir.NewDAGRunRef(dag.Name, dagRunID)
		err = cli.UpdateStatus(ctx, root, dagRunStatus)
		require.NoError(t, err)

		statusByDAGRunID, err := cli.GetSavedStatus(ctx, ref)
		require.NoError(t, err)

		require.Equal(t, 1, len(dagRunStatus.Nodes))
		require.Equal(t, newStatus, statusByDAGRunID.Nodes[0].Status)
	})
	t.Run("UpdateSubDAGRunStatus", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `
steps:
  - name: "1"
    action: dag.run
    with:
      dag: tree_child
---
name: tree_child
steps:
  - name: "1"
    run: "exit 0"
---
`)

		spec := th.SubCmdBuilder.Start(dag.DAG, launcher.StartOptions{})
		err := launcher.Start(th.Context, spec)
		require.NoError(t, err)

		var status ir.DAGRunStatus
		require.Eventually(t, func() bool {
			latest, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			if err != nil {
				return false
			}
			status = latest
			t.Logf("latest status=%s errors=%v", latest.Status.String(), latest.Errors())
			return latest.Status == ir.Succeeded
		}, platformTestDuration(30*time.Second, 4*time.Minute), 100*time.Millisecond)

		// Get the sub dag-run status.
		dagRunID := status.DAGRunID
		subDAGRun := status.Nodes[0].SubRuns[0]

		root := ir.NewDAGRunRef(dag.Name, dagRunID)
		subDAGRunStatus, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, subDAGRun.DAGRunID)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded.String(), subDAGRunStatus.Status.String())

		// Update the the sub dag-run status.
		subDAGRunStatus.Nodes[0].Status = ir.NodeFailed
		err = th.DAGRunMgr.UpdateStatus(th.Context, root, *subDAGRunStatus)
		require.NoError(t, err)

		// Check if the sub dag-run status is updated.
		subDAGRunStatus, err = th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, subDAGRun.DAGRunID)
		require.NoError(t, err)
		require.Equal(t, ir.NodeFailed.String(), subDAGRunStatus.Nodes[0].Status.String())
	})
	t.Run("FindSubDAGRunStatusRepairsStaleLocalChildRun", func(t *testing.T) {
		t.Parallel()
		rootDAG := th.DAG(t, `name: stale-local-root
steps:
  - name: child
    run: echo child
`)
		childDAG := th.DAG(t, `name: stale-local-child
steps:
  - name: work
    run: echo ok
`)

		rootRunID := uuid.Must(uuid.NewV7()).String()
		childRunID := uuid.Must(uuid.NewV7()).String()
		staleAt := time.Now().Add(-3 * time.Second)
		childStatus := testNewStatus(childDAG.DAG, childRunID, ir.Running, ir.NodeRunning)
		childStatus.WorkerID = "local"
		childStatus.StartedAt = stringutil.FormatTime(staleAt)
		childStatus.CreatedAt = staleAt.UnixMilli()
		childAttempt := createRunningSubAttempt(t, th, rootDAG.DAG, childDAG.DAG, rootRunID, childRunID, childStatus)

		rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)
		status, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, rootRef, childRunID)

		require.NoError(t, err)
		require.Equal(t, ir.Failed, status.Status)
		require.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
		require.Equal(t, "process terminated unexpectedly - stale local process detected", status.Nodes[0].Error)

		persisted, err := childAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, persisted.Status)
		require.Equal(t, ir.NodeFailed, persisted.Nodes[0].Status)
	})
	t.Run("FindSubDAGRunStatusKeepsFreshLocalChildRunDuringStartupGrace", func(t *testing.T) {
		t.Parallel()
		rootDAG := th.DAG(t, `name: fresh-local-root
steps:
  - name: child
    run: echo child
`)
		childDAG := th.DAG(t, `name: fresh-local-child
steps:
  - name: work
    run: echo ok
`)

		rootRunID := uuid.Must(uuid.NewV7()).String()
		childRunID := uuid.Must(uuid.NewV7()).String()
		statusTime := time.Now().UTC()
		mgr := runtime.NewManager(
			th.DAGRunRepository,
			th.ProcRepository,
			th.Config,
			runtime.WithManagerClock(func() time.Time { return statusTime }),
		)
		childStatus := testNewStatus(childDAG.DAG, childRunID, ir.Running, ir.NodeRunning)
		childStatus.WorkerID = "local"
		childStatus.StartedAt = stringutil.FormatTime(statusTime)
		childStatus.CreatedAt = statusTime.UnixMilli()
		childAttempt := createRunningSubAttempt(t, th, rootDAG.DAG, childDAG.DAG, rootRunID, childRunID, childStatus)

		rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)
		status, err := mgr.FindSubDAGRunStatus(th.Context, rootRef, childRunID)

		require.NoError(t, err)
		require.Equal(t, ir.Running, status.Status)
		require.Equal(t, ir.NodeRunning, status.Nodes[0].Status)

		persisted, err := childAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Running, persisted.Status)
		require.Equal(t, ir.NodeRunning, persisted.Nodes[0].Status)
	})
	t.Run("FindSubDAGRunStatusDoesNotRepairDistributedChildRun", func(t *testing.T) {
		t.Parallel()
		rootDAG := th.DAG(t, `name: distributed-child-root
steps:
  - name: child
    run: echo child
`)
		childDAG := th.DAG(t, `name: distributed-child
steps:
  - name: work
    run: echo ok
`)

		rootRunID := uuid.Must(uuid.NewV7()).String()
		childRunID := uuid.Must(uuid.NewV7()).String()
		staleAt := time.Now().Add(-3 * time.Second)
		childStatus := testNewStatus(childDAG.DAG, childRunID, ir.Running, ir.NodeRunning)
		childStatus.WorkerID = "worker-1"
		childStatus.StartedAt = stringutil.FormatTime(staleAt)
		childStatus.CreatedAt = staleAt.UnixMilli()
		childAttempt := createRunningSubAttempt(t, th, rootDAG.DAG, childDAG.DAG, rootRunID, childRunID, childStatus)

		rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)
		status, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, rootRef, childRunID)

		require.NoError(t, err)
		require.Equal(t, ir.Running, status.Status)
		require.Equal(t, "worker-1", status.WorkerID)
		require.Equal(t, ir.NodeRunning, status.Nodes[0].Status)

		persisted, err := childAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Running, persisted.Status)
		require.Equal(t, ir.NodeRunning, persisted.Nodes[0].Status)
	})
	t.Run("FindSubDAGRunStatusReturnsNoStatusDataForNilChildStatus", func(t *testing.T) {
		t.Parallel()
		ctx := th.Context
		attempt := new(testutil.MockAttempt)
		attempt.On("ReadStatus", ctx).Return(nil, nil).Once()
		store := &managerDAGRunStore{subAttempt: attempt}
		repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
		mgr := runtime.NewManager(repository, th.ProcRepository, th.Config)

		status, err := mgr.FindSubDAGRunStatus(ctx, ir.NewDAGRunRef("root", "root-run"), "child-run")

		require.Nil(t, status)
		require.ErrorIs(t, err, dagrun.ErrNoStatusData)
		attempt.AssertExpectations(t)
	})
	t.Run("InvalidUpdateStatusWithInvalidDAGRunID", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		cli := th.DAGRunMgr

		// update with invalid dag-run ID.
		status := testNewStatus(dag.DAG, "unknown-req-id", ir.Failed, ir.NodeFailed)

		// Check if the update fails.
		root := ir.NewDAGRunRef(dag.Name, "unknown-req-id")
		err := cli.UpdateStatus(ctx, root, status)
		require.Error(t, err)
	})
	t.Run("GetLatestStatusRepairsStaleRun", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		staleAt := time.Now().Add(-3 * time.Second)
		runningStatus.StartedAt = staleAt.UTC().Format(time.RFC3339)
		runningStatus.CreatedAt = staleAt.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, latest.Status)
		require.Equal(t, ir.NodeFailed, latest.Nodes[0].Status)
		require.Equal(t, "process terminated unexpectedly - stale local process detected", latest.Nodes[0].Error)

		persisted, err := att.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, persisted.Status)
		require.Equal(t, ir.NodeFailed, persisted.Nodes[0].Status)
	})
	t.Run("GetCurrentStatusWithoutRunIDUsesLatestRunSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		stopSocket := startStatusSocketServer(t, ctx, procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)), ir.NewStatusBuilder(dag.DAG).Create(
			dagRunID, ir.Running, 0, time.Now(),
		))
		defer stopSocket()

		current, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, "")
		require.NoError(t, err)
		require.Equal(t, dagRunID, current.DAGRunID)
		require.Equal(t, ir.Running, current.Status)
	})
	t.Run("GetLatestStatusKeepsRunAliveWithFreshRunHeartbeat", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = att.ID()
		runningStatus.AttemptKey = ir.GenerateAttemptKey(dag.Name, dagRunID, dag.Name, dagRunID, runningStatus.AttemptID)
		staleAt := time.Now().Add(-3 * time.Second)
		runningStatus.StartedAt = staleAt.UTC().Format(time.RFC3339)
		runningStatus.CreatedAt = staleAt.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		proc, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), procctrl.ProcMeta{
			StartedAt:    time.Now().Unix(),
			Name:         dag.Name,
			DAGRunID:     dagRunID,
			AttemptID:    "fresh-other-attempt",
			RootName:     dag.Name,
			RootDAGRunID: dagRunID,
		})
		require.NoError(t, err)
		defer func() {
			_ = proc.Stop(ctx)
		}()

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Running, latest.Status)
		require.Equal(t, ir.NodeRunning, latest.Nodes[0].Status)
		require.Empty(t, latest.Error)

		persisted, err := att.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Running, persisted.Status)
		require.Equal(t, ir.NodeRunning, persisted.Nodes[0].Status)
	})
	t.Run("GetLatestStatusKeepsRunAliveWithStaleHeartbeatAndAlivePID", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = att.ID()
		runningStatus.AttemptKey = ir.GenerateAttemptKey(dag.Name, dagRunID, dag.Name, dagRunID, runningStatus.AttemptID)
		runningStatus.WorkerID = "local"
		runningStatus.PID = ir.PID(os.Getpid())
		pidStartedAt, ok := procutil.StartTime(os.Getpid())
		require.True(t, ok)
		runningStatus.PIDStartedAt = pidStartedAt
		staleAt := time.Now().Add(-3 * time.Second)
		runningStatus.StartedAt = staleAt.UTC().Format(time.RFC3339)
		runningStatus.CreatedAt = staleAt.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Running, latest.Status)
		require.Equal(t, ir.NodeRunning, latest.Nodes[0].Status)
		require.Empty(t, latest.Error)

		persisted, err := att.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Running, persisted.Status)
		require.Equal(t, ir.NodeRunning, persisted.Nodes[0].Status)
	})
	t.Run("GetSavedStatusRepairsStaleRun", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context
		ref := ir.NewDAGRunRef(dag.Name, dagRunID)

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		staleAt := time.Now().Add(-3 * time.Second)
		runningStatus.StartedAt = staleAt.UTC().Format(time.RFC3339)
		runningStatus.CreatedAt = staleAt.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		saved, err := th.DAGRunMgr.GetSavedStatus(ctx, ref)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, saved.Status)
		require.Equal(t, ir.NodeFailed, saved.Nodes[0].Status)
		require.Equal(t, "process terminated unexpectedly - stale local process detected", saved.Nodes[0].Error)
	})
	t.Run("GetSavedStatusUsesPersistedProcGroupWhenDAGReadFails", func(t *testing.T) {
		t.Parallel()
		ctx := th.Context
		ref := ir.NewDAGRunRef("unreadable-dag", uuid.Must(uuid.NewV7()).String())
		status := testNewStatus(&ir.DAG{Name: ref.Name}, ref.ID, ir.Running, ir.NodeRunning)
		status.AttemptID = "attempt-1"
		status.ProcGroup = "persisted-group"
		staleAt := time.Now().Add(-3 * time.Second)
		status.StartedAt = stringutil.FormatTime(staleAt)
		status.CreatedAt = staleAt.UnixMilli()

		attempt := new(testutil.MockAttempt)
		attempt.On("ReadStatus", ctx).Return(&status, nil).Once()
		attempt.On("ReadDAG", ctx).Return(nil, errors.New("dag unavailable")).Once()
		store := &managerDAGRunStore{rootAttempt: attempt}
		repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
		processes := &managerProcessRepository{attemptAlive: true}
		mgr := runtime.NewManager(repository, processes, th.Config)

		saved, err := mgr.GetSavedStatus(ctx, ref)

		require.NoError(t, err)
		require.Equal(t, ir.Running, saved.Status)
		require.Equal(t, "persisted-group", processes.attemptGroup)
		attempt.AssertExpectations(t)
	})
	t.Run("GetSavedStatusUsesPersistedProcGroupAfterDAGQueueChange", func(t *testing.T) {
		t.Parallel()
		ctx := th.Context
		ref := ir.NewDAGRunRef("changed-dag", uuid.Must(uuid.NewV7()).String())
		status := testNewStatus(&ir.DAG{Name: ref.Name}, ref.ID, ir.Running, ir.NodeRunning)
		status.AttemptID = "attempt-1"
		status.ProcGroup = "original-group"
		staleAt := time.Now().Add(-3 * time.Second)
		status.StartedAt = stringutil.FormatTime(staleAt)
		status.CreatedAt = staleAt.UnixMilli()

		attempt := new(testutil.MockAttempt)
		attempt.On("ReadStatus", ctx).Return(&status, nil).Once()
		attempt.On("ReadDAG", ctx).Return(&ir.DAG{Name: ref.Name, Queue: "updated-group"}, nil).Once()
		store := &managerDAGRunStore{rootAttempt: attempt}
		repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
		processes := &managerProcessRepository{attemptAlive: true}
		mgr := runtime.NewManager(repository, processes, th.Config)

		saved, err := mgr.GetSavedStatus(ctx, ref)

		require.NoError(t, err)
		require.Equal(t, ir.Running, saved.Status)
		require.Equal(t, "original-group", processes.attemptGroup)
		attempt.AssertExpectations(t)
	})
	t.Run("GetSavedStatusKeepsRunThatStartsWaitingDuringTheRead", func(t *testing.T) {
		t.Parallel()
		// The run process writes Waiting and exits after its status is read as
		// Running. A run parked for input has no process, so it is not stale.
		ctx := th.Context
		ref := ir.NewDAGRunRef("parked-dag", uuid.Must(uuid.NewV7()).String())
		dag := &ir.DAG{Name: ref.Name}
		running := testNewStatus(dag, ref.ID, ir.Running, ir.NodeRunning)
		staleAt := time.Now().Add(-3 * time.Second)
		running.StartedAt = stringutil.FormatTime(staleAt)
		running.CreatedAt = staleAt.UnixMilli()
		waiting := testNewStatus(dag, ref.ID, ir.Waiting, ir.NodeWaiting)

		attempt := new(testutil.MockAttempt)
		attempt.Test(t)
		attempt.On("ReadStatus", ctx).Return(&running, nil).Once()
		attempt.On("ReadDAG", ctx).Return(dag, nil).Once()
		attempt.On("ReadStatus", ctx).Return(&waiting, nil).Once()
		store := &managerDAGRunStore{rootAttempt: attempt}
		repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
		mgr := runtime.NewManager(repository, &managerProcessRepository{}, th.Config)

		saved, err := mgr.GetSavedStatus(ctx, ref)

		require.NoError(t, err)
		require.Equal(t, ir.Waiting, saved.Status)
		require.Equal(t, ir.NodeWaiting, saved.Nodes[0].Status)
		attempt.AssertExpectations(t)
	})
	t.Run("GetLatestStatusKeepsFreshRunDuringStartupGrace", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		statusTime := now.UTC()
		ctx := th.Context
		mgr := runtime.NewManager(
			th.DAGRunRepository,
			th.ProcRepository,
			th.Config,
			runtime.WithManagerClock(func() time.Time { return statusTime }),
		)

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.StartedAt = stringutil.FormatTime(statusTime)
		runningStatus.CreatedAt = statusTime.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		latest, err := mgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Running, latest.Status)
		require.Equal(t, ir.NodeRunning, latest.Nodes[0].Status)

		persisted, err := att.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Running, persisted.Status)
		require.Equal(t, ir.NodeRunning, persisted.Nodes[0].Status)
	})
	t.Run("GetSavedStatusKeepsFreshRunDuringStartupGrace", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		statusTime := now.UTC()
		ctx := th.Context
		ref := ir.NewDAGRunRef(dag.Name, dagRunID)
		mgr := runtime.NewManager(
			th.DAGRunRepository,
			th.ProcRepository,
			th.Config,
			runtime.WithManagerClock(func() time.Time { return statusTime }),
		)

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.StartedAt = stringutil.FormatTime(statusTime)
		runningStatus.CreatedAt = statusTime.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		saved, err := mgr.GetSavedStatus(ctx, ref)
		require.NoError(t, err)
		require.Equal(t, ir.Running, saved.Status)
		require.Equal(t, ir.NodeRunning, saved.Nodes[0].Status)
	})
	t.Run("GetSavedStatusDoesNotRepairDistributedRunWhenLeaseMissing", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context
		ref := ir.NewDAGRunRef(dag.Name, dagRunID)

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = "attempt-1"
		runningStatus.AttemptKey = ir.GenerateAttemptKey(dag.Name, dagRunID, dag.Name, dagRunID, runningStatus.AttemptID)
		runningStatus.WorkerID = "worker-1"
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		saved, err := th.DAGRunMgr.GetSavedStatus(ctx, ref)
		require.NoError(t, err)
		require.Equal(t, ir.Running, saved.Status)
		require.Equal(t, "worker-1", saved.WorkerID)
		require.Empty(t, saved.Error)
		require.Equal(t, ir.NodeRunning, saved.Nodes[0].Status)
	})
	t.Run("GetLatestStatusDoesNotReadLocalSocketForDistributedRun", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = "attempt-1"
		runningStatus.AttemptKey = ir.GenerateAttemptKey(dag.Name, dagRunID, dag.Name, dagRunID, runningStatus.AttemptID)
		runningStatus.WorkerID = "worker-1"
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))
		stopSocket := startStatusSocketServer(t, ctx, procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)), ir.NewStatusBuilder(dag.DAG).Create(
			dagRunID, ir.Failed, 0, time.Now(),
		))
		defer stopSocket()

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Running, latest.Status)
		require.Equal(t, "worker-1", latest.WorkerID)
	})
	t.Run("GetCurrentStatusDoesNotReadLocalSocketForDistributedRun", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = "attempt-1"
		runningStatus.AttemptKey = ir.GenerateAttemptKey(dag.Name, dagRunID, dag.Name, dagRunID, runningStatus.AttemptID)
		runningStatus.WorkerID = "worker-1"
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))
		stopSocket := startStatusSocketServer(t, ctx, procctrl.DAGSocketAddr(th.Config.Paths.DataDir, ir.NewDAGRunRef(dag.Name, dagRunID)), ir.NewStatusBuilder(dag.DAG).Create(
			dagRunID, ir.Failed, 0, time.Now(),
		))
		defer stopSocket()

		current, err := th.DAGRunMgr.GetCurrentStatus(ctx, dag.DAG, dagRunID)
		require.NoError(t, err)
		require.Equal(t, ir.Running, current.Status)
		require.Equal(t, "worker-1", current.WorkerID)
	})
	t.Run("GetLatestStatusDoesNotRepairDistributedRunWhenLeaseMissing", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		now := time.Now()
		ctx := th.Context

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = "attempt-1"
		runningStatus.AttemptKey = ir.GenerateAttemptKey(dag.Name, dagRunID, dag.Name, dagRunID, runningStatus.AttemptID)
		runningStatus.WorkerID = "worker-1"
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Running, latest.Status)
		require.Equal(t, "worker-1", latest.WorkerID)
		require.Empty(t, latest.Error)
		require.Equal(t, ir.NodeRunning, latest.Nodes[0].Status)
	})
	t.Run("IsRunningFallsBackToFreshProcWithoutSocket", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		attemptID := "attempt-no-socket"

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{
			AttemptID: attemptID,
		})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))
		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.AttemptID = attemptID
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		proc, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), procctrl.ProcMeta{
			StartedAt:    time.Now().Unix(),
			Name:         dag.Name,
			DAGRunID:     dagRunID,
			AttemptID:    attemptID,
			RootName:     dag.Name,
			RootDAGRunID: dagRunID,
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = proc.Stop(ctx)
		})

		require.True(t, th.DAGRunMgr.IsRunning(ctx, dag.DAG, dagRunID))
	})
	t.Run("IsRunningIgnoresProcWithoutReadableRunningStatus", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()

		proc, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), procctrl.ProcMeta{
			StartedAt:    time.Now().Unix(),
			Name:         dag.Name,
			DAGRunID:     dagRunID,
			AttemptID:    "attempt-without-status",
			RootName:     dag.Name,
			RootDAGRunID: dagRunID,
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = proc.Stop(ctx)
		})

		require.False(t, th.DAGRunMgr.IsRunning(ctx, dag.DAG, dagRunID))
	})
	t.Run("IsRunningWithoutProcRepositoryReturnsFalse", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		mgr := runtime.NewManager(nil, nil, th.Config)

		require.False(t, mgr.IsRunning(th.Context, dag.DAG, uuid.Must(uuid.NewV7()).String()))
	})
	t.Run("GetCurrentStatusWithoutStoresReturnsInitial", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		mgr := runtime.NewManager(nil, nil, th.Config)

		status, err := mgr.GetCurrentStatus(th.Context, dag.DAG, "")
		require.NoError(t, err)
		require.Equal(t, ir.NotStarted, status.Status)
	})
	t.Run("GetCurrentStatusWithoutRunIDSkipsRepairWithoutProcRepository", func(t *testing.T) {
		t.Parallel()
		dag := th.DAG(t, `steps:
  - name: "1"
    run: "exit 0"
`)
		ctx := th.Context
		dagRunID := uuid.Must(uuid.NewV7()).String()
		startedAt := time.Now().Add(-time.Minute)
		mgr := runtime.NewManager(
			th.DAGRunRepository,
			nil,
			th.Config,
			runtime.WithManagerClock(func() time.Time { return time.Now() }),
		)

		att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, startedAt, dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, att.Open(ctx))

		runningStatus := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
		runningStatus.StartedAt = stringutil.FormatTime(startedAt)
		runningStatus.CreatedAt = startedAt.UnixMilli()
		require.NoError(t, att.Write(ctx, runningStatus))
		require.NoError(t, att.Close(ctx))

		status, err := mgr.GetCurrentStatus(ctx, dag.DAG, "")
		require.NoError(t, err)
		require.Equal(t, ir.Running, status.Status)
		require.Equal(t, dagRunID, status.DAGRunID)
	})
}

// testNewStatus builds a minimal persisted DAG run status for manager tests.
func testNewStatus(dag *ir.DAG, dagRunID string, dagStatus ir.Status, nodeStatus ir.NodeStatus) ir.DAGRunStatus {
	nodes := []runtime.NodeData{{State: runtime.NodeState{Status: nodeStatus}}}
	return ir.NewStatusBuilder(dag).Create(dagRunID, dagStatus, 0, time.Now(), transform.WithNodes(nodes))
}

func createRunningSubAttempt(
	t *testing.T,
	th test.Helper,
	rootDAG *ir.DAG,
	childDAG *ir.DAG,
	rootRunID string,
	childRunID string,
	status ir.DAGRunStatus,
) dagrun.Attempt {
	t.Helper()

	ctx := th.Context
	rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)

	rootAttempt, err := th.DAGRunRepository.CreateAttempt(ctx, rootDAG, time.Now(), rootRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(ctx))
	rootStatus := testNewStatus(rootDAG, rootRunID, ir.Running, ir.NodeRunning)
	rootStatus.AttemptID = rootAttempt.ID()
	rootStatus.AttemptKey = ir.GenerateAttemptKey(rootDAG.Name, rootRunID, rootDAG.Name, rootRunID, rootStatus.AttemptID)
	require.NoError(t, rootAttempt.Write(ctx, rootStatus))
	require.NoError(t, rootAttempt.Close(ctx))

	childAttempt, err := th.DAGRunRepository.CreateAttempt(ctx, childDAG, time.Now(), childRunID, persis.DAGRunCreateAttemptOptions{
		RootDAGRun: rootRef,
	})
	require.NoError(t, err)
	require.NoError(t, childAttempt.Open(ctx))
	status.AttemptID = childAttempt.ID()
	status.AttemptKey = ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, childDAG.Name, childRunID, status.AttemptID)
	status.Root = rootRef
	status.Parent = rootRef
	status.DAGRunID = childRunID
	require.NoError(t, childAttempt.Write(ctx, status))
	require.NoError(t, childAttempt.Close(ctx))
	return childAttempt
}

type managerDAGRunStore struct {
	testutil.DAGRunStoreStub
	rootAttempt dagrun.Attempt
	subAttempt  dagrun.Attempt
}

func (s *managerDAGRunStore) FindAttempt(context.Context, ir.DAGRunRef) (dagrun.Attempt, error) {
	if s.rootAttempt == nil {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	return s.rootAttempt, nil
}

func (s *managerDAGRunStore) FindSubAttempt(context.Context, ir.DAGRunRef, string) (dagrun.Attempt, error) {
	if s.subAttempt == nil {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	return s.subAttempt, nil
}

func createLiveRootAttempt(t *testing.T, th test.Helper, dag *ir.DAG, dagRunID string) dagrun.Attempt {
	t.Helper()

	ctx := th.Context
	attempt, err := th.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := testNewStatus(dag, dagRunID, ir.Running, ir.NodeRunning)
	status.AttemptID = attempt.ID()
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	process, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), procctrl.ProcMeta{
		StartedAt:    time.Now().Unix(),
		Name:         dag.Name,
		DAGRunID:     dagRunID,
		AttemptID:    attempt.ID(),
		RootName:     dag.Name,
		RootDAGRunID: dagRunID,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = process.Stop(ctx)
	})

	return attempt
}

// checkpointProcesses reports every attempt alive until released, and signals
// the first liveness check that saw an attempt alive.
type checkpointProcesses struct {
	observedAlive chan struct{}
	released      chan struct{}
	observe       sync.Once
}

func newCheckpointProcesses() *checkpointProcesses {
	return &checkpointProcesses{observedAlive: make(chan struct{}), released: make(chan struct{})}
}

func (p *checkpointProcesses) IsAttemptAlive(context.Context, string, ir.DAGRunRef, string) (bool, error) {
	select {
	case <-p.released:
		return false, nil
	default:
	}
	p.observe.Do(func() { close(p.observedAlive) })
	return true, nil
}

func (p *checkpointProcesses) IsRunAlive(context.Context, string, ir.DAGRunRef) (bool, error) {
	return false, nil
}

func (p *checkpointProcesses) ListAlive(context.Context, string) ([]ir.DAGRunRef, error) {
	return nil, nil
}

func (p *checkpointProcesses) ListAllAlive(context.Context) (map[string][]ir.DAGRunRef, error) {
	return nil, nil
}

func (p *checkpointProcesses) FreshEntriesByDAGName(context.Context, string, string) ([]procctrl.ProcEntry, error) {
	return nil, nil
}

// StopAttempt acts on the attempt it names alone. While an earlier attempt
// that failed with retries left reads as the run's latest, a stop of a later
// attempt that no process holds leaves the earlier one and its retry as they
// are.
func TestManagerStopAttemptLeavesOtherAttempt(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	ctx := th.Context
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const dagRunID = "stop-attempt"
	earlier, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now().Add(-time.Minute), dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, earlier.Open(ctx))
	failed := testNewStatus(dag.DAG, dagRunID, ir.Failed, ir.NodeFailed)
	failed.AttemptID = earlier.ID()
	failed.AutoRetryLimit = 3
	require.NoError(t, earlier.Write(ctx, failed))
	require.NoError(t, earlier.Close(ctx))
	// The later attempt has no status yet, so the earlier one reads as latest.
	later, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)

	require.NoError(t, th.DAGRunMgr.StopAttempt(ctx, dag.DAG, dagRunID, later.ID()))

	st, err := earlier.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, st.Status)
	aborting, err := earlier.IsAborting(ctx)
	require.NoError(t, err)
	require.False(t, aborting)
}

func TestLiveRetryGrant(t *testing.T) {
	cfg := &config.Config{}
	cfg.Paths.DataDir = t.TempDir()
	// Windows CI's shared TEMP grants write access to the Users group.
	require.NoError(t, fileutil.RestrictToOwner(cfg.Paths.DataDir))
	now := time.Now()
	mgr := runtime.NewManager(nil, nil, cfg, runtime.WithManagerClock(func() time.Time { return now }))
	req := runtime.LiveStepRetry{Run: ir.NewDAGRunRef("test", "run"), AttemptID: "attempt", StepName: "B", FailureID: "one"}
	sent := make(chan string, 1)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	stop := startSocketServer(t, t.Context(), mgr.SocketAddr(req.Run), func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		sent <- string(body)
		<-resume
		w.WriteHeader(http.StatusAccepted)
	})
	defer stop()
	defer release()
	reply := make(chan error, 1)
	go func() { reply <- mgr.RetryStepLive(t.Context(), req) }()
	var token string
	select {
	case token = <-sent:
	case err := <-reply:
		t.Fatalf("request did not reach the socket: %v", err)
	}
	got, err := mgr.VerifyLiveRetry(token, req.Run)
	require.NoError(t, err)
	require.Equal(t, req, got)
	dir := filepath.Join(cfg.Paths.DataDir, "auth", "live-retry")
	require.NoError(t, fileutil.CheckPrivate(dir))
	// A matching digest in an inherited Windows DACL or a shared Unix
	// directory must not be trusted, even before the first legitimate grant.
	saved := dir + "-private"
	require.NoError(t, fileutil.Rename(dir, saved))
	require.NoError(t, os.Mkdir(dir, 0750))
	require.NoError(t, os.Chmod(dir, 0750))
	entries, err := fileutil.ReadDir(saved)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NoError(t, os.Mkdir(filepath.Join(dir, entries[0].Name()), 0700))
	_, err = mgr.VerifyLiveRetry(token, req.Run)
	require.ErrorIs(t, err, sock.ErrRejected)
	require.ErrorIs(t, mgr.RetryStepLive(t.Context(), req), sock.ErrRejected)
	require.Empty(t, sent)
	require.NoError(t, fileutil.RemoveAll(dir))
	require.NoError(t, fileutil.Rename(saved, dir))
	// Valid JSON with the same fields but no matching frontend grant.
	_, err = mgr.VerifyLiveRetry(token+" ", req.Run)
	require.ErrorIs(t, err, sock.ErrRejected)
	other := runtime.NewManager(nil, nil, cfg, runtime.WithManagerNamespace("other"))
	_, err = other.VerifyLiveRetry(token, req.Run)
	require.ErrorIs(t, err, sock.ErrRejected)
	now = now.Add(time.Minute)
	_, err = mgr.VerifyLiveRetry(token, req.Run)
	require.ErrorIs(t, err, sock.ErrRejected)
	now = now.Add(-time.Minute)
	release()
	require.NoError(t, <-reply)
	_, err = mgr.VerifyLiveRetry(token, req.Run)
	require.ErrorIs(t, err, sock.ErrRejected)

	// Access to the socket and data directory alone cannot stand in for
	// permission to publish a grant under the frontend's auth directory.
	require.NoError(t, fileutil.Remove(dir))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.DataDir, "auth", "live-retry"), nil, 0600))
	require.ErrorIs(t, mgr.RetryStepLive(t.Context(), req), sock.ErrRejected)
	require.Empty(t, sent)
}

type failedAbortAttempt struct {
	dagrun.Attempt
}

func (failedAbortAttempt) Abort(context.Context) error { return os.ErrPermission }

func TestManagerStopPersistence(t *testing.T) {
	th := test.Setup(t)
	ctx := th.Context
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	t.Run("waiting", func(t *testing.T) {
		id := uuid.Must(uuid.NewV7()).String()
		attempt := createWaitingRootAttempt(t, th, dag.DAG, id)
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		err = th.DAGRunRepository.AbortWaitingRun(ctx, failedAbortAttempt{attempt}, status, time.Now())
		require.ErrorIs(t, err, os.ErrPermission)
		latest, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Waiting, latest.Status)

		if !windowsShellTest() {
			lock := filepath.Join(attempt.(interface{ Dir() string }).Dir(), ".cancel.lock")
			require.NoError(t, os.Symlink(lock, lock))
		}
		require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, id))
		latest, err = attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, latest.Status)
		stopped, err := attempt.IsAborting(ctx)
		require.NoError(t, err)
		require.True(t, stopped)
	})
	t.Run("owner changed after publication", func(t *testing.T) {
		const id = "owner-changed"
		attempt := createLiveRootAttempt(t, th, dag.DAG, id)
		stop := startSocketServer(t, ctx, th.DAGRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, id)), func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != attempt.ID() {
				t.Errorf("stop was not bound to the recorded attempt: %q, %v", body, err)
			}
			w.WriteHeader(http.StatusConflict)
		})
		defer stop()
		require.ErrorIs(t, th.DAGRunMgr.Stop(ctx, dag.DAG, id), sock.ErrRejected)
		stopped, err := attempt.IsAborting(ctx)
		require.NoError(t, err)
		require.True(t, stopped)
	})
	t.Run("visible marker sync failure", func(t *testing.T) {
		id := uuid.Must(uuid.NewV7()).String()
		attempt := createLiveRootAttempt(t, th, dag.DAG, id)
		require.NoError(t, attempt.Abort(ctx))
		dir := attempt.(interface{ Dir() string }).Dir()
		fileutil.OnSyncDirForTest(t, func(path string) error {
			if path == dir {
				return os.ErrPermission
			}
			return nil
		})
		mgr := th.DAGRunMgr
		called := make(chan string, 3)
		stop := startSocketServer(t, ctx, mgr.SocketAddr(ir.NewDAGRunRef(dag.Name, id)), func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			called <- r.URL.Path + ":" + string(body)
			w.WriteHeader(http.StatusOK)
		})
		defer stop()
		for _, target := range []string{attempt.ID(), ""} {
			err := mgr.StopAttempt(ctx, dag.DAG, id, target)
			require.ErrorIs(t, err, dagrun.ErrStopSyncUnconfirmed)
			require.ErrorIs(t, err, os.ErrPermission)
			require.Empty(t, called)
		}
		err := mgr.Stop(ctx, dag.DAG, id)
		require.ErrorIs(t, err, dagrun.ErrStopSyncUnconfirmed)
		require.ErrorIs(t, err, os.ErrPermission)
		require.Len(t, called, 1)
		require.Equal(t, "/stop-attempt:"+attempt.ID(), <-called)
	})
	for _, mode := range []string{"lock", "write"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.Must(uuid.NewV7()).String()
			attempt := createLiveRootAttempt(t, th, dag.DAG, id)
			mgr := th.DAGRunMgr
			if mode == "write" {
				store := &managerDAGRunStore{rootAttempt: failedAbortAttempt{attempt}}
				repo := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
				mgr = runtime.NewManager(repo, th.ProcRepository, th.Config)
			} else {
				if windowsShellTest() {
					t.Skip("uses a symlink loop")
				}
				lock := filepath.Join(attempt.(interface{ Dir() string }).Dir(), ".cancel.lock")
				require.NoError(t, os.Symlink(lock, lock))
			}
			called := make(chan struct{}, 1)
			stop := startSocketServer(t, ctx, mgr.SocketAddr(ir.NewDAGRunRef(dag.Name, id)), func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != attempt.ID() || r.URL.Path != "/stop" {
					t.Errorf("expected attempt-specific stop, got %s %q: %v", r.URL.Path, body, err)
				}
				called <- struct{}{}
				w.WriteHeader(http.StatusOK)
			})
			t.Cleanup(stop)
			if mode == "write" {
				// Restart returns on persistence failure, before launching a
				// replacement. It must not interrupt the current attempt.
				require.ErrorIs(t, mgr.StopAttempt(ctx, dag.DAG, id, attempt.ID()), os.ErrPermission)
				require.Empty(t, called)
			}
			err := mgr.Stop(ctx, dag.DAG, id)
			if mode == "write" {
				require.ErrorIs(t, err, os.ErrPermission)
				require.Empty(t, called)
			} else {
				require.NoError(t, err)
				require.Len(t, called, 1)
			}
			stopped, err := attempt.IsAborting(ctx)
			require.NoError(t, err)
			require.Equal(t, mode == "lock", stopped)
		})
	}
}

func writeLegacyProc(t *testing.T, th test.Helper, dag *ir.DAG, id string, now time.Time) {
	t.Helper()
	dir := filepath.Join(th.Config.Paths.ProcDir, fileutil.EscapeName(dag.ProcGroup()), dag.Name)
	require.NoError(t, os.MkdirAll(dir, 0o750))
	path := filepath.Join(dir, "proc_"+now.UTC().Format("20060102_150405Z")+"_"+id+".proc")
	require.NoError(t, os.WriteFile(path, binary.BigEndian.AppendUint64(nil, uint64(now.Unix())), 0o600)) //nolint:gosec // current heartbeat
}

func TestManagerStopLegacy(t *testing.T) {
	for _, mode := range []string{"Running", "OtherAttempt", "TwoOwners", "Successor", "Terminal", "UnknownModern"} {
		t.Run(mode, func(t *testing.T) {
			th := test.Setup(t)
			ctx := th.Context
			dag := th.DAG(t, "name: legacy-stop\nsteps:\n  - run: echo hold\n")
			const id = "legacy-run"
			now := time.Now()
			att, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now.Add(-time.Minute), id, persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			require.NoError(t, att.Open(ctx))
			status := testNewStatus(dag.DAG, id, ir.Running, ir.NodeRunning)
			status.AttemptID = att.ID()
			if mode == "Terminal" {
				status.Status = ir.Aborted
			}
			require.NoError(t, att.Write(ctx, status))
			require.NoError(t, att.Close(ctx))
			if mode == "UnknownModern" {
				handle, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), procctrl.ProcMeta{
					Name: dag.Name, DAGRunID: id, AttemptID: "legacy_unknown", RootName: dag.Name, RootDAGRunID: id,
				})
				require.NoError(t, err)
				defer func() { _ = handle.Stop(ctx) }()
			} else {
				writeLegacyProc(t, th, dag.DAG, id, now)
			}
			switch mode {
			case "TwoOwners":
				writeLegacyProc(t, th, dag.DAG, id, now.Add(-time.Second))
			case "Successor":
				_, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, now, id, persis.DAGRunCreateAttemptOptions{Retry: true})
				require.NoError(t, err)
			}
			switch mode {
			case "Running":
				require.NoError(t, th.DAGRunMgr.Stop(ctx, dag.DAG, id))
			case "OtherAttempt":
				require.NoError(t, th.DAGRunMgr.StopAttempt(ctx, dag.DAG, id, "other"))
			case "UnknownModern":
				require.ErrorIs(t, th.DAGRunMgr.StopAttempt(ctx, dag.DAG, id, att.ID()), dagrun.ErrNoStatusData)
			default:
				require.ErrorIs(t, th.DAGRunMgr.Stop(ctx, dag.DAG, id), dagrun.ErrNoStatusData)
			}
			stopped, err := att.IsAborting(ctx)
			require.NoError(t, err)
			require.Equal(t, mode == "Running", stopped)
		})
	}
}

func TestManagerStopAttemptLatestReachesSocket(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	ctx := th.Context
	dag := th.DAG(t, "steps:\n  - run: echo hold\n")
	const dagRunID = "stop-attempt-socket"
	attempt, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now().Add(-time.Minute), dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	running := testNewStatus(dag.DAG, dagRunID, ir.Running, ir.NodeRunning)
	running.AttemptID = attempt.ID()
	require.NoError(t, attempt.Write(ctx, running))
	require.NoError(t, attempt.Close(ctx))
	writeLegacyProc(t, th, dag.DAG, dagRunID, time.Now())

	stopped := make(chan struct{}, 1)
	stopServer := startSocketServer(t, ctx, th.DAGRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, dagRunID)), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			select {
			case stopped <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	t.Cleanup(stopServer)

	require.NoError(t, th.DAGRunMgr.StopAttempt(ctx, dag.DAG, dagRunID, attempt.ID()))
	select {
	case <-stopped:
	default:
		require.FailNow(t, "the stop did not reach the run's socket")
	}
}

// createWaitingRootAttempt records a root run whose process reached a waiting
// checkpoint and exited.
func createWaitingRootAttempt(t *testing.T, th test.Helper, dag *ir.DAG, dagRunID string) dagrun.Attempt {
	t.Helper()

	ctx := th.Context
	attempt, err := th.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := testNewStatus(dag, dagRunID, ir.Waiting, ir.NodeWaiting)
	status.AttemptID = attempt.ID()
	status.FinishedAt = stringutil.FormatTime(time.Now())
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
	return attempt
}

// startStatusSocketServer serves a fixed status over the requested socket.
func startStatusSocketServer(t *testing.T, ctx context.Context, addr string, status ir.DAGRunStatus) func() {
	t.Helper()

	jsonData, err := json.Marshal(status)
	require.NoError(t, err)
	return startSocketServer(t, ctx, addr, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(jsonData)
	})
}

func startSocketServer(t *testing.T, ctx context.Context, addr string, handler sock.HTTPHandlerFunc) func() {
	t.Helper()

	socketServer, err := sock.NewServer(addr, handler)
	require.NoError(t, err)

	listen := make(chan error, 1)
	go func() {
		_ = socketServer.Serve(ctx, listen)
		_ = socketServer.Shutdown(ctx)
	}()
	require.NoError(t, <-listen)

	return func() {
		_ = socketServer.Shutdown(ctx)
	}
}

type managerProcessRepository struct {
	attemptAlive bool
	attemptGroup string
}

func (*managerProcessRepository) ListAlive(context.Context, string) ([]ir.DAGRunRef, error) {
	return nil, nil
}

func (*managerProcessRepository) ListAllAlive(context.Context) (map[string][]ir.DAGRunRef, error) {
	return nil, nil
}

func (*managerProcessRepository) IsRunAlive(context.Context, string, ir.DAGRunRef) (bool, error) {
	return false, nil
}

func (r *managerProcessRepository) IsAttemptAlive(_ context.Context, group string, _ ir.DAGRunRef, _ string) (bool, error) {
	r.attemptGroup = group
	return r.attemptAlive, nil
}

func (*managerProcessRepository) FreshEntriesByDAGName(context.Context, string, string) ([]procctrl.ProcEntry, error) {
	return nil, nil
}

// With latest_status_today, the usual lookup ignores a run of an earlier day,
// and a DAG that ran yesterday looks as if it never ran. The restart scanner
// needs the latest run whatever its day.
func TestManagerAllHistoryFindsTheLatestRunOfAnEarlierDay(t *testing.T) {
	th := test.Setup(t, test.WithStatusPersistence(), test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Server.LatestStatusToday = true
	}))
	dag := th.DAG(t, "steps:\n  - name: one\n    command: echo one\n")
	ctx := th.Context

	attempt, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now().Add(-48*time.Hour), "run-old", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := ir.InitialStatus(dag.DAG)
	status.DAGRunID = "run-old"
	status.AttemptID = attempt.ID()
	status.Status = ir.Succeeded
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	today, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
	require.NoError(t, err)
	require.Empty(t, today.DAGRunID, "the lookup limited to today finds no run")

	allHistory := th.DAGRunMgr.AllHistory()
	all, err := allHistory.GetLatestStatus(ctx, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, "run-old", all.DAGRunID)
}

// ReadLatestStatus returns the initial status only for a DAG without a run. A
// latest run whose status cannot be read is an error, which GetLatestStatus
// still reports as the initial status.
func TestManagerReadLatestStatus(t *testing.T) {
	th := test.Setup(t, test.WithStatusPersistence())
	ctx := th.Context

	t.Run("NoRun", func(t *testing.T) {
		dag := th.DAG(t, "steps:\n  - name: one\n    command: echo one\n")
		status, err := th.DAGRunMgr.ReadLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Empty(t, status.DAGRunID)
	})

	t.Run("UnreadableStatus", func(t *testing.T) {
		dag := th.DAG(t, "steps:\n  - name: one\n    command: echo one\n")
		attempt, err := th.DAGRunRepository.CreateAttempt(ctx, dag.DAG, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		status := ir.InitialStatus(dag.DAG)
		status.DAGRunID = "run-1"
		status.AttemptID = attempt.ID()
		status.Status = ir.Succeeded
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))

		files, err := filepath.Glob(filepath.Join(th.Config.Paths.DAGRunsDir, dag.Name, "dag-runs", "*", "*", "*", "*", "*", "status.jsonl"))
		require.NoError(t, err)
		require.Len(t, files, 1)
		require.NoError(t, os.WriteFile(files[0], []byte("{not json\n"), 0o600))

		_, err = th.DAGRunMgr.ReadLatestStatus(ctx, dag.DAG)
		require.Error(t, err)

		latest, err := th.DAGRunMgr.GetLatestStatus(ctx, dag.DAG)
		require.NoError(t, err)
		require.Empty(t, latest.DAGRunID)
	})
}

func TestCheckNewRun(t *testing.T) {
	t.Parallel()

	const steps = "steps:\n  - run: echo ok\n"
	const service = "restart_policy: always\nrestart_wait_sec: 1\n" + steps

	for _, tt := range []struct {
		name    string
		spec    string
		status  ir.Status
		age     time.Duration
		ownRun  bool
		refused bool
	}{
		{name: "Queued", spec: service, status: ir.Queued, refused: true},
		{name: "Waiting", spec: service, status: ir.Waiting, refused: true},
		// A run that waits for a worker has no process and no queue item.
		{name: "NotStarted", spec: service, status: ir.NotStarted, refused: true},
		// The scheduler fails such a run, and may not be running to do so.
		{name: "NotStartedTooLong", spec: service, status: ir.NotStarted, age: runtime.ServiceRunStartTimeout + time.Minute},
		{name: "Succeeded", spec: service, status: ir.Succeeded},
		{name: "OwnRun", spec: service, status: ir.Queued, ownRun: true},
		{name: "NoPolicy", spec: steps, status: ir.Queued},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			th := test.Setup(t)
			dag := th.DAG(t, tt.spec)
			const runID = "run-1"
			writeServiceRun(t, th, dag.DAG, runID, time.Now().Add(-tt.age), tt.status)

			newRun := "run-2"
			if tt.ownRun {
				newRun = runID
			}
			err := th.DAGRunMgr.CheckNewRun(th.Context, dag.DAG, newRun)
			if tt.refused {
				require.ErrorIs(t, err, runtime.ErrServiceRunActive)
				return
			}
			require.NoError(t, err)
		})
	}

	t.Run("NoRun", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)
		dag := th.DAG(t, service)
		require.NoError(t, th.DAGRunMgr.CheckNewRun(th.Context, dag.DAG, "run-1"))
	})

	// The process of an ended run cleans up after its final status. Its live
	// record does not hide a run queued meanwhile.
	t.Run("QueuedNextToExitingRun", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)
		dag := th.DAG(t, service)
		ended := writeServiceRun(t, th, dag.DAG, "ended", time.Now().Add(-time.Minute), ir.Succeeded)
		writeServiceRun(t, th, dag.DAG, "queued", time.Now(), ir.Queued)
		handle, err := th.ProcRepository.Acquire(th.Context, dag.ProcGroup(), procctrl.ProcMeta{
			Name:         dag.Name,
			DAGRunID:     "ended",
			AttemptID:    ended,
			RootName:     dag.Name,
			RootDAGRunID: "ended",
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = handle.Stop(th.Context) })

		require.ErrorIs(t, th.DAGRunMgr.CheckNewRun(th.Context, dag.DAG, "run-3"), runtime.ErrServiceRunActive)
	})
}

// writeServiceRun stores a run of dag with a status and returns its attempt ID.
func writeServiceRun(t *testing.T, th test.Helper, dag *ir.DAG, runID string, createdAt time.Time, status ir.Status) string {
	t.Helper()

	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, createdAt, runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  runID,
		AttemptID: attempt.ID(),
		Status:    status,
		CreatedAt: createdAt.UnixMilli(),
	}))
	require.NoError(t, attempt.Close(th.Context))
	return attempt.ID()
}
