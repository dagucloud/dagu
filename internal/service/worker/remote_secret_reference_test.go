// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	workersvc "github.com/dagucloud/dagu/v2/internal/service/worker"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"
	"google.golang.org/grpc/metadata"
)

func TestRemoteTaskHandlerResolvesRegistrySecretsViaCoordinator(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-secrets")
	require.NoError(t, err)
	coordinatorSecrets, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)

	now := time.Now().UTC()
	sec, err := secretpkg.New(secretpkg.CreateInput{
		Ref:          "prod/my-secret",
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "test",
	}, now)
	require.NoError(t, err)
	require.NoError(t, coordinatorSecrets.Create(ctx, sec, &secretpkg.WriteValueInput{
		Value:     "coordinator-secret-value",
		CreatedBy: "test",
		CreatedAt: now,
	}))

	client := &secretResolvingRemoteCoordinatorClient{
		resolveSecret: func(ctx context.Context, ref secretref.Ref, workspace string, checkOnly bool) (string, error) {
			resolver := secretpkg.NewReferenceResolver(coordinatorSecrets, workspace)
			if checkOnly {
				return "", resolver.CheckReferenceAccessibility(ctx, ref)
			}
			return resolver.ResolveReference(ctx, ref)
		},
	}
	workerID := "secret-reference-worker"
	dagRunID := "secret-reference-run"

	cfg := &config.Config{
		Paths: config.PathsConfig{DataDir: t.TempDir()},
	}
	backend := file.NewBackend(cfg.Paths)
	handler := workersvc.NewRemoteTaskHandler(workersvc.RemoteTaskHandlerConfig{
		WorkerID:          workerID,
		CoordinatorClient: client,
		Config:            cfg,
		SecretStore:       file.NewSecretStore(ctx, cfg, backend.Collection(persis.CollectionSecrets)),
		ProfileStore:      file.NewProfileStore(ctx, cfg, backend.Collection(persis.CollectionProfiles)),
	})

	task := &coordinatorv1.Task{
		Operation:            coordinatorv1.Operation_OPERATION_START,
		Target:               "registry-secret-dag",
		RootDagRunName:       "registry-secret-dag",
		RootDagRunId:         dagRunID,
		DagRunId:             dagRunID,
		AttemptId:            "attempt-1",
		AttemptKey:           "attempt-key-1",
		OwnerCoordinatorId:   "coord-1",
		OwnerCoordinatorHost: "127.0.0.1",
		OwnerCoordinatorPort: 4521,
		Definition: fmt.Sprintf(`
secrets:
  - name: MY_SECRET
    ref: prod/my-secret
steps:
  - name: main
%s
`, secretAssertionStep()),
	}

	err = handler.Handle(ctx, task)
	require.NoError(t, err)
	require.Equal(t, []secretref.Ref{{Name: "MY_SECRET", Ref: "prod/my-secret"}}, client.resolvedRefs())
	require.Equal(t, []serviceregistry.HostInfo{{ID: "coord-1", Host: "127.0.0.1", Port: 4521}}, client.resolvedOwners())
	require.Equal(t, []coordinator.WorkerAttempt{{
		WorkerID: workerID, AttemptKey: "attempt-key-1", AttemptID: "attempt-1", DAGName: "registry-secret-dag",
	}}, client.resolvedRuns())

	reported := client.reportedStatuses()
	require.NotEmpty(t, reported)
	status, convErr := convert.ProtoToDAGRunStatus(reported[len(reported)-1].Status)
	require.NoError(t, convErr)
	assert.Equal(t, ir.Succeeded, status.Status)
}

// An SSH key and its passphrase from the secret registry reach a worker
// through the coordinator, and the worker unlocks the key at run start.
func TestRemoteTaskHandlerResolvesSSHCredentialsViaCoordinator(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-secrets")
	require.NoError(t, err)
	coordinatorSecrets, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := gossh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("open sesame"))
	require.NoError(t, err)
	keyPEM := string(pem.EncodeToMemory(block))

	now := time.Now().UTC()
	for ref, value := range map[string]string{"ssh/deploy-key": keyPEM, "ssh/passphrase": "open sesame"} {
		sec, err := secretpkg.New(secretpkg.CreateInput{
			Ref:          ref,
			ProviderType: secretpkg.ProviderDaguManaged,
			CreatedBy:    "test",
		}, now)
		require.NoError(t, err)
		require.NoError(t, coordinatorSecrets.Create(ctx, sec, &secretpkg.WriteValueInput{
			Value:     value,
			CreatedBy: "test",
			CreatedAt: now,
		}))
	}

	client := &secretResolvingRemoteCoordinatorClient{
		resolveSecret: func(ctx context.Context, ref secretref.Ref, workspace string, _ bool) (string, error) {
			return secretpkg.NewReferenceResolver(coordinatorSecrets, workspace).ResolveReference(ctx, ref)
		},
	}
	cfg := &config.Config{
		Paths: config.PathsConfig{DataDir: t.TempDir()},
	}
	backend := file.NewBackend(cfg.Paths)
	handler := workersvc.NewRemoteTaskHandler(workersvc.RemoteTaskHandlerConfig{
		WorkerID:          "ssh-secret-worker",
		CoordinatorClient: client,
		Config:            cfg,
		SecretStore:       file.NewSecretStore(ctx, cfg, backend.Collection(persis.CollectionSecrets)),
		ProfileStore:      file.NewProfileStore(ctx, cfg, backend.Collection(persis.CollectionProfiles)),
	})

	err = handler.Handle(ctx, &coordinatorv1.Task{
		Operation:            coordinatorv1.Operation_OPERATION_START,
		Target:               "ssh-secret-dag",
		RootDagRunName:       "ssh-secret-dag",
		RootDagRunId:         "ssh-secret-run",
		DagRunId:             "ssh-secret-run",
		AttemptId:            "attempt-1",
		AttemptKey:           "attempt-key-1",
		OwnerCoordinatorId:   "coord-1",
		OwnerCoordinatorHost: "127.0.0.1",
		OwnerCoordinatorPort: 4521,
		Definition: `
ssh:
  host: app.invalid
  user: deploy
  strict_host_key: false
  key: {secret: ssh/deploy-key}
  passphrase: {secret: ssh/passphrase}
steps:
  - name: main
    action: noop
`,
	})
	require.NoError(t, err)
	require.Equal(t, []secretref.Ref{
		{Name: "ssh.key", Ref: "ssh/deploy-key"},
		{Name: "ssh.passphrase", Ref: "ssh/passphrase"},
	}, client.resolvedRefs())

	reported := client.reportedStatuses()
	require.NotEmpty(t, reported)
	status, convErr := convert.ProtoToDAGRunStatus(reported[len(reported)-1].Status)
	require.NoError(t, convErr)
	assert.Equal(t, ir.Succeeded, status.Status)
	statusJSON, err := json.Marshal(status)
	require.NoError(t, err)
	assert.NotContains(t, string(statusJSON), "open sesame")
}

func secretAssertionStep() string {
	if runtime.GOOS == "windows" {
		return `    run: |
      if ($env:MY_SECRET -ne 'coordinator-secret-value') { throw "unexpected secret value: $env:MY_SECRET" }
    with:
      shell: powershell`
	}
	return `    run: test "$MY_SECRET" = "coordinator-secret-value"`
}

type secretResolvingRemoteCoordinatorClient struct {
	mu            sync.Mutex
	reported      []*coordinatorv1.ReportStatusRequest
	resolved      []secretref.Ref
	owners        []serviceregistry.HostInfo
	runs          []coordinator.WorkerAttempt
	checks        []bool
	resolveSecret func(context.Context, secretref.Ref, string, bool) (string, error)
}

var _ coordinator.Client = (*secretResolvingRemoteCoordinatorClient)(nil)
var _ coordinator.SecretReferenceClient = (*secretResolvingRemoteCoordinatorClient)(nil)

func (c *secretResolvingRemoteCoordinatorClient) reportedStatuses() []*coordinatorv1.ReportStatusRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*coordinatorv1.ReportStatusRequest(nil), c.reported...)
}

func (c *secretResolvingRemoteCoordinatorClient) resolvedRefs() []secretref.Ref {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]secretref.Ref(nil), c.resolved...)
}

func (c *secretResolvingRemoteCoordinatorClient) resolvedOwners() []serviceregistry.HostInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]serviceregistry.HostInfo(nil), c.owners...)
}

func (c *secretResolvingRemoteCoordinatorClient) resolvedRuns() []coordinator.WorkerAttempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]coordinator.WorkerAttempt(nil), c.runs...)
}

func (c *secretResolvingRemoteCoordinatorClient) Dispatch(context.Context, dispatch.DispatchRequest) error {
	return nil
}

func (c *secretResolvingRemoteCoordinatorClient) Cleanup(context.Context) error {
	return nil
}

func (c *secretResolvingRemoteCoordinatorClient) GetDAGRunStatus(context.Context, string, string, *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
	return &dispatch.DAGRunStatusResult{Found: false}, nil
}

func (c *secretResolvingRemoteCoordinatorClient) RequestCancel(context.Context, string, string, *ir.DAGRunRef) error {
	return nil
}

func (c *secretResolvingRemoteCoordinatorClient) Poll(context.Context, backoff.RetryPolicy, *coordinatorv1.PollRequest) (*coordinatorv1.Task, error) {
	return nil, nil
}

func (c *secretResolvingRemoteCoordinatorClient) GetWorkers(context.Context) ([]*coordinatorv1.WorkerInfo, error) {
	return nil, nil
}

func (c *secretResolvingRemoteCoordinatorClient) Heartbeat(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	return &coordinatorv1.HeartbeatResponse{}, nil
}

func (c *secretResolvingRemoteCoordinatorClient) AckTaskClaimTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
	return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
}

func (c *secretResolvingRemoteCoordinatorClient) RunHeartbeatTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error) {
	return &coordinatorv1.RunHeartbeatResponse{}, nil
}

func (c *secretResolvingRemoteCoordinatorClient) ReportStatus(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	c.mu.Lock()
	c.reported = append(c.reported, req)
	c.mu.Unlock()
	return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
}

func (c *secretResolvingRemoteCoordinatorClient) ReportStatusTo(ctx context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	return c.ReportStatus(ctx, req)
}

func (c *secretResolvingRemoteCoordinatorClient) StreamLogs(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	return newSecretTestStreamLogsClient(), nil
}

func (c *secretResolvingRemoteCoordinatorClient) StreamLogsTo(ctx context.Context, _ serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	return c.StreamLogs(ctx)
}

func (c *secretResolvingRemoteCoordinatorClient) StreamArtifacts(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	return newSecretTestStreamArtifactsClient(), nil
}

func (c *secretResolvingRemoteCoordinatorClient) StreamArtifactsTo(ctx context.Context, _ serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	return c.StreamArtifacts(ctx)
}

func (c *secretResolvingRemoteCoordinatorClient) GetDAG(context.Context, string) (string, error) {
	return "", nil
}

func (c *secretResolvingRemoteCoordinatorClient) Metrics() coordinator.Metrics {
	return coordinator.Metrics{IsConnected: true}
}

func (c *secretResolvingRemoteCoordinatorClient) ResolveSecretReference(ctx context.Context, owner serviceregistry.HostInfo, ref secretref.Ref, workspace string, checkOnly bool, run coordinator.WorkerAttempt) (string, error) {
	if owner.Host == "" {
		return "", fmt.Errorf("secret resolution for %q did not target the owner coordinator", ref.Ref)
	}
	c.mu.Lock()
	c.resolved = append(c.resolved, ref)
	c.owners = append(c.owners, owner)
	c.runs = append(c.runs, run)
	c.checks = append(c.checks, checkOnly)
	c.mu.Unlock()
	return c.resolveSecret(ctx, ref, workspace, checkOnly)
}

func (c *secretResolvingRemoteCoordinatorClient) resolvedChecks() []bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]bool(nil), c.checks...)
}

func (c *secretResolvingRemoteCoordinatorClient) ResolveNodeSecretReference(_ context.Context, _ serviceregistry.HostInfo, node string, ref secretref.Ref, _ string, _ coordinator.WorkerAttempt) (string, error) {
	return "", fmt.Errorf("no node secret %q for node %q", ref.Ref, node)
}

type secretTestStreamLogsClient struct {
	mu     sync.Mutex
	chunks []*coordinatorv1.LogChunk
	ctx    context.Context
}

func newSecretTestStreamLogsClient() *secretTestStreamLogsClient {
	return &secretTestStreamLogsClient{ctx: context.Background()}
}

func (c *secretTestStreamLogsClient) Send(chunk *coordinatorv1.LogChunk) error {
	c.mu.Lock()
	c.chunks = append(c.chunks, chunk)
	c.mu.Unlock()
	return nil
}

func (c *secretTestStreamLogsClient) CloseAndRecv() (*coordinatorv1.StreamLogsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &coordinatorv1.StreamLogsResponse{ChunksReceived: uint64(len(c.chunks))}, nil
}

func (c *secretTestStreamLogsClient) Header() (metadata.MD, error) { return nil, nil }
func (c *secretTestStreamLogsClient) Trailer() metadata.MD         { return nil }
func (c *secretTestStreamLogsClient) CloseSend() error             { return nil }
func (c *secretTestStreamLogsClient) Context() context.Context     { return c.ctx }
func (c *secretTestStreamLogsClient) SendMsg(any) error            { return nil }
func (c *secretTestStreamLogsClient) RecvMsg(any) error            { return nil }

type secretTestStreamArtifactsClient struct {
	mu     sync.Mutex
	chunks []*coordinatorv1.ArtifactChunk
	ctx    context.Context
}

func newSecretTestStreamArtifactsClient() *secretTestStreamArtifactsClient {
	return &secretTestStreamArtifactsClient{ctx: context.Background()}
}

func (c *secretTestStreamArtifactsClient) Send(chunk *coordinatorv1.ArtifactChunk) error {
	c.mu.Lock()
	c.chunks = append(c.chunks, chunk)
	c.mu.Unlock()
	return nil
}

func (c *secretTestStreamArtifactsClient) CloseAndRecv() (*coordinatorv1.StreamArtifactsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &coordinatorv1.StreamArtifactsResponse{ChunksReceived: uint64(len(c.chunks))}, nil
}

func (c *secretTestStreamArtifactsClient) Header() (metadata.MD, error) { return nil, nil }
func (c *secretTestStreamArtifactsClient) Trailer() metadata.MD         { return nil }
func (c *secretTestStreamArtifactsClient) CloseSend() error             { return nil }
func (c *secretTestStreamArtifactsClient) Context() context.Context     { return c.ctx }
func (c *secretTestStreamArtifactsClient) SendMsg(any) error            { return nil }
func (c *secretTestStreamArtifactsClient) RecvMsg(any) error            { return nil }

func (*secretResolvingRemoteCoordinatorClient) SendScreenTo(context.Context, *coordinatorv1.ScreenWatch) (coordinatorv1.CoordinatorService_SendScreenClient, error) {
	return nil, nil
}

func (*secretResolvingRemoteCoordinatorClient) WatchScreens(context.Context, *coordinatorv1.WatchScreensRequest, func(*coordinatorv1.ScreenFrame) error) error {
	return nil
}

func (*secretResolvingRemoteCoordinatorClient) CallSandbox(context.Context, *coordinatorv1.SandboxCall) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	return nil, nil
}

func (*secretResolvingRemoteCoordinatorClient) AnswerSandboxTo(context.Context, *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error) {
	return nil, nil
}
