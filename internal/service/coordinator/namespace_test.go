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

// stubNamespaces serves the stores of one registered namespace.
type stubNamespaces struct {
	scope  dispatch.NamespaceScope
	stores *NamespaceStores
}

func (p stubNamespaces) Stores(_ context.Context, scope dispatch.NamespaceScope) (*NamespaceStores, error) {
	if scope != p.scope {
		return nil, errors.New("namespace is not registered")
	}
	return p.stores, nil
}

func (p stubNamespaces) Namespaces() []dispatch.NamespaceScope {
	return []dispatch.NamespaceScope{p.scope}
}

// A migrated namespace shares the default namespace's run IDs, so a DAG of the
// same name in both runs on workers under the same run ID. Each run is
// recorded, leased, and reported in its own namespace's stores, and a report
// that names no namespace reaches only the default namespace's run.
func TestHandlerKeepsNamespaceRunsApart(t *testing.T) {
	registerCommandExecutorCapsForCoordinatorTest()
	ctx := t.Context()
	baseDir := t.TempDir()
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
	require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID: "worker-1", LastHeartbeatAt: time.Now().UnixMilli(), Namespaces: true,
	}))
	defaults, weatherRuns := newMockDAGRunStore(), newMockDAGRunStore()
	weather := dispatch.NamespaceScope{ID: "weather-id"}
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     defaults.repository,
		DispatchTaskStore:    newTestDispatchTaskStore(baseDir),
		DAGRunLeaseStore:     leaseStore,
		WorkerHeartbeatStore: heartbeatStore,
		Namespaces:           stubNamespaces{scope: weather, stores: &NamespaceStores{Name: "weather", DAGRunRepository: weatherRuns.repository}},
	})
	t.Cleanup(func() { h.Close(context.Background()) })

	// The worker gets the name of the run's namespace from the coordinator's
	// registry, whatever the dispatcher sent.
	names := map[dispatch.NamespaceScope]string{{}: "", weather: "weather"}
	claimed := map[dispatch.NamespaceScope]*coordinatorv1.Task{}
	for scope, runs := range map[dispatch.NamespaceScope]*mockDAGRunStore{{}: defaults, weather: weatherRuns} {
		// Each namespace queued its run as its own attempt.
		runs.addAttempt(ir.DAGRunRef{Name: "forecast", ID: "run-1"}, &ir.DAGRunStatus{
			Name: "forecast", DAGRunID: "run-1", AttemptID: "queued-" + scope.ID, Status: ir.Queued,
		}).SetDAG(&ir.DAG{Name: "forecast"})
		_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
			Operation:     coordinatorv1.Operation_OPERATION_START,
			DagRunId:      "run-1",
			Target:        "forecast",
			Definition:    "steps:\n  - name: wait\n    run: sleep 2\n",
			Namespace:     convert.NamespaceScopeToProto(scope),
			NamespaceName: "other",
		}})
		require.NoError(t, err)
		polled, err := h.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: "worker-1", PollerId: "poller-1", Namespaces: true})
		require.NoError(t, err)
		require.Equal(t, scope, convert.ProtoToNamespaceScope(polled.Task.GetNamespace()))
		assert.Equal(t, names[scope], polled.Task.NamespaceName)
		ack, err := h.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{
			WorkerId: "worker-1", ClaimToken: polled.Task.ClaimToken, AttemptKey: polled.Task.AttemptKey,
		})
		require.NoError(t, err)
		require.True(t, ack.Accepted, ack.Error)
		lease, err := leaseStore.Get(ctx, polled.Task.AttemptKey)
		require.NoError(t, err)
		assert.Equal(t, scope, lease.Namespace)
		claimed[scope] = polled.Task
	}
	require.NotNil(t, defaults.attempts["run-1"])
	require.NotNil(t, weatherRuns.attempts["run-1"])

	report := func(task *coordinatorv1.Task, namespace *coordinatorv1.NamespaceScope) (*coordinatorv1.ReportStatusResponse, error) {
		protoStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name: task.Target, DAGRunID: task.DagRunId, AttemptID: task.AttemptId, AttemptKey: task.AttemptKey,
			WorkerID: "worker-1", Status: ir.Running,
		})
		require.NoError(t, err)
		return h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status: protoStatus, WorkerId: "worker-1", Namespace: namespace,
		})
	}
	readStatus := func(runs *mockDAGRunStore) ir.Status {
		current, err := runs.attempts["run-1"].ReadStatus(ctx)
		require.NoError(t, err)
		return current.Status
	}

	// A report that names no namespace is refused for the weather run.
	_, err := report(claimed[weather], nil)
	require.Equal(t, codes.PermissionDenied, status.Code(err), err)
	assert.NotEqual(t, ir.Running, readStatus(weatherRuns))

	resp, err := report(claimed[weather], convert.NamespaceScopeToProto(weather))
	require.NoError(t, err)
	require.True(t, resp.Accepted, resp.Error)
	assert.Equal(t, ir.Running, readStatus(weatherRuns))
	assert.NotEqual(t, ir.Running, readStatus(defaults))

	resp, err = report(claimed[dispatch.NamespaceScope{}], nil)
	require.NoError(t, err)
	require.True(t, resp.Accepted, resp.Error)
	assert.Equal(t, ir.Running, readStatus(defaults))

	// A running task that names another namespace than its lease is stopped,
	// though a run of the same ID runs in the namespace it names.
	task := claimed[weather]
	for _, tc := range []struct {
		namespace *coordinatorv1.NamespaceScope
		stopped   bool
	}{{nil, true}, {convert.NamespaceScopeToProto(weather), false}} {
		heartbeat, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId: "worker-1",
			RunningTasks: []*coordinatorv1.RunningTask{{
				DagName: task.Target, DagRunId: task.DagRunId, AttemptKey: task.AttemptKey, Namespace: tc.namespace,
			}},
		})
		require.NoError(t, err)
		assert.Equal(t, tc.stopped, len(heartbeat.CancelledRuns) == 1, tc.namespace)
	}
}

// recordingNamespaces serves no namespace's stores and records the namespaces
// asked for.
type recordingNamespaces struct {
	scopes []dispatch.NamespaceScope
	asked  []string
}

func (p *recordingNamespaces) Stores(_ context.Context, scope dispatch.NamespaceScope) (*NamespaceStores, error) {
	p.asked = append(p.asked, scope.ID)
	return &NamespaceStores{}, nil
}

func (p *recordingNamespaces) Namespaces() []dispatch.NamespaceScope { return p.scopes }

// Workers that claim cleanups in turn each check every namespace within as
// many claims as there are namespaces, whatever the other workers claim.
func TestCleanupClaimsVisitEveryNamespacePerWorker(t *testing.T) {
	t.Parallel()
	namespaces := &recordingNamespaces{scopes: []dispatch.NamespaceScope{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}}
	h := NewHandler(HandlerConfig{Namespaces: namespaces})

	seen := map[string]map[string]bool{}
	for range len(namespaces.scopes) {
		for _, worker := range []string{"w1", "w2"} {
			_, err := h.ClaimAgentSessionCleanup(t.Context(), &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: worker})
			require.NoError(t, err)
			if seen[worker] == nil {
				seen[worker] = map[string]bool{}
			}
			seen[worker][namespaces.asked[len(namespaces.asked)-1]] = true
		}
	}
	for _, worker := range []string{"w1", "w2"} {
		assert.Len(t, seen[worker], len(namespaces.scopes), worker)
	}
}

// A lease or a running task of a namespace whose stores the coordinator does
// not hold, such as one dropped from the registry, is skipped: the zombie
// passes and heartbeats go on with the other runs.
func TestHandlerSkipsRunsOfUnservedNamespaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	gone := dispatch.NamespaceScope{ID: "gone"}
	leases := newTestDAGRunLeaseStore(t.TempDir())
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "key-1", AttemptID: "attempt-1", WorkerID: "worker-1",
		DAGRun: ir.NewDAGRunRef("forecast", "run-1"), Namespace: gone,
	}))
	h := NewHandler(HandlerConfig{
		DAGRunRepository: newMockDAGRunStore().repository,
		DAGRunLeaseStore: leases,
		Namespaces:       stubNamespaces{scope: dispatch.NamespaceScope{ID: "weather-id"}},
	})

	h.detectStaleLeases(ctx)
	resp, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
		WorkerId: "worker-1",
		Stats: &coordinatorv1.WorkerStats{RunningTasks: []*coordinatorv1.RunningTask{{
			DagName: "forecast", DagRunId: "run-1", AttemptKey: "key-1",
			Namespace: convert.NamespaceScopeToProto(gone),
		}}},
	})
	require.NoError(t, err)
	assert.Empty(t, resp.CancelledRuns)
	_, err = leases.Get(ctx, "key-1")
	require.NoError(t, err, "the lease of an unserved namespace is kept")
}

// A heartbeat finds a running task's run in the namespace the worker names
// for it, so a lease that cannot be read cancels no healthy run of another
// namespace.
func TestHeartbeatKeepsRunWithUnreadableLease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	weather := dispatch.NamespaceScope{ID: "weather-id"}
	weatherRuns := newMockDAGRunStore()
	weatherRuns.addAttempt(ir.NewDAGRunRef("forecast", "run-1"), &ir.DAGRunStatus{
		Name: "forecast", DAGRunID: "run-1", AttemptID: "attempt-1", AttemptKey: "key-1",
		WorkerID: "worker-1", Status: ir.Running,
	})
	h := NewHandler(HandlerConfig{
		DAGRunRepository: newMockDAGRunStore().repository,
		DAGRunLeaseStore: corruptLeaseStore{DAGRunLeaseStore: newTestDAGRunLeaseStore(t.TempDir()), attemptKey: "key-1"},
		Namespaces:       stubNamespaces{scope: weather, stores: &NamespaceStores{DAGRunRepository: weatherRuns.repository}},
	})

	resp, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
		WorkerId: "worker-1",
		Stats: &coordinatorv1.WorkerStats{RunningTasks: []*coordinatorv1.RunningTask{{
			DagName: "forecast", DagRunId: "run-1", AttemptKey: "key-1",
			Namespace: convert.NamespaceScopeToProto(weather),
		}}},
	})
	require.NoError(t, err)
	assert.Empty(t, resp.CancelledRuns)
}

// A call that names a namespace the coordinator does not serve is refused.
func TestHandlerRefusesUnservedNamespace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	unknown := &coordinatorv1.NamespaceScope{NamespaceId: "unknown"}

	_, err := NewHandler(HandlerConfig{}).GetDAG(ctx, &coordinatorv1.GetDAGRequest{Name: "forecast", Namespace: unknown})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), err)

	h := NewHandler(HandlerConfig{Namespaces: stubNamespaces{scope: dispatch.NamespaceScope{ID: "weather-id"}}})
	_, err = h.GetDAGRunStatus(ctx, &coordinatorv1.GetDAGRunStatusRequest{DagName: "forecast", DagRunId: "run-1", Namespace: unknown})
	assert.Equal(t, codes.Unavailable, status.Code(err), err)
}

// A worker's read of another namespace's run status names an attempt that it
// holds there, with the worker certificate that accepted it when the call
// carries one. A call on the peer token that names no attempt, as the
// scheduler's and the CLI's, reads any run.
func TestGetDAGRunStatusAuthorizesWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	weather := dispatch.NamespaceScope{ID: "weather-id"}
	runs := newMockDAGRunStore()
	runs.addAttempt(ir.NewDAGRunRef("forecast", "run-1"), &ir.DAGRunStatus{Name: "forecast", DAGRunID: "run-1", Status: ir.Running})
	leases := newTestDAGRunLeaseStore(t.TempDir())
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "key-1", AttemptID: "attempt-1", WorkerID: "worker-1", CertificateID: "cert-a",
		DAGRun: ir.NewDAGRunRef("caller", "run-0"), Namespace: weather, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
	// The worker also holds an attempt of the default namespace.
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
		Namespaces:          stubNamespaces{scope: weather, stores: &NamespaceStores{DAGRunRepository: runs.repository}},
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
		{name: "OtherNamespaceLease", ctx: withCertificate("cert-a"), caller: &coordinatorv1.CallerAttempt{WorkerId: "worker-1", AttemptKey: "key-2", AttemptId: "attempt-2"}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.GetDAGRunStatus(tc.ctx, &coordinatorv1.GetDAGRunStatusRequest{
				DagName: "forecast", DagRunId: "run-1", Namespace: convert.NamespaceScopeToProto(weather), Caller: tc.caller,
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

// A namespace whose event store is not open records no run events, rather
// than recording them in the default namespace's store that an outer context
// names.
func TestNamespaceWithoutEventStoreRecordsNoEvents(t *testing.T) {
	t.Parallel()
	weather := dispatch.NamespaceScope{ID: "weather-id"}
	h := NewHandler(HandlerConfig{
		EventService: eventstore.New(nil),
		Namespaces:   stubNamespaces{scope: weather, stores: &NamespaceStores{}},
	})

	scoped, err := h.inNamespace(h.eventContext(t.Context()), weather)
	require.NoError(t, err)
	_, _, ok := eventstore.FromContext(scoped)
	assert.False(t, ok)

	defaults, err := h.inNamespace(scoped, dispatch.NamespaceScope{})
	require.NoError(t, err)
	service, _, ok := eventstore.FromContext(defaults)
	require.True(t, ok)
	assert.Same(t, h.defaults.EventService, service)
}
