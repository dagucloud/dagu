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
	authErr := func(ctx context.Context) error {
		_, err := auth.authorize(ctx, method)
		return err
	}

	for want, err := range map[string]error{
		"own_certificates":    withoutCA(coordinatorv1.BuiltinTLSReason_BUILTIN_TLS_REASON_OWN_CERTIFICATES),
		"ca_unavailable":      withoutCA(coordinatorv1.BuiltinTLSReason_BUILTIN_TLS_REASON_CA_UNAVAILABLE),
		"peer_token_missing":  authErr(context.Background()),
		"peer_token_mismatch": authErr(wrongToken),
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

// A refused caller is told what to run or set, with the address it dialed, and
// nothing about where the coordinator keeps its generated token.
func TestCredentialRefusalGuidance(t *testing.T) {
	t.Parallel()

	const (
		poll    = coordinatorv1.CoordinatorService_Poll_FullMethodName
		missing = "the coordinator requires a credential, and this call has none. "
		invite  = "For a worker, run 'dagu worker invite --address %s' on the coordinator's host, and start the worker with the command it prints. " +
			"For any other process, set peer.token to the coordinator's peer token"
	)
	withPeerCA := NewPeerTokenAuth("token", false, true)
	withPeerCA.AcceptWorkerCertificates(NewHandler(HandlerConfig{PeerCA: newTestCA(t)}))
	withoutPeerCA := NewPeerTokenAuth("token", false, true)

	for name, tc := range map[string]struct {
		auth   *PeerTokenAuth
		method string
		call   []string
		want   string
	}{
		"Worker":        {auth: withPeerCA, method: poll, call: []string{":authority", "coord.example.com:50055"}, want: missing + fmt.Sprintf(invite, "coord.example.com:50055")},
		"IPv6":          {auth: withPeerCA, method: poll, call: []string{":authority", "[2001:db8::1]:50055"}, want: missing + fmt.Sprintf(invite, `"[2001:db8::1]:50055"`)},
		"AddressUnfit":  {auth: withPeerCA, method: poll, call: []string{":authority", "$(id):50055"}, want: missing + fmt.Sprintf(invite, "<host:port>")},
		"WrongToken":    {auth: withPeerCA, method: poll, call: []string{peerTokenMetadataKey, "other"}, want: "the peer token does not match the coordinator's peer token. " + fmt.Sprintf(invite, "<host:port>")},
		"WithoutPeerCA": {auth: withoutPeerCA, method: poll, want: missing + "Set peer.token to the coordinator's peer token, or set peer.client_ca_file on the coordinator and peer.cert_file and peer.key_file on this process"},
		// Only the peer token makes these calls.
		"Administration": {auth: withPeerCA, method: coordinatorv1.CoordinatorService_CreateInvite_FullMethodName, want: "the coordinator requires a peer token: set peer.token"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(tc.call...))
			_, err := tc.auth.authorize(ctx, tc.method)
			assert.Equal(t, codes.Unauthenticated, status.Code(err))
			assert.Equal(t, tc.want, status.Convert(err).Message())
		})
	}
}
