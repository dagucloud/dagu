// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// stubProjects serves the stores of one registered project.
type stubProjects struct {
	scope  dispatch.ProjectScope
	stores *ProjectStores
}

func (p stubProjects) Stores(_ context.Context, scope dispatch.ProjectScope) (*ProjectStores, error) {
	if scope != p.scope {
		return nil, errors.New("project is not registered")
	}
	return p.stores, nil
}

func (p stubProjects) Projects() []dispatch.ProjectScope {
	return []dispatch.ProjectScope{p.scope}
}

// A migrated project shares the default project's run IDs, so a DAG of the
// same name in both runs on workers under the same run ID. Each run is
// recorded, leased, and reported in its own project's stores, and a report
// that names no project reaches only the default project's run.
func TestHandlerKeepsProjectRunsApart(t *testing.T) {
	registerCommandExecutorCapsForCoordinatorTest()
	ctx := t.Context()
	baseDir := t.TempDir()
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
	require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID: "worker-1", LastHeartbeatAt: time.Now().UnixMilli(), Projects: true,
	}))
	defaults, weatherRuns := newMockDAGRunStore(), newMockDAGRunStore()
	weather := dispatch.ProjectScope{ID: "weather-id"}
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     defaults.repository,
		DispatchTaskStore:    newTestDispatchTaskStore(baseDir),
		DAGRunLeaseStore:     leaseStore,
		WorkerHeartbeatStore: heartbeatStore,
		Projects:             stubProjects{scope: weather, stores: &ProjectStores{DAGRunRepository: weatherRuns.repository}},
	})
	t.Cleanup(func() { h.Close(context.Background()) })

	claimed := map[dispatch.ProjectScope]*coordinatorv1.Task{}
	for scope, runs := range map[dispatch.ProjectScope]*mockDAGRunStore{{}: defaults, weather: weatherRuns} {
		// Each project queued its run as its own attempt.
		runs.addAttempt(ir.DAGRunRef{Name: "forecast", ID: "run-1"}, &ir.DAGRunStatus{
			Name: "forecast", DAGRunID: "run-1", AttemptID: "queued-" + scope.ID, Status: ir.Queued,
		}).SetDAG(&ir.DAG{Name: "forecast"})
		_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
			Operation:  coordinatorv1.Operation_OPERATION_START,
			DagRunId:   "run-1",
			Target:     "forecast",
			Definition: "steps:\n  - name: wait\n    run: sleep 2\n",
			Project:    convert.ProjectScopeToProto(scope),
		}})
		require.NoError(t, err)
		polled, err := h.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: "worker-1", PollerId: "poller-1", Projects: true})
		require.NoError(t, err)
		require.Equal(t, scope, convert.ProtoToProjectScope(polled.Task.GetProject()))
		ack, err := h.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{
			WorkerId: "worker-1", ClaimToken: polled.Task.ClaimToken, AttemptKey: polled.Task.AttemptKey,
		})
		require.NoError(t, err)
		require.True(t, ack.Accepted, ack.Error)
		lease, err := leaseStore.Get(ctx, polled.Task.AttemptKey)
		require.NoError(t, err)
		assert.Equal(t, scope, lease.Project)
		claimed[scope] = polled.Task
	}
	require.NotNil(t, defaults.attempts["run-1"])
	require.NotNil(t, weatherRuns.attempts["run-1"])

	report := func(task *coordinatorv1.Task, project *coordinatorv1.ProjectScope) (*coordinatorv1.ReportStatusResponse, error) {
		protoStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name: task.Target, DAGRunID: task.DagRunId, AttemptID: task.AttemptId, AttemptKey: task.AttemptKey,
			WorkerID: "worker-1", ClaimToken: task.ClaimToken, Status: ir.Running,
		})
		require.NoError(t, err)
		return h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status: protoStatus, WorkerId: "worker-1", Project: project,
		})
	}
	readStatus := func(runs *mockDAGRunStore) ir.Status {
		current, err := runs.attempts["run-1"].ReadStatus(ctx)
		require.NoError(t, err)
		return current.Status
	}

	// A report that names no project is refused for the weather run.
	_, err := report(claimed[weather], nil)
	require.Equal(t, codes.PermissionDenied, status.Code(err), err)
	assert.NotEqual(t, ir.Running, readStatus(weatherRuns))

	resp, err := report(claimed[weather], convert.ProjectScopeToProto(weather))
	require.NoError(t, err)
	require.True(t, resp.Accepted, resp.Error)
	assert.Equal(t, ir.Running, readStatus(weatherRuns))
	assert.NotEqual(t, ir.Running, readStatus(defaults))

	resp, err = report(claimed[dispatch.ProjectScope{}], nil)
	require.NoError(t, err)
	require.True(t, resp.Accepted, resp.Error)
	assert.Equal(t, ir.Running, readStatus(defaults))

	// A running task that names another project than its lease is stopped,
	// though a run of the same ID runs in the project it names.
	task := claimed[weather]
	for _, tc := range []struct {
		project *coordinatorv1.ProjectScope
		stopped bool
	}{{nil, true}, {convert.ProjectScopeToProto(weather), false}} {
		heartbeat, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId: "worker-1",
			RunningTasks: []*coordinatorv1.RunningTask{{
				DagName: task.Target, DagRunId: task.DagRunId, AttemptKey: task.AttemptKey, Project: tc.project,
			}},
		})
		require.NoError(t, err)
		assert.Equal(t, tc.stopped, len(heartbeat.CancelledRuns) == 1, tc.project)
	}
}

// recordingProjects serves no project's stores and records the projects
// asked for.
type recordingProjects struct {
	scopes []dispatch.ProjectScope
	asked  []string
}

func (p *recordingProjects) Stores(_ context.Context, scope dispatch.ProjectScope) (*ProjectStores, error) {
	p.asked = append(p.asked, scope.ID)
	return &ProjectStores{}, nil
}

func (p *recordingProjects) Projects() []dispatch.ProjectScope { return p.scopes }

// Workers that claim cleanups in turn each check every project within as
// many claims as there are projects, whatever the other workers claim.
func TestCleanupClaimsVisitEveryProjectPerWorker(t *testing.T) {
	t.Parallel()
	projects := &recordingProjects{scopes: []dispatch.ProjectScope{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}}
	h := NewHandler(HandlerConfig{Projects: projects})

	seen := map[string]map[string]bool{}
	for range len(projects.scopes) {
		for _, worker := range []string{"w1", "w2"} {
			_, err := h.ClaimAgentSessionCleanup(t.Context(), &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: worker})
			require.NoError(t, err)
			if seen[worker] == nil {
				seen[worker] = map[string]bool{}
			}
			seen[worker][projects.asked[len(projects.asked)-1]] = true
		}
	}
	for _, worker := range []string{"w1", "w2"} {
		assert.Len(t, seen[worker], len(projects.scopes), worker)
	}
}

// A lease or a running task of a project whose stores the coordinator does
// not hold, such as one dropped from the registry, is skipped: the zombie
// passes and heartbeats go on with the other runs.
func TestHandlerSkipsRunsOfUnservedProjects(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	gone := dispatch.ProjectScope{ID: "gone"}
	leases := newTestDAGRunLeaseStore(t.TempDir())
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "key-1", AttemptID: "attempt-1", WorkerID: "worker-1",
		DAGRun: ir.NewDAGRunRef("forecast", "run-1"), Project: gone,
	}))
	h := NewHandler(HandlerConfig{
		DAGRunRepository: newMockDAGRunStore().repository,
		DAGRunLeaseStore: leases,
		Projects:         stubProjects{scope: dispatch.ProjectScope{ID: "weather-id"}},
	})

	h.detectStaleLeases(ctx)
	resp, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
		WorkerId: "worker-1",
		Stats: &coordinatorv1.WorkerStats{RunningTasks: []*coordinatorv1.RunningTask{{
			DagName: "forecast", DagRunId: "run-1", AttemptKey: "key-1",
			Project: convert.ProjectScopeToProto(gone),
		}}},
	})
	require.NoError(t, err)
	assert.Empty(t, resp.CancelledRuns)
	_, err = leases.Get(ctx, "key-1")
	require.NoError(t, err, "the lease of an unserved project is kept")
}

// A heartbeat finds a running task's run in the project the worker names
// for it, so a lease that cannot be read cancels no healthy run of another
// project.
func TestHeartbeatKeepsRunWithUnreadableLease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	weather := dispatch.ProjectScope{ID: "weather-id"}
	weatherRuns := newMockDAGRunStore()
	weatherRuns.addAttempt(ir.NewDAGRunRef("forecast", "run-1"), &ir.DAGRunStatus{
		Name: "forecast", DAGRunID: "run-1", AttemptID: "attempt-1", AttemptKey: "key-1",
		WorkerID: "worker-1", Status: ir.Running,
	})
	h := NewHandler(HandlerConfig{
		DAGRunRepository: newMockDAGRunStore().repository,
		DAGRunLeaseStore: corruptLeaseStore{DAGRunLeaseStore: newTestDAGRunLeaseStore(t.TempDir()), attemptKey: "key-1"},
		Projects:         stubProjects{scope: weather, stores: &ProjectStores{DAGRunRepository: weatherRuns.repository}},
	})

	resp, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
		WorkerId: "worker-1",
		Stats: &coordinatorv1.WorkerStats{RunningTasks: []*coordinatorv1.RunningTask{{
			DagName: "forecast", DagRunId: "run-1", AttemptKey: "key-1",
			Project: convert.ProjectScopeToProto(weather),
		}}},
	})
	require.NoError(t, err)
	assert.Empty(t, resp.CancelledRuns)
}

// A call that names a project the coordinator does not serve is refused.
func TestHandlerRefusesUnservedProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	unknown := &coordinatorv1.ProjectScope{ProjectId: "unknown"}

	_, err := NewHandler(HandlerConfig{}).GetDAG(ctx, &coordinatorv1.GetDAGRequest{Name: "forecast", Project: unknown})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), err)

	h := NewHandler(HandlerConfig{Projects: stubProjects{scope: dispatch.ProjectScope{ID: "weather-id"}}})
	_, err = h.GetDAGRunStatus(ctx, &coordinatorv1.GetDAGRunStatusRequest{DagName: "forecast", DagRunId: "run-1", Project: unknown})
	assert.Equal(t, codes.Unavailable, status.Code(err), err)
}

// A worker's read of another project's run status names an attempt that it
// holds there, with the worker certificate that accepted it when the call
// carries one. A call on the peer token that names no attempt, as the
// scheduler's and the CLI's, reads any run.
func TestGetDAGRunStatusAuthorizesWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	weather := dispatch.ProjectScope{ID: "weather-id"}
	runs := newMockDAGRunStore()
	runs.addAttempt(ir.NewDAGRunRef("forecast", "run-1"), &ir.DAGRunStatus{Name: "forecast", DAGRunID: "run-1", Status: ir.Running})
	leases := newTestDAGRunLeaseStore(t.TempDir())
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "key-1", AttemptID: "attempt-1", WorkerID: "worker-1", CertificateID: "cert-a",
		DAGRun: ir.NewDAGRunRef("caller", "run-0"), Project: weather, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
	// The worker also holds an attempt of the default project.
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "key-2", AttemptID: "attempt-2", WorkerID: "worker-1", CertificateID: "cert-a",
		DAGRun: ir.NewDAGRunRef("caller", "run-2"), LastHeartbeatAt: time.Now().UnixMilli(),
	}))
	ca, err := LoadOrCreatePeerCA(filepath.Join(t.TempDir(), "peer", "ca.pem"))
	require.NoError(t, err)
	h := NewHandler(HandlerConfig{
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		PeerCA:              ca,
		Projects:            stubProjects{scope: weather, stores: &ProjectStores{DAGRunRepository: runs.repository}},
	})
	withCertificate := func(id string) context.Context {
		return workerCertificateContext(&x509.Certificate{Subject: pkix.Name{CommonName: id}, NotAfter: time.Now().Add(time.Hour)}, ca)
	}
	held := &coordinatorv1.CallerAttempt{WorkerId: "worker-1", AttemptKey: "key-1", AttemptId: "attempt-1"}

	for _, tc := range []struct {
		name    string
		ctx     context.Context
		caller  *coordinatorv1.CallerAttempt
		refused bool
	}{
		{name: "PeerTokenWithoutCaller", ctx: ctx},
		{name: "PeerTokenHeldCaller", ctx: ctx, caller: held},
		{name: "PeerTokenOtherWorker", ctx: ctx, caller: &coordinatorv1.CallerAttempt{WorkerId: "worker-2", AttemptKey: "key-1", AttemptId: "attempt-1"}, refused: true},
		{name: "CertificateWithoutCaller", ctx: withCertificate("cert-a"), refused: true},
		{name: "AcceptingCertificate", ctx: withCertificate("cert-a"), caller: held},
		{name: "OtherCertificate", ctx: withCertificate("cert-b"), caller: held, refused: true},
		{name: "OtherProjectLease", ctx: withCertificate("cert-a"), caller: &coordinatorv1.CallerAttempt{WorkerId: "worker-1", AttemptKey: "key-2", AttemptId: "attempt-2"}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.GetDAGRunStatus(tc.ctx, &coordinatorv1.GetDAGRunStatusRequest{
				DagName: "forecast", DagRunId: "run-1", Project: convert.ProjectScopeToProto(weather), Caller: tc.caller,
			})
			if tc.refused {
				assert.Equal(t, codes.PermissionDenied, status.Code(err), err)
				return
			}
			require.NoError(t, err)
			assert.True(t, resp.GetFound())
		})
	}
}

// A project whose event store is not open records no run events, rather
// than recording them in the default project's store that an outer context
// names.
func TestProjectWithoutEventStoreRecordsNoEvents(t *testing.T) {
	t.Parallel()
	weather := dispatch.ProjectScope{ID: "weather-id"}
	h := NewHandler(HandlerConfig{
		EventService: eventstore.New(nil),
		Projects:     stubProjects{scope: weather, stores: &ProjectStores{}},
	})

	scoped, err := h.inProject(h.eventContext(t.Context()), weather)
	require.NoError(t, err)
	_, _, ok := eventstore.FromContext(scoped)
	assert.False(t, ok)

	defaults, err := h.inProject(scoped, dispatch.ProjectScope{})
	require.NoError(t, err)
	service, _, ok := eventstore.FromContext(defaults)
	require.True(t, ok)
	assert.Same(t, h.defaults.EventService, service)
}
