// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// With coordinator.require_token off, a claim token proves no credential,
// since whoever reaches the port can claim a run. The mint needs a credential
// that the connection or the call proved. Each case is a real connection
// through the peer token check, as the coordinator command serves it.
func TestMintIdentityTokenCallers(t *testing.T) {
	t.Parallel()
	const token = "generated"
	peerCA := newTestCA(t)
	ownCA := newTestCA(t)
	ownClient := clientCertificateFrom(t, ownCA)
	workerCert := workerCertificateFrom(t, peerCA)
	coordinatorCert, err := peerCA.issueCoordinatorCertificate(t.Context(), nil)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		// server and peerCA are what the coordinator serves with: nothing for
		// h2c, own certificates, or built-in TLS.
		server credentials.TransportCredentials
		peerCA *PeerCA
		// client is the certificate that the worker presents, if any.
		client *tls.Certificate
		token  string
		// require is coordinator.require_token.
		require bool
		want    codes.Code
		hint    string
	}{
		"Plaintext":               {want: codes.PermissionDenied, hint: "peer.client_ca_file"},
		"PlaintextWithPeerCA":     {server: builtinCredentials(t, peerCA), peerCA: peerCA, want: codes.PermissionDenied, hint: "dagu worker invite"},
		"PlaintextWrongPeerToken": {token: "other", want: codes.PermissionDenied},
		"PlaintextPeerToken":      {token: token, want: codes.OK},
		// What a worker gets for its invite.
		"WorkerCertificate":              {server: builtinCredentials(t, peerCA), peerCA: peerCA, client: &workerCert, want: codes.OK},
		"WorkerCertificateTokenRequired": {server: builtinCredentials(t, peerCA), peerCA: peerCA, client: &workerCert, require: true, want: codes.OK},
		"OwnCertificatesMutualTLS":       {server: ownCertificates(t, ownCA), client: &ownClient, want: codes.OK},
		// Nothing verified the certificate, so the worker proved nothing.
		"OwnCertificatesWithoutClientCA": {server: ownCertificates(t, nil), client: &ownClient, want: codes.PermissionDenied, hint: "peer.client_ca_file"},
		// peer.client_ca_file is no substitute for a required peer token.
		"OwnCertificatesTokenRequired": {server: ownCertificates(t, ownCA), client: &ownClient, require: true, want: codes.Unauthenticated},
		// The peer CA also signs the certificate that a coordinator serves
		// with. It allows no client authentication, so no handshake takes it.
		"CoordinatorCertificateBuiltinTLS": {server: builtinCredentials(t, peerCA), peerCA: peerCA, client: &coordinatorCert, want: codes.Unavailable},
		"CoordinatorCertificateMutualTLS":  {server: ownCertificates(t, peerCA), client: &coordinatorCert, want: codes.Unavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			f.h.peerCA = tc.peerCA
			f.h.removals.load(nil)
			if tc.client == &workerCert {
				// Only the certificate that claimed a run gets its tokens.
				f.enrollWorker(t, peerCA)
			}
			run := f.start(t, f.backupTask())
			run.report(t, ir.Running, node("upload", ir.NodeRunning, 2))
			auth := NewPeerTokenAuth(token, false, tc.require)
			auth.AcceptWorkerCertificates(f.h)
			client := serveToWorker(t, f.h, auth, tc.server, tc.client, tc.token)

			_, err := client.MintIdentityToken(f.ctx, &coordinatorv1.MintIdentityTokenRequest{
				Provider: "aws", StepName: "upload", StepRetry: 2, WorkerId: identityWorker,
				AttemptKey: run.task.AttemptKey, AttemptId: run.task.AttemptId, ClaimToken: run.task.ClaimToken,
			})
			assert.Equal(t, tc.want, status.Code(err), "%v", err)
			if tc.hint != "" {
				assert.ErrorContains(t, err, tc.hint)
			}
			if tc.token != token && tc.want != codes.Unavailable {
				_, err = client.ListInvites(f.ctx, &coordinatorv1.ListInvitesRequest{})
				assert.ErrorContains(t, err, "peer token", "administration needs it")
			}
		})
	}
}

// ownCertificates returns the server credentials of a coordinator with its own
// certificate, and with clientCA as peer.client_ca_file unless it is nil.
func ownCertificates(t *testing.T, clientCA *PeerCA) credentials.TransportCredentials {
	t.Helper()
	cert, err := newTestCA(t).issueCoordinatorCertificate(t.Context(), nil)
	require.NoError(t, err)
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	if clientCA != nil {
		config.ClientAuth, config.ClientCAs = tls.RequireAndVerifyClientCert, certPool(clientCA.cert)
	}
	return credentials.NewTLS(config)
}

// workerCertificateFrom returns the certificate that ca issues to a worker that
// joins with an invite.
func workerCertificateFrom(t *testing.T, ca *PeerCA) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, _, err := ca.issueWorkerCertificate(key.Public(), "cert-1", "invite-1", time.Now())
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// clientCertificateFrom returns a client certificate that ca signed, as a
// company's own CA issues it.
func clientCertificateFrom(t *testing.T, ca *PeerCA) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "worker"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, key.Public(), ca.key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// serveToWorker serves h with creds behind auth, and returns a client that
// presents cert and token, each unless it is empty.
func serveToWorker(t *testing.T, h *Handler, auth *PeerTokenAuth, creds credentials.TransportCredentials, cert *tls.Certificate, token string) coordinatorv1.CoordinatorServiceClient {
	t.Helper()
	opts := []grpc.ServerOption{grpc.ChainUnaryInterceptor(auth.UnaryInterceptor())}
	if creds != nil {
		opts = append(opts, grpc.Creds(creds))
	}
	server := grpc.NewServer(opts...)
	coordinatorv1.RegisterCoordinatorServiceServer(server, h)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	transport := insecure.NewCredentials()
	if cert != nil {
		transport = credentials.NewTLS(&tls.Config{
			// Sends the certificate whatever CAs the coordinator names.
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil },
			InsecureSkipVerify:   true, //nolint:gosec // The test is about the client's certificate.
			MinVersion:           tls.VersionTLS12,
		})
	}
	conn, err := grpc.NewClient(listener.Addr().String(),
		grpc.WithTransportCredentials(transport), grpc.WithPerRPCCredentials(newPeerTokenCredentials(token, "")))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return coordinatorv1.NewCoordinatorServiceClient(conn)
}
