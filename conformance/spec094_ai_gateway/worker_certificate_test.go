// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// coordinatorCertName is the name in the certificate of a coordinator on
// built-in TLS.
const coordinatorCertName = "coordinator.dagu.invalid"

// A chat.completion step runs on a worker that holds no peer token and
// proves itself with the worker certificate it enrolled with. While the
// step's stream is open, a request of that step with the certificate that
// accepted the attempt and no claim token passes the identity checks and
// gets the masked answer, and the same request with neither is refused. The
// run then ends with the masked answer, and no file of the worker or of the
// coordinator holds the key (Spec 094 §Identity Checks).
func TestWorkerCertificate(t *testing.T) {
	t.Parallel()
	held := newHeldProvider()
	env, _, _ := gatewayHome(t, serveOn(t, http.HandlerFunc(held.serve), outboundIP(t)))
	dagu := harness.NewRunner(t)
	dagu.Run("peer", "init", "--out", "peer").ExpectExitCode(0)
	env = append(env,
		"DAGU_PEER_CA_CERT_FILE="+dagu.ProjectPath("peer/ca.crt"),
		"DAGU_PEER_CA_KEY_FILE="+dagu.ProjectPath("peer/ca.key"),
	)
	_, coordinatorPort := startServices(t, dagu, env)
	admin := coordinatorClient(t, coordinatorPort, credentials.NewTLS(builtinTLS(t, dagu)))
	created, err := admin.CreateInvite(peerContext(t), &coordinatorv1.CreateInviteRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)

	workerHome := t.TempDir()
	startWorker(t, dagu, coordinatorPort, []string{
		"DAGU_HOME=" + workerHome, "DAGU_WORKER_INVITE=" + created.Invite, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	})

	const runID = "spec094-worker-certificate"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	waitClosed(t, held.opened, "the provider got no request")
	leases, err := coordinatorStores(env).DAGRunLeaseStore.ListAll(context.Background())
	require.NoError(t, err)
	require.Len(t, leases, 1)
	require.NotEmpty(t, leases[0].CertificateID, "a worker certificate accepted the attempt")

	creds := builtinTLS(t, dagu)
	creds.Certificates = []tls.Certificate{workerCertificate(t, workerHome)}
	status, answer, err := relayRequest(callContext(t), coordinatorClient(t, coordinatorPort, credentials.NewTLS(creds)), leases[0])
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, answer, "done "+strings.Repeat("*", len(modelKey)))
	_, _, err = relayRequest(peerContext(t), coordinatorClient(t, coordinatorPort, insecure.NewCredentials()), leases[0])
	require.Equal(t, codes.PermissionDenied, grpcstatus.Code(err), "a call with no certificate and no claim token: %v", err)

	close(held.release)
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Succeeded")
	workers, err := admin.GetWorkers(peerContext(t), &coordinatorv1.GetWorkersRequest{})
	require.NoError(t, err)
	idx := slices.IndexFunc(workers.Workers, func(w *coordinatorv1.WorkerInfo) bool { return w.WorkerId == "spec094-worker" })
	require.NotEqual(t, -1, idx, "the coordinator lists the worker")
	require.Equal(t, coordinatorv1.WorkerConnection_WORKER_CONNECTION_CERTIFICATE, workers.Workers[idx].Connection,
		"the worker calls the coordinator with its certificate")
	require.Equal(t, []string{modelKey, modelKey}, held.requestKeys())
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome)
}

// relayRequest sends a Messages request of the step summarize of the
// attempt that lease names over RelayModelRequest of client, with no claim
// token, and returns the status and the body of the answer.
func relayRequest(ctx context.Context, client coordinatorv1.CoordinatorServiceClient, lease dispatch.DAGRunLease) (int, string, error) {
	stream, err := client.RelayModelRequest(ctx)
	if err != nil {
		return 0, "", err
	}
	body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`)
	if err := stream.Send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Open{Open: &coordinatorv1.RelayOpen{
		WorkerId: lease.WorkerID, AttemptKey: lease.AttemptKey, AttemptId: lease.AttemptID,
		DagName: lease.DAGRun.Name, StepName: "summarize", Connection: "anthropic-main", Protocol: "anthropic-messages",
		Method: http.MethodPost, Path: "/v1/messages", ContentLength: int64(len(body)),
		Headers: []*coordinatorv1.RelayHeader{
			{Name: "Content-Type", Value: "application/json"},
			{Name: "Anthropic-Version", Value: "2023-06-01"},
		},
	}}}); err != nil {
		return 0, "", err
	}
	// A refusal ends the stream, so a send fails with io.EOF and the
	// receive below reads why.
	_ = stream.Send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Body{
		Body: &coordinatorv1.RelayBody{Data: body, End: true},
	}})
	var (
		code   int
		answer strings.Builder
	)
	for {
		msg, err := stream.Recv()
		if err != nil {
			return 0, "", err
		}
		switch kind := msg.GetKind().(type) {
		case *coordinatorv1.RelayServerMessage_Head:
			code = int(kind.Head.GetStatus())
		case *coordinatorv1.RelayServerMessage_Body:
			answer.Write(kind.Body.GetData())
		case *coordinatorv1.RelayServerMessage_Error:
			return 0, "", fmt.Errorf("%s", kind.Error.GetMessage())
		case *coordinatorv1.RelayServerMessage_End:
			return code, answer.String(), nil
		}
	}
}

// workerCertificate returns the certificate and key that the worker with
// the Dagu home home keeps after its enrollment.
func workerCertificate(t *testing.T, home string) tls.Certificate {
	t.Helper()
	var path string
	require.NoError(t, filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "credential.json" && filepath.Base(filepath.Dir(p)) == "worker" {
			path = p
		}
		return err
	}))
	require.NotEmpty(t, path, "the worker keeps no certificate")
	data, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	var credential struct {
		Key         string `json:"key"`
		Certificate string `json:"certificate"`
	}
	require.NoError(t, json.Unmarshal(data, &credential))
	cert, err := tls.X509KeyPair([]byte(credential.Certificate), []byte(credential.Key))
	require.NoError(t, err)
	return cert
}

// builtinTLS returns the configuration of a client on built-in TLS, which
// trusts the CA of dagu peer init in the project.
func builtinTLS(t *testing.T, dagu *harness.Runner) *tls.Config {
	t.Helper()
	caPEM, err := fileutil.ReadFile(dagu.ProjectPath("peer/ca.crt"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(caPEM))
	return &tls.Config{RootCAs: roots, ServerName: coordinatorCertName, MinVersion: tls.VersionTLS13}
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
	return metadata.AppendToOutgoingContext(callContext(t), "dagu-peer-token", peerToken)
}

// callContext returns a context of a call, which ends with the wait budget
// of the test.
func callContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), harness.WaitTimeout(t))
	t.Cleanup(cancel)
	return ctx
}
