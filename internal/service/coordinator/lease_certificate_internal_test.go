// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A run heartbeat counts for a run only with the worker certificate that
// accepted it: one with another certificate that names the run's worker
// leaves the lease as it was. A call on the peer token counts as before
// (Spec 108 §Runs of a Certificate).
func TestRunHeartbeatNeedsLeaseCertificate(t *testing.T) {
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
