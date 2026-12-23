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
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// identityCoordinator answers MintIdentityToken with respond.
type identityCoordinator func(*coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error)

func (c identityCoordinator) MintIdentityToken(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
	return c(req)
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

// Before the first step the worker checks each identity that the DAG uses once,
// for what uses it. The answers tell which connections have one provider.
func TestRemoteIdentitiesAdmit(t *testing.T) {
	t.Parallel()
	backup, inline := ir.Identity{Connection: "backup-s3"}, ir.Identity{Target: &ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "a"}}
	for name, test := range map[string]struct {
		step []ir.Identity
		err  error
		want string
	}{
		"Admitted":   {step: []ir.Identity{backup, inline}},
		"TwoOfAWS":   {step: []ir.Identity{backup, {Connection: "archive-s3"}}, want: `step "upload" has two identities of the provider aws`},
		"Refused":    {step: []ir.Identity{inline}, err: status.Error(codes.FailedPrecondition, "this server cannot sign identity tokens"), want: `identity "backup-s3": this server cannot sign identity tokens`},
		"OldVersion": {step: []ir.Identity{inline}, err: status.Error(codes.Unimplemented, "unknown method"), want: errIdentityCoordinatorUpgrade.Error()},
	} {
		var asked []string
		source, _ := newTestIdentities(identityCoordinator(func(req *coordinatorv1.MintIdentityTokenRequest) (*coordinatorv1.MintIdentityTokenResponse, error) {
			assert.True(t, req.GetCheckOnly(), name)
			asked = append(asked, req.GetStepName()+":"+req.GetConnection()+req.GetProvider())
			if test.err != nil {
				return nil, test.err
			}
			target := backupTarget
			if req.GetProvider() != "" {
				target = *inline.Target
			}
			return &coordinatorv1.MintIdentityTokenResponse{Target: convert.IdentityTargetToProto(target)}, nil
		}))
		unused := ir.Identity{Target: &ir.IdentityTarget{Provider: ir.IdentityProviderVault}}
		source.dag = &ir.DAG{
			Name: "backup", Identities: []ir.Identity{backup, unused}, Secrets: []secretref.Ref{{Name: "DB_PASSWORD", Provider: "aws"}},
			Steps: []ir.Step{{Name: "upload", Identities: test.step}, {Name: "check"}},
		}
		err := source.Admit(t.Context(), "attempt-1")
		if test.want != "" {
			assert.ErrorContains(t, err, test.want, name)
			continue
		}
		require.NoError(t, err, name)
		assert.Equal(t, []string{":backup-s3", "upload:oidc"}, asked)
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
// that names one, only while it can load such a DAG.
func TestWorkerReportsIdentity(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		client := newMockRemoteCoordinatorClient()
		var mu sync.Mutex
		var heartbeat, poll []string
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
		w := NewWorker("worker-1", 1, client, nil, &config.Config{WorkloadIdentityEnabled: enabled}, nil)
		w.SetHandler(noopHealthTaskHandler{})
		require.NoError(t, w.Start(ctx))
		cancel()
		mu.Lock()
		for name, consumers := range map[string][]string{"heartbeat": heartbeat, "poll": poll} {
			require.NotEmpty(t, consumers, name)
			assert.Equal(t, enabled, slices.Contains(consumers, connection.ConsumerIdentity), name)
		}
		mu.Unlock()
	}
}
