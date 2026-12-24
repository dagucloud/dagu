// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

func TestLoadOrCreatePeerToken(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "coordinator", "peer-token")

	first, err := LoadOrCreatePeerToken(path)
	require.NoError(t, err)
	require.NotEmpty(t, first)

	// A second coordinator on the same data directory reads the same token.
	second, err := LoadOrCreatePeerToken(path)
	require.NoError(t, err)
	assert.Equal(t, first, second)

	token, err := readPeerToken(path)
	require.NoError(t, err)
	assert.Equal(t, first, token)
}

// callContext returns the incoming context of a call made with the client's
// peer token credentials.
func callContext(t *testing.T, creds *peerTokenCredentials) context.Context {
	t.Helper()
	md, err := creds.GetRequestMetadata(context.Background())
	require.NoError(t, err)
	return metadata.NewIncomingContext(context.Background(), metadata.New(md))
}

func TestPeerTokenAuth(t *testing.T) {
	t.Parallel()

	const (
		method              = "/coordinator.v1.CoordinatorService/Poll"
		joinReadinessMethod = "/coordinator.v1.CoordinatorService/GetJoinReadiness"
	)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "coordinator", "peer-token")
	token, err := LoadOrCreatePeerToken(tokenFile)
	require.NoError(t, err)
	otherFile := filepath.Join(dir, "other", "peer-token")
	_, err = LoadOrCreatePeerToken(otherFile)
	require.NoError(t, err)
	missingFile := filepath.Join(dir, "missing", "peer-token")

	tests := []struct {
		name       string
		auth       *PeerTokenAuth
		client     *peerTokenCredentials
		method     string
		wantDenied bool
	}{
		{name: "client reads the generated token", auth: NewPeerTokenAuth(token, false, true), client: newPeerTokenCredentials("", tokenFile)},
		{name: "configured token", auth: NewPeerTokenAuth("shared", true, true), client: newPeerTokenCredentials("shared", "")},
		{name: "no token is accepted when not required", auth: NewPeerTokenAuth(token, false, false), client: newPeerTokenCredentials("", missingFile)},
		{name: "no token is rejected when required", auth: NewPeerTokenAuth(token, false, true), client: newPeerTokenCredentials("", missingFile), wantDenied: true},
		{name: "another coordinator's generated token is accepted when not required", auth: NewPeerTokenAuth(token, false, false), client: newPeerTokenCredentials("", otherFile)},
		{name: "another generated token is rejected when required", auth: NewPeerTokenAuth(token, false, true), client: newPeerTokenCredentials("", otherFile), wantDenied: true},
		{name: "a token other than the configured one is rejected", auth: NewPeerTokenAuth("shared", true, false), client: newPeerTokenCredentials("other", ""), wantDenied: true},
		{name: "health checks need no token", auth: NewPeerTokenAuth(token, false, true), client: newPeerTokenCredentials("", missingFile), method: "/grpc.health.v1.Health/Check"},
		{name: "join readiness with the token", auth: NewPeerTokenAuth(token, false, false), client: newPeerTokenCredentials("", tokenFile), method: joinReadinessMethod},
		{name: "join readiness needs a token when none is required", auth: NewPeerTokenAuth(token, false, false), client: newPeerTokenCredentials("", missingFile), method: joinReadinessMethod, wantDenied: true},
		{name: "join readiness rejects another generated token", auth: NewPeerTokenAuth(token, false, false), client: newPeerTokenCredentials("", otherFile), method: joinReadinessMethod, wantDenied: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			callMethod := method
			if test.method != "" {
				callMethod = test.method
			}
			_, err := test.auth.authorize(callContext(t, test.client), callMethod)
			if test.wantDenied {
				assert.Equal(t, codes.Unauthenticated, status.Code(err))
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// A coordinator that regenerates its token, after its token file is removed,
// is followed by clients that read the file.
func TestPeerTokenCredentialsRereadFile(t *testing.T) {
	t.Parallel()

	tokenFile := filepath.Join(t.TempDir(), "peer-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("first\n"), 0o600))
	creds := newPeerTokenCredentials("", tokenFile)
	assert.Equal(t, "first", creds.current())

	require.NoError(t, os.WriteFile(tokenFile, []byte("second\n"), 0o600))
	creds.readAt = creds.readAt.Add(-peerTokenRereadInterval)
	assert.Equal(t, "second", creds.current())

	// A failed read keeps the last token.
	require.NoError(t, os.Remove(tokenFile))
	creds.readAt = creds.readAt.Add(-peerTokenRereadInterval)
	assert.Equal(t, "second", creds.current())
}

// A client that dialed before the coordinator wrote its token file picks the
// token up within a second, not after the full re-read interval.
func TestPeerTokenCredentialsRetryMissingFile(t *testing.T) {
	t.Parallel()

	tokenFile := filepath.Join(t.TempDir(), "peer-token")
	creds := newPeerTokenCredentials("", tokenFile)
	assert.Empty(t, creds.current())

	require.NoError(t, os.WriteFile(tokenFile, []byte("generated\n"), 0o600))
	creds.readAt = creds.readAt.Add(-peerTokenRetryInterval)
	assert.Equal(t, "generated", creds.current())
}

func TestReadPeerTokenRejectsNonPrintable(t *testing.T) {
	t.Parallel()

	tokenFile := filepath.Join(t.TempDir(), "peer-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("first\x00second\n"), 0o600))

	_, err := readPeerToken(tokenFile)
	require.Error(t, err)
}

// A client certificate is a credential when the peer CA signed it, or on a
// coordinator without a peer CA, when peer.client_ca_file verified it.
// Administration calls take neither.
func TestPeerTokenAuthClientCertificate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	peerCA, err := LoadOrCreatePeerCA(filepath.Join(dir, "peer", "ca.pem"))
	require.NoError(t, err)
	otherCA, err := LoadOrCreatePeerCA(filepath.Join(dir, "other", "ca.pem"))
	require.NoError(t, err)
	leaf := &x509.Certificate{Subject: pkix.Name{CommonName: "certificate-id"}, NotAfter: time.Now().Add(time.Hour)}
	ctx := workerCertificateContext(leaf, peerCA)

	for _, tc := range []struct {
		name               string
		peerCA             *PeerCA
		want               codes.Code
		wantAdministration codes.Code
	}{
		{name: "peer CA", peerCA: peerCA, want: codes.OK, wantAdministration: codes.PermissionDenied},
		{name: "another peer CA", peerCA: otherCA, want: codes.Unauthenticated, wantAdministration: codes.Unauthenticated},
		{name: "own certificates", want: codes.OK, wantAdministration: codes.Unauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := NewPeerTokenAuth("token", true, true)
			h := NewHandler(HandlerConfig{PeerCA: tc.peerCA})
			h.removals.load(nil)
			auth.AcceptWorkerCertificates(h)
			_, err := auth.authorize(ctx, coordinatorv1.CoordinatorService_Poll_FullMethodName)
			assert.Equal(t, tc.want, status.Code(err))
			_, err = auth.authorize(ctx, coordinatorv1.CoordinatorService_CreateInvite_FullMethodName)
			assert.Equal(t, tc.wantAdministration, status.Code(err))
		})
	}
}

// A call with a worker certificate past its expiry is refused, also on a
// connection whose handshake came before the expiry, except Enroll, which
// its invite admits. A certificate with no expiry date stays accepted
// (Spec 108 §Renewal).
func TestPeerTokenAuthExpiredWorkerCertificate(t *testing.T) {
	t.Parallel()

	const poll = "/coordinator.v1.CoordinatorService/Poll"
	peerCA, err := LoadOrCreatePeerCA(filepath.Join(t.TempDir(), "peer", "ca.pem"))
	require.NoError(t, err)
	h := NewHandler(HandlerConfig{PeerCA: peerCA})
	h.removals.load(nil)
	expiry := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	h.clock = func() time.Time { return expiry.Add(time.Second) }
	auth := NewPeerTokenAuth("token", true, true)
	auth.AcceptWorkerCertificates(h)

	expired := workerCertificateContext(&x509.Certificate{Subject: pkix.Name{CommonName: "expired"}, NotAfter: expiry}, peerCA)
	_, err = auth.authorize(expired, poll)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
	assert.Equal(t, "the worker certificate expired: enroll the worker again", status.Convert(err).Message())
	_, err = auth.authorize(expired, coordinatorv1.CoordinatorService_Enroll_FullMethodName)
	assert.NoError(t, err)

	legacy := workerCertificateContext(&x509.Certificate{Subject: pkix.Name{CommonName: "legacy"}, NotAfter: peerCANoExpiry}, peerCA)
	_, err = auth.authorize(legacy, poll)
	assert.NoError(t, err)
}

// A coordinator says which host calls without a credential and what to run,
// once per host, however often the host calls.
func TestPeerTokenAuthLogsUncredentialed(t *testing.T) {
	t.Parallel()

	logs := &bytes.Buffer{}
	call := func(auth *PeerTokenAuth, addr string) {
		tcp, err := net.ResolveTCPAddr("tcp", addr)
		require.NoError(t, err)
		ctx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithQuiet(), logger.WithWriter(logs)))
		_, _ = auth.authorize(peer.NewContext(ctx, &peer.Peer{Addr: tcp}), coordinatorv1.CoordinatorService_Heartbeat_FullMethodName)
	}

	closed := NewPeerTokenAuth("token", false, true)
	call(closed, "192.0.2.1:4001")
	call(closed, "192.0.2.1:4002")
	call(closed, "192.0.2.2:4001")
	assert.Equal(t, 2, strings.Count(logs.String(), "Coordinator refused a call"))
	assert.Contains(t, logs.String(), `"peer":"192.0.2.1:4001"`)
	assert.Contains(t, logs.String(), `"peer":"192.0.2.2:4001"`)
	assert.Contains(t, logs.String(), "Set peer.token to the coordinator's peer token")

	logs.Reset()
	open := NewPeerTokenAuth("token", false, false)
	call(open, "192.0.2.1:4001")
	call(open, "192.0.2.1:4002")
	assert.Equal(t, 1, strings.Count(logs.String(), "Coordinator accepted a call without a credential"))
	assert.Contains(t, logs.String(), "coordinator.require_token: true")

	// Many hosts do not fill the log.
	logs.Reset()
	for i := range 2 * maxUncredentialedLogs {
		call(closed, fmt.Sprintf("198.51.100.%d:4001", i))
	}
	assert.LessOrEqual(t, strings.Count(logs.String(), "Coordinator refused a call"), maxUncredentialedLogs)
}

// workerCertificateContext is the context of a call over TLS whose client
// certificate leaf chains to ca.
func workerCertificateContext(leaf *x509.Certificate, ca *PeerCA) context.Context {
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, ca.cert}}},
	}})
}
