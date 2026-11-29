// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/persis"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

const (
	// renewalNeedsCertificateMessage refuses a renewal without a worker
	// certificate.
	renewalNeedsCertificateMessage = "renewal needs a worker certificate"
	// noExpiryRenewalMessage refuses the renewal of a certificate with no
	// expiry date.
	noExpiryRenewalMessage = "this worker certificate does not expire, so it is not renewed"
	// removingRenewalMessage refuses the renewal of a certificate in
	// removal.
	removingRenewalMessage = "this worker is being removed, so its certificate is not renewed"
	// prunedRenewalMessage refuses the renewal of a certificate whose record
	// was pruned, until a heartbeat writes it again.
	prunedRenewalMessage = "the coordinator has no record of this worker certificate yet; try again after the next heartbeat"
)

// RenewCertificate issues the calling worker certificate again for the same
// certificate ID, invite, and key, valid for workerCertLifetime from now.
// It records the new expiry before it returns the certificate, and returns
// none for a certificate in removal.
func (h *Handler) RenewCertificate(ctx context.Context, _ *coordinatorv1.RenewCertificateRequest) (*coordinatorv1.RenewCertificateResponse, error) {
	if err := h.requirePeerCA(); err != nil {
		return nil, err
	}
	cert := h.callerCertificate(ctx)
	if cert == nil {
		return nil, status.Error(codes.Unauthenticated, renewalNeedsCertificateMessage)
	}
	if certificateExpiry(cert).IsZero() {
		return nil, status.Error(codes.FailedPrecondition, noExpiryRenewalMessage)
	}
	certID := cert.Subject.CommonName
	if removal, ok := h.removals.get(certID); ok {
		return nil, renewalRefusal(removal.State)
	}

	issuedAt := h.clock().UTC().Truncate(time.Second)
	der, expiresAt, err := h.peerCA.issueWorkerCertificate(cert.PublicKey, certID, certificateInviteID(cert), issuedAt)
	if err != nil {
		logger.Error(ctx, "Failed to renew a worker certificate", slog.String("certificate-id", certID), tag.Error(err))
		return nil, status.Error(codes.Internal, "failed to renew the worker certificate")
	}
	record, err := h.workerCertificates.Renew(ctx, certID, expiresAt)
	if err == nil && record.State == persis.WorkerCertificateActive {
		// A removal that began while the renewal was recorded keeps the new
		// certificate from being handed out.
		record, err = h.workerCertificates.Get(ctx, certID)
	}
	switch {
	case errors.Is(err, persis.ErrWorkerCertificateNotFound):
		return nil, status.Error(codes.FailedPrecondition, prunedRenewalMessage)
	case err != nil:
		logger.Error(ctx, "Failed to record a worker certificate renewal", slog.String("certificate-id", certID), tag.Error(err))
		return nil, status.Error(codes.Internal, "failed to record the worker certificate renewal")
	case record.State != persis.WorkerCertificateActive:
		h.removals.apply(removalOf(record))
		return nil, renewalRefusal(record.State)
	}
	logger.Info(ctx, "Worker certificate renewed",
		slog.String("certificate-id", certID),
		slog.Time("expires-at", expiresAt),
	)
	return &coordinatorv1.RenewCertificateResponse{Certificate: der}, nil
}

// renewalRefusal is the refusal of a renewal of a certificate in state, which
// is in removal.
func renewalRefusal(state persis.WorkerCertificateState) error {
	if state == persis.WorkerCertificateRevoked {
		return status.Error(codes.Unauthenticated, removedWorkerMessage)
	}
	return status.Error(codes.FailedPrecondition, removingRenewalMessage)
}
