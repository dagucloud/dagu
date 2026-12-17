// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	persisttestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	pb "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestRecoveryFenced(t *testing.T) {
	for _, scenario := range []struct {
		name, pause string
		running     bool
	}{
		{name: "queued", pause: "heartbeat"},
		{name: "running", pause: "heartbeat", running: true},
		{name: "renewed lease", pause: "fence", running: true},
		{name: "cleanup after another admission", pause: "delete", running: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			const threshold = time.Second
			cfg := &config.Config{}
			cfg.Paths.DataDir = t.TempDir()
			cfg.Paths.DAGRunsDir = filepath.Join(cfg.Paths.DataDir, "runs")
			cfg.Paths.ProcDir = filepath.Join(cfg.Paths.DataDir, "proc")
			cfg.Queues.Enabled = true
			cfg.Queues.Config = []config.QueueConfig{{Name: "queue", MaxActiveRuns: 1}}
			cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
			repo := persisfile.NewDAGRunRepository(cfg)
			procs := persisfile.NewProcRepository(cfg)
			manager := runtime.NewManager(repo, procs, cfg)
			qs := persiststore.NewQueueStore(persisttestutil.NewMemoryBackend().Collection(persis.CollectionQueue))
			recorder := &retryDispatchRecorder{}
			api := frontendapi.New(nil, repo, qs, procs, manager, cfg, recorder, nil, prometheus.NewRegistry(), nil)
			def := "queue: queue\nworker_selector: {type: cpu}\nsteps:\n  - name: a\n    run: echo a\n"
			dag := &ir.DAG{Name: "queued", Queue: "queue", YamlData: []byte(def), WorkerSelector: map[string]string{"type": "cpu"}, Steps: []ir.Step{{Name: "a"}}}
			ref := ir.NewDAGRunRef("queued", "run")
			att, err := repo.CreateAttempt(ctx, dag, time.Now().Add(-time.Second), ref.ID, persis.DAGRunCreateAttemptOptions{AttemptID: "original"})
			require.NoError(t, err)
			st := ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, AttemptID: att.ID(), Root: ref, Status: ir.Failed, Nodes: ir.NewNodesFromSteps(dag.Steps)}
			st.AttemptKey = dispatch.AttemptKeyForStatus(&st, st.AttemptID)
			st.ClaimKey = st.AttemptKey
			st.WorkerID = "cpu-1"
			require.NoError(t, att.Open(ctx))
			require.NoError(t, att.Write(ctx, st))
			require.NoError(t, att.Close(ctx))
			ds := persiststore.NewDispatchTaskStore(persisfile.NewCollection(t.TempDir()))
			leaseDir, activeDir := t.TempDir(), t.TempDir()
			ls := persiststore.NewDAGRunLeaseStore(persisfile.NewCollection(leaseDir))
			active := persiststore.NewActiveDistributedRunStore(persisfile.NewCollection(activeDir))
			hs := persiststore.NewWorkerHeartbeatStore(persisfile.NewCollection(t.TempDir()))
			h := coordinator.NewHandler(coordinator.HandlerConfig{DAGRunRepository: repo, DispatchTaskStore: ds, DAGRunLeaseStore: ls, WorkerHeartbeatStore: hs, ActiveDistributedRunStore: active, WorkerWaitTimeout: time.Minute, StaleLeaseThreshold: threshold})
			t.Cleanup(func() { h.Close(context.Background()) })
			const w = "cpu-1"
			labels := map[string]string{"type": "cpu"}
			require.NoError(t, hs.Upsert(ctx, dispatch.WorkerHeartbeatRecord{WorkerID: w, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli()}))
			in := executeInput{Action: executeActionRetry, Name: ref.Name, DAGRunID: ref.ID, StepName: "a", Wait: true, WaitTimeoutSeconds: 1}
			whole := in
			whole.StepName = ""
			read := func() *ir.DAGRunStatus {
				a, e := repo.FindAttempt(ctx, ref)
				require.NoError(t, e)
				s, e := a.ReadStatusUncached(ctx)
				require.NoError(t, e)
				return s
			}
			seq := 0
			claim := func() (frontendapi.RetryWaitTarget, *pb.Task) {
				seq++
				waiter, e := api.RetryDAGRunForWait(ctx, retryDAGRunRequest(whole))
				require.NoError(t, e)
				prev := read()
				task := &pb.Task{Operation: pb.Operation_OPERATION_RETRY, Definition: def, WorkerSelector: labels, Target: ref.Name, DagRunId: ref.ID, RootDagRunName: ref.Name, RootDagRunId: ref.ID, AttemptId: fmt.Sprintf("scheduler-%d", seq)}
				task.PreviousStatus, e = convert.DAGRunStatusToProto(prev)
				require.NoError(t, e)
				resp, e := h.Dispatch(ctx, &pb.DispatchRequest{Task: task})
				require.NoError(t, e)
				pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				poll, e := h.Poll(pctx, &pb.PollRequest{WorkerId: w, PollerId: "poll", Labels: labels})
				require.NoError(t, e)
				c := poll.GetTask()
				require.NotNil(t, c)
				require.Equal(t, resp.AttemptId, c.AttemptId)
				ack, e := h.AckTaskClaim(ctx, &pb.AckTaskClaimRequest{WorkerId: w, ClaimToken: c.ClaimToken, AttemptKey: c.AttemptKey})
				require.NoError(t, e)
				require.True(t, ack.GetAccepted())
				return waiter, c
			}

			first, c1 := claim()
			sendLive := func(c *pb.Task, at string, state ir.Status) bool {
				payload := ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, Root: ref, AttemptID: c.AttemptId, AttemptKey: c.AttemptKey, ClaimKey: c.AttemptKey, ClaimToken: c.ClaimToken, WorkerID: w, Status: state, TriggerType: ir.TriggerTypeRetry, QueuedAt: at, Nodes: ir.NewNodesFromSteps(dag.Steps)}
				wire, e := convert.DAGRunStatusToProto(&payload)
				require.NoError(t, e)
				res, e := h.ReportStatus(ctx, &pb.ReportStatusRequest{WorkerId: w, Status: wire})
				require.NoError(t, e)
				t.Logf("reported status=%s accepted=%v err=%q", state, res.Accepted, res.Error)
				return res.Accepted
			}
			if scenario.running {
				require.True(t, sendLive(c1, first.QueuedAt, ir.Running))
			}
			require.NoError(t, hs.Upsert(ctx, dispatch.WorkerHeartbeatRecord{WorkerID: w, Labels: labels, Stats: &dispatch.WorkerStats{}, LastHeartbeatAt: time.Now().UnixMilli()}))
			entered, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			pause := sync.OnceFunc(func() { close(entered); <-resume })
			detector := func(heartbeats dispatch.WorkerHeartbeatStore, leases dispatch.DAGRunLeaseStore) func() {
				clean := coordinator.NewHandler(coordinator.HandlerConfig{
					DAGRunRepository: persisfile.NewDAGRunRepository(cfg), DispatchTaskStore: ds,
					DAGRunLeaseStore: leases, WorkerHeartbeatStore: heartbeats,
					ActiveDistributedRunStore: persiststore.NewActiveDistributedRunStore(persisfile.NewCollection(activeDir)),
					StaleLeaseThreshold:       threshold, WorkerWaitTimeout: time.Minute,
				})
				cc, cancel := context.WithCancel(ctx)
				clean.StartZombieDetector(cc, 30*time.Millisecond)
				return sync.OnceFunc(func() { cancel(); clean.WaitZombieDetector(); clean.Close(context.Background()) })
			}
			heartbeat := func(task *pb.Task) {
				t.Helper()
				hb, err := h.RunHeartbeat(ctx, &pb.RunHeartbeatRequest{WorkerId: w, RunningTasks: []*pb.RunningTask{
					{DagName: ref.Name, DagRunId: ref.ID, RootDagRunName: ref.Name, RootDagRunId: ref.ID, AttemptKey: task.AttemptKey},
				}})
				require.NoError(t, err)
				require.Empty(t, hb.GetCancelledRuns())
			}
			var slowHeartbeats dispatch.WorkerHeartbeatStore = hs
			var slowLeases dispatch.DAGRunLeaseStore = persiststore.NewDAGRunLeaseStore(persisfile.NewCollection(leaseDir))
			if scenario.pause == "heartbeat" {
				slowHeartbeats = pausedRecoveryHeartbeat{WorkerHeartbeatStore: hs, pause: pause}
			} else {
				slowLeases = pausedRecoveryLease{DAGRunLeaseStore: slowLeases, phase: scenario.pause, pause: pause}
			}
			stopSlow := detector(slowHeartbeats, slowLeases)
			defer stopSlow()
			defer unblock()
			select {
			case <-entered:
			case <-time.After(4 * time.Second):
				t.Fatal("recovery did not reach the barrier")
			}
			second, c2 := first, c1
			if scenario.pause == "fence" {
				expired, err := ls.Get(ctx, c1.AttemptKey)
				require.NoError(t, err)
				heartbeat(c1)
				renewed, err := ls.Get(ctx, c1.AttemptKey)
				require.NoError(t, err)
				require.Greater(t, renewed.LastHeartbeatAt, expired.LastHeartbeatAt)
			} else {
				stopFast := detector(hs, ls)
				defer stopFast()
				require.Eventually(t, func() bool {
					_, err := ls.Get(ctx, c1.AttemptKey)
					return read().Status == ir.Failed && errors.Is(err, dispatch.ErrDAGRunLeaseNotFound)
				}, 4*time.Second, 10*time.Millisecond)
				stopFast()
				second, c2 = claim()
				require.Equal(t, c1.AttemptId, c2.AttemptId)
				require.Equal(t, c1.AttemptKey, c2.AttemptKey)
				require.NotEqual(t, c1.ClaimToken, c2.ClaimToken)
				require.NotEqual(t, first.QueuedAt, second.QueuedAt)
				if scenario.running {
					require.True(t, sendLive(c2, second.QueuedAt, ir.Running))
				}
			}
			before := read()
			require.False(t, before.Status.IsTerminal())
			unblock()
			stopSlow()
			saved := read()
			require.Equal(t, before.Status, saved.Status)
			require.Equal(t, second.QueuedAt, saved.QueuedAt)
			lease, err := ls.Get(ctx, c2.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, c2.ClaimToken, lease.ClaimToken)
			require.False(t, lease.Reaping)
			indexed, err := active.Get(ctx, c2.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, c2.ClaimToken, indexed.ClaimToken)
			heartbeat(c2)
			svc := &Service{api: api, watchPollInterval: 10 * time.Millisecond}
			out := map[string]any{}
			svc.waitForRun(ctx, in, ref.ID, second, out)
			require.Equal(t, false, out["completed"])
			require.True(t, sendLive(c2, second.QueuedAt, ir.Succeeded))
			out = map[string]any{}
			svc.waitForRun(ctx, in, ref.ID, second, out)
			require.Equal(t, true, out["completed"])
			require.Equal(t, daguapi.StatusLabelSucceeded, out["statusLabel"])
		})
	}
}

type pausedRecoveryHeartbeat struct {
	dispatch.WorkerHeartbeatStore
	pause func()
}

func (s pausedRecoveryHeartbeat) Get(ctx context.Context, worker string) (*dispatch.WorkerHeartbeatRecord, error) {
	record, err := s.WorkerHeartbeatStore.Get(ctx, worker)
	s.pause()
	return record, err
}

type pausedRecoveryLease struct {
	dispatch.DAGRunLeaseStore
	phase string
	pause func()
}

func (s pausedRecoveryLease) FenceForRecovery(ctx context.Context, expected *dispatch.DAGRunLease, candidate dispatch.DAGRunLease) (*dispatch.DAGRunLease, error) {
	if s.phase == "fence" {
		s.pause()
	}
	return s.DAGRunLeaseStore.FenceForRecovery(ctx, expected, candidate)
}

func (s pausedRecoveryLease) DeleteSnapshot(ctx context.Context, lease dispatch.DAGRunLease) error {
	if s.phase == "delete" {
		s.pause()
	}
	return s.DAGRunLeaseStore.DeleteSnapshot(ctx, lease)
}
