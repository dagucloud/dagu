// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

// missingConnections fails the check of every connection, recording what
// each check was asked.
type missingConnections struct {
	mu     sync.Mutex
	checks []string
}

func (c *missingConnections) CheckConnection(_ context.Context, workspace string, ref ir.ConnectionRef) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks = append(c.checks, fmt.Sprintf("%s/%s%v", workspace, ref.Name, ref.Servers))
	return fmt.Errorf("connection %q not found", ref.Name)
}

func (c *missingConnections) Connections(string) runtime.Connections { return nil }

// Every declared connection, those of mcp_servers included, is checked in
// the run's workspace, and a failed check fails the run before its first
// step, naming each connection.
func TestAgent_ConnectionCheckFailsBeforeAnyStep(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `
labels:
  - workspace=ops
steps:
  - name: local
    run: echo started
  - name: unread
    action: mcp.call
    with: {connection: work-google, server: gmail, tool: search_threads}
  - name: send
    action: mcp.call
    with: {connection: ops-mail, tool: send}
  - name: ask
    action: chat.completion
    with: {provider: openai, model: gpt-4o, prompt: Hi., mcp_servers: [docs]}
`)
	checker := &missingConnections{}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
	err := dagAgent.Run(dagAgent.Context)
	require.ErrorContains(t, err, `connection "work-google" not found`)
	require.ErrorContains(t, err, `connection "ops-mail" not found`)
	require.ErrorContains(t, err, `connection "docs" not found`)
	require.Equal(t, ir.Failed, dagAgent.Status(th.Context).Status)

	// The stored status names the connections, so the run page shows them.
	stored, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Contains(t, stored.Error, `connection "work-google" not found`)
	require.Contains(t, stored.Error, `connection "ops-mail" not found`)

	require.Equal(t, []string{"ops/work-google[gmail]", "ops/ops-mail[]", "ops/docs[]"}, checker.checks)
	for _, node := range dagAgent.Status(th.Context).Nodes {
		require.Equal(t, ir.NodeNotStarted, node.Status, "step %q ran", node.Step.Name)
	}
}

// With ai.require_connections, a model step that would use the provider keys
// or a CLI's own sign-in fails the run before its first step with
// connection_required, also in a process that checks no connection record
// (Spec 093 "Policy").
func TestAgent_RequireConnectionsFailsBeforeAnyStep(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.AI.RequireConnections = true
	}))
	dag := th.DAG(t, `
steps:
  - name: local
    run: echo started
  - name: summarize
    action: chat.completion
    with: {provider: openai, model: gpt-4o, prompt: Hi.}
  - name: review
    action: harness.run
    with: {provider: claude, prompt: Review.}
`)
	dagAgent := dag.Agent()
	err := dagAgent.Run(dagAgent.Context)
	require.ErrorIs(t, err, connection.ErrConnectionRequired)
	require.ErrorContains(t, err, `step "summarize": field 'llm.connection': connection_required`)
	require.ErrorContains(t, err, `step "review": field 'with.connection': connection_required`)
	for _, node := range dagAgent.Status(th.Context).Nodes {
		require.Equal(t, ir.NodeNotStarted, node.Status, "step %q ran", node.Step.Name)
	}
}

// With ai.require_connections, a CLI step that names no connection takes
// llm.connection, and fails the run before its first step with
// connection_required when its CLI cannot use the connection: it serves
// none of the CLI's protocols, is not a model connection, or is missing.
// The step would otherwise use the CLI's own sign-in (Spec 093 "Keys").
func TestAgent_InheritedConnectionUnusable(t *testing.T) {
	t.Parallel()

	stores := namespaceStores(t, "ops")
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	ctx := context.Background()
	_, err = store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}},
	})
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "Example", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
		ClientID: "client", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	_, err = store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work", Provider: connection.ProviderOAuth2,
		App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), nil, nil)

	for name, conn := range map[string]string{
		"another protocol": "anthropic-main", "not a model connection": "work", "missing": "absent",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) {
				cfg.AI.RequireConnections = true
			}))
			dag := th.DAG(t, fmt.Sprintf(`
labels:
  - workspace=ops
llm: {connection: %s, model: gpt-5}
steps:
  - name: local
    run: echo started
  - name: review
    action: harness.run
    with: {provider: codex, prompt: Review.}
`, conn))
			dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
			err := dagAgent.Run(dagAgent.Context)
			require.ErrorIs(t, err, connection.ErrConnectionRequired)
			require.ErrorContains(t, err, fmt.Sprintf(`step "review": field 'with.connection': connection_required: ai.require_connections is on, and codex cannot take llm.connection %q`, conn))
			for _, node := range dagAgent.Status(th.Context).Nodes {
				require.Equal(t, ir.NodeNotStarted, node.Status, "step %q ran", node.Step.Name)
			}
		})
	}
}

// Without ai.require_connections, a CLI step that names no connection uses
// its own sign-in, so a mail account's connection that is also
// llm.connection is still checked only at use, and the run starts.
func TestAgent_InheritedConnectionWithoutPolicy(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `
labels: [workspace=ops]
llm: {connection: ops-mail, model: gpt-5}
mail_accounts:
  ops@example.com:
    imap: {host: imap.example.com}
    connection: ops-mail
steps:
  - name: local
    run: echo started
  - name: review
    depends: [local]
    preconditions:
      - condition: "no"
        expected: "yes"
    action: harness.run
    with: {provider: codex, prompt: Review.}
`)
	checker := &missingConnections{}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
	_ = dagAgent.Run(dagAgent.Context)

	require.Equal(t, ir.NodeSucceeded, dagAgent.Status(th.Context).Nodes[0].Status)
	require.Empty(t, checker.checks)
}

// A mail account's connection is checked when a step uses the account, so
// the run's other steps run, and the step that uses it fails, naming it
// and the reason.
func TestAgent_MailConnectionCheckedAtUse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		labels  string
		checker agent.ConnectionChecker
		wantErr string
	}{
		{name: "SwitchOff", labels: "[workspace=ops]", checker: agent.NewDisabledConnectionChecker(), wantErr: "connections are not enabled"},
		{name: "NoWorkspace", labels: "[workspace=ops, workspace=sales]", checker: &missingConnections{}, wantErr: "the DAG's workspace labels name no single valid workspace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			th := test.Setup(t)
			dag := th.DAG(t, `
labels: `+tt.labels+`
mail_accounts:
  ops@example.com:
    imap: {host: imap.example.com}
    connection: ops-mail
steps:
  - name: local
    run: echo started
  - name: unread
    depends: [local]
    action: mail.search
    with: {mailbox: ops@example.com}
`)
			dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: tt.checker}))
			dagAgent.RunError(t)

			nodes := dagAgent.Status(th.Context).Nodes
			require.Len(t, nodes, 2)
			require.Equal(t, ir.NodeSucceeded, nodes[0].Status)
			require.Equal(t, ir.NodeFailed, nodes[1].Status)
			require.Contains(t, nodes[1].Error, `connection "ops-mail": `+tt.wantErr)
		})
	}
}

// notFoundConnections finds no connection, recording the owner of each
// check.
type notFoundConnections struct{ missingConnections }

func (c *notFoundConnections) CheckConnection(ctx context.Context, owner string, ref ir.ConnectionRef) error {
	_ = c.missingConnections.CheckConnection(ctx, owner, ref)
	return fmt.Errorf("%w: %q", connection.ErrNotFound, ref.Name)
}

// A run in a namespace checks its connections in the namespace, whatever the
// DAG's workspace labels, and a missing connection's error names the
// namespace.
func TestAgent_ConnectionCheckInNamespace(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	th.DAGRunMgr = runtime.NewManager(th.DAGRunRepository, th.ProcRepository, th.Config, runtime.WithManagerNamespace(namespace.Namespace{Name: "ops"}))
	dag := th.DAG(t, `
labels:
  - workspace=sales
  - workspace=billing
steps:
  - name: unread
    action: mcp.call
    with: {connection: work-google, server: gmail, tool: search_threads}
`)
	checker := &notFoundConnections{}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
	dagAgent.RunCheckErr(t, `connection not found: "work-google" in namespace "ops"`)
	require.Equal(t, []string{"ops/work-google[gmail]"}, checker.checks)
}

// An s3 step cannot have AWS credentials of its own beside an aws identity
// (Spec 116 §S3 Actions). Only the record of a connection tells that it is
// one, so the run fails before its first step. The s3 block of the base config
// counts as that of the DAG.
func TestAgent_S3CredentialsBesideIdentityConnection(t *testing.T) {
	t.Parallel()

	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	_, err = store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "backup-s3", Provider: connection.ProviderAWS, Grant: connection.GrantWorkloadIdentity,
		Identity: &ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: "arn:aws:iam::111122223333:role/backup"}},
	})
	require.NoError(t, err)

	th := test.Setup(t)
	require.NoError(t, os.WriteFile(th.Config.Paths.BaseConfig, []byte("s3: {profile: backup}\n"), 0o600))
	dag := th.DAG(t, `
labels:
  - workspace=ops
identity: backup-s3
steps:
  - name: local
    run: echo started
  - name: upload
    action: s3.upload
    with: {bucket: example, key: a, source: a}
`)
	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), nil, nil)
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
	dagAgent.RunCheckErr(t, `step "upload" gets an aws identity, so it cannot also have s3.profile`)
	for _, node := range dagAgent.Status(th.Context).Nodes {
		require.Equal(t, ir.NodeNotStarted, node.Status, "step %q ran", node.Step.Name)
	}
}

// Two workspace labels name no workspace, so the run is not checked against
// the .global connections, which serve only DAGs without the label.
func TestAgent_ConnectionCheckRejectsInvalidWorkspaceLabel(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `
labels:
  - workspace=ops
  - workspace=sales
steps:
  - name: unread
    action: mcp.call
    with: {connection: work-google, server: gmail, tool: search_threads}
`)
	checker := &missingConnections{}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
	dagAgent.RunCheckErr(t, `connection "work-google": the DAG's workspace labels name no single valid workspace`)
	require.Empty(t, checker.checks)
}

// namespaceStores returns the server stores of a new data directory in which
// namespaces are registered.
func namespaceStores(t *testing.T, namespaces ...string) *file.ServerStores {
	t.Helper()
	dataDir := t.TempDir()
	for _, name := range namespaces {
		_, err := namespaceregistry.New(dataDir).Create(context.Background(), namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	return file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dataDir}})
}

// A run's steps get the connections of the run's namespace, and the run
// keeps each token it receives, so a later change of the stored token does
// not reach it.
func TestStoreConnections(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := namespaceStores(t, "ops", "sales")
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "Example", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
		ClientID: "client", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	stored, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work", Provider: connection.ProviderOAuth2,
		App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	setToken := func(token string) {
		_, err := store.UpdateTokenState(ctx, stored, func(st *connection.TokenState) error {
			st.Status = connection.TokenStatusConnected
			st.Account = "ops@example.com"
			st.AccessTokens = map[string]connection.AccessToken{"": {Token: token, ExpiresAt: time.Now().Add(time.Hour)}}
			return nil
		})
		require.NoError(t, err)
	}
	setToken("at-1")

	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), nil, nil)
	conns := checker.Connections("ops")
	conn, err := conns.Connection(ctx, "work")
	require.NoError(t, err)
	require.Equal(t, stored.ID, conn.ID)

	for range 2 {
		token, _, err := conns.Token(ctx, conn, "", broker.StepMinTTL)
		require.NoError(t, err)
		require.Equal(t, "at-1", token)
		setToken("at-2")
	}
	account, err := conns.Account(ctx, conn)
	require.NoError(t, err)
	require.Equal(t, "ops@example.com", account)

	_, err = checker.Connections("sales").Connection(ctx, "work")
	require.ErrorIs(t, err, connection.ErrNotFound)
}

// An http.request step that names an mcp connection fails with the
// refusal, and gets no token for masking before it runs: the stored token
// expired, so getting one would call the token endpoint.
func TestRefusedConnectionGetsNoToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	provider := oauth2test.New(t, oauth2test.Options{ClientID: "client"})
	stores := namespaceStores(t, "ops")
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "Tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO,
		ClientID: "client", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Authorize: provider.AuthorizeURL(), Token: provider.TokenURL()},
	})
	require.NoError(t, err)
	stored, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work", Provider: connection.ProviderMCP, Resource: "https://mcp.example.com/mcp",
		App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, stored, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.RefreshToken = "rt-1"
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: "at-1", ExpiresAt: time.Now().Add(-time.Minute)}}
		return nil
	})
	require.NoError(t, err)

	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), nil, nil)
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "refused"}, "run-1", "dag.log", runtime.WithConnections(checker.Connections("ops")))
	node := runtime.NewNode(ir.Step{
		Name: "get",
		ExecutorConfig: ir.ExecutorConfig{Type: "http", Config: map[string]any{
			"connection": "work", "method": "GET", "url": "https://mcp.example.com/items",
		}},
	}, runtime.NodeState{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	err = runtime.NewStepExecutor().Execute(ctx, node)
	require.NoError(t, node.Teardown())

	require.ErrorContains(t, err, `connection "work": with.connection cannot use an mcp connection`)
	require.Zero(t, provider.TokenCalls())
}

// The MCP gateway checks a connection's status before it reads a catalog:
// a pending connection fails with reconnect_required and is never listed.
func TestMCPGatewayPending(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := namespaceStores(t, "ops")
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "docs", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO,
		ClientID: "client", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Resource: "https://docs.example.com/mcp",
		App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)

	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), stores.ConnectionCatalogLocks(), nil)
	attempt := checker.(agent.MCPGatewaySource).MCPGateway().Attempt("ask")
	defer attempt.End()
	_, err = attempt.Tools(ctx, conn)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	_, err = store.Catalog(ctx, conn, "mcp-gateway")
	require.ErrorIs(t, err, connection.ErrCatalogNotFound)
}

// A check of the MCP gateway reads the stored state alone: a token near its
// expiry is not refreshed by it.
func TestMCPGatewayCheckRefreshesNothing(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	provider := oauth2test.New(t, oauth2test.Options{ClientID: "client"})
	stores := namespaceStores(t, "ops")
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "docs", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO,
		ClientID: "client", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Authorize: provider.AuthorizeURL(), Token: provider.TokenURL()},
	})
	require.NoError(t, err)
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Resource: "https://docs.example.com/mcp",
		App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.RefreshToken = "rt-1"
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: "at-1", ExpiresAt: time.Now().Add(time.Minute)}}
		return nil
	})
	require.NoError(t, err)

	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), stores.ConnectionCatalogLocks(), nil)
	attempt := checker.(agent.MCPGatewaySource).MCPGateway().Attempt("ask")
	defer attempt.End()
	require.NoError(t, attempt.Check(ctx, conn, 1))
	require.Zero(t, provider.TokenCalls())
}

// A token that a reconnect stored after the attempt pinned its generation
// is never sent: the call gets connection_changed, not dispatched. The
// account recorded is that of the pinned generation, so the attempt that
// pinned the old one gets none, and one that pins the new one gets the
// new account.
func TestMCPGatewayCallReconnected(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	stores := namespaceStores(t, "ops")
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "docs", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO,
		ClientID: "client", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Resource: srv.URL + "/mcp",
		App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 2
		st.Account = "other@example.com"
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: "at-other-account", ExpiresAt: time.Now().Add(time.Hour)}}
		return nil
	})
	require.NoError(t, err)

	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), stores.ConnectionCatalogLocks(), nil)
	gateway := checker.(agent.MCPGatewaySource).MCPGateway()
	attempt := gateway.Attempt("ask")
	defer attempt.End()
	_, err = attempt.Call(ctx, conn, 1, "search", json.RawMessage(`{}`))
	var cerr *runctx.MCPCallError
	require.ErrorAs(t, err, &cerr)
	require.Equal(t, runctx.MCPConnectionChanged, cerr.Outcome)
	require.False(t, cerr.Dispatched)
	require.Zero(t, requests.Load())
	_, err = attempt.Account(ctx, conn, 1)
	require.ErrorContains(t, err, "connection_changed")

	next := gateway.Attempt("ask")
	defer next.End()
	account, err := next.Account(ctx, conn, 2)
	require.NoError(t, err)
	require.Equal(t, "other@example.com", account)
}

// A local chat step with an empty mcp_servers, in a run that declares no
// connection, makes its start checks and runs.
func TestAgent_EmptyMCPServers(t *testing.T) {
	t.Parallel()

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(model.Close)
	th := test.Setup(t)
	dag := th.DAG(t, `
steps:
  - name: ask
    action: chat.completion
    with: {provider: local, model: local-model, base_url: "`+model.URL+`", stream: false, prompt: Hi., mcp_servers: []}
`)
	stores := file.NewServerStores(th.Config)
	checker := agent.NewStoreConnectionChecker(stores.ConnectionStore, stores.ConnectionLocks(), stores.ConnectionCatalogLocks(), nil)
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ConnectionChecker: checker}))
	require.NoError(t, dagAgent.Run(dagAgent.Context))

	nodes := dagAgent.Status(th.Context).Nodes
	require.Len(t, nodes, 1)
	require.Equal(t, ir.NodeSucceeded, nodes[0].Status)
}
