// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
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

func TestRetryStatusDelivery(t *testing.T) {
	for _, scenario := range []string{"legacy to direct", "missing queue time", "late queue report", "late direct report"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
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
			require.NoError(t, att.Open(ctx))
			require.NoError(t, att.Write(ctx, st))
			require.NoError(t, att.Close(ctx))
			ds := persiststore.NewDispatchTaskStore(persisfile.NewCollection(t.TempDir()))
			ls := persiststore.NewDAGRunLeaseStore(persisfile.NewCollection(t.TempDir()))
			hs := persiststore.NewWorkerHeartbeatStore(persisfile.NewCollection(t.TempDir()))
			h := coordinator.NewHandler(coordinator.HandlerConfig{DAGRunRepository: repo, DispatchTaskStore: ds, DAGRunLeaseStore: ls, WorkerHeartbeatStore: hs, WorkerWaitTimeout: time.Minute})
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
			claim := func(direct bool) (frontendapi.RetryWaitTarget, *pb.Task) {
				seq++
				args := whole
				if direct {
					args = in
				}
				waiter, e := api.RetryDAGRunForWait(ctx, retryDAGRunRequest(args))
				require.NoError(t, e)
				prev := read()
				task := &pb.Task{Operation: pb.Operation_OPERATION_RETRY, Definition: def, WorkerSelector: labels, Target: ref.Name, DagRunId: ref.ID, RootDagRunName: ref.Name, RootDagRunId: ref.ID, AttemptId: fmt.Sprintf("scheduler-%d", seq)}
				if direct {
					rec := recorder.tasks[len(recorder.tasks)-1]
					prev = rec.PreviousStatus
					task.Step = rec.Step
					task.AttemptId = rec.AttemptID
				}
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
			send := func(c *pb.Task, s ir.Status, at string, token string) (*pb.ReportStatusRequest, bool) {
				payload := ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, Root: ref, AttemptID: c.AttemptId, AttemptKey: c.AttemptKey, ClaimKey: c.AttemptKey, ClaimToken: token, WorkerID: w, Status: s, TriggerType: ir.TriggerTypeRetry, QueuedAt: at, Nodes: ir.NewNodesFromSteps(dag.Steps)}
				if s.IsTerminal() {
					payload.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
				}
				wire, e := convert.DAGRunStatusToProto(&payload)
				require.NoError(t, e)
				req := &pb.ReportStatusRequest{WorkerId: w, Status: wire}
				res, e := h.ReportStatus(ctx, req)
				require.NoError(t, e)
				return req, res.Accepted
			}
			svc := &Service{api: api, watchPollInterval: 10 * time.Millisecond}
			wait := func(target frontendapi.RetryWaitTarget) map[string]any {
				out := map[string]any{}
				svc.waitForRun(ctx, in, ref.ID, target, out)
				return out
			}
			first, c1 := claim(scenario == "late direct report")
			firstState, secondState := ir.Succeeded, ir.Failed
			if scenario == "late direct report" {
				firstState, secondState = ir.Failed, ir.Succeeded
			}
			original, ok := send(c1, firstState, first.QueuedAt, c1.ClaimToken)
			require.True(t, ok)
			repeated, err := h.ReportStatus(ctx, original)
			require.NoError(t, err)
			require.True(t, repeated.GetAccepted(), repeated.GetError())
			second, c2 := claim(scenario == "legacy to direct")
			require.NotEqual(t, c1.ClaimToken, c2.ClaimToken)
			if strings.HasPrefix(scenario, "late ") {
				require.Equal(t, c1.AttemptKey, c2.AttemptKey)
				_, ok = send(c2, ir.Running, second.QueuedAt, c2.ClaimToken)
				require.True(t, ok)
				legacy, err := convert.ProtoToDAGRunStatus(original.Status)
				require.NoError(t, err)
				legacy.ClaimToken = ""
				wire, err := convert.DAGRunStatusToProto(legacy)
				require.NoError(t, err)
				for _, stale := range []*pb.ReportStatusRequest{original, {WorkerId: w, Status: wire}} {
					replay, err := h.ReportStatus(ctx, stale)
					require.NoError(t, err)
					require.False(t, replay.GetAccepted())
				}
				saved := read()
				require.Equal(t, ir.Running, saved.Status)
				require.Equal(t, c2.ClaimToken, saved.ClaimToken)
				lease, err := ls.Get(ctx, c2.AttemptKey)
				require.NoError(t, err)
				require.Equal(t, c2.ClaimToken, lease.ClaimToken)
				heartbeat, err := h.RunHeartbeat(ctx, &pb.RunHeartbeatRequest{WorkerId: w, RunningTasks: []*pb.RunningTask{
					{DagName: ref.Name, DagRunId: ref.ID, RootDagRunName: ref.Name, RootDagRunId: ref.ID, AttemptKey: c2.AttemptKey},
				}})
				require.NoError(t, err)
				require.Empty(t, heartbeat.GetCancelledRuns())
				require.Equal(t, false, wait(second)["completed"])
				_, ok = send(c2, secondState, second.QueuedAt, c2.ClaimToken)
				require.True(t, ok)
				out := wait(second)
				require.Equal(t, true, out["completed"])
				require.Equal(t, daguapi.StatusLabel(secondState.String()), out["statusLabel"])
				return
			}
			at := ""
			if scenario == "legacy to direct" {
				at = first.QueuedAt
			}
			// Neither an inherited queue timestamp on a direct retry nor a
			// missing timestamp on a queued retry identifies this claim.
			before := read()
			if scenario == "missing queue time" {
				require.Equal(t, ir.Queued, before.Status)
			}
			_, ok = send(c2, ir.Failed, at, "")
			require.False(t, ok)
			require.Equal(t, before, read())
			lease, err := ls.Get(ctx, c2.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, c2.ClaimToken, lease.ClaimToken)
			_, ok = send(c2, ir.Failed, at, c2.ClaimToken)
			require.True(t, ok)
			saved := read()
			require.Equal(t, second.QueuedAt, saved.QueuedAt)
			require.False(t, first.Matches(saved.RetryExecution()))
			require.True(t, second.Matches(saved.RetryExecution()))
			prior := wait(first)
			if scenario == "legacy to direct" {
				// The direct dispatch created a new attempt. Its failed
				// result must not hide the retained queue generation.
				require.Equal(t, true, prior["completed"])
				require.Equal(t, daguapi.StatusLabelSucceeded, prior["statusLabel"])
				require.Equal(t, first.QueuedAt, prior["run"].(map[string]any)["queuedAt"])
			} else {
				// The second queue generation replaced the first in place.
				require.Equal(t, false, prior["completed"])
				require.NotContains(t, prior, "run")
			}
			out := wait(second)
			require.Equal(t, true, out["completed"])
			require.Equal(t, daguapi.StatusLabelFailed, out["statusLabel"])
		})
	}
}
