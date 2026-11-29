// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// workerCertLifetime is how long a worker certificate is valid after it is
// issued or renewed.
const workerCertLifetime = 90 * 24 * time.Hour

// renew renews the worker certificate cert for key and returns the renewed
// certificate.
func (s peerTLSServer) renew(t *testing.T, cert *x509.Certificate, key *ecdsa.PrivateKey) (*x509.Certificate, error) {
	t.Helper()
	resp, err := s.workerClient(t, cert.Raw, key).RenewCertificate(t.Context(), &coordinatorv1.RenewCertificateRequest{})
	if err != nil {
		return nil, err
	}
	renewed, err := x509.ParseCertificate(resp.Certificate)
	require.NoError(t, err)
	return renewed, nil
}

// assertRenewalRefused fails the test unless err refuses a renewal with code
// and message.
func assertRenewalRefused(t *testing.T, err error, code codes.Code, message string) {
	t.Helper()
	assert.Equal(t, code, status.Code(err), "%v", err)
	assert.Equal(t, message, status.Convert(err).Message())
}

// A renewal issues the certificate again for the same ID, invite, and key,
// valid for 90 days from the call, and records the new expiry. The
// certificate it replaces keeps working (Spec 108 §Renewal).
func TestRenewCertificate(t *testing.T) {
	t.Parallel()
	server := startPeerTLSServer(t, certHosts)
	key, cert, _ := server.enrolled(t)

	before := time.Now().Truncate(time.Second)
	renewed, err := server.renew(t, cert, key)
	require.NoError(t, err)
	assert.Equal(t, cert.Subject.CommonName, renewed.Subject.CommonName)
	assert.Equal(t, cert.URIs, renewed.URIs)
	assert.Equal(t, cert.ExtKeyUsage, renewed.ExtKeyUsage)
	assert.True(t, key.PublicKey.Equal(renewed.PublicKey))
	assert.NotZero(t, cert.SerialNumber.Cmp(renewed.SerialNumber), "a renewal is a new certificate")
	assert.WithinRange(t, renewed.NotAfter, before.Add(workerCertLifetime), time.Now().Add(workerCertLifetime))
	roots := x509.NewCertPool()
	roots.AddCert(server.caCert)
	_, err = renewed.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	require.NoError(t, err)

	record, err := server.shared.certs.Get(t.Context(), cert.Subject.CommonName)
	require.NoError(t, err)
	assert.True(t, renewed.NotAfter.Equal(record.ExpiresAt))
	assertServed(t, server.workerClient(t, cert.Raw, key))
	assertServed(t, server.workerClient(t, renewed.Raw, key))
}

// A renewal needs a worker certificate; the peer token alone renews
// nothing (Spec 108 §Renewal).
func TestRenewCertificateNeedsWorkerCertificate(t *testing.T) {
	t.Parallel()
	server := startPeerTLSServer(t, certHosts)

	_, err := server.tlsClient(t).RenewCertificate(callContext(t), &coordinatorv1.RenewCertificateRequest{})
	assertRenewalRefused(t, err, codes.Unauthenticated, "renewal needs a worker certificate")
}

// A renewal issues nothing for a certificate in removal: a removing one is
// refused with FailedPrecondition, and a revoked one as every call of it is
// (Spec 108 §Renewal).
func TestRenewCertificateInRemoval(t *testing.T) {
	t.Parallel()
	t.Run("Removing", func(t *testing.T) {
		t.Parallel()
		server := startPeerTLSServer(t, certHosts)
		key, cert, _ := server.enrolled(t)
		server.heartbeat(t, key, cert, enrollWorkerID)
		require.Equal(t, coordinatorv1.WorkerRemovalState_WORKER_REMOVAL_STATE_REMOVING,
			server.remove(t, coordinatorv1.RemoveWorkerRuns_REMOVE_WORKER_RUNS_FINISH).State)

		_, err := server.renew(t, cert, key)
		assertRenewalRefused(t, err, codes.FailedPrecondition, "this worker is being removed, so its certificate is not renewed")
		record, err := server.shared.certs.Get(t.Context(), cert.Subject.CommonName)
		require.NoError(t, err)
		assert.True(t, cert.NotAfter.Equal(record.ExpiresAt), "a refused renewal records no expiry")
	})
	t.Run("Revoked", func(t *testing.T) {
		t.Parallel()
		server := startPeerTLSServer(t, certHosts)
		key, cert, _ := server.enrolled(t)
		require.Equal(t, coordinatorv1.WorkerRemovalState_WORKER_REMOVAL_STATE_REMOVED,
			server.remove(t, coordinatorv1.RemoveWorkerRuns_REMOVE_WORKER_RUNS_FINISH).State)

		_, err := server.renew(t, cert, key)
		assertRenewalRefused(t, err, codes.Unauthenticated, removedWorkerMessage)
	})
}

// A certificate whose record was pruned is renewed once a heartbeat wrote
// the record again (Spec 108 §Renewal).
func TestRenewCertificatePrunedRecord(t *testing.T) {
	t.Parallel()
	server := startPeerTLSServer(t, certHosts)
	key, cert, _ := server.enrolled(t)
	pruned, err := server.shared.certs.Prune(t.Context(), time.Now().Add(workerCertLifetime+24*time.Hour))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)

	_, err = server.renew(t, cert, key)
	assertRenewalRefused(t, err, codes.FailedPrecondition,
		"the coordinator has no record of this worker certificate yet; try again after the next heartbeat")
	server.heartbeat(t, key, cert, enrollWorkerID)
	_, err = server.renew(t, cert, key)
	assert.NoError(t, err)
}

// A worker certificate with no expiry date, as builds before renewal issued,
// keeps working and is not renewed (Spec 108 §Renewal).
func TestRenewCertificateNoExpiry(t *testing.T) {
	t.Parallel()
	server := startPeerTLSServer(t, certHosts)
	key := newWorkerKey(t)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "legacy-certificate"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{{Scheme: "urn", Opaque: "dagu:invite:invite-1"}},
	}, server.caCert, key.Public(), server.caKey)
	require.NoError(t, err)
	worker := server.workerClient(t, der, key)

	assertServed(t, worker)
	_, err = worker.RenewCertificate(t.Context(), &coordinatorv1.RenewCertificateRequest{})
	assertRenewalRefused(t, err, codes.FailedPrecondition, "this worker certificate does not expire, so it is not renewed")
}

// workerConfig returns a client configuration that presents the worker
// certificate cert for key, verifying coordinators against the server's CA.
func (s peerTLSServer) workerConfig(cert *x509.Certificate, key *ecdsa.PrivateKey) *coordinator.Config {
	config := coordinator.DefaultConfig().WithWorkerCertificate(
		tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}, s.caCert)
	config.DialTimeout = 5 * time.Second
	return config
}

// RenewWorkerCertificate returns the renewed certificate with the worker's
// key, and the coordinator's refusal of a revoked certificate as one that
// IsWorkerRemoved reports (Spec 108 §Renewal).
func TestRenewWorkerCertificate(t *testing.T) {
	t.Parallel()
	server := startPeerTLSServer(t, certHosts)
	key, cert, _ := server.enrolled(t)
	config := server.workerConfig(cert, key)

	renewed, err := coordinator.RenewWorkerCertificate(t.Context(), config, server.addr)
	require.NoError(t, err)
	assert.Equal(t, key, renewed.PrivateKey)
	require.NotNil(t, renewed.Leaf)
	assert.Equal(t, cert.Subject.CommonName, renewed.Leaf.Subject.CommonName)
	assert.Equal(t, renewed.Certificate[0], renewed.Leaf.Raw)

	server.remove(t, coordinatorv1.RemoveWorkerRuns_REMOVE_WORKER_RUNS_FINISH)
	_, err = coordinator.RenewWorkerCertificate(t.Context(), config, server.addr)
	assert.True(t, coordinator.IsWorkerRemoved(err), "%v", err)
}
