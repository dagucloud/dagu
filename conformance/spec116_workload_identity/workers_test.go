// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// vaultServer takes every identity token and keeps its subject.
type vaultServer struct {
	address, caCert string

	mu       sync.Mutex
	subjects []string
}

func startVault(t *testing.T) *vaultServer {
	t.Helper()
	v := &vaultServer{caCert: filepath.Join(t.TempDir(), "ca.pem")}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/jwt/login":
			var login struct{ JWT string }
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&login))
			var claims jwt.RegisteredClaims
			_, _, err := jwt.NewParser().ParseUnverified(login.JWT, &claims)
			assert.NoError(t, err)
			v.mu.Lock()
			v.subjects = append(v.subjects, claims.Subject)
			v.mu.Unlock()
			_, _ = io.WriteString(w, `{"auth": {"client_token": "vault-session"}}`)
		case "/v1/auth/token/revoke-self":
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, `{"data": {"data": {"password": "from-vault"}}}`)
		}
	}))
	t.Cleanup(server.Close)
	v.address = server.URL
	require.NoError(t, os.WriteFile(v.caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	return v
}

// startCertificateWorker starts the services of s and a worker of another data
// directory, with the label test=true, which joins with an invite.
func (s *issuerServer) startCertificateWorker(t *testing.T) {
	t.Helper()
	const token = "spec116-peer-token"
	s.runner.Run("peer", "init", "--out", "peer").ExpectExitCode(0)
	s.env = append(s.env, "DAGU_PEER_TOKEN="+token, "DAGU_CHECK_UPDATES=false",
		"DAGU_PEER_CA_CERT_FILE="+s.runner.ProjectPath("peer/ca.crt"), "DAGU_PEER_CA_KEY_FILE="+s.runner.ProjectPath("peer/ca.key"))
	address := fmt.Sprintf("127.0.0.1:%d", harness.FreePort(t))
	services := s.runner.StartWithEnv(s.env, "start-all", "--host=127.0.0.1", "--port=0",
		"--coordinator.host=127.0.0.1", "--coordinator.advertise=127.0.0.1", "--coordinator.port="+address[len("127.0.0.1:"):])
	t.Cleanup(services.Stop)

	ca, err := os.ReadFile(s.runner.ProjectPath("peer/ca.crt"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(ca))
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(credentials.NewTLS(
		&tls.Config{RootCAs: roots, ServerName: "coordinator.dagu.invalid", MinVersion: tls.VersionTLS13})))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), "dagu-peer-token", token), harness.WaitTimeout(t))
	defer cancel()
	invite, err := coordinatorv1.NewCoordinatorServiceClient(conn).CreateInvite(ctx, &coordinatorv1.CreateInviteRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)

	worker := s.runner.StartWithEnv([]string{
		"DAGU_HOME=" + t.TempDir(), "DAGU_WORKER_INVITE=" + invite.Invite,
		"DAGU_EXPERIMENTAL_WORKLOAD_IDENTITY=true", "DAGU_EXPERIMENTAL_NAMESPACES=true",
	},
		"worker", "--worker.id=spec116-worker", "--worker.health-port=0", "--worker.labels=test=true", "--worker.coordinators="+address)
	t.Cleanup(worker.Stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("services:\n%s\nworker:\n%s", services.Output(), worker.Output())
		}
	})
}

// Spec 116 "Tokens on Workers": a worker with a certificate gets tokens for
// the runs that it was given and for the child runs that those call by a name
// written in the DAG, each with the subject of its own DAG. The process of a
// step reads one, and an s3 step trades one. The worker starts no DAG with an
// identity by a computed name, and the error says what to do. A parent on the
// server's host may compute the name.
func TestTokensOnWorkers(t *testing.T) {
	t.Parallel()
	vault, s, home := startVault(t), newIssuerServer(t), t.TempDir()
	s.env = append(s.env, "DAGU_HOME="+home, "DAGU_IDENTITY_ISSUER="+staticIssuer, "DAGU_EXPERIMENTAL_NAMESPACES=true")
	s.runner.RunWithEnv(s.env, "namespace", "create", "ops").ExpectExitCode(0)
	dir := filepath.Join(home, "namespaces", "ops")
	reading := fmt.Sprintf(`
worker_selector: {test: "true"}
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
steps:
  - name: read
    run: echo "${DB_PASSWORD}"
    identity: false
`, vault.address, vault.caCert)
	aws, out := &fakeAWS{verify: s.verifier(t), uploads: map[string]string{}}, t.TempDir()
	awsServer := httptest.NewServer(aws)
	t.Cleanup(awsServer.Close)
	using := fmt.Sprintf(`
  - id: call
    identity: {oidc: inventory}
    run: cp "$DAG_RUN_IDENTITY_TOKEN_FILE" %[1]q
  - id: upload
    identity: {aws: arn:aws:iam::111122223333:role/backup}
    action: s3.upload
    with: {key: ca.pem, source: %[3]q}
env:
  - AWS_ENDPOINT_URL_STS: %[2]q
s3: {endpoint: %[2]q, force_path_style: true, bucket: backups}
`, filepath.Join(out, "token"), awsServer.URL, vault.caCert)
	const calling = `
worker_selector: {test: "true"}
params: {TARGET: load}
steps:
  - name: call
    action: dag.run
    with: {dag: "${TARGET}"}
`
	for name, spec := range map[string]string{
		// The worker starts load by its call, and the server's host by this name.
		"load": "name: load-job" + reading + using, "computed": calling,
		"hosted":  strings.ReplaceAll(calling, `worker_selector: {test: "true"}`, ""),
		"nightly": reading + "  - name: call\n    action: dag.run\n    with: {dag: load}\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(spec), 0o600))
	}
	s.startCertificateWorker(t)

	// run returns what the status command prints of a run of dag that ended with
	// result.
	run := func(dag, result string) string {
		s.runner.RunWithEnv(s.env, "enqueue", "--namespace=ops", "--run-id="+dag, dag).ExpectExitCode(0)
		var out string
		require.Eventually(t, func() bool {
			out = s.runner.RunWithEnv(s.env, "status", "--namespace=ops", "--run-id="+dag, dag).Stdout()
			return strings.Contains(out, "Result: "+result)
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		return out
	}

	run("nightly", "Succeeded")
	vault.mu.Lock()
	require.Len(t, vault.subjects, 2)
	assert.Regexp(t, `^server:[0-9a-f-]{36}:namespace:ops:dag:nightly$`, vault.subjects[0])
	assert.Regexp(t, `^server:[0-9a-f-]{36}:namespace:ops:dag:load$`, vault.subjects[1])
	token, err := os.ReadFile(filepath.Join(out, "token"))
	require.NoError(t, err)
	called, err := aws.verify(string(token), "inventory")
	require.NoError(t, err)
	aws.mu.Lock()
	for step, claims := range map[string]jwt.MapClaims{"call": called, "upload": aws.claims} {
		for claim, want := range map[string]string{
			"sub": vault.subjects[1], "dag": "load", "root_dag": "dag:nightly", "root_run_id": "nightly", "step": step,
		} {
			assert.Equal(t, want, claims[claim], claim)
		}
	}
	assert.Equal(t, "role-key", aws.uploads["/backups/ca.pem"])
	aws.mu.Unlock()
	vault.mu.Unlock()

	// The command wraps the error.
	refusal := strings.Join(strings.Fields(run("computed", "Failed")), " ")
	assert.Contains(t, refusal, "write the name in the step, or run the parent on the server's host")
	vault.mu.Lock()
	assert.Len(t, vault.subjects, 2)
	vault.mu.Unlock()

	run("hosted", "Succeeded")
	vault.mu.Lock()
	defer vault.mu.Unlock()
	require.Len(t, vault.subjects, 3)
	assert.Equal(t, vault.subjects[1], vault.subjects[2])
}
