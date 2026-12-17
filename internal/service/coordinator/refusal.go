// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// refusalDomain marks the reason a coordinator attaches to its refusals.
const refusalDomain = "coordinator.dagu"

// The reasons of the refusals that a caller acts on.
const (
	reasonOwnCertificates    = "own_certificates"
	reasonCAUnavailable      = "ca_unavailable"
	reasonPeerAuthMissing    = "peer_token_missing"
	reasonPeerAuthMismatch   = "peer_token_mismatch"
	reasonRequireTLS         = "require_tls"
	reasonPeerAuthWorker     = "peer_token_worker"
	reasonCertificateChanged = "certificate_changed"
	reasonRetryLater         = "retry_later"
	reasonDispatchNoWorkers  = "dispatch_no_available_workers"
)

// legacyPeerTokenMissing is how coordinators of an earlier release refuse
// a call without the peer token.
const legacyPeerTokenMissing = "the coordinator requires a peer token: set peer.token, or let this process read the coordinator's data directory"

// refusal is a coordinator's refusal of a call: its code and message.
type refusal struct {
	code    codes.Code
	message string
}

// refusalReasons names the refusals of coordinators that attach no
// reason, as those of an earlier release.
var refusalReasons = map[refusal]string{
	{codes.FailedPrecondition, ownCertificatesMessage}: reasonOwnCertificates,
	{codes.FailedPrecondition, caUnavailableMessage}:   reasonCAUnavailable,
	{codes.Unauthenticated, peerTokenMissingMessage}:   reasonPeerAuthMissing,
	{codes.Unauthenticated, legacyPeerTokenMissing}:    reasonPeerAuthMissing,
	{codes.Unauthenticated, peerTokenMismatchMessage}:  reasonPeerAuthMismatch,
	{codes.Unauthenticated, requireTLSMessage}:         reasonRequireTLS,
	{codes.FailedPrecondition, peerTokenWorkerMessage}: reasonPeerAuthWorker,
}

// reasonedRefusal returns a refusal with code and message that carries reason,
// so a caller does not depend on the message.
func reasonedRefusal(code codes.Code, reason, message string) error {
	st, err := status.New(code, message).WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: refusalDomain})
	if err != nil {
		return status.Error(code, message)
	}
	return st.Err()
}

// RefusalReason returns why a coordinator refused an invite, removal, or
// join readiness call, as a stable name such as "own_certificates" or
// "require_tls", or "" for an error it does not name.
func RefusalReason(err error) string {
	// The status itself, not one that FromError builds around the message
	// of an error that wraps it.
	var withStatus interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &withStatus) {
		return ""
	}
	st := withStatus.GRPCStatus()
	if reason := detailReason(st); reason != "" {
		return reason
	}
	return refusalReasons[refusal{st.Code(), st.Message()}]
}

// detailReason returns the reason st carries as a status detail, or "" for
// none, as in a refusal of a coordinator of an earlier release.
func detailReason(st *status.Status) string {
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.Domain == refusalDomain {
			return info.Reason
		}
	}
	return ""
}

// dispatchOutcomeUnknown identifies RPC failures that can hide an accepted task.
func dispatchOutcomeUnknown(err error) bool {
	st, ok := status.FromError(err)
	if !ok || RefusalReason(err) == reasonDispatchNoWorkers {
		return false
	}
	code := st.Code()
	return code == codes.Canceled || code == codes.DeadlineExceeded ||
		code == codes.Unavailable || code == codes.Internal || code == codes.Unknown
}

type dispatchOutcomeError struct {
	cause   error
	unknown bool
}

func (e *dispatchOutcomeError) Error() string { return e.cause.Error() }
func (e *dispatchOutcomeError) Unwrap() error { return e.cause }

// DispatchOutcomeUnknown reports whether a dispatch response leaves admission uncertain.
func DispatchOutcomeUnknown(err error) bool {
	if outcome, ok := errors.AsType[*dispatchOutcomeError](err); ok {
		return outcome.unknown
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return dispatchOutcomeUnknown(err)
}
