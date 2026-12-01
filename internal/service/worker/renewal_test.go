// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
)

// certLifetime is how long a coordinator's worker certificates are valid.
const certLifetime = 90 * 24 * time.Hour

// fakeRenew renews the certificate that enroll enrolled, signing its key
// again with ca for 90 days, unless errs holds an error for the address. It
// records the addresses it is called for, and the last certificate it issued.
// With hold set, it renews once hold is closed.
type fakeRenew struct {
	ca     testCA
	enroll *fakeEnroll
	errs   map[string]error
	called chan struct{}
	hold   chan struct{}

	mu     sync.Mutex
	calls  []string
	issued []byte
}

func newFakeRenew(ca testCA, enroll *fakeEnroll, errs map[string]error) *fakeRenew {
	return &fakeRenew{ca: ca, enroll: enroll, errs: errs, called: make(chan struct{}, 8)}
}

func (f *fakeRenew) renew(_ context.Context, _ *coordinator.Config, address string) (tls.Certificate, error) {
	defer func() { f.called <- struct{}{} }()
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, address)
	if err := f.errs[address]; err != nil {
		return tls.Certificate{}, err
	}
	f.enroll.mu.Lock()
	req := f.enroll.requests[len(f.enroll.requests)-1]
	f.enroll.mu.Unlock()
	csr, err := x509.ParseCertificateRequest(req.Csr)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: "cert-" + req.WorkerId},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(certLifetime),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, f.ca.cert, csr.PublicKey, f.ca.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}
	f.issued = der
	return tls.Certificate{Certificate: [][]byte{der}, Leaf: leaf}, nil
}

// wait waits for n calls.
func (f *fakeRenew) wait(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-f.called:
		case <-time.After(10 * time.Second):
			t.Fatal("no renewal")
		}
	}
}

func (f *fakeRenew) addresses() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// keepCredential keeps a credential in dataDir whose certificate from ca
// expires at notAfter, as one enrolled with invite.
func keepCredential(t *testing.T, dataDir string, ca testCA, invite string, notAfter time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: "cert-kept"},
		NotBefore:    notAfter.Add(-certLifetime),
		NotAfter:     notAfter,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca.cert, key.Public(), ca.key)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	parsed, ok := coordinator.ParseInvite(invite)
	require.True(t, ok)
	require.NoError(t, newCredentialStore(dataDir).save(&credential{
		cert:         tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		ca:           ca.cert,
		inviteDigest: parsed.Digest(),
	}))
}

// A certificate is due for renewal once less than two thirds of its
// validity remain, 30 days after issuance for a 90-day certificate. One
// with no expiry date never is (Spec 108 §Renewal).
func TestRenewalDue(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, tc := range []struct {
		name      string
		notBefore time.Time
		notAfter  time.Time
		want      bool
	}{
		{name: "Fresh", notBefore: now.Add(-day), notAfter: now.Add(certLifetime - day)},
		{name: "ThirtyDaysOld", notBefore: now.Add(-30*day - time.Second), notAfter: now.Add(60*day - time.Second), want: true},
		{name: "Expired", notBefore: now.Add(-certLifetime - day), notAfter: now.Add(-day), want: true},
		{name: "NoExpiry", notBefore: now.Add(-365 * day), notAfter: time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, renewalDue(&x509.Certificate{NotBefore: tc.notBefore, NotAfter: tc.notAfter}, now))
		})
	}
}

// A worker whose certificate is due renews it once it connected, with the
// first coordinator that renews it, keeps the renewed certificate, and uses
// it from then on. A failure with every coordinator keeps the current
// certificate (Spec 108 §Renewal).
func TestMembershipRenews(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		errs      map[string]error
		wantCalls []string
		renewed   bool
	}{
		{name: "FirstCoordinator", wantCalls: []string{coordinatorA}, renewed: true},
		{name: "NextCoordinator", errs: map[string]error{coordinatorA: status.Error(codes.Unavailable, "down")},
			wantCalls: []string{coordinatorA, coordinatorB}, renewed: true},
		{name: "NoCoordinator", errs: map[string]error{
			coordinatorA: status.Error(codes.Unavailable, "down"),
			coordinatorB: status.Error(codes.FailedPrecondition, "this worker is being removed, so its certificate is not renewed"),
		}, wantCalls: []string{coordinatorA, coordinatorB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The fake enrolls certificates valid for two hours, one of which
			// is left, so the renewal is due at once.
			ca := newTestCA(t)
			fake := enrolling(ca)
			renew := newFakeRenew(ca, fake, tc.errs)
			dataDir := t.TempDir()
			m, err := openWith(t, workerConfig(dataDir, ca.invite(t)), fake, renew.renew)
			require.NoError(t, err)
			require.NoError(t, connect(t.Context(), t, m))
			enrolled := m.currentCredential().cert.Certificate[0]
			renew.wait(t, len(tc.wantCalls))
			require.NoError(t, m.Close())

			assert.Equal(t, tc.wantCalls, renew.addresses())
			kept, err := newCredentialStore(dataDir).load()
			require.NoError(t, err)
			want := enrolled
			if tc.renewed {
				want = renew.issued
			}
			assert.Equal(t, want, kept.cert.Certificate[0])
			assert.Equal(t, want, m.cred.cert.Certificate[0])
		})
	}
}

// A renewal that the worker cannot keep in its data directory leaves the
// current certificate in use, so a later attempt renews again (Spec 108
// §Renewal).
func TestMembershipRenewalNotKept(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("needs a rename onto a directory to fail")
	}
	ca := newTestCA(t)
	fake := enrolling(ca)
	renew := newFakeRenew(ca, fake, nil)
	renew.hold = make(chan struct{})
	dataDir := t.TempDir()
	m, err := openWith(t, workerConfig(dataDir, ca.invite(t)), fake, renew.renew)
	require.NoError(t, err)
	require.NoError(t, connect(t.Context(), t, m))
	enrolled := m.currentCredential().cert.Certificate[0]

	// A directory in place of the credential file fails the save.
	path := credentialPath(dataDir)
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "blocked"), 0o700))
	close(renew.hold)
	renew.wait(t, 1)
	require.NoError(t, m.Close())

	assert.NotNil(t, renew.issued, "the coordinator renewed it")
	assert.Equal(t, enrolled, m.cred.cert.Certificate[0])
}

// A refusal of the renewal as revoked is handled as on any other call: the
// worker keeps the refusal with its certificate, so a restart exits
// (Spec 108 §Renewal, §Worker Start).
func TestMembershipRenewalRefusedAsRevoked(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	fake := enrolling(ca)
	renew := newFakeRenew(ca, fake, map[string]error{coordinatorA: removedAnswer})
	dataDir := t.TempDir()
	invite := ca.invite(t)
	m, err := openWith(t, workerConfig(dataDir, invite), fake, renew.renew)
	require.NoError(t, err)
	require.NoError(t, connect(t.Context(), t, m))
	renew.wait(t, 1)
	require.NoError(t, m.Close())

	assert.Equal(t, []string{coordinatorA}, renew.addresses())
	kept, err := newCredentialStore(dataDir).load()
	require.NoError(t, err)
	assert.True(t, kept.removed)
	_, err = open(t, workerConfig(dataDir, invite), fake)
	assert.ErrorContains(t, err, "This worker was removed from the coordinator")
}

// A worker whose kept certificate expired enrolls again with worker.invite,
// and without one exits at start (Spec 108 §Worker Start).
func TestMembershipExpiredCertificate(t *testing.T) {
	t.Parallel()

	t.Run("WithInvite", func(t *testing.T) {
		ca := newTestCA(t)
		invite := ca.invite(t)
		dataDir := t.TempDir()
		keepCredential(t, dataDir, ca, invite, time.Now().Add(-time.Minute))
		fake := enrolling(ca)

		m := join(t, workerConfig(dataDir, invite), fake)
		assert.Equal(t, 1, fake.calls())
		assert.False(t, m.cred.expired(time.Now()))
	})
	t.Run("WithoutInvite", func(t *testing.T) {
		ca := newTestCA(t)
		dataDir := t.TempDir()
		keepCredential(t, dataDir, ca, ca.invite(t), time.Now().Add(-time.Minute))

		_, err := open(t, workerConfig(dataDir, ""), nil)
		assert.ErrorContains(t, err, "This worker's certificate expired")
		_, err = CoordinatorClientConfig(workerConfig(dataDir, ""), nil)
		assert.ErrorContains(t, err, "This worker's certificate expired")
	})
}
