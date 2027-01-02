// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec108_peer_transport_test

import (
	"fmt"
	"net"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/test/nettest"
	"github.com/dagucloud/dagu/v3/internal/test/peercert"
)

// dagu worker --check prints the start line and the ignored-setting warnings
// instead of logging them, then what the coordinator answered. A worker that
// shares the coordinator's data directory uses built-in TLS from its
// published CA certificate and sends the peer token there. Without
// worker.coordinators, the check dials the coordinators in the service
// registry of its data directory, then fails since the worker does not
// start without worker.coordinators (Spec 108 §dagu worker --check).
func TestWorkerCheckBuiltinTLS(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	sharedHome := []string{"DAGU_HOME=" + t.TempDir()}
	addr := startCoordinator(t, dagu, sharedHome)

	result := dagu.RunWithEnv(sharedHome, "worker", "--check", "--worker.coordinators="+addr)

	result.ExpectExitCode(0)
	for _, want := range []string{
		builtinFromDataDir + "\nCoordinator " + addr + "\n",
		"  Transport: built-in TLS (from the coordinator's data directory)\n  Reachable: yes\n  Handshake: TLS\n",
		"DNS:" + coordinatorCertName,
		"  Credential: the peer token that the coordinator generated\n",
		"  Coordinator answered: serving, and it accepted the call\n",
	} {
		assert.Contains(t, result.Stdout(), want)
	}
	result.ExpectStderrNotContains("Peer transport:")

	result = dagu.RunWithEnv(sharedHome, "worker", "--check")

	result.ExpectExitCode(1)
	assert.Contains(t, result.Stdout(), "Coordinator "+addr+"\n  Transport: built-in TLS (from the coordinator's data directory)\n  Reachable: yes\n")
	assert.Contains(t, result.Stdout(), "  Coordinator answered: serving, and it accepted the call\n")
	result.ExpectStderrContains("worker.coordinators is required: set it to the address of a coordinator above that passed")
}

// A worker with no TLS source uses h2c, and peer.insecure: true selects it
// too. A coordinator without CA settings serves both built-in TLS, from the
// CA it generates, and h2c. A coordinator under coordinator.require_tls
// refuses the call, and the check says so as the worker does (Spec 108
// §Coordinator Line, §Require TLS, §Messages).
func TestWorkerCheckH2C(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	addr := serveCoordinator(t, dagu, nil, "Coordinator transport: built-in TLS and h2c (from the generated CA)")
	strict := startCoordinator(t, dagu, []string{"DAGU_COORDINATOR_REQUIRE_TLS=true"})

	for _, tc := range []struct {
		name     string
		addr     string
		args     []string
		exitCode int
		want     []string
	}{
		{name: "NoTLSSource", addr: addr, want: []string{
			h2cNoSource + "\n",
			"  Transport: h2c (from no TLS source)\n",
			"  Handshake: none, the worker uses h2c\n",
			"  Coordinator answered: serving, and it accepted the call\n",
		}},
		{name: "RequireTLS", addr: strict, args: []string{"--peer.insecure"}, exitCode: 1, want: []string{
			"  Transport: h2c (from peer.insecure: true)\n",
			"  Coordinator answered: The coordinator requires TLS. Remove peer.insecure: true.\n",
		}},
		{name: "RequireTLSNoTLSSource", addr: strict, exitCode: 1, want: []string{
			"  Transport: h2c (from no TLS source)\n",
			"  Coordinator answered: The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate.\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := dagu.Run(append([]string{"worker", "--check", "--worker.coordinators=" + tc.addr}, tc.args...)...)

			result.ExpectExitCode(tc.exitCode)
			for _, want := range tc.want {
				assert.Contains(t, result.Stdout(), want)
			}
		})
	}
}

// An address that does not answer gets the message of Spec 108 §Messages.
func TestWorkerCheckUnreachable(t *testing.T) {
	t.Parallel()
	addr := nettest.RefusedAddr
	_, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)

	result := harness.NewRunner(t).Run("worker", "--check", "--worker.coordinators="+addr)

	result.ExpectExitCode(1)
	assert.Contains(t, result.Stdout(), "  Cannot reach coordinator at "+addr+"\n"+
		"  Check that the coordinator accepts workers from other hosts, that port "+port+
		" is open on the way, and that the address is right.\n")
}

// A failed handshake names what the certificate covers, the address dialed,
// and the CA the certificate chains to (Spec 108 §dagu worker --check).
func TestWorkerCheckHandshake(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := peercert.Write(t, dir, peercert.Options{Name: "server", DNSNames: []string{"coordinator.test"}})
	otherCA, _ := peercert.Write(t, dir, peercert.Options{Name: "other"})
	dagu := harness.NewRunner(t)
	addr := startCoordinator(t, dagu, nil, "--peer.cert-file="+certFile, "--peer.key-file="+keyFile)

	for _, tc := range []struct {
		name   string
		caFile string
		want   string
	}{
		{name: "NameNotCovered", caFile: certFile, want: "  Handshake: failed, the certificate does not cover 127.0.0.1\n"},
		{name: "OtherCA", caFile: otherCA, want: "the certificate does not chain to a CA this client trusts\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := dagu.Run("worker", "--check", "--worker.coordinators="+addr,
				"--peer.client-ca-file="+tc.caFile)

			result.ExpectExitCode(1)
			for _, want := range []string{
				tc.want,
				"    Address dialed: " + addr + "\n",
				"    Certificate covers: DNS:coordinator.test\n",
				"    Certificate chains to: server (the certificate signs itself)\n",
			} {
				assert.Contains(t, result.Stdout(), want)
			}
		})
	}
}

// Behind a proxy that passes only plaintext, a worker with a TLS setting does
// not pass the check, which says what to change (Spec 108 §When TLS fails).
func TestWorkerCheckPlaintextProxy(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	caFile, _ := peercert.Write(t, t.TempDir(), peercert.Options{Name: "ca"})
	proxy := plaintextProxy(t, startCoordinator(t, dagu, nil))

	result := dagu.Run("worker", "--check", "--worker.coordinators="+proxy, "--peer.client-ca-file="+caFile)

	result.ExpectExitCode(1)
	assert.Contains(t, result.Stdout(), "  Transport: TLS (from peer TLS files)\n")
	assert.Contains(t, result.Stdout(), "  The coordinator's address did not answer with TLS. "+
		"If a proxy on the way passes only plaintext, let it pass TLS, or set peer.insecure: true to use plaintext.\n")
	assert.NotContains(t, result.Stdout(), "h2c")
}

// A coordinator that requires a client certificate refuses none, and one
// another CA signed, and the check says which (Spec 108 §dagu worker
// --check).
func TestWorkerCheckClientCertificate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	serverCert, serverKey := peercert.Write(t, dir, peercert.Options{Name: "server", IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}})
	clientCA, _ := peercert.Write(t, dir, peercert.Options{Name: "client-ca"})
	otherCert, otherKey := peercert.Write(t, dir, peercert.Options{Name: "other-client"})
	dagu := harness.NewRunner(t)
	addr := startCoordinator(t, dagu, nil,
		"--peer.cert-file="+serverCert, "--peer.key-file="+serverKey, "--peer.client-ca-file="+clientCA)

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "None", want: "  Handshake: failed, the coordinator requires a client certificate, and the worker sends none"},
		{name: "OtherCA", args: []string{"--peer.cert-file=" + otherCert, "--peer.key-file=" + otherKey},
			want: "  Handshake: failed, the coordinator requires a client certificate that its peer.client_ca_file signed, and " +
				otherCert + " is not one, so the worker sends none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := dagu.Run(append([]string{"worker", "--check", "--worker.coordinators=" + addr,
				"--peer.insecure=false", "--peer.client-ca-file=" + serverCert}, tc.args...)...)

			result.ExpectExitCode(1)
			assert.Contains(t, result.Stdout(), tc.want)
		})
	}
}

// startCoordinator starts a coordinator on a loopback port with env and
// returns its address once it serves.
func startCoordinator(t *testing.T, dagu *harness.Runner, env []string, args ...string) string {
	t.Helper()
	port := harness.FreePort(t)
	coordinator := dagu.StartWithEnv(env, append([]string{
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	}, args...)...)
	waitForOutput(t, coordinator, "Starting to serve on coordinator service")
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}
