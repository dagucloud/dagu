// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func TestRestoreAcrossCheckpoints(t *testing.T) {
	t.Parallel()
	t.Run("direct dispatch", testRestoreAcrossStops)
	t.Run("durable queue replay", testRestoreQueuedCheckpointReplay)
}

func testRestoreAcrossStops(t *testing.T) {
	ctx := t.Context()
	f := newRestorePathFixture(t, nil)
	audits := &restAuditStore{}
	f.api.auditService = audit.New(audits)
	dispatcher := &blockingRestorationDispatcher{
		entered: make(chan *dispatch.DispatchTask, 3),
		result:  make(chan error, 3),
	}
	dispatcher.result <- nil
	dispatcher.result <- nil
	dispatcher.result <- nil
	f.api.coordinatorCli = dispatcher
	initial, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	swap := func(expected ir.Status, update func(*ir.DAGRunStatus)) {
		t.Helper()
		_, ok, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(
			ctx, f.root, initial.AttemptID, expected, func(st *ir.DAGRunStatus) error {
				update(st)
				return nil
			}, persis.DAGRunCompareAndSwapOptions{})
		require.NoError(t, err)
		require.True(t, ok)
	}
	swap(ir.Failed, func(st *ir.DAGRunStatus) {
		st.Nodes = []*ir.Node{
			{Step: ir.Step{Name: "first"}, Status: ir.NodeFailed},
			{Step: ir.Step{Name: "same-round"}, Status: ir.NodeFailed},
			{Step: ir.Step{Name: "later"}, Status: ir.NodeAborted},
		}
	})
	first := &api.RestoreStepRequest{Reason: "verified first", AttemptId: initial.AttemptID}
	sameRound := &api.RestoreStepRequest{Reason: "verified same round", AttemptId: initial.AttemptID}
	for _, saved := range []struct {
		step string
		body *api.RestoreStepRequest
	}{{"first", first}, {"same-round", sameRound}, {"same-round", sameRound}} {
		result, err := f.api.restoreStep(ctx, f.root, "", saved.step, saved.body)
		require.NoError(t, err)
		require.False(t, result.Resumed)
	}
	require.Empty(t, dispatcher.entered)
	require.Len(t, audits.entries, 2)

	first.Resume = ptrOf(true)
	result, err := f.api.restoreStep(ctx, f.root, "", "first", first)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	swap(ir.Queued, func(st *ir.DAGRunStatus) {
		st.Status = ir.Failed
		st.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		st.RestorationPending = false
		st.RestorationClaimDigest = "synthetic-second-claim"
		st.Nodes[2].Status = ir.NodeFailed
	})
	later := &api.RestoreStepRequest{Reason: "verified later", AttemptId: initial.AttemptID}
	result, err = f.api.restoreStep(ctx, f.root, "", "later", later)
	require.NoError(t, err)
	require.False(t, result.Resumed)

	for _, replay := range []struct {
		step string
		body *api.RestoreStepRequest
	}{{"first", first}, {"same-round", sameRound}} {
		replay.body.Resume = ptrOf(true)
		result, err = f.api.restoreStep(ctx, f.root, "", replay.step, replay.body)
		var conflict *Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
		require.False(t, result.Resumed)
	}
	require.Len(t, dispatcher.entered, 1)
	require.Len(t, audits.entries, 4)

	later.Resume = ptrOf(true)
	result, err = f.api.restoreStep(ctx, f.root, "", "later", later)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	require.Len(t, dispatcher.entered, 2)
	require.Len(t, audits.entries, 5)
	require.Equal(t, "dag_step_restore_resume", audits.entries[2].Action)
	require.Contains(t, audits.entries[2].Details, `"step_name":"first"`)
	require.Equal(t, "dag_step_restore_resume", audits.entries[4].Action)
	require.Contains(t, audits.entries[4].Details, `"step_name":"later"`)
}

func testRestoreQueuedCheckpointReplay(t *testing.T) {
	f := newRestorePathFixture(t, nil)
	ctx := t.Context()
	f.api.config.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: f.root.Name, MaxActiveRuns: 1}}}
	f.api.queueStore = store.NewQueueStore(file.NewCollection(t.TempDir()))
	audits := &restAuditStore{}
	f.api.auditService = audit.New(audits)
	stopped, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	body := &api.RestoreStepRequest{AttemptId: stopped.AttemptID, Reason: "verified checkpoint", Resume: ptrOf(true)}
	result, err := f.api.restoreStep(ctx, f.root, "", stopped.Nodes[0].Step.Name, body)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	f.api.admission = new(intake.Gate)
	f.api.admission.Close("draining")
	result, err = f.api.restoreStep(ctx, f.root, "", stopped.Nodes[0].Step.Name, body)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	current, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, current.Status)
	require.NotEqual(t, stopped.QueuedAt, current.QueuedAt)
	require.True(t, current.MatchesStepRestoration(current.Nodes[0].Restoration))
	items, err := f.api.queueStore.List(ctx, f.root.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Len(t, audits.entries, 2)
}

func TestRestoreDispatchPreflight(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t, nil)
	ctx := t.Context()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var checks, dispatches atomic.Int32
	var healthy atomic.Bool
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (any, error) {
		switch info.FullMethod {
		case healthv1.Health_Check_FullMethodName:
			checks.Add(1)
			if !healthy.Load() {
				return nil, status.Error(codes.Unavailable, "fixture unavailable at health probe")
			}
		case coordinatorv1.CoordinatorService_Dispatch_FullMethodName:
			dispatches.Add(1)
			return &coordinatorv1.DispatchResponse{}, nil
		}
		return handle(ctx, req)
	}))
	healthv1.RegisterHealthServer(server, health.NewServer())
	coordinatorv1.RegisterCoordinatorServiceServer(server, &coordinatorv1.UnimplementedCoordinatorServiceServer{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	registry, err := coordinator.NewStaticRegistry([]string{listener.Addr().String()})
	require.NoError(t, err)
	cfg := coordinator.DefaultConfig()
	cfg.MaxRetries, cfg.RetryInterval = 1, time.Millisecond
	client := coordinator.New(registry, cfg)
	t.Cleanup(func() { require.NoError(t, client.Cleanup(context.Background())) })
	f.api.coordinatorCli = client
	f.body.Resume = ptrOf(true)
	_, err = f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	var unavailable *Error
	require.ErrorAs(t, err, &unavailable)
	require.Equal(t, http.StatusServiceUnavailable, unavailable.HTTPStatus)
	require.Equal(t, map[string]any{"restorationStored": true, "resumePending": true}, unavailable.Details)
	require.Positive(t, checks.Load())
	require.Zero(t, dispatches.Load())
	root, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, root.Status)
	leaf, err := f.leaf.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.True(t, leaf.RestorationPending)
	require.Equal(t, ir.NodeSucceeded, leaf.Nodes[0].Status)

	healthy.Store(true)
	result, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	require.EqualValues(t, 1, dispatches.Load())
}

func TestRestoreLegacyCheckpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		digest string
	}{
		{name: "pending"},
		{name: "ambiguous after claim", digest: "synthetic-prior-claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestorePathFixture(t, nil)
			ctx := t.Context()
			_, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
			require.NoError(t, err)
			recorded, err := f.leaf.ReadStatusUncached(ctx)
			require.NoError(t, err)
			_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(
				ctx, recorded.DAGRun(), recorded.AttemptID, recorded.Status, func(st *ir.DAGRunStatus) error {
					st.Nodes[0].Restoration.Checkpoint = nil
					st.RestorationClaimDigest = tc.digest
					return nil
				}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: f.root})
			require.NoError(t, err)
			require.True(t, swapped)

			_, err = f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
			if tc.digest == "" {
				require.NoError(t, err)
				return
			}
			var conflict *Error
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
		})
	}
}
