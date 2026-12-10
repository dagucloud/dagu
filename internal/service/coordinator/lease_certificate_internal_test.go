// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A lease that the stale-run check writes again, for a run with no lease
// that a fresh worker heartbeat still lists, names the certificate that
// accepted the run: the one the run's status records, or else the one of
// the heartbeat that confirmed the run. The worker's run heartbeats then
// keep counting for its run (Spec 108 §Runs of a Certificate).
func TestRestoredLeaseKeepsAcceptingCertificate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		inStatus bool
	}{
		{name: "FromStatus", inStatus: true},
		{name: "FromHeartbeat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ca, err := LoadOrCreatePeerCA(filepath.Join(t.TempDir(), "peer", "ca.pem"))
			require.NoError(t, err)
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err)
			der, _, err := ca.issueWorkerCertificate(key.Public(), "cert-a", "invite-1", time.Now())
			require.NoError(t, err)
			cert, err := x509.ParseCertificate(der)
			require.NoError(t, err)
			workerCtx := peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
				State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert, ca.cert}}},
			}})

			store := newMockDAGRunStore()
			baseDir := filepath.Join(t.TempDir(), "distributed")
			leaseStore := newTestDAGRunLeaseStore(baseDir)
			heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
			h := NewHandler(HandlerConfig{
				DAGRunRepository:        store.repository,
				WorkerHeartbeatStore:    heartbeatStore,
				DAGRunLeaseStore:        leaseStore,
				StaleHeartbeatThreshold: time.Minute,
				StaleLeaseThreshold:     time.Second,
				PeerCA:                  ca,
			})
			status := &ir.DAGRunStatus{
				Name: "lease-dag", DAGRunID: "run-lease", AttemptID: "attempt-1", AttemptKey: "lease-key-1",
				Status: ir.Running, WorkerID: "worker-1", Nodes: []*ir.Node{{Status: ir.NodeRunning}},
			}
			if tc.inStatus {
				status.CertificateID = "cert-a"
			}
			store.addAttempt(ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}, status)
			task := &dispatch.RunningTask{DAGRunID: "run-lease", DAGName: "lease-dag", AttemptKey: "lease-key-1"}
			require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
				WorkerID: "worker-1", CertificateID: "cert-a", LastHeartbeatAt: time.Now().UTC().UnixMilli(),
				Stats: &dispatch.WorkerStats{RunningTasks: []*dispatch.RunningTask{task}},
			}))

			h.detectStaleLeases(ctx)

			lease, err := leaseStore.Get(ctx, "lease-key-1")
			require.NoError(t, err)
			assert.Equal(t, "cert-a", lease.CertificateID)
			resp, err := h.RunHeartbeat(workerCtx, &coordinatorv1.RunHeartbeatRequest{
				WorkerId:     "worker-1",
				RunningTasks: []*coordinatorv1.RunningTask{{AttemptKey: "lease-key-1", DagRunId: "run-lease", DagName: "lease-dag"}},
			})
			require.NoError(t, err)
			assert.False(t, slices.ContainsFunc(resp.CancelledRuns, func(run *coordinatorv1.CancelledRun) bool {
				return run.AttemptKey == "lease-key-1"
			}), "the worker's own run is not cancelled")
		})
	}
}

// A run heartbeat counts for a run only with the worker certificate that
// accepted it: one with another certificate that names the run's worker
// leaves the lease as it was. A call on the peer token counts as before
// (Spec 108 §Runs of a Certificate).
func TestRunHeartbeatNeedsLeaseCertificate(t *testing.T) {
	t.Parallel()

	f := newRemovalFixture(t)
	a, b := f.enroll(t, "worker-a"), f.enroll(t, "worker-b")

	for _, tc := range []struct {
		name      string
		ctx       context.Context
		refreshed bool
	}{
		{name: "AcceptingCertificate", ctx: a.ctx, refreshed: true},
		{name: "OtherCertificate", ctx: b.ctx},
		{name: "PeerToken", ctx: t.Context(), refreshed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-" + tc.name
			f.lease(t, a, runID)
			_, err := f.h.RunHeartbeat(tc.ctx, &coordinatorv1.RunHeartbeatRequest{
				WorkerId:     a.id,
				RunningTasks: []*coordinatorv1.RunningTask{{AttemptKey: attemptKeyOf(runID), DagRunId: runID, DagName: "dag"}},
			})
			require.NoError(t, err)
			lease, err := f.leases.Get(t.Context(), attemptKeyOf(runID))
			require.NoError(t, err)
			assert.Equal(t, tc.refreshed, lease.LastHeartbeatAt > f.now.UnixMilli())
		})
	}
}

// A worker certificate lists only the workers that use it, so it learns no
// other worker's ID or runs. The peer token lists every worker (Spec 108
// §Runs of a Certificate).
func TestGetWorkersForWorkerCertificate(t *testing.T) {
	t.Parallel()

	f := newRemovalFixture(t)
	a, b := f.enroll(t, "worker-a"), f.enroll(t, "worker-b")
	f.heartbeat(t, f.h, a, "run-1")
	f.heartbeat(t, f.h, b, "run-2")

	listed := func(ctx context.Context) []string {
		t.Helper()
		resp, err := f.h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		var ids []string
		for _, worker := range resp.Workers {
			ids = append(ids, worker.WorkerId)
		}
		return ids
	}
	assert.Equal(t, []string{a.id}, listed(a.ctx))
	assert.ElementsMatch(t, []string{a.id, b.id}, listed(t.Context()))
}

// A status report while the run's lease lasts records the certificate that
// accepted the run in the run's status. Once the run ended and its lease is
// gone, a report counts only with that certificate: a follow-up report from
// it is written, and one from another certificate is refused (Spec 108 §Runs
// of a Certificate).
func TestReportStatusKeepsAcceptingCertificate(t *testing.T) {
	t.Parallel()

	f := newRemovalFixture(t)
	a, b := f.enroll(t, "worker-a"), f.enroll(t, "worker-b")
	ref := ir.DAGRunRef{Name: "dag", ID: "run-1"}
	run := func(status ir.Status, errText string) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{
			Name: "dag", DAGRunID: "run-1", AttemptID: "attempt-1", AttemptKey: attemptKeyOf("run-1"),
			WorkerID: a.id, Status: status, Error: errText,
		}
	}
	report := func(ctx context.Context, status *ir.DAGRunStatus) bool {
		t.Helper()
		reported, err := convert.DAGRunStatusToProto(status)
		require.NoError(t, err)
		resp, err := f.h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: reported, WorkerId: a.id})
		require.NoError(t, err)
		return resp.Accepted
	}
	attempt := f.runs.addAttempt(ref, run(ir.Running, ""))
	f.lease(t, a, "run-1")

	require.True(t, report(a.ctx, run(ir.Running, "")))
	stored, err := attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, a.certID, stored.CertificateID)

	require.True(t, report(a.ctx, run(ir.Failed, "first")))
	_, err = f.leases.Get(t.Context(), attemptKeyOf("run-1"))
	require.Error(t, err, "a run that ended keeps no lease")

	assert.False(t, report(b.ctx, run(ir.Failed, "from another certificate")))
	assert.True(t, report(a.ctx, run(ir.Failed, "follow-up")))
	stored, err = attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "follow-up", stored.Error)
	assert.Equal(t, a.certID, stored.CertificateID)
}

// A lease written again from a worker's status report names the reporting
// certificate, so the worker's later calls for the run pass (Spec 108 §Runs
// of a Certificate).
func TestLeaseFromStatusNamesReportingCertificate(t *testing.T) {
	t.Parallel()

	f := newRemovalFixture(t)
	a := f.enroll(t, "worker-a")
	f.h.attemptOwnership().syncFromStatus(a.ctx, a.id, &ir.DAGRunStatus{
		Name: "dag", DAGRunID: "run-1", AttemptID: "attempt-1", AttemptKey: attemptKeyOf("run-1"),
		Status: ir.Running, WorkerID: a.id,
	}, "attempt-1")

	lease, err := f.leases.Get(t.Context(), attemptKeyOf("run-1"))
	require.NoError(t, err)
	assert.Equal(t, a.certID, lease.CertificateID)
	assert.True(t, f.h.heldByCaller(a.ctx, lease))
}
