// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Each refusal a caller acts on, as the coordinator makes it, has its name,
// also when an error wraps it.
func TestRefusalReason(t *testing.T) {
	t.Parallel()

	withoutCA := func(reason coordinatorv1.BuiltinTLSReason) error {
		h := NewHandler(HandlerConfig{JoinReadiness: JoinReadinessConfig{BuiltinTLSReason: reason}})
		_, err := h.CreateInvite(t.Context(), &coordinatorv1.CreateInviteRequest{})
		return err
	}
	auth := NewPeerTokenAuth("token", true, false)
	method := coordinatorv1.CoordinatorService_CreateInvite_FullMethodName
	wrongToken := metadata.NewIncomingContext(t.Context(), metadata.Pairs(peerTokenMetadataKey, "other"))

	for want, err := range map[string]error{
		"own_certificates":    withoutCA(coordinatorv1.BuiltinTLSReason_BUILTIN_TLS_REASON_OWN_CERTIFICATES),
		"ca_unavailable":      withoutCA(coordinatorv1.BuiltinTLSReason_BUILTIN_TLS_REASON_CA_UNAVAILABLE),
		"peer_token_missing":  auth.authorize(context.Background(), method),
		"peer_token_mismatch": auth.authorize(wrongToken, method),
		"require_tls":         fmt.Errorf("get join readiness: %w", requireTLS(context.Background(), method)),
	} {
		assert.Equal(t, want, RefusalReason(err), "%v", err)
	}
	assert.Empty(t, RefusalReason(fmt.Errorf("no coordinators available")))
}

// The reason travels as a status detail, so it survives a reworded
// message, and a coordinator of an earlier release that attaches none is
// still named by its message.
func TestRefusalReasonDetail(t *testing.T) {
	t.Parallel()

	reworded := reasonedRefusal(codes.FailedPrecondition, reasonOwnCertificates, "a reworded message")
	assert.Equal(t, reasonOwnCertificates, RefusalReason(reworded))
	assert.Equal(t, reasonCAUnavailable, RefusalReason(status.Error(codes.FailedPrecondition, caUnavailableMessage)))
	assert.Empty(t, RefusalReason(status.Error(codes.FailedPrecondition, "a reworded message")))
	assert.Equal(t, reasonPeerAuthMissing, RefusalReason(status.Error(codes.Unauthenticated, legacyPeerTokenMissing)))
}

// A refused call is told the setting to change, and where an invite helps, the
// command to run with the address it dialed. It learns nothing about where the
// coordinator keeps its generated token.
func TestPeerTokenRefusalGuidance(t *testing.T) {
	t.Parallel()

	const (
		poll    = coordinatorv1.CoordinatorService_Poll_FullMethodName
		missing = "the coordinator requires a peer token: set peer.token"
	)
	withPeerCA := NewPeerTokenAuth("token", false, true)
	withPeerCA.AcceptWorkerCertificates(NewHandler(HandlerConfig{PeerCA: newTestCA(t)}))

	refusal := func(auth *PeerTokenAuth, method string, call ...string) string {
		err := auth.authorize(metadata.NewIncomingContext(t.Context(), metadata.Pairs(call...)), method)
		assert.Equal(t, codes.Unauthenticated, status.Code(err))
		return status.Convert(err).Message()
	}
	for dialed, want := range map[string]string{
		"coord.example.com:50055": "coord.example.com:50055",
		"[2001:db8::1]:50055":     `"[2001:db8::1]:50055"`,
		// No worker on another host can dial these.
		"127.0.0.1:50055": "<host:port>",
		"localhost:50055": "<host:port>",
		"0.0.0.0:50055":   "<host:port>",
		"$(id):50055":     "<host:port>",
	} {
		hint := ". A worker can join with an invite instead: run 'dagu worker invite --address " + want + "' on the coordinator's host"
		assert.Equal(t, missing+hint, refusal(withPeerCA, poll, ":authority", dialed))
		assert.Equal(t, "the peer token does not match the coordinator's peer token"+hint,
			refusal(withPeerCA, poll, ":authority", dialed, peerTokenMetadataKey, "other"))
	}
	assert.Equal(t, missing, refusal(NewPeerTokenAuth("token", false, true), poll), "no invites without a peer CA")
	assert.Equal(t, missing, refusal(withPeerCA, coordinatorv1.CoordinatorService_CreateInvite_FullMethodName), "an invite does not admit administration")
}
