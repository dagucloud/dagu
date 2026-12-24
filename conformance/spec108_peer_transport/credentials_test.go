// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec108_peer_transport_test

import (
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/test/peercert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

const requireCredential = "DAGU_COORDINATOR_REQUIRE_TOKEN=true"

// A worker without a credential is told the command that gives it one, and
// that command and the one it prints join the worker, here on the
// coordinator's own host (Spec 108 §Credentials, §dagu worker invite).
func TestCredentialRefusalJoinsWorker(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	peer := newPeerFixture(t, dagu)
	peer.env = append(peer.env, requireCredential)
	coordinator := startCommandCoordinator(t, dagu, peer)
	workerHome := []string{"DAGU_HOME=" + dagu.ProjectPath("worker-home")}

	check := dagu.RunWithEnv(workerHome, "worker", "--check", "--worker.coordinators="+coordinator.addr)
	check.ExpectExitCode(1)
	_, remedy, ok := strings.Cut(check.Stdout(), "the coordinator requires a credential, and this call has none. For a worker, run 'dagu ")
	require.True(t, ok, check.Stdout())
	command, _, _ := strings.Cut(remedy, "'")
	assert.Equal(t, "worker invite --address "+coordinator.addr, command)
	waitForOutput(t, coordinator.process, "Coordinator refused a call", "peer=127.0.0.1:")

	invite := dagu.RunWithEnv(coordinator.env, strings.Fields(command)...)
	invite.ExpectExitCode(0)
	_, join, ok := strings.Cut(invite.Stdout(), "Run on the coordinator's host:\n  dagu ")
	require.True(t, ok, invite.Stdout())

	worker := dagu.StartWithEnv(workerHome, append(strings.Fields(join), "--worker.id=joined", "--worker.health-port=0")...)
	waitForOutput(t, worker, workerEnrolled)
	admin := inviteCoordinator{
		addr:  coordinator.addr,
		admin: coordinatorv1.NewCoordinatorServiceClient(dialCoordinator(t, coordinator.addr, peer.builtinTLS())),
		token: peer.token,
	}
	admin.waitForWorker(t, "joined")
}

// A client certificate that peer.client_ca_file verified is a credential, and
// a token beside it changes nothing (Spec 108 §Credentials).
func TestCredentialOwnClientCertificate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	serverCert, serverKey := peercert.Write(t, dir, peercert.Options{Name: "server", IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}})
	clientCert, clientKey := peercert.Write(t, dir, peercert.Options{Name: "client"})
	dagu := harness.NewRunner(t)
	addr := startCoordinator(t, dagu, []string{requireCredential, "DAGU_PEER_TOKEN=configured"},
		"--peer.cert-file="+serverCert, "--peer.key-file="+serverKey, "--peer.client-ca-file="+clientCert)

	for name, env := range map[string][]string{"NoToken": nil, "OtherToken": {"DAGU_PEER_TOKEN=other"}} {
		t.Run(name, func(t *testing.T) {
			result := dagu.RunWithEnv(env, "worker", "--check", "--worker.coordinators="+addr, "--peer.insecure=false",
				"--peer.client-ca-file="+serverCert, "--peer.cert-file="+clientCert, "--peer.key-file="+clientKey)
			result.ExpectExitCode(0)
			assert.Contains(t, result.Stdout(), "serving, and it accepted the call")
		})
	}
}
