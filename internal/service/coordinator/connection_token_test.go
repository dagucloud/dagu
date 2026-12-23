// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	runtestutil "github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// connectionRun is an attempt that worker-1 runs of a DAG in workspace ops
// that declares the connection work, calling its service mail. Its local
// DAG calendar calls work's calendar, which is not one of its services,
// unlabeled declares notify, the name of the notification connection,
// models declares work for claude, inherits declares work only as
// llm.connection that claude can take, and mixed declares work for codex
// and as llm.connection that claude can take. The DAG names docs only in
// mcp_servers, and docs-inherits names docs in mcp_servers and as
// llm.connection that claude can take. The attempt was dispatched with the claim token claim-1 and
// accepted with the worker certificate cert-a.
type connectionRun struct {
	handler    *coordinator.Handler
	attemptKey string
	attemptID  string
	// refreshes counts the provider's refresh requests.
	refreshes *atomic.Int32
	conns     connection.Store
	tokens    broker.Source
	leases    dispatch.DAGRunLeaseStore
	// withCertificate returns the context of a call with the worker
	// certificate id.
	withCertificate func(id string) context.Context
}

func newConnectionRun(t *testing.T) connectionRun {
	t.Helper()
	ctx := context.Background()
	refreshes := &atomic.Int32{}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-2", "token_type": "Bearer", "expires_in": 3600})
	}))
	t.Cleanup(endpoint.Close)

	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	conns, err := stores.ConnectionStore()
	require.NoError(t, err)
	app, err := conns.CreateApp(ctx, &connection.App{
		Name: "Example", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
		ClientID: "client", ClientSecret: "secret", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Token: endpoint.URL},
	})
	require.NoError(t, err)
	for _, conn := range []*connection.Connection{
		{
			Workspace: "ops", Name: "work", Provider: connection.ProviderOAuth2, App: app.ID,
			Grant:            connection.GrantAuthorizationCode,
			Services:         []connection.Service{{Name: "mail", Access: connection.AccessRead}},
			BoundHosts:       []string{"api.example.com"},
			AllowTokenExport: true,
		},
		{Name: "notify", Provider: connection.ProviderOAuth2, App: app.ID, Grant: connection.GrantAuthorizationCode},
	} {
		created, err := conns.Create(ctx, conn)
		require.NoError(t, err)
		_, err = conns.UpdateTokenState(ctx, created, func(st *connection.TokenState) error {
			st.Status = connection.TokenStatusConnected
			st.RefreshToken = "rt-1"
			st.Account = "ops@example.com"
			// The token is older than a minute, so a rejection of it refreshes.
			now := time.Now()
			st.AccessTokens = map[string]connection.AccessToken{
				"": {Token: "at-1", ExpiresAt: now.Add(time.Hour), IssuedAt: now.Add(-time.Hour)},
			}
			return nil
		})
		require.NoError(t, err)
	}
	tokens, err := broker.New(broker.Config{Store: conns, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)

	dag := &ir.DAG{
		Name:           "mail-dag",
		Labels:         ir.NewLabels([]string{"workspace=ops"}),
		Connections:    []ir.ConnectionRef{{Name: "work", Servers: []string{"mail"}}},
		MCPConnections: []ir.ConnectionRef{{Name: "docs", Consumers: []string{connection.ConsumerMCPServers}}},
		LocalDAGs: map[string]*ir.DAG{
			"calendar": {
				Name:        "calendar",
				Labels:      ir.NewLabels([]string{"workspace=ops"}),
				Connections: []ir.ConnectionRef{{Name: "work", Servers: []string{"calendar"}}},
			},
			"unlabeled": {Name: "unlabeled", Connections: []ir.ConnectionRef{{Name: "notify"}}},
			"models": {
				Name:        "models",
				Labels:      ir.NewLabels([]string{"workspace=ops"}),
				Connections: []ir.ConnectionRef{{Name: "work", Consumers: []string{"claude"}}},
			},
			"identities": {
				Name:        "identities",
				Labels:      ir.NewLabels([]string{"workspace=ops"}),
				Connections: []ir.ConnectionRef{{Name: "backup-s3", Consumers: []string{connection.ConsumerIdentity}}},
			},
			"inherits": {
				Name:                 "inherits",
				Labels:               ir.NewLabels([]string{"workspace=ops"}),
				LLM:                  &ir.LLMConfig{Connection: "work", Model: "claude-sonnet-4-6"},
				InheritedConnections: []ir.ConnectionRef{{Name: "work", Consumers: []string{"claude"}}},
			},
			"mixed": {
				Name:                 "mixed",
				Labels:               ir.NewLabels([]string{"workspace=ops"}),
				LLM:                  &ir.LLMConfig{Connection: "work", Model: "claude-sonnet-4-6"},
				Connections:          []ir.ConnectionRef{{Name: "work", Consumers: []string{"codex"}}},
				InheritedConnections: []ir.ConnectionRef{{Name: "work", Consumers: []string{"claude"}}},
			},
			"docs-inherits": {
				Name:                 "docs-inherits",
				Labels:               ir.NewLabels([]string{"workspace=ops"}),
				LLM:                  &ir.LLMConfig{Connection: "docs"},
				MCPConnections:       []ir.ConnectionRef{{Name: "docs", Consumers: []string{connection.ConsumerMCPServers}}},
				InheritedConnections: []ir.ConnectionRef{{Name: "docs", Consumers: []string{"claude"}}},
			},
		},
	}
	now := time.Now().UTC()
	repo := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running,
	}))
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun:     ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:       ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", CertificateID: "cert-a",
		ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	files, err := coordinator.WritePeerInit(filepath.Join(t.TempDir(), "peer"))
	require.NoError(t, err)
	ca, err := coordinator.LoadPeerCA(files[0], files[1])
	require.NoError(t, err)
	pair, err := tls.LoadX509KeyPair(files[0], files[1])
	require.NoError(t, err)
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		ConnectionStore:     conns,
		ConnectionTokens:    tokens,
		ConnectionsEnabled:  true,
		DAGRunRepository:    repo,
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		PeerCA:              ca,
	})
	withCertificate := func(id string) context.Context {
		leaf := &x509.Certificate{Subject: pkix.Name{CommonName: id}, NotAfter: now.Add(time.Hour)}
		return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
			State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, pair.Leaf}}},
		}})
	}
	return connectionRun{
		handler: handler, attemptKey: attemptKey, attemptID: attempt.ID(), refreshes: refreshes, conns: conns, tokens: tokens,
		leases: leases, withCertificate: withCertificate,
	}
}

// resolve sends req as worker-1's request for the run on the peer token.
func (r connectionRun) resolve(req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	req.ClaimToken = "claim-1"
	return r.resolveAs(context.Background(), req)
}

// resolveAs sends req as worker-1's request for the run, with ctx.
func (r connectionRun) resolveAs(ctx context.Context, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	req.WorkerId, req.AttemptKey, req.AttemptId = "worker-1", r.attemptKey, r.attemptID
	return r.handler.ResolveConnectionToken(ctx, req)
}

// A declared connection answers its stored token with the token's lifetime
// and the binding with the account; a check-only request answers the binding
// alone.
func TestResolveConnectionToken(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	wantBinding := &coordinatorv1.ConnectionBinding{
		Provider:         "oauth2",
		Services:         []*coordinatorv1.ConnectionService{{Name: "mail", Access: "read"}},
		BoundHosts:       []string{"api.example.com"},
		AllowTokenExport: true,
		Account:          "ops@example.com",
	}

	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", MinTtlSeconds: 300})
	require.NoError(t, err)
	assert.Equal(t, "at-1", resp.GetAccessToken())
	assert.InDelta(t, 3600, resp.GetExpiresInSeconds(), 60)
	assert.True(t, proto.Equal(wantBinding, resp.GetBinding()), resp.GetBinding())

	resp, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", CheckOnly: true})
	require.NoError(t, err)
	assert.Empty(t, resp.GetAccessToken())
	// Admission reads no token state, so a check-only answer has no account.
	wantBinding.Account = ""
	assert.True(t, proto.Equal(wantBinding, resp.GetBinding()), resp.GetBinding())
	assert.Zero(t, run.refreshes.Load())
}

// A reported token refreshes only while it is the stored one.
func TestResolveConnectionTokenRejected(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)

	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", RejectedToken: "at-0"})
	require.NoError(t, err)
	assert.Equal(t, "at-1", resp.GetAccessToken(), "an older token takes the stored one")
	assert.Zero(t, run.refreshes.Load())

	resp, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", RejectedToken: "at-1"})
	require.NoError(t, err)
	assert.Equal(t, "at-2", resp.GetAccessToken())
	assert.Equal(t, int32(1), run.refreshes.Load())
}

// A check-only request runs the admission checks on the servers the DAG
// snapshot names beside the connection.
func TestResolveConnectionTokenCheckFails(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)

	_, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "calendar", CheckOnly: true})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, `server "calendar" is not one of its services`)
}

// A model connection's key stays with the coordinator: a worker gets no
// token, and a check-only request passes only for model steps, answering
// the provider alone. A localhost base URL names the coordinator's host,
// so a run on a worker cannot use it.
func TestResolveConnectionTokenModel(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	ctx := context.Background()
	key := run.modelWork(t)

	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, `connection "work": a model connection serves only model steps`)
	assert.Nil(t, resp)
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", CheckOnly: true})
	assert.ErrorContains(t, err, "a model connection serves only model steps")
	assert.NotContains(t, err.Error(), "sk-ant-key")

	resp, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "models", CheckOnly: true})
	require.NoError(t, err)
	assert.True(t, proto.Equal(&coordinatorv1.ConnectionBinding{Provider: "model", ModelProtocols: []string{"anthropic-messages"}}, resp.GetBinding()), resp.GetBinding())
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "models"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = run.conns.Update(ctx, key, func(c *connection.Connection) error {
		c.Model = &connection.ModelSettings{Preset: "ollama", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "http://localhost:11434", Auth: connection.AuthBearer},
		}}
		return nil
	})
	require.NoError(t, err)
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "models", CheckOnly: true})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, `connection "work": the base URL of anthropic-messages, http://localhost:11434, is local to the host that dials it, so a run on a worker cannot use it`)
}

// An identity connection has no token to answer: a check-only request passes
// for the key identity, and a token request is refused.
func TestResolveConnectionTokenIdentity(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	_, err := run.conns.Create(context.Background(), &connection.Connection{
		Workspace: "ops", Name: "backup-s3", Provider: connection.ProviderAWS, Grant: connection.GrantWorkloadIdentity,
		Identity: &ir.IdentityTarget{
			Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: "arn:aws:iam::111122223333:role/dagu-backup"},
		},
	})
	require.NoError(t, err)

	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "backup-s3", DagName: "identities"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, `connection "backup-s3": an identity connection serves only identity`)
	assert.Nil(t, resp)

	// This coordinator has workload identity off.
	resp, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "backup-s3", DagName: "identities", CheckOnly: true})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "workload identity is not enabled on the coordinator")
	assert.Nil(t, resp)
}

// A connection that only CLI steps naming no connection declare, which take
// it as llm.connection under the policy of the worker, has no consumer to
// admit: a check-only request answers its binding, from which the worker
// checks that the CLI can use it. A model connection still gives no token
// (Spec 093 "Keys").
func TestResolveConnectionTokenInherited(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	run.modelWork(t)

	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "inherits", CheckOnly: true})
	require.NoError(t, err)
	assert.True(t, proto.Equal(&coordinatorv1.ConnectionBinding{Provider: "model", ModelProtocols: []string{"anthropic-messages"}}, resp.GetBinding()), resp.GetBinding())
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "inherits"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

// The declaration of llm.connection for CLIs that name no connection never
// authorizes a token, so the connected OAuth connection work gives none,
// though a check answers its provider.
func TestResolveConnectionTokenInheritedOAuth(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)

	for _, inherited := range []bool{false, true} {
		resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "inherits", Inherited: inherited})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Nil(t, resp)
	}
	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "inherits", CheckOnly: true})
	require.NoError(t, err)
	assert.Empty(t, resp.GetAccessToken())
	assert.True(t, proto.Equal(&coordinatorv1.ConnectionBinding{Provider: string(connection.ProviderOAuth2)}, resp.GetBinding()), resp.GetBinding())
}

// Codex naming the Anthropic connection work fails admission, while claude
// taking it as llm.connection can still read its binding, so the worker
// reports no connection_required for claude.
func TestResolveConnectionTokenInheritedMixed(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	run.modelWork(t)

	_, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "mixed", CheckOnly: true})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, "codex needs openai-responses")
	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "mixed", CheckOnly: true, Inherited: true})
	require.NoError(t, err)
	assert.True(t, proto.Equal(&coordinatorv1.ConnectionBinding{Provider: "model", ModelProtocols: []string{"anthropic-messages"}}, resp.GetBinding()), resp.GetBinding())
}

// modelWork replaces the connection work, if any, with a model connection
// that serves anthropic-messages, and returns its key.
func (r connectionRun) modelWork(t *testing.T) connection.Key {
	t.Helper()
	ctx := context.Background()
	key := connection.Key{Workspace: "ops", Name: "work"}
	if err := r.conns.Delete(ctx, key); !errors.Is(err, connection.ErrNotFound) {
		require.NoError(t, err)
	}
	conn, err := r.conns.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}},
	})
	require.NoError(t, err)
	_, err = r.conns.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: "sk-ant-key", Endpoints: map[connection.Protocol]connection.ModelEndpoint{
			connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}}
		return nil
	})
	require.NoError(t, err)
	return key
}

// A worker gets no value of a static mcp connection: a token request is
// refused, and a check of a step that is not mcp_servers fails admission,
// naming the host at most.
func TestResolveConnectionTokenStatic(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	ctx := context.Background()
	key := connection.Key{Workspace: "ops", Name: "work"}
	require.NoError(t, run.conns.Delete(ctx, key))
	conn, err := run.conns.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: "https://docs.example.com",
	})
	require.NoError(t, err)
	_, err = run.conns.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.StaticCredential = &connection.StaticCredential{Resource: "https://docs.example.com/path-secret", Token: "static-token"}
		return nil
	})
	require.NoError(t, err)

	resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "a static mcp connection serves only mcp_servers")
	assert.Nil(t, resp)
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", CheckOnly: true})
	assert.ErrorContains(t, err, "a static mcp connection serves only mcp_servers")
	assert.NotContains(t, err.Error(), "static-token")
	assert.NotContains(t, err.Error(), "path-secret")
}

// A connection that the DAG names only in mcp_servers serves the MCP
// gateway alone (Spec 107 "Workers"): a token request is denied as for an
// undeclared connection, as a coordinator that does not know the field
// denies it, and a check answers its provider, grant, and host, with no
// token and nothing of its URL past the host.
func TestResolveConnectionTokenGatewayOnly(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	ctx := context.Background()
	app, err := run.conns.CreateApp(ctx, &connection.App{
		Name: "docs", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO, ClientID: "client",
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	conn, err := run.conns.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Resource: "https://docs.example.com/mcp/path-secret",
	})
	require.NoError(t, err)
	_, err = run.conns.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: "docs-token", ExpiresAt: time.Now().Add(time.Hour)}}
		return nil
	})
	require.NoError(t, err)

	// docs-inherits also declares docs as llm.connection, which changes
	// neither answer.
	for _, dagName := range []string{"", "docs-inherits"} {
		resp, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "docs", DagName: dagName})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.ErrorContains(t, err, "connection access denied")
		assert.Nil(t, resp)

		resp, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "docs", DagName: dagName, CheckOnly: true})
		require.NoError(t, err)
		assert.Empty(t, resp.GetAccessToken())
		assert.True(t, proto.Equal(&coordinatorv1.ConnectionBinding{
			Provider: string(connection.ProviderMCP), Grant: string(connection.GrantAuthorizationCode),
			BoundHosts: []string{"docs.example.com"},
		}, resp.GetBinding()), "binding: %v", resp.GetBinding())
	}
}

// A connection that needs reconnecting fails with a detail that a pending
// one lacks, so the worker records only the first as a run's cause.
func TestResolveConnectionTokenNeedsAttention(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		status         connection.TokenStatus
		needsAttention bool
	}{
		{name: "Pending", status: connection.TokenStatusPending},
		{name: "NeedsReconnect", status: connection.TokenStatusNeedsReconnect, needsAttention: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := newConnectionRun(t)
			conn, err := run.conns.Get(context.Background(), connection.Key{Workspace: "ops", Name: "work"})
			require.NoError(t, err)
			_, err = run.conns.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
				st.Status = tt.status
				return nil
			})
			require.NoError(t, err)

			_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", MinTtlSeconds: 300})
			st := status.Convert(err)
			assert.Equal(t, codes.FailedPrecondition, st.Code())
			needsAttention := slices.ContainsFunc(st.Details(), func(detail any) bool {
				info, ok := detail.(*errdetails.ErrorInfo)
				return ok && info.GetReason() == coordinator.ConnectionNeedsAttentionReason
			})
			assert.Equal(t, tt.needsAttention, needsAttention)
		})
	}
}

// While connections are off, the coordinator refuses every request, also
// for a connection the run declares, with an error that says so.
func TestResolveConnectionTokenDisabled(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	off := coordinator.NewHandler(coordinator.HandlerConfig{ConnectionStore: run.conns, ConnectionTokens: run.tokens})

	for _, checkOnly := range []bool{true, false} {
		_, err := off.ResolveConnectionToken(context.Background(), &coordinatorv1.ResolveConnectionTokenRequest{
			WorkerId: "worker-1", AttemptKey: run.attemptKey, AttemptId: run.attemptID, Connection: "work", CheckOnly: checkOnly,
		})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.ErrorContains(t, err, `connection "work": connections are not enabled on the coordinator; set experimental_connections: true on it`)
	}
}

func TestResolveConnectionTokenDenied(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)

	_, err := run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "other"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "a connection the DAG does not declare")

	_, err = run.handler.ResolveConnectionToken(context.Background(), &coordinatorv1.ResolveConnectionTokenRequest{
		WorkerId: "worker-2", AttemptKey: run.attemptKey, AttemptId: run.attemptID, ClaimToken: "claim-1", Connection: "work",
	})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "another worker")

	// A DAG without a workspace label resolves in .global, never to the
	// notification connection.
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "notify", DagName: "unlabeled"})
	assert.Equal(t, codes.NotFound, status.Code(err))

	// A child the run does not name as written, such as one named by a
	// reference, is denied with the reason.
	_, err = run.resolve(&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work", DagName: "mail-ops"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "a child named by a reference cannot use connections on the worker that runs its parent")

	_, err = coordinator.NewHandler(coordinator.HandlerConfig{ConnectionsEnabled: true}).ResolveConnectionToken(context.Background(),
		&coordinatorv1.ResolveConnectionTokenRequest{Connection: "work"})
	assert.Equal(t, codes.Unavailable, status.Code(err), "no connection store")

	// FailedPrecondition is kept for a connection that needs reconnecting.
	_, err = coordinator.NewHandler(coordinator.HandlerConfig{ConnectionStore: run.conns, ConnectionTokens: run.tokens, ConnectionsEnabled: true}).ResolveConnectionToken(context.Background(),
		&coordinatorv1.ResolveConnectionTokenRequest{WorkerId: "worker-1", AttemptKey: run.attemptKey, AttemptId: run.attemptID, ClaimToken: "claim-1", Connection: "work"})
	assert.Equal(t, codes.Internal, status.Code(err), "no lease store")
}

// A token goes only to the worker the attempt was dispatched to: one that
// sends the attempt's claim token, or that carries the worker certificate
// that accepted the attempt. Another peer on the shared peer token that
// knows the attempt's IDs gets nothing (Spec 107 §Workers).
func TestResolveConnectionTokenNeedsDispatchedWorker(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	tests := []struct {
		name       string
		ctx        context.Context
		claimToken string
		// wantError is part of the refusal; empty for an answer.
		wantError string
	}{
		{name: "ClaimToken", ctx: context.Background(), claimToken: "claim-1"},
		{name: "AcceptingCertificate", ctx: run.withCertificate("cert-a")},
		{name: "PeerTokenWithoutClaimToken", ctx: context.Background(), wantError: "a worker on the peer token must send the attempt's claim token; upgrade the worker"},
		{name: "OtherClaimToken", ctx: context.Background(), claimToken: "claim-2", wantError: "connection access denied"},
		{name: "OtherCertificate", ctx: run.withCertificate("cert-b"), claimToken: "claim-1", wantError: "connection access denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, checkOnly := range []bool{true, false} {
				resp, err := run.resolveAs(tt.ctx, &coordinatorv1.ResolveConnectionTokenRequest{
					Connection: "work", CheckOnly: checkOnly, ClaimToken: tt.claimToken,
				})
				if tt.wantError != "" {
					assert.Equal(t, codes.PermissionDenied, status.Code(err))
					assert.ErrorContains(t, err, tt.wantError)
					continue
				}
				require.NoError(t, err)
				assert.Equal(t, []string{"api.example.com"}, resp.GetBinding().GetBoundHosts())
			}
		})
	}
}

// A lease rebuilt from run status holds no claim token, so a call on the
// peer token is refused with any claim token or none, while the accepting
// certificate still proves the dispatch.
func TestResolveConnectionTokenLeaseWithoutClaimToken(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	lease, err := run.leases.Get(context.Background(), run.attemptKey)
	require.NoError(t, err)
	rebuilt := *lease
	rebuilt.AttemptKey, rebuilt.ClaimToken = "rebuilt-key", ""
	require.NoError(t, run.leases.Upsert(context.Background(), rebuilt))
	request := func(claimToken string) *coordinatorv1.ResolveConnectionTokenRequest {
		return &coordinatorv1.ResolveConnectionTokenRequest{
			WorkerId: "worker-1", AttemptKey: "rebuilt-key", AttemptId: run.attemptID, ClaimToken: claimToken, Connection: "work",
		}
	}

	for _, claimToken := range []string{"", "claim-1"} {
		_, err := run.handler.ResolveConnectionToken(context.Background(), request(claimToken))
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "claim token %q", claimToken)
	}
	resp, err := run.handler.ResolveConnectionToken(run.withCertificate("cert-a"), request(""))
	require.NoError(t, err)
	assert.Equal(t, "at-1", resp.GetAccessToken())
}

// oneNamespace serves the stores of one registered namespace.
type oneNamespace struct {
	scope  dispatch.NamespaceScope
	stores *coordinator.NamespaceStores
}

func (p oneNamespace) Stores(_ context.Context, scope dispatch.NamespaceScope) (*coordinator.NamespaceStores, error) {
	if scope != p.scope {
		return nil, errors.New("namespace is not registered")
	}
	return p.stores, nil
}

func (p oneNamespace) Namespaces() []dispatch.NamespaceScope {
	return []dispatch.NamespaceScope{p.scope}
}

// While namespaces are on, a run on a worker resolves the connections of the
// namespace its lease names, whatever its DAG's workspace label, and a
// missing connection's error names the namespace.
func TestResolveConnectionTokenNamespaceRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	data := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true, Paths: config.PathsConfig{DataDir: data, DAGsDir: filepath.Join(data, "dags")}}
	weather, err := namespaceregistry.New(data).Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	conns, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	_, err = conns.Create(ctx, &connection.Connection{
		Workspace: "weather", Name: "work", Provider: connection.ProviderOAuth2, App: "app-1",
		Grant: connection.GrantAuthorizationCode, Services: []connection.Service{{Name: "mail", Access: connection.AccessRead}},
	})
	require.NoError(t, err)

	dag := &ir.DAG{
		Name:        "mail-dag",
		Labels:      ir.NewLabels([]string{"workspace=ops", "workspace=sales"}),
		Connections: []ir.ConnectionRef{{Name: "work", Servers: []string{"mail"}}, {Name: "missing"}},
	}
	newRepo := func() *persis.DAGRunRepository {
		return runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	}
	repo := newRepo()
	now := time.Now().UTC()
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running,
	}))
	tokens, err := broker.New(broker.Config{Store: conns, Locks: file.NewServerStores(cfg).ConnectionLocks()})
	require.NoError(t, err)
	scope := dispatch.NamespaceScope{ID: weather.ID}
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun:     ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:       ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
		Namespace: scope,
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		ConnectionStore:     conns,
		ConnectionTokens:    tokens,
		ConnectionsEnabled:  true,
		DAGRunRepository:    newRepo(),
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		NamespacesEnabled:   true,
		Namespaces:          oneNamespace{scope: scope, stores: &coordinator.NamespaceStores{Name: "weather", DAGRunRepository: repo}},
	})
	check := func(name string) error {
		_, err := handler.ResolveConnectionToken(ctx, &coordinatorv1.ResolveConnectionTokenRequest{
			WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: attempt.ID(), ClaimToken: "claim-1",
			Connection: name, CheckOnly: true,
		})
		return err
	}

	require.NoError(t, check("work"))
	err = check("missing")
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.ErrorContains(t, err, `"missing" in namespace "weather"`)
}

// The client keeps the coordinator's status, so a worker tells a missing
// connection from other failures.
func TestClientResolveConnectionToken(t *testing.T) {
	t.Parallel()
	run := newConnectionRun(t)
	server, addr := startMockServer(t, run.handler)
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{{
		ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
	}}}, coordinator.DefaultConfig())
	tokens, ok := client.(coordinator.ConnectionTokenClient)
	require.True(t, ok)
	request := func(name, dagName string) *coordinatorv1.ResolveConnectionTokenRequest {
		return &coordinatorv1.ResolveConnectionTokenRequest{
			WorkerId: "worker-1", AttemptKey: run.attemptKey, AttemptId: run.attemptID, ClaimToken: "claim-1",
			Connection: name, DagName: dagName,
		}
	}

	resp, err := tokens.ResolveConnectionToken(context.Background(), serviceregistry.HostInfo{}, request("work", ""))
	require.NoError(t, err)
	assert.Equal(t, "at-1", resp.GetAccessToken())

	_, err = tokens.ResolveConnectionToken(context.Background(), serviceregistry.HostInfo{}, request("notify", "unlabeled"))
	assert.Equal(t, codes.NotFound, status.Code(err))
}
