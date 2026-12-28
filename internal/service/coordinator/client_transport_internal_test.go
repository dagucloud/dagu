// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/test/peercert"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// otherCoordinator is a registry entry with built-in TLS that no test
// coordinator has. With it alone in the registry, the address of a test
// coordinator is unlisted.
var otherCoordinator = serviceregistry.HostInfo{Host: "127.0.0.1", Port: 1, TLS: serviceregistry.TLSBuiltin}

// Each row of Spec 108 §TLS or plaintext, in its order of precedence.
func TestStartTransport(t *testing.T) {
	t.Parallel()

	published := publishedCA(t, newTestCA(t))
	garbage := filepath.Join(t.TempDir(), "peer-ca.crt")
	require.NoError(t, os.WriteFile(garbage, []byte("not a certificate"), 0o600))

	for _, tc := range []struct {
		name    string
		config  Config
		want    string
		wantErr error
	}{
		{name: "InsecureTrue", config: Config{Insecure: true, BuiltinCAFile: "ca.crt", PublishedCAFile: published}, want: "h2c (from peer.insecure: true)"},
		{name: "TLSFiles", config: Config{CertFile: "client.crt", KeyFile: "client.key", PublishedCAFile: published}, want: "TLS (from peer.insecure: false)"},
		{name: "SkipTLSVerify", config: Config{SkipTLSVerify: true}, want: "TLS (from peer.insecure: false)"},
		{name: "UnsetTLSFiles", config: unset(Config{CAFile: "ca.crt"}), want: "TLS (from peer TLS files)"},
		{name: "UnsetSkipTLSVerify", config: unset(Config{SkipTLSVerify: true}), want: "h2c (from no TLS source)"},
		{name: "WorkerCertificate", config: unset(Config{workerCert: &workerCredential{}, BuiltinCAFile: "ca.crt", PublishedCAFile: published}), want: "built-in TLS (from worker certificate)"},
		{name: "InsecureFalseWorkerCertificate", config: Config{workerCert: &workerCredential{}}, want: "built-in TLS (from worker certificate)"},
		{name: "Invite", config: unset(Config{invite: &Invite{}, PublishedCAFile: published}), want: "built-in TLS (from worker.invite)"},
		{name: "InsecureFalseInvite", config: Config{invite: &Invite{}}, want: "built-in TLS (from worker.invite)"},
		{name: "CACertFile", config: unset(Config{BuiltinCAFile: "ca.crt", PublishedCAFile: published}), want: "built-in TLS (from peer.ca_cert_file)"},
		{name: "PublishedCA", config: unset(Config{PublishedCAFile: published}), want: "built-in TLS (from the coordinator's data directory)"},
		{name: "InsecureFalsePublishedCA", config: Config{PublishedCAFile: published}, want: "built-in TLS (from the coordinator's data directory)"},
		{name: "UnreadablePublishedCA", config: unset(Config{PublishedCAFile: garbage}), want: "h2c (from no TLS source)"},
		{name: "NoSource", config: unset(Config{PublishedCAFile: filepath.Join(t.TempDir(), "missing")}), want: "h2c (from no TLS source)"},
		{name: "InsecureFalseWithoutTLS", config: Config{PublishedCAFile: garbage}, wantErr: ErrMissingTLSConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.config.StartTransport()
			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.want, got)
			if tc.wantErr != nil {
				assert.ErrorIs(t, tc.config.Validate(), tc.wantErr)
			}
		})
	}
}

// A client that shares the data directory uses built-in TLS for each
// registry entry that reports it, and h2c for the others (Spec 108 §Built-in
// TLS Sources).
func TestClientTransportFromRegistry(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca))

	for _, tc := range []struct {
		name      string
		published bool
		tls       string
		wantTLS   bool
		wantLines []string
	}{
		{name: "BuiltinEntry", published: true, tls: serviceregistry.TLSBuiltin, wantTLS: true},
		{name: "EntryWithoutBuiltin", published: true, wantLines: []string{"Peer transport to " + coord.addr + ": h2c (from no TLS source)"}},
		{name: "NoPublishedCA", tls: serviceregistry.TLSBuiltin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := coord.member(tc.tls)
			config := unset(*DefaultConfig())
			if tc.published {
				config.PublishedCAFile = publishedCA(t, ca)
			}
			cli := newTestClient(t, &config, member)

			lines := healthCheck(t, cli, member)
			assert.Equal(t, tc.wantTLS, coord.lastTLS.Load())
			assert.Equal(t, tc.wantLines, transportLines(lines))
		})
	}
}

// A coordinator certificate that does not verify never falls back on an
// address that a registry entry lists, or with peer.ca_cert_file (Spec 108
// §Unlisted Addresses).
func TestClientTransportNoFallbackOnVerification(t *testing.T) {
	t.Parallel()

	coord := serveTestCoordinator(t, builtinCredentials(t, newTestCA(t)))
	other := publishedCA(t, newTestCA(t))

	for name, config := range map[string]Config{
		"ListedAddress": unset(Config{PublishedCAFile: other}),
		"CACertFile":    unset(Config{BuiltinCAFile: other}),
	} {
		t.Run(name, func(t *testing.T) {
			member := coord.member(serviceregistry.TLSBuiltin)
			config.DialTimeout = time.Second
			cli := newTestClient(t, &config, member)
			client, err := cli.getOrCreateDiscoveredClient(member)
			require.NoError(t, err)
			err = cli.isHealthy(t.Context(), client)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "certificate signed by unknown authority")
			assert.Zero(t, coord.h2cCalls.Load())
		})
	}
}

// An address in worker.coordinators that no registry entry lists, whose
// certificate does not chain to the published CA certificate, gets h2c for
// 10 minutes, and built-in TLS again on the next connection after that
// (Spec 108 §Unlisted Addresses).
func TestClientTransportUnlistedAddress(t *testing.T) {
	t.Parallel()

	coord := serveTestCoordinator(t, builtinCredentials(t, newTestCA(t)))
	config := unset(*DefaultConfig())
	config.PublishedCAFile = publishedCA(t, newTestCA(t))
	cli := newTestClient(t, &config, otherCoordinator)
	clock := fakeClock(cli)
	member := coord.member("")

	lines := healthCheck(t, cli, member)
	assert.Equal(t, []string{"Peer transport to " + coord.addr + ": h2c (from no TLS source)"}, transportLines(lines))
	assert.False(t, coord.lastTLS.Load())
	assert.Equal(t, int32(1), coord.tlsHellos.Load())

	reconnect(t, cli)
	healthCheck(t, cli, member)
	assert.Equal(t, int32(1), coord.tlsHellos.Load(), "h2c within 10 minutes")

	clock.Add(int64(h2cWindowLength))
	reconnect(t, cli)
	healthCheck(t, cli, member)
	assert.Equal(t, int32(2), coord.tlsHellos.Load(), "built-in TLS again after 10 minutes")
	assert.False(t, coord.lastTLS.Load())
}

// A client that has nothing to verify a coordinator with but the published
// CA certificate keeps working with one of another Dagu that serves h2c
// only: the handshake fails at the transport level, and the same call
// succeeds over h2c. When the window ends, the client opens a new
// connection, which tries built-in TLS again.
func TestClientTransportUnlistedPlaintext(t *testing.T) {
	t.Parallel()

	coord := serveTestCoordinator(t, insecure.NewCredentials())
	config := unset(*DefaultConfig())
	config.PublishedCAFile = publishedCA(t, newTestCA(t))
	member := coord.member("")
	cli := newTestClient(t, &config, otherCoordinator)
	clock := fakeClock(cli)

	lines := healthCheck(t, cli, member)
	assert.False(t, coord.lastTLS.Load())
	require.Len(t, lines, 1, lines)
	assert.Equal(t, []string{"Peer transport to " + coord.addr + ": h2c (from no TLS source)"}, transportLines(lines))

	clock.Add(int64(h2cWindowLength - time.Second))
	reconnect(t, cli)
	healthCheck(t, cli, member)
	assert.Equal(t, int32(1), coord.tlsHellos.Load(), "h2c within 10 minutes")

	clock.Add(int64(time.Second))
	healthCheck(t, cli, member)
	assert.Equal(t, int32(2), coord.tlsHellos.Load(), "built-in TLS again after 10 minutes")
}

// A client on h2c for an unlisted address moves to built-in TLS once the
// registry lists the address, before the h2c window ends.
func TestClientTransportListedDuringWindow(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca))
	config := unset(*DefaultConfig())
	config.PublishedCAFile = publishedCA(t, ca)
	cli := newTestClient(t, &config, otherCoordinator)
	clock := fakeClock(cli)
	now := cli.transport.now()
	require.True(t, cli.transport.windows.open(coord.addr, h2cWindow{Until: now.Add(h2cWindowLength), Source: sourceNoTLS}, now))
	member := coord.member(serviceregistry.TLSBuiltin)
	healthCheck(t, cli, member)
	require.False(t, coord.lastTLS.Load())

	config.LocalRegistry.(*mutableRegistry).set(member)
	clock.Add(int64(replanInterval))
	healthCheck(t, cli, member)
	assert.True(t, coord.lastTLS.Load())
}

// A client that has a TLS source or TLS files for a coordinator never falls
// back to h2c: when the address does not answer with TLS, the call fails,
// and the client says once what to change.
func TestClientTransportNoTLSAnswer(t *testing.T) {
	t.Parallel()

	ca := publishedCA(t, newTestCA(t))
	for name, config := range map[string]Config{
		"ListedAddress": unset(Config{PublishedCAFile: ca}),
		"CACertFile":    unset(Config{BuiltinCAFile: ca}),
		"TLSFiles":      unset(Config{CAFile: ca}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			coord := serveTestCoordinator(t, insecure.NewCredentials())
			member := coord.member(serviceregistry.TLSBuiltin)
			config.DialTimeout = time.Second
			cli := newTestClient(t, &config, member)

			lines := captureClientLogs(t, func(ctx context.Context) {
				client, err := cli.getOrCreateDiscoveredClient(member)
				require.NoError(t, err)
				for range 3 {
					require.Error(t, cli.isHealthy(ctx, client))
				}
			})
			assert.Zero(t, coord.h2cCalls.Load())
			require.Len(t, lines, 1, lines)
			assert.Equal(t, "ERROR", lines[0].Level)
			assert.Equal(t, noTLSAnswer, lines[0].Msg)
			assert.Equal(t, coord.addr, lines[0].Addr)
			assert.NotEmpty(t, lines[0].Error)
		})
	}
}

// A client with peer.insecure unset uses TLS from its TLS files with a
// coordinator that serves own certificates, also when it knows the CA
// certificate of another coordinator.
func TestClientTransportTLSFiles(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, ownCertificateCredentials(t, ca))
	member := coord.member("")
	config := unset(*DefaultConfig())
	config.CAFile = publishedCA(t, ca)
	assert.Empty(t, healthCheck(t, newTestClient(t, &config, member), member))
	assert.True(t, coord.lastTLS.Load())

	config.FallbackFile = ""
	config.PublishedCAFile = publishedCA(t, newTestCA(t))
	lines := healthCheck(t, newTestClient(t, &config, otherCoordinator), member)
	assert.Equal(t, []string{"Peer transport to " + coord.addr + ": TLS (from peer TLS files)"}, transportLines(lines))
}

// TLS files that do not load, or do not fit the coordinator, fail the call
// to a coordinator that serves h2c too.
func TestClientTransportTLSFilesFail(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	fitting := publishedCA(t, ca)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca))
	member := coord.member("")
	for _, tc := range []struct {
		name   string
		config Config
		want   string
	}{
		{name: "BuiltinCoordinator", config: Config{CAFile: publishedCA(t, newTestCA(t))}, want: "TLS with the peer TLS files: "},
		{name: "MissingFile", config: Config{CAFile: filepath.Join(t.TempDir(), "ca.crt")}, want: "failed to read CA certificate"},
		{name: "CertFileWithoutKey", config: Config{CAFile: fitting, CertFile: "client.crt"}, want: "peer.cert_file and peer.key_file must be set together"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := unset(tc.config)
			config.DialTimeout = time.Second
			cli := newTestClient(t, &config, member)
			client, err := cli.getOrCreateDiscoveredClient(member)
			require.NoError(t, err)
			assert.ErrorContains(t, cli.isHealthy(t.Context(), client), tc.want)
			assert.Zero(t, coord.h2cCalls.Load())
		})
	}
}

// TLS files do not replace built-in TLS on a coordinator that the registry
// in the client's data directory lists with it.
func TestClientTransportTLSFilesListedAddress(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca))
	config := unset(*DefaultConfig())
	config.PublishedCAFile = publishedCA(t, ca)
	config.CAFile = publishedCA(t, newTestCA(t))
	member := coord.member(serviceregistry.TLSBuiltin)

	assert.Empty(t, healthCheck(t, newTestClient(t, &config, member), member))
	assert.True(t, coord.lastTLS.Load())
}

// ownCertificateCredentials serve TLS with own certificates for 127.0.0.1
// that ca signs, as a coordinator with peer.cert_file and peer.key_file does.
func ownCertificateCredentials(t *testing.T, ca *PeerCA) credentials.TransportCredentials {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leaf := signedBy(t, ca, key.Public(), &x509.Certificate{
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	return credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leaf}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS13,
	})
}

// A client on h2c, as every client before Spec 108 is, still calls a
// coordinator that serves built-in TLS (Spec 108 §One Port).
func TestClientTransportInsecureClient(t *testing.T) {
	t.Parallel()

	coord := serveTestCoordinator(t, builtinCredentials(t, newTestCA(t)))
	config := DefaultConfig()
	member := coord.member(serviceregistry.TLSBuiltin)
	cli := newTestClient(t, config, member)

	assert.Empty(t, transportLines(healthCheck(t, cli, member)))
	assert.False(t, coord.lastTLS.Load())
}

// coordinator.require_tls refuses h2c calls but health checks, and the
// client logs the refusal once (Spec 108 §Require TLS).
func TestClientTransportRequireTLS(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca),
		grpc.ChainUnaryInterceptor(RequireTLSUnaryInterceptor()),
		grpc.ChainStreamInterceptor(RequireTLSStreamInterceptor()),
	)
	member := coord.member(serviceregistry.TLSBuiltin)

	t.Run("H2C", func(t *testing.T) {
		cli := newTestClient(t, DefaultConfig(), member)
		lines := healthCheck(t, cli, member)
		// A stream reports its refusal when it ends.
		lines = append(lines, captureClientLogs(t, func(ctx context.Context) {
			client, err := cli.getOrCreateDiscoveredClient(member)
			require.NoError(t, err)
			stream, err := client.client.StreamLogs(ctx)
			require.NoError(t, err)
			_, err = stream.CloseAndRecv()
			assert.Equal(t, codes.Unauthenticated, status.Code(err))
			assert.Equal(t, "The coordinator requires TLS. Remove peer.insecure: true.", status.Convert(err).Message())
		})...)
		for range 2 {
			lines = append(lines, captureClientLogs(t, func(ctx context.Context) {
				err := getWorkers(ctx, t, cli, member)
				assert.Equal(t, codes.Unauthenticated, status.Code(err))
				assert.Equal(t, "The coordinator requires TLS. Remove peer.insecure: true.", status.Convert(err).Message())
			})...)
		}
		require.Len(t, lines, 1)
		assert.Equal(t, "ERROR", lines[0].Level)
		assert.Equal(t, "The coordinator requires TLS. Remove peer.insecure: true.", lines[0].Msg)
	})
	// The refusal names the change for the reason of the client's h2c, and
	// after a fallback the handshake error that caused it.
	for _, tc := range []struct {
		name string
		// window is the h2c window open for the coordinator, if any.
		window       *h2cWindow
		want         string
		wantTLSError string
	}{
		{name: "NoTLSSource", want: "The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate."},
		{name: "UnlistedAddress", window: &h2cWindow{Source: sourceNoTLS, Error: "x509: certificate signed by unknown authority"},
			want:         "The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate.",
			wantTLSError: "x509: certificate signed by unknown authority"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := unset(*DefaultConfig())
			if tc.window != nil {
				config.PublishedCAFile = publishedCA(t, ca)
				config.FallbackFile = filepath.Join(t.TempDir(), "peer-h2c.json")
				now := time.Now()
				window := *tc.window
				window.Until = now.Add(h2cWindowLength)
				sharedH2CWindows(config.FallbackFile).open(coord.addr, window, now)
			}
			cli := newTestClient(t, &config, otherCoordinator)
			lines := captureClientLogs(t, func(ctx context.Context) {
				err := getWorkers(ctx, t, cli, member)
				assert.Equal(t, codes.Unauthenticated, status.Code(err))
				assert.Equal(t, tc.want, status.Convert(err).Message(), "the call error agrees with the refusal line")
			})
			require.NotEmpty(t, lines)
			refusal := lines[len(lines)-1]
			assert.Equal(t, "ERROR", refusal.Level)
			assert.Equal(t, tc.want, refusal.Msg)
			assert.Equal(t, tc.wantTLSError, refusal.TLSError)
		})
	}
	// A stream's refusal names the reason and the handshake error of the
	// connection that carried it, even once its link has reconnected over
	// built-in TLS or its h2c window has ended.
	for _, tc := range []struct {
		name    string
		between func(clock *atomic.Int64, link *connLink)
	}{
		{name: "StreamAfterReconnect", between: func(_ *atomic.Int64, link *connLink) {
			// What a new connection over built-in TLS records on the link.
			link.connected(connectionPlan{choice: transportChoice{transportBuiltinTLS, sourceDataDir}, roots: x509.NewCertPool()})
		}},
		{name: "StreamAfterWindowEnds", between: func(clock *atomic.Int64, _ *connLink) {
			clock.Add(int64(h2cWindowLength))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := unset(*DefaultConfig())
			config.PublishedCAFile = publishedCA(t, ca)
			config.FallbackFile = filepath.Join(t.TempDir(), "peer-h2c.json")
			now := time.Now()
			sharedH2CWindows(config.FallbackFile).open(coord.addr,
				h2cWindow{Until: now.Add(h2cWindowLength), Source: sourceNoTLS, Error: "EOF"}, now)
			cli := newTestClient(t, &config, otherCoordinator)
			clock := fakeClock(cli)
			lines := captureClientLogs(t, func(ctx context.Context) {
				client, err := cli.getOrCreateDiscoveredClient(member)
				require.NoError(t, err)
				stream, err := client.client.StreamLogs(ctx)
				require.NoError(t, err)
				tc.between(clock, client.link)
				_, err = stream.CloseAndRecv()
				assert.Equal(t, "The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate.", status.Convert(err).Message())
			})
			require.NotEmpty(t, lines)
			refusal := lines[len(lines)-1]
			assert.Equal(t, "The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate.", refusal.Msg)
			assert.Equal(t, "EOF", refusal.TLSError)
		})
	}
	t.Run("BuiltinTLS", func(t *testing.T) {
		config := unset(*DefaultConfig())
		config.PublishedCAFile = publishedCA(t, ca)
		cli := newTestClient(t, &config, member)
		err := getWorkers(t.Context(), t, cli, member)
		assert.Equal(t, codes.Unimplemented, status.Code(err), "the call passes coordinator.require_tls")
	})
}

// A client sends why it uses h2c on each call over h2c, from the same
// choice that picked h2c, and nothing over TLS (Spec 108 §h2c Reasons).
func TestClientTransportH2CReason(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	builtin := serveTestCoordinator(t, builtinCredentials(t, ca))
	plain := serveTestCoordinator(t, insecure.NewCredentials())

	for _, tc := range []struct {
		name      string
		coord     *testCoordinator
		insecure  bool
		published bool
		unlisted  bool
		tls       string
		want      string
	}{
		{name: "InsecureTrue", coord: builtin, insecure: true, published: true, tls: serviceregistry.TLSBuiltin, want: h2cReasonInsecure},
		{name: "NoTLSSource", coord: builtin, tls: serviceregistry.TLSBuiltin, want: h2cReasonNoTLS},
		{name: "EntryWithoutBuiltin", coord: builtin, published: true, want: h2cReasonNoTLS},
		{name: "UnlistedAddress", coord: plain, published: true, unlisted: true, want: h2cReasonNoTLS},
		{name: "BuiltinTLS", coord: builtin, published: true, tls: serviceregistry.TLSBuiltin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := *DefaultConfig()
			if !tc.insecure {
				config = unset(config)
			}
			if tc.published {
				config.PublishedCAFile = publishedCA(t, ca)
			}
			member := tc.coord.member(tc.tls)
			listed := member
			if tc.unlisted {
				listed = otherCoordinator
			}
			cli := newTestClient(t, &config, listed)

			healthCheck(t, cli, member)
			assert.Equal(t, tc.want, tc.coord.lastReason.Load())
		})
	}
}

// workerCertificateConfig returns the config of a worker that holds a
// worker certificate from ca, with a peer token it must not send.
func workerCertificateConfig(t *testing.T, ca *PeerCA) Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, _, err := ca.issueWorkerCertificate(key.Public(), "cert-1", "invite-1", time.Now())
	require.NoError(t, err)
	config := unset(*DefaultConfig())
	config.workerCert = &workerCredential{cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}
	config.workerCA = ca.cert
	config.Token = "peer-token"
	config.DialTimeout = time.Second
	return config
}

// A worker with a worker certificate presents it on built-in TLS, verifies
// the coordinator against the CA it stored, and sends no peer token (Spec
// 108 §Worker Side).
func TestClientTransportWorkerCertificate(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca))
	config := workerCertificateConfig(t, ca)
	member := coord.member("")
	cli := newTestClient(t, &config, member)

	assert.Empty(t, transportLines(healthCheck(t, cli, member)), "the start line already says worker certificate")
	assert.True(t, coord.lastTLS.Load())
	assert.True(t, coord.lastCert.Load())
	assert.Empty(t, coord.lastToken.Load())
}

// After a renewal replaced the worker certificate, the client's next call
// presents the renewed one, on a connection that replaces the one opened
// with the old certificate (Spec 108 §Renewal).
func TestClientTransportReplacedWorkerCertificate(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	coord := serveTestCoordinator(t, builtinCredentials(t, ca))
	config := workerCertificateConfig(t, ca)
	member := coord.member("")
	cli := newTestClient(t, &config, member)
	healthCheck(t, cli, member)
	before := coord.lastCertSerial.Load()

	current, _ := config.workerCert.current()
	key := current.PrivateKey.(*ecdsa.PrivateKey)
	der, _, err := ca.issueWorkerCertificate(key.Public(), "cert-1", "invite-1", time.Now())
	require.NoError(t, err)
	renewed, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	config.ReplaceWorkerCertificate(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: renewed})

	healthCheck(t, cli, member)
	assert.NotEqual(t, before, coord.lastCertSerial.Load())
	assert.Equal(t, renewed.SerialNumber.String(), coord.lastCertSerial.Load())
	healthCheck(t, cli, member)
	assert.Equal(t, renewed.SerialNumber.String(), coord.lastCertSerial.Load(), "the new connection stays")
}

// A client on built-in TLS sends the host it dials as the server name, so a
// proxy in front of several coordinators can route by it, and checks the
// certificate for coordinator.dagu.invalid, which here names no other host
// (Spec 108 §Built-in TLS Sources).
func TestClientTransportSendsDialedHost(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	cert, err := ca.issueCoordinatorCertificate(t.Context(), nil)
	require.NoError(t, err)
	serverNames := make(chan string, 4)
	coord := serveTestCoordinator(t, credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequestClientCert,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			serverNames <- hello.ServerName
			return &cert, nil
		},
	}))
	config := workerCertificateConfig(t, ca)
	member := serviceregistry.HostInfo{ID: "coord-localhost", Host: "localhost", Port: coord.port}
	cli := newTestClient(t, &config, member)

	healthCheck(t, cli, member)
	assert.Equal(t, "localhost", <-serverNames)
	assert.True(t, coord.lastCert.Load())
}

// An invite worker never falls back to h2c, also not through a window that
// another process on the host opened (Spec 108 §Fallback to h2c).
func TestClientTransportWorkerCertificateNoFallback(t *testing.T) {
	t.Parallel()

	coord := serveTestCoordinator(t, insecure.NewCredentials())
	config := workerCertificateConfig(t, newTestCA(t))
	member := coord.member(serviceregistry.TLSBuiltin)
	cli := newTestClient(t, &config, member)
	now := time.Now()
	require.True(t, sharedH2CWindows(config.FallbackFile).open(coord.addr, h2cWindow{Until: now.Add(h2cWindowLength), Source: sourceNoTLS}, now))

	for range 2 {
		client, err := cli.getOrCreateDiscoveredClient(member)
		require.NoError(t, err)
		require.Error(t, cli.isHealthy(t.Context(), client))
	}
	assert.Zero(t, coord.h2cCalls.Load())
}

// A worker certificate client says which coordinator belongs to another
// Dagu: one on built-in TLS whose CA did not sign the certificate (Spec 108
// §Messages).
//
// Own certificates that name coordinator.dagu.invalid and come with their
// CA are not one of another Dagu, and get the change to make instead.
func TestClientTransportWorkerCertificateOtherDagu(t *testing.T) {
	t.Parallel()

	workerCA := newTestCA(t)
	for _, tc := range []struct {
		name  string
		creds credentials.TransportCredentials
		want  string
	}{
		{name: "OtherDagu", creds: builtinCredentials(t, newTestCA(t)),
			want: `%s belongs to a different Dagu than the one this worker joined. Get a new command from "Add worker" to join it.`},
		{name: "OwnCertificatesWithBuiltinName", creds: ownChainCredentials(t, coordinatorCertName), want: ownCertificatesFormat},
		// Own certificates for an ordinary name fail on the name first.
		{name: "OwnCertificates", creds: ownChainCredentials(t, "coordinator.test"), want: ownCertificatesFormat},
		// Own certificates from the worker's own CA verify, and their
		// profile tells them apart.
		{name: "OwnCertificatesFromWorkerCA", creds: ownChainCredentialsFrom(t, workerCA, coordinatorCertName), want: ownCertificatesFormat},
		{name: "WildcardNameFromWorkerCA", creds: profileCredentials(t, workerCA, notCoordinatorProfiles["WildcardName"]), want: ownCertificatesFormat},
		{name: "ExtraUsageFromWorkerCA", creds: profileCredentials(t, workerCA, notCoordinatorProfiles["ExtraUsage"]), want: ownCertificatesFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coord := serveTestCoordinator(t, tc.creds)
			config := workerCertificateConfig(t, workerCA)
			member := coord.member("")
			cli := newTestClient(t, &config, member)

			lines := captureClientLogs(t, func(ctx context.Context) {
				client, err := cli.getOrCreateDiscoveredClient(member)
				require.NoError(t, err)
				require.Error(t, cli.isHealthy(ctx, client))
				// The line comes with the context of the next call.
				_ = cli.isHealthy(ctx, client)
			})
			require.NotEmpty(t, lines)
			assert.Equal(t, "ERROR", lines[0].Level)
			assert.Equal(t, fmt.Sprintf(tc.want, coord.addr), lines[0].Msg)
		})
	}
}

// testCoordinator serves the health service and an unimplemented coordinator
// service, and records how clients reach it.
type testCoordinator struct {
	addr string
	port int
	// lastTLS reports whether the last call came over TLS.
	lastTLS  atomic.Bool
	h2cCalls atomic.Int32
	// tlsHellos counts the connections that started with a TLS record.
	tlsHellos atomic.Int32
	// lastReason is the h2c reason the last call carried.
	lastReason atomic.Value
	// lastToken is the peer token the last call carried, and lastCert
	// reports whether its connection presented a client certificate, with
	// lastCertSerial the serial number of that certificate.
	lastToken      atomic.Value
	lastCert       atomic.Bool
	lastCertSerial atomic.Value
}

func serveTestCoordinator(t *testing.T, creds credentials.TransportCredentials, opts ...grpc.ServerOption) *testCoordinator {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	coord := &testCoordinator{addr: listener.Addr().String(), port: listener.Addr().(*net.TCPAddr).Port}
	record := func(ctx context.Context) {
		p, _ := peer.FromContext(ctx)
		info, isTLS := p.AuthInfo.(credentials.TLSInfo)
		coord.lastTLS.Store(isTLS)
		coord.lastCert.Store(isTLS && len(info.State.PeerCertificates) > 0)
		if isTLS && len(info.State.PeerCertificates) > 0 {
			coord.lastCertSerial.Store(info.State.PeerCertificates[0].SerialNumber.String())
		}
		md, _ := metadata.FromIncomingContext(ctx)
		coord.lastReason.Store(strings.Join(md.Get(h2cReasonMetadataKey), ","))
		coord.lastToken.Store(strings.Join(md.Get(peerTokenMetadataKey), ","))
		if !isTLS {
			coord.h2cCalls.Add(1)
		}
	}
	server := grpc.NewServer(append([]grpc.ServerOption{
		grpc.Creds(creds),
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			record(ctx)
			return handler(ctx, req)
		}),
	}, opts...)...)
	grpc_health_v1.RegisterHealthServer(server, health.NewServer())
	coordinatorv1.RegisterCoordinatorServiceServer(server, coordinatorv1.UnimplementedCoordinatorServiceServer{})
	go func() { _ = server.Serve(&helloCountingListener{Listener: listener, hellos: &coord.tlsHellos}) }()
	t.Cleanup(server.Stop)
	return coord
}

// member returns the registry entry of the coordinator with tls.
func (c *testCoordinator) member(tls string) serviceregistry.HostInfo {
	return serviceregistry.HostInfo{ID: "coord-" + strconv.Itoa(c.port), Host: "127.0.0.1", Port: c.port, TLS: tls}
}

// helloCountingListener counts the connections that start with a TLS
// record.
type helloCountingListener struct {
	net.Listener
	hellos *atomic.Int32
}

func (l *helloCountingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &helloCountingConn{Conn: conn, hellos: l.hellos}, nil
}

type helloCountingConn struct {
	net.Conn
	hellos *atomic.Int32
	read   bool
}

func (c *helloCountingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && !c.read {
		c.read = true
		if p[0] == tlsHandshakeRecord {
			c.hellos.Add(1)
		}
	}
	return n, err
}

func newTestCA(t *testing.T) *PeerCA {
	t.Helper()
	ca, err := LoadOrCreatePeerCA(filepath.Join(t.TempDir(), "peer-ca.pem"))
	require.NoError(t, err)
	return ca
}

func publishedCA(t *testing.T, ca *PeerCA) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "peer-ca.crt")
	publish(t, ca, path)
	return path
}

func builtinCredentials(t *testing.T, ca *PeerCA) credentials.TransportCredentials {
	t.Helper()
	creds, err := NewPeerTransportCredentials(t.Context(), ca)
	require.NoError(t, err)
	return creds
}

// unset returns config with peer.insecure unset.
func unset(config Config) Config {
	config.Insecure = true
	config.InsecureUnset = true
	return config
}

// newTestClient returns a client whose local registry lists members. The
// client keeps its h2c windows in a record of its own unless config names
// one.
func newTestClient(t *testing.T, config *Config, members ...serviceregistry.HostInfo) *clientImpl {
	t.Helper()
	registry := &mutableRegistry{members: members}
	config.LocalRegistry = registry
	if config.FallbackFile == "" {
		config.FallbackFile = filepath.Join(t.TempDir(), "peer-h2c.json")
	}
	require.NoError(t, config.Validate())
	cli := New(registry, config).(*clientImpl)
	t.Cleanup(func() { _ = cli.Cleanup(context.Background()) })
	return cli
}

// fakeClock makes cli read the time from the returned nanoseconds.
func fakeClock(cli *clientImpl) *atomic.Int64 {
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	cli.transport.now = func() time.Time { return time.Unix(0, clock.Load()) }
	return &clock
}

// reconnect closes the client's connections, so the next call opens one.
func reconnect(t *testing.T, cli *clientImpl) {
	t.Helper()
	require.NoError(t, cli.Cleanup(t.Context()))
}

// healthCheck checks member's health through cli and returns what cli logs.
func healthCheck(t *testing.T, cli *clientImpl, member serviceregistry.HostInfo) []clientLogLine {
	t.Helper()
	return captureClientLogs(t, func(ctx context.Context) {
		client, err := cli.getOrCreateDiscoveredClient(member)
		require.NoError(t, err)
		require.NoError(t, cli.isHealthy(ctx, client))
	})
}

func getWorkers(ctx context.Context, t *testing.T, cli *clientImpl, member serviceregistry.HostInfo) error {
	t.Helper()
	client, err := cli.getOrCreateDiscoveredClient(member)
	require.NoError(t, err)
	_, err = client.client.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
	return err
}

// clientLogLine is one line the client logs.
type clientLogLine struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Addr  string `json:"addr"`
	Error string `json:"err"`
	// TLSError is the handshake error that caused an h2c fallback.
	TLSError string `json:"tls-error"`
}

// captureClientLogs returns what fn logs at level info and above.
func captureClientLogs(t *testing.T, fn func(context.Context)) []clientLogLine {
	t.Helper()
	var out bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithQuiet(), logger.WithFormat("json"), logger.WithWriter(&out)))
	fn(ctx)
	var lines []clientLogLine
	for line := range strings.Lines(out.String()) {
		var record clientLogLine
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		lines = append(lines, record)
	}
	return lines
}

// transportLines returns the per-coordinator lines among lines.
func transportLines(lines []clientLogLine) []string {
	var transport []string
	for _, line := range lines {
		if strings.HasPrefix(line.Msg, "Peer transport to ") {
			transport = append(transport, line.Msg)
		}
	}
	return transport
}

// A client dials a coordinator on its host at its local address, and still
// verifies its certificate against the advertised name. When nothing answers
// there, it dials the advertised address.
func TestClientLocalAddress(t *testing.T) {
	t.Parallel()

	certFile, keyFile := peercert.Write(t, t.TempDir(), peercert.Options{
		Name: "server", DNSNames: []string{"coordinator.invalid", "localhost"},
	})
	creds, err := credentials.NewServerTLSFromFile(certFile, keyFile)
	require.NoError(t, err)
	coord := serveTestCoordinator(t, creds)
	port := strconv.Itoa(coord.port)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, closed.Close())

	for _, tt := range []struct{ name, advertised, local string }{
		{"Local", "coordinator.invalid:" + port, coord.addr},
		{"Fallback", "localhost:" + port, closed.Addr().String()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			config := DefaultConfig()
			config.Insecure = false
			config.CAFile = certFile
			config.LocalAddress = func(advertised string) string {
				if advertised == tt.advertised {
					return tt.local
				}
				return ""
			}
			member := hostInfo(tt.advertised, "")
			cli := newTestClient(t, config, member)
			client, err := cli.getOrCreateDiscoveredClient(member)
			require.NoError(t, err)
			assert.NoError(t, cli.isHealthy(t.Context(), client))
		})
	}
}
