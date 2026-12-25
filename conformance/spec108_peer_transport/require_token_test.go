// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec108_peer_transport_test

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/test/peercert"
)

const requireToken = "DAGU_COORDINATOR_REQUIRE_TOKEN=true"

// Under coordinator.require_token, the refusal of a worker names the command
// that invites it, with the address it dialed, on h2c and on built-in TLS. The
// coordinator's host accepts that command (Spec 108 §One Port).
func TestRequireTokenRefusal(t *testing.T) {
	t.Parallel()
	host := machineAddress(t)
	dagu := harness.NewRunner(t)
	peer := newPeerFixture(t, dagu)
	peer.env = append(peer.env, requireToken)
	coordinator := startCommandCoordinator(t, dagu, peer, "--coordinator.host=0.0.0.0")
	_, port, err := net.SplitHostPort(coordinator.addr)
	require.NoError(t, err)
	address := net.JoinHostPort(host, port)
	workerEnv := []string{"DAGU_HOME=" + dagu.ProjectPath("worker-home")}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "H2C"},
		{name: "BuiltinTLS", args: []string{"--peer.ca-cert-file=" + dagu.ProjectPath("peer/ca.crt")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := dagu.RunWithEnv(workerEnv, append([]string{"worker", "--check", "--worker.coordinators=" + address}, tc.args...)...)
			check.ExpectExitCode(1)
			assert.Contains(t, check.Stdout(), "the coordinator requires a peer token: set peer.token. "+
				"A worker can join with an invite instead: run 'dagu worker invite --address "+address+"' on the coordinator's host")
		})
	}
	dagu.RunWithEnv(coordinator.env, "worker", "invite", "--address", address).ExpectExitCode(0)
}

// A client certificate that peer.client_ca_file verified satisfies
// coordinator.require_token (Spec 108 §One Port).
func TestRequireTokenOwnClientCertificate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	serverCert, serverKey := peercert.Write(t, dir, peercert.Options{Name: "server", IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}})
	clientCert, clientKey := peercert.Write(t, dir, peercert.Options{Name: "client"})
	dagu := harness.NewRunner(t)
	addr := startCoordinator(t, dagu, []string{requireToken, "DAGU_PEER_TOKEN=configured"},
		"--peer.cert-file="+serverCert, "--peer.key-file="+serverKey, "--peer.client-ca-file="+clientCert)

	check := dagu.Run("worker", "--check", "--worker.coordinators="+addr, "--peer.insecure=false",
		"--peer.client-ca-file="+serverCert, "--peer.cert-file="+clientCert, "--peer.key-file="+clientKey)
	check.ExpectExitCode(0)
	assert.Contains(t, check.Stdout(), "serving, and it accepted the call")
}
