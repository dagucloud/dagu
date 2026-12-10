// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/persis"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// afterRenew runs hook once, after the store recorded a renewal.
type afterRenew struct {
	persis.WorkerCertificateStore
	hook func()
}

func (s *afterRenew) Renew(ctx context.Context, id string, expiresAt time.Time) (persis.WorkerCertificate, error) {
	cert, err := s.WorkerCertificateStore.Renew(ctx, id, expiresAt)
	if hook := s.hook; hook != nil {
		s.hook = nil
		hook()
	}
	return cert, err
}

// A removal that another coordinator begins after the renewal is recorded,
// and before the renewed certificate is returned, keeps it from being
// handed out. The coordinator then knows the certificate to be removing
// (Spec 108 §Renewal).
func TestRemovalDuringRenewal(t *testing.T) {
	t.Parallel()

	f := newRemovalFixture(t)
	w := f.enroll(t, "worker-a")
	f.heartbeat(t, f.h, w)
	other := f.coordinator(t)
	f.h.workerCertificates = &afterRenew{WorkerCertificateStore: f.certs, hook: func() {
		resp, err := other.RemoveWorker(t.Context(), &coordinatorv1.RemoveWorkerRequest{WorkerId: w.id})
		require.NoError(t, err)
		require.Equal(t, coordinatorv1.WorkerRemovalState_WORKER_REMOVAL_STATE_REMOVING, resp.State)
	}}

	resp, err := f.h.RenewCertificate(w.ctx, &coordinatorv1.RenewCertificateRequest{})
	assert.Nil(t, resp)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, removingRenewalMessage, status.Convert(err).Message())
	removal, ok := f.h.removals.get(w.certID)
	require.True(t, ok)
	assert.Equal(t, persis.WorkerCertificateRemoving, removal.State)
}
