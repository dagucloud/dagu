// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Only the coordinator's refusal of a revoked certificate counts as a
// removal, whatever wraps it.
func TestIsWorkerRemoved(t *testing.T) {
	t.Parallel()
	removed := status.Error(codes.Unauthenticated, removedWorkerMessage)
	assert.True(t, IsWorkerRemoved(removed))
	assert.True(t, IsWorkerRemoved(fmt.Errorf("heartbeat failed: %w", removed)))
	assert.False(t, IsWorkerRemoved(status.Error(codes.PermissionDenied, removedWorkerMessage)))
	assert.False(t, IsWorkerRemoved(status.Error(codes.Unauthenticated, "the peer token does not match the coordinator's peer token")))
	assert.False(t, IsWorkerRemoved(errors.New(removedWorkerMessage)))
	assert.False(t, IsWorkerRemoved(nil))
}

// endedStream is a client stream whose call ended with err.
type endedStream struct {
	grpc.ClientStream
	err error
}

func (s endedStream) RecvMsg(any) error { return s.err }

// A stream whose context ends before its refusal is read still reports the
// refusal: the end releases the stream on its link, and the read reports
// its status (Spec 108 §Removed Worker).
func TestStreamReportsAfterContextEnd(t *testing.T) {
	t.Parallel()
	var refusals int
	config := DefaultConfig()
	config.onRemoved = func() { refusals++ }
	link := &connLink{transport: newClientTransport(config), address: "coordinator:50055"}
	link.begin()
	s := &reportingStream{
		ClientStream: endedStream{err: status.Error(codes.Unauthenticated, removedWorkerMessage)},
		link:         link,
		ctx:          t.Context(),
		method:       coordinatorv1.CoordinatorService_StreamLogs_FullMethodName,
		peer:         &peer.Peer{},
		stop:         func() bool { return true },
	}

	s.release()
	assert.Error(t, s.RecvMsg(&emptypb.Empty{}))
	assert.Equal(t, 1, refusals)
	assert.Zero(t, link.inflight, "the stream ends on its link once")
}

// The start confirmation asks the coordinators at the addresses the client
// dials, in their configured order, with the default port filled in, and
// names another Dagu by the address it dialed (Spec 108 §Worker Start).
func TestNewWorkerClientProbesRegistryAddresses(t *testing.T) {
	t.Parallel()
	config := DefaultConfig().WithWorkerCertificate(tls.Certificate{}, nil)
	var probed []string
	_, otherDagu, err := newWorkerClient(t.Context(), []string{"127.0.0.1", "coordinator-b:50056"}, config, func() {},
		func(_ context.Context, _ *Config, address string) (bool, error) {
			probed = append(probed, address)
			return false, ErrInviteCAMismatch
		})
	assert.ErrorIs(t, err, ErrInviteCAMismatch)
	assert.Equal(t, []string{"127.0.0.1:50055", "coordinator-b:50056"}, probed)
	assert.Equal(t, "127.0.0.1:50055", otherDagu)
}

// The check's answer for a certificate refused as revoked gives the next
// step for where the worker runs, as the worker's own exit does (Spec 108
// §Messages).
func TestRemovedWorkerCheckAnswer(t *testing.T) {
	t.Parallel()
	assert.Equal(t, removedWorkerCheckAnswer, removedWorkerAnswer(coordinatorv1.HostEnvironment_HOST_ENVIRONMENT_HOST))
	assert.Equal(t, removedWorkerCheckAnswer, removedWorkerAnswer(coordinatorv1.HostEnvironment_HOST_ENVIRONMENT_CONTAINER))
	assert.Equal(t, removedWorkerCheckAnswerKubernetes, removedWorkerAnswer(coordinatorv1.HostEnvironment_HOST_ENVIRONMENT_KUBERNETES))
	assert.Equal(t, removedWorkerAnswer(ProcessEnvironment()), removedWorkerError{}.Error())
}

// A renewal reply counts only when it renews the worker's certificate: same
// certificate ID, invite, and key, from the worker's CA, for client
// authentication only, and expiring no earlier (Spec 108 §Renewal).
func TestCheckRenewal(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	issuedAt := time.Now().Truncate(time.Second)
	der, _, err := ca.issueWorkerCertificate(key.Public(), "cert-1", "invite-1", issuedAt)
	require.NoError(t, err)
	current := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	issue := func(ca *PeerCA, key crypto.PublicKey, certID, inviteID string, at time.Time) []byte {
		der, _, err := ca.issueWorkerCertificate(key, certID, inviteID, at)
		require.NoError(t, err)
		return der
	}

	for _, tc := range []struct {
		name    string
		reply   []byte
		wantErr string
	}{
		{name: "Renewal", reply: issue(ca, key.Public(), "cert-1", "invite-1", issuedAt.Add(time.Hour))},
		{name: "OtherKey", reply: issue(ca, otherKey.Public(), "cert-1", "invite-1", issuedAt.Add(time.Hour)), wantErr: "another key"},
		{name: "OtherCertificateID", reply: issue(ca, key.Public(), "cert-2", "invite-1", issuedAt.Add(time.Hour)), wantErr: "another certificate ID"},
		{name: "OtherInvite", reply: issue(ca, key.Public(), "cert-1", "invite-2", issuedAt.Add(time.Hour)), wantErr: "another certificate ID or invite"},
		{name: "OtherCA", reply: issue(newTestCA(t), key.Public(), "cert-1", "invite-1", issuedAt.Add(time.Hour)), wantErr: "does not chain"},
		{name: "Earlier", reply: issue(ca, key.Public(), "cert-1", "invite-1", issuedAt.Add(-time.Hour)), wantErr: "expires earlier"},
		{name: "Unreadable", reply: []byte("not a certificate"), wantErr: "cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renewed, err := checkRenewal(tc.reply, current, ca.cert)
			if tc.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, tc.reply, renewed.Raw)
				return
			}
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}
