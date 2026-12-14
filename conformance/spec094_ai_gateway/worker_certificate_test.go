// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// coordinatorCertName is the name in the certificate of a coordinator on
// built-in TLS.
const coordinatorCertName = "coordinator.dagu.invalid"

// A chat.completion step runs on a worker that holds no peer token and
// proves itself with the worker certificate it enrolled with: its request
// passes the identity checks over the certificate, the provider gets the
// key, the run keeps the masked answer, and no file of the worker or of the
// coordinator holds the key (Spec 094 §Identity Checks).
func TestWorkerCertificate(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	dagu.Run("peer", "init", "--out", "peer").ExpectExitCode(0)
	env = append(env,
		"DAGU_PEER_CA_CERT_FILE="+dagu.ProjectPath("peer/ca.crt"),
		"DAGU_PEER_CA_KEY_FILE="+dagu.ProjectPath("peer/ca.key"),
	)
	_, coordinatorPort := startServices(t, dagu, env)
	admin := builtinTLSClient(t, dagu, coordinatorPort)
	created, err := admin.CreateInvite(peerContext(t), &coordinatorv1.CreateInviteRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)

	workerHome := t.TempDir()
	startWorker(t, dagu, coordinatorPort, []string{
		"DAGU_HOME=" + workerHome, "DAGU_WORKER_INVITE=" + created.Invite, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	})

	const runID = "spec094-worker-certificate"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Succeeded")

	workers, err := admin.GetWorkers(peerContext(t), &coordinatorv1.GetWorkersRequest{})
	require.NoError(t, err)
	idx := slices.IndexFunc(workers.Workers, func(w *coordinatorv1.WorkerInfo) bool { return w.WorkerId == "spec094-worker" })
	require.NotEqual(t, -1, idx, "the coordinator lists the worker")
	require.Equal(t, coordinatorv1.WorkerConnection_WORKER_CONNECTION_CERTIFICATE, workers.Workers[idx].Connection,
		"the worker calls the coordinator with its certificate")
	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome)
}

// builtinTLSClient returns a client of the coordinator at coordinatorPort
// on built-in TLS, which trusts the CA of dagu peer init in the project.
func builtinTLSClient(t *testing.T, dagu *harness.Runner, coordinatorPort int) coordinatorv1.CoordinatorServiceClient {
	t.Helper()
	caPEM, err := fileutil.ReadFile(dagu.ProjectPath("peer/ca.crt"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(caPEM))
	creds := credentials.NewTLS(&tls.Config{RootCAs: roots, ServerName: coordinatorCertName, MinVersion: tls.VersionTLS13})
	return coordinatorClient(t, coordinatorPort, creds)
}

// coordinatorClient returns a client of the coordinator at coordinatorPort
// over creds.
func coordinatorClient(t *testing.T, coordinatorPort int, creds credentials.TransportCredentials) coordinatorv1.CoordinatorServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", coordinatorPort), grpc.WithTransportCredentials(creds))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return coordinatorv1.NewCoordinatorServiceClient(conn)
}

// peerContext returns a context of a call with the peer token, which ends
// with the wait budget of the test.
func peerContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), harness.WaitTimeout(t))
	t.Cleanup(cancel)
	return metadata.AppendToOutgoingContext(ctx, "dagu-peer-token", peerToken)
}
