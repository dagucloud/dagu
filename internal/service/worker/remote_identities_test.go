// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// identityCoordinator answers MintIdentityToken with respond.
type identityCoordinator func(*coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error)

func (c identityCoordinator) MintIdentityToken(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	return c(req)
}

func (c identityCoordinator) AdmitIdentities(context.Context, serviceregistry.HostInfo, *coordinatorv1.AdmitIdentitiesRequest) error {
	return errors.New("not expected")
}

// admissionCoordinator answers AdmitIdentities with itself, and nothing else.
type admissionCoordinator func(*coordinatorv1.AdmitIdentitiesRequest) error

func (c admissionCoordinator) AdmitIdentities(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.AdmitIdentitiesRequest) error {
	return c(req)
}

func (c admissionCoordinator) MintIdentityToken(context.Context, serviceregistry.HostInfo, *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	return nil, errors.New("not expected")
}

func newTestIdentities(client coordinator.IdentityTokenClient) (*remoteIdentities, *testClock) {
	clock := &testClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return &remoteIdentities{
		client: client, claimToken: "claim-1", dag: &ir.DAG{Name: "backup"}, dagRunID: "run-1", now: clock.Now,
		run: coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: "key-1", AttemptID: "attempt-1"},
	}, clock
}

var backupTarget = ir.IdentityTarget{
	Provider: ir.IdentityProviderAWS, Scope: ir.IdentityScopeDAG, Audience: "sts.amazonaws.com",
	AWS: &ir.AWSIdentity{RoleARN: "arn:aws:iam::111122223333:role/dagu-backup", Region: "eu-west-1"},
}

// A request names the attempt, its claim token, the run, and what is asked
// for, and the token has all that the coordinator answered. The time that the
// answer took counts against the lifetime.
func TestRemoteIdentitiesToken(t *testing.T) {
	t.Parallel()
	var got *coordinatorv1.MintIdentityTokenRequest
	var clock *testClock
	source, moving := newTestIdentities(identityCoordinator(func(req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
		got = req
		clock.Advance(20 * time.Second)
		return &coordinatorv1.MintIdentityTokenResponse{
			Token: "signed", LifetimeSeconds: 900, TokenId: "jti-1", Issuer: "https://console.example.com/oidc/servers/a", Subject: "server:a:dag:backup",
			Target: convert.IdentityTargetToProto(backupTarget),
		}, nil
	}))
	clock = moving

	token, err := source.Token(t.Context(), identity.TokenRequest{Connection: "backup-s3", Step: "upload", StepRetry: 2})
	require.NoError(t, err)
	want := &coordinatorv1.MintIdentityTokenRequest{
		WorkerId: "worker-1", AttemptKey: "key-1", AttemptId: "attempt-1", ClaimToken: "claim-1",
		DagName: "backup", DagRunId: "run-1", Connection: "backup-s3", StepName: "upload", StepRetry: 2,
	}
	assert.True(t, proto.Equal(want, got), got)
	assert.Equal(t, &identity.Token{
		Value: "signed", Lifetime: 880 * time.Second, ID: "jti-1", Issuer: "https://console.example.com/oidc/servers/a",
		Subject: "server:a:dag:backup", Audience: "sts.amazonaws.com", Target: backupTarget,
	}, token)

	// A child run tells which calls lead to it.
	source.calls = []ir.DAGCall{{Name: "etl/backup", Digest: "ab12"}, {NodeStep: "restart"}}
	_, err = source.Token(t.Context(), identity.TokenRequest{Connection: "backup-s3", Step: "upload", StepRetry: 2})
	require.NoError(t, err)
	want.Calls = []*coordinatorv1.DAGCall{{Name: "etl/backup", DefinitionSha256: "ab12"}, {NodeStep: "restart"}}
	assert.True(t, proto.Equal(want, got), got)
}

// Each failure names the identity, and a coordinator that predates identities
// is told apart from one that refuses.
func TestRemoteIdentitiesError(t *testing.T) {
	t.Parallel()
	for want, respond := range map[string]identityCoordinator{
		`identity "aws": the coordinator must be upgraded to mint identity tokens for workers`: func(*coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
			return nil, status.Error(codes.Unimplemented, "unknown method MintIdentityToken")
		},
		`identity "aws": identity token denied: step "upload": the step is at retry 1, not 0`: func(*coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
			return nil, status.Error(codes.PermissionDenied, `identity token denied: step "upload": the step is at retry 1, not 0`)
		},
		`identity "aws": the coordinator is gone`: func(*coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
			return nil, errors.New("the coordinator is gone")
		},
		`identity "aws": the coordinator answered settings that this worker cannot use: `: func(*coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
			return &coordinatorv1.MintIdentityTokenResponse{Token: "signed", Target: &coordinatorv1.IdentityTarget{Provider: "later"}}, nil
		},
	} {
		source, _ := newTestIdentities(respond)
		token, err := source.Token(t.Context(), identity.TokenRequest{Provider: "aws", Step: "upload"})
		assert.ErrorContains(t, err, want)
		assert.NotContains(t, err.Error(), "signed")
		assert.Nil(t, token)
	}
}

// The admission of a run is one request, whose answer the worker passes on.
func TestRemoteIdentitiesAdmit(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		answer error
		want   string
	}{
		"Admitted": {},
		"Refused": {status.Error(codes.NotFound, "connection \"backup-s3\": connection not found\nconnection \"lake\": connection not found"),
			"connection \"backup-s3\": connection not found\nconnection \"lake\": connection not found"},
		"OldVersion": {status.Error(codes.Unimplemented, "unknown method"), errIdentityCoordinatorUpgrade.Error()},
		"NoAnswer":   {errors.New("the coordinator is gone"), "the coordinator is gone"},
	} {
		var got []*coordinatorv1.AdmitIdentitiesRequest
		source, _ := newTestIdentities(admissionCoordinator(func(req *coordinatorv1.AdmitIdentitiesRequest) error {
			got = append(got, req)
			return test.answer
		}))
		source.calls = []ir.DAGCall{{Name: "etl/backup", Digest: "ab12"}}
		err := source.Admit(t.Context(), "attempt-1")
		if test.want == "" {
			require.NoError(t, err, name)
		} else {
			require.EqualError(t, err, test.want, name)
		}
		require.Len(t, got, 1, name)
		assert.True(t, proto.Equal(&coordinatorv1.AdmitIdentitiesRequest{
			WorkerId: "worker-1", AttemptKey: "key-1", AttemptId: "attempt-1", ClaimToken: "claim-1",
			DagName: "backup", DagRunId: "run-1", Calls: []*coordinatorv1.DAGCall{{Name: "etl/backup", DefinitionSha256: "ab12"}},
		}, got[0]), name)
	}
}

// A check of an identity connection answers the settings of its target.
func TestRemoteConnectionsIdentity(t *testing.T) {
	t.Parallel()
	conns, _ := newTestConnections(&tokenCoordinator{respond: func(*coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
		return &coordinatorv1.ResolveConnectionTokenResponse{Binding: &coordinatorv1.ConnectionBinding{
			Provider: "aws", Identity: convert.IdentityTargetToProto(backupTarget),
		}}, nil
	}})
	conn, err := conns.Connection(t.Context(), "backup-s3")
	require.NoError(t, err)
	assert.Equal(t, &connection.Connection{Name: "backup-s3", Provider: connection.ProviderAWS, Identity: &backupTarget}, conn)
}

// A worker reports the consumer of identities, without which it gets no run
// that names one.
func TestWorkerReportsIdentity(t *testing.T) {
	t.Parallel()
	heartbeat, poll := reportedConsumers(t, func(*Worker) {})
	assert.Contains(t, heartbeat, connection.ConsumerIdentity)
	assert.Contains(t, poll, connection.ConsumerIdentity)
}

// A worker reports the consumer of sandboxed steps only when the check of
// its host passed as it started, so that a worker whose host cannot start a
// sandbox, or that has sandboxes off, gets no run with a sandboxed step and
// takes every other run.
func TestWorkerReportsSandboxes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		check func() error
		want  bool
	}{
		"off":        {nil, false},
		"host lacks": {func() error { return errors.New("runsc is missing") }, false},
		"host can":   {func() error { return nil }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			heartbeat, poll := reportedConsumers(t, func(w *Worker) {
				if tc.check != nil {
					w.SetSandboxCheck(tc.check)
				}
			})
			assert.Equal(t, tc.want, slices.Contains(heartbeat, spec.ConnectionConsumerSandbox), "heartbeat")
			assert.Equal(t, tc.want, slices.Contains(poll, spec.ConnectionConsumerSandbox), "poll")
			assert.Contains(t, poll, connection.ConsumerIdentity)
		})
	}
}

// reportedConsumers starts a worker that setup prepares, and returns the
// connection consumers of its first heartbeat and of its first poll.
func reportedConsumers(t *testing.T, setup func(*Worker)) (heartbeat, poll []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := newMockRemoteCoordinatorClient()
	var mu sync.Mutex
	client.HeartbeatFunc = func(_ context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		heartbeat = req.GetConnectionConsumers()
		if poll != nil {
			cancel()
		}
		return &coordinatorv1.HeartbeatResponse{}, nil
	}
	client.PollFunc = func(ctx context.Context, _ backoff.RetryPolicy, req *coordinatorv1.PollRequest) (*coordinatorv1.Task, error) {
		mu.Lock()
		poll = req.GetConnectionConsumers()
		if heartbeat != nil {
			cancel()
		}
		mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	w := NewWorker("worker-1", 1, client, nil, &config.Config{}, nil)
	w.SetHandler(noopHealthTaskHandler{})
	setup(w)
	require.NoError(t, w.Start(ctx))
	mu.Lock()
	defer mu.Unlock()
	return heartbeat, poll
}
