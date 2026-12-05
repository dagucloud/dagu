// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	// coordinatorDisabled is what start-all logs when it runs no
	// coordinator.
	coordinatorDisabled = "Coordinator disabled via configuration"
	// servingBuiltinTLSOnly is what a coordinator logs when it refuses h2c.
	servingBuiltinTLSOnly = "Coordinator transport: built-in TLS only"
	// coordinatorCertName is the name every coordinator certificate holds.
	coordinatorCertName = "coordinator.dagu.invalid"
	// remoteDAG names a DAG with a worker selector, remoteDAGSpec.
	remoteDAG     = "remote"
	remoteDAGSpec = "worker_selector:\n  gpu: \"true\"\nsteps:\n  - id: hello\n    run: echo hello\n"
)

// TestCoordinatorOffByDefault shows the desktop service running no
// coordinator while coordinator.enabled is unset, and the desktop CLI running
// a DAG with a worker selector on this host, as the service does.
func TestCoordinatorOffByDefault(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	writeFile(t, filepath.Join(p.dagsDir, remoteDAG+".yaml"), remoteDAGSpec)
	port := harness.FreePort(t)

	server := install.dagu.StartWithEnv(append([]string{"DAGU_COORDINATOR_PORT=" + strconv.Itoa(port)}, install.env...),
		startAllArgs(harness.FreePort(t))...)

	waitForOutput(t, server, serverListening, coordinatorDisabled)
	_, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	assert.Error(t, err, "the coordinator port accepts connections")
	install.run(t, nil, "start", remoteDAG).ExpectExitCode(0)
}

// TestCoordinatorBuiltinTLSOnly shows the coordinator that the desktop
// service runs once coordinator.enabled is set: it refuses h2c and calls
// without the peer token, answers built-in TLS verified against the
// published CA certificate with the token, and is not in the service
// registry, while the service's server reaches it.
func TestCoordinatorBuiltinTLSOnly(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	port, webPort := harness.FreePort(t), harness.FreePort(t)

	server := install.dagu.StartWithEnv(append([]string{
		"DAGU_COORDINATOR_ENABLED=true",
		"DAGU_COORDINATOR_PORT=" + strconv.Itoa(port),
	}, install.env...), startAllArgs(webPort)...)

	waitForOutput(t, server, serverListening, servingBuiltinTLSOnly)
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	builtinTLS := credentials.NewTLS(&tls.Config{
		RootCAs:    readCertPool(t, filepath.Join(p.dataDir, "coordinator", "peer-ca.crt")),
		ServerName: coordinatorCertName,
		MinVersion: tls.VersionTLS13,
	})
	token := readToken(t, filepath.Join(p.dataDir, "coordinator", "peer-token"))

	err := getWorkers(t, address, insecure.NewCredentials(), token)
	assert.Equal(t, codes.Unauthenticated, status.Code(err), "h2c: %v", err)
	assert.Contains(t, status.Convert(err).Message(), "requires TLS")
	err = getWorkers(t, address, builtinTLS, "")
	assert.Equal(t, codes.Unauthenticated, status.Code(err), "no token: %v", err)
	require.NoError(t, getWorkers(t, address, builtinTLS, token))

	entries, err := os.ReadDir(filepath.Join(p.dataDir, "service-registry", "coordinator"))
	if err == nil {
		assert.Empty(t, entries, "the coordinator registered")
	} else {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	var workers struct {
		Errors []string `json:"errors"`
	}
	api := fmt.Sprintf("http://127.0.0.1:%d/api/v1", webPort)
	require.Equal(t, http.StatusOK, call(t, http.MethodGet, api+"/workers", nil, &workers))
	assert.Empty(t, workers.Errors, "the server did not reach the coordinator")
}

// TestCoordinatorDesktopCLI shows the desktop CLI reaching the coordinator of
// the desktop service at the address of the service's private discovery
// record: dagu start of a DAG with a worker selector gets the coordinator's
// answer that no worker is available, and dagu worker invite its join
// readiness, where a CLI that finds no coordinator says so.
func TestCoordinatorDesktopCLI(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	writeFile(t, filepath.Join(p.dagsDir, remoteDAG+".yaml"), remoteDAGSpec)
	server := install.dagu.StartWithEnv(append([]string{
		"DAGU_COORDINATOR_ENABLED=true",
		"DAGU_COORDINATOR_PORT=" + strconv.Itoa(harness.FreePort(t)),
		// A dispatch that no worker can take fails at once.
		"DAGU_COORDINATOR_WORKER_WAIT_TIMEOUT=0s",
	}, install.env...), startAllArgs(harness.FreePort(t))...)
	waitForOutput(t, server, serverListening, servingBuiltinTLSOnly)
	records := filepath.Join(install.folder, runtimeFolder, "web-servers")
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(records)
		return err == nil && len(entries) > 0
	}, harness.WaitTimeout(t), 50*time.Millisecond, "no private discovery record")

	result := install.run(t, nil, "start", remoteDAG)

	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("no available workers")
	// An invite reaches the coordinator too, which takes no worker from
	// another host.
	invite := install.run(t, nil, "worker", "invite", "--address", "192.168.1.20:50055")
	invite.ExpectExitCode(1)
	invite.ExpectStderrContains("cannot accept workers from other hosts")
}

// TestCoordinatorRefused shows the desktop service exiting before it opens
// a listener when its coordinator would serve own certificates or listen
// beyond this computer.
func TestCoordinatorRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env     []string
		message string
	}{
		"OwnCertificates": {
			env:     []string{"DAGU_PEER_CERT_FILE=server.crt", "DAGU_PEER_KEY_FILE=server.key"},
			message: "Dagu Desktop runs the coordinator with built-in TLS only: remove peer.cert_file and peer.key_file",
		},
		"NotLoopback": {
			env:     []string{"DAGU_COORDINATOR_HOST=0.0.0.0"},
			message: "Dagu Desktop serves only on this computer: coordinator.host is 0.0.0.0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			install := newDesktopInstall(t)
			install.writeServerProfile(t)

			result := install.run(t, append([]string{"DAGU_COORDINATOR_ENABLED=true"}, tc.env...), startAllArgs(harness.FreePort(t))...)

			result.ExpectExitCode(1)
			result.ExpectStderrContains(tc.message)
			assert.NotContains(t, result.Stdout()+result.Stderr(), serverListening)
		})
	}
}

// getWorkers calls GetWorkers at address over creds, with token when it is
// not empty.
func getWorkers(t *testing.T, address string, creds credentials.TransportCredentials, token string) error {
	t.Helper()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(creds))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), harness.WaitTimeout(t))
	defer cancel()
	if token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "dagu-peer-token", token)
	}
	_, err = coordinatorv1.NewCoordinatorServiceClient(conn).GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{}, grpc.WaitForReady(true))
	return err
}

func readCertPool(t *testing.T, path string) *x509.CertPool {
	t.Helper()
	data, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(data), "no certificate in %s", path)
	return roots
}

func readToken(t *testing.T, path string) string {
	t.Helper()
	data, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	return strings.TrimSpace(string(data))
}
