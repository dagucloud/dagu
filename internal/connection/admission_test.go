// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// The fixture follows Spec 107's examples: namespaces ops and sales, a
// Google app with the agent flag and one without, and a connection that
// signs in no user.
func TestAdmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := admissionStore(t)

	tests := []struct {
		name      string
		namespace string
		conn      string
		consumers []connection.Consumer
		servers   []string
		urls      []string
		// wantErr is empty when the run is admitted.
		wantErr  string
		notFound bool
	}{
		{name: "AgentApp", namespace: "ops", conn: "work-google", servers: []string{"gmail"}},
		{name: "SameNameOtherNamespace", namespace: "sales", conn: "work-google", servers: []string{"gmail"}},
		{name: "NoServer", namespace: "ops", conn: "ops-mail"},
		{name: "ClientCredentialsNeedsNoAgent", namespace: "ops", conn: "ops-robot", servers: []string{"gmail"}},
		{name: "DefaultNamespace", namespace: namespace.DefaultName, conn: "shared"},
		// Admission reads no token state, so a broken connection runs its
		// other steps and fails only where a step asks for a token.
		{name: "NeedsReconnectOnInvalidApp", namespace: "ops", conn: "broken", servers: []string{"gmail"}},
		{
			name: "Missing", namespace: "ops", conn: "missing", notFound: true,
			wantErr: `connection not found: "missing" in namespace "ops"`,
		},
		{
			name: "DefaultIsNoFallback", namespace: "ops", conn: "shared", notFound: true,
			wantErr: `connection not found: "shared"`,
		},
		{
			name: "OtherNamespaceIsNoFallback", namespace: namespace.DefaultName, conn: "work-google", notFound: true,
			wantErr: `connection not found: "work-google"`,
		},
		{
			// The notification connection's empty namespace serves no run.
			name: "NoNamespace", conn: "shared", notFound: true,
			wantErr: `connection not found: "shared"`,
		},
		{
			name: "ServerNotAService", namespace: "ops", conn: "work-google", servers: []string{"drive"},
			wantErr: `connection "work-google": server "drive" is not one of its services (gmail)`,
		},
		{
			// mcp.call cannot call a service whose preset has no MCP server.
			name: "ServiceWithoutMCPServer", namespace: "ops", conn: "ops-mail", servers: []string{"mailbox"},
			wantErr: `connection "ops-mail": service "mailbox" has no MCP server`,
		},
		{
			name: "AppLacksAgent", namespace: "ops", conn: "ops-mail", servers: []string{"gmail"},
			wantErr: `connection "ops-mail": app "google-std" lacks the agent flag, which Google MCP server "gmail" needs`,
		},
		{name: "BoundURL", namespace: "ops", conn: "ops-mail", urls: []string{"https://gmail.googleapis.com/gmail/v1/users/me/messages"}},
		{
			name: "URLNotHTTPS", namespace: "ops", conn: "ops-mail", urls: []string{"http://gmail.googleapis.com/gmail/v1/users/me/messages"},
			wantErr: `connection "ops-mail": http.request URL http://gmail.googleapis.com is not HTTPS`,
		},
		{
			// A subdomain of a bound host is not bound.
			name: "URLOffBoundHosts", namespace: "ops", conn: "ops-mail", urls: []string{"https://api.gmail.googleapis.com/v1"},
			wantErr: `connection "ops-mail": http.request URL host api.gmail.googleapis.com is not one of its bound hosts (`,
		},
		{
			name: "ModelConsumer", namespace: "ops", conn: "work-google", consumers: []connection.Consumer{claudeConsumer},
			wantErr: `connection "work-google": a model step needs a model connection, not a google connection (claude)`,
		},
		{
			// A model step beside another consumer fails on a connection of
			// any provider.
			name: "MixedConsumers", namespace: "ops", conn: "work-google", servers: []string{"gmail"},
			consumers: []connection.Consumer{{Name: "mcp.call"}, codexConsumer},
			wantErr:   `connection "work-google": a model step needs a model connection, not a google connection (codex)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := connection.Admit(ctx, store, tt.namespace, tt.conn, tt.consumers, tt.servers, tt.urls)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Equal(t, tt.notFound, errors.Is(err, connection.ErrNotFound))
		})
	}
}

func admissionStore(t *testing.T) connection.Store {
	t.Helper()
	ctx := context.Background()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}}
	for _, name := range []string{"ops", "sales"} {
		_, err := namespaceregistry.New(cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)

	newApp := func(app connection.App) *connection.App {
		app.Provider = connection.ProviderGoogle
		app.Kind = connection.AppKindBYO
		app.ClientID = app.Name + "-client"
		created, err := store.CreateApp(ctx, &app)
		require.NoError(t, err)
		return created
	}
	agentApp := newApp(connection.App{Name: "google-agent", ClientType: connection.ClientTypeWeb, Agent: true})
	stdApp := newApp(connection.App{Name: "google-std", ClientType: connection.ClientTypeWeb})
	invalidApp := newApp(connection.App{Name: "google-invalid", ClientType: connection.ClientTypeWeb, Agent: true})
	_, err = store.UpdateApp(ctx, invalidApp.ID, func(app *connection.App) error {
		app.Status = connection.AppStatusInvalid
		return nil
	})
	require.NoError(t, err)

	gmailRead := []connection.Service{{Name: "gmail", Access: connection.AccessRead}}
	for _, conn := range []connection.Connection{
		{Namespace: "ops", Name: "work-google", App: agentApp.ID, Services: gmailRead},
		{Namespace: "sales", Name: "work-google", App: agentApp.ID, Services: gmailRead},
		{Namespace: "ops", Name: "ops-mail", App: stdApp.ID, Services: []connection.Service{
			{Name: "gmail", Access: connection.AccessWrite},
			{Name: "mailbox", Access: connection.AccessWrite},
		}},
		{
			Namespace: "ops", Name: "ops-robot", App: stdApp.ID, Services: gmailRead,
			Grant: connection.GrantClientCredentials,
		},
		{Namespace: "ops", Name: "broken", App: invalidApp.ID, Services: gmailRead},
		{Namespace: namespace.DefaultName, Name: "shared", App: stdApp.ID, Services: gmailRead},
	} {
		conn.Provider = connection.ProviderGoogle
		if conn.Grant == "" {
			conn.Grant = connection.GrantAuthorizationCode
		}
		created, err := store.Create(ctx, &conn)
		require.NoError(t, err)
		if conn.Name == "broken" {
			_, err = store.UpdateTokenState(ctx, created, func(st *connection.TokenState) error {
				st.Status = connection.TokenStatusNeedsReconnect
				return nil
			})
			require.NoError(t, err)
		}
	}
	return store
}

// An mcp connection calls its one MCP server, so a step that names a
// server beside it is not admitted.
func TestAdmitMCPConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := admissionStore(t)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO, ClientID: "client",
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	_, err = store.Create(ctx, &connection.Connection{
		Namespace: "ops", Name: "tracker", Provider: connection.ProviderMCP, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Resource: "https://mcp.example.com/mcp",
	})
	require.NoError(t, err)

	require.NoError(t, connection.Admit(ctx, store, "ops", "tracker", nil, nil, nil))
	err = connection.Admit(ctx, store, "ops", "tracker", nil, []string{"gmail"}, nil)
	assert.ErrorContains(t, err, `connection "tracker": an mcp connection calls its one MCP server and takes no server (gmail)`)
}

// A GitHub connection serves git sync, so no step is admitted to it.
func TestAdmitGitHubConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := admissionStore(t)
	_, err := store.Create(ctx, &connection.Connection{
		Namespace: "ops", Name: "github-acme", Provider: connection.ProviderGitHub, Holder: connection.HolderCloud,
		CloudAccount: "42", Services: []connection.Service{{Name: "repos", Access: connection.AccessWrite}},
	})
	require.NoError(t, err)

	err = connection.Admit(ctx, store, "ops", "github-acme", nil, nil, []string{"https://api.github.com/repos/acme/dags"})
	assert.ErrorContains(t, err, `connection "github-acme": a github connection serves only git sync`)
}

// mcp_servers names only an mcp connection.
func TestAdmitMCPServers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := admissionStore(t)
	_, err := store.Create(ctx, &connection.Connection{
		Namespace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: "https://docs.example.com",
	})
	require.NoError(t, err)

	mcpServers := []connection.Consumer{{Name: connection.ConsumerMCPServers}}
	require.NoError(t, connection.Admit(ctx, store, "ops", "docs", mcpServers, nil, nil))
	err = connection.Admit(ctx, store, "ops", "work-google", mcpServers, nil, nil)
	assert.ErrorContains(t, err, `connection "work-google": mcp_servers takes only an mcp connection, not one of the provider google`)
}

// A model connection's key goes only to model steps: every other consumer
// is refused, with or without a server or URL, alone or beside a model
// step, and so is a reference that names no consumer, as one from before
// consumers were recorded. A model step passes when the connection serves
// one of its protocols.
func TestAdmitModelConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := admissionStore(t)
	_, err := store.Create(ctx, &connection.Connection{
		Namespace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}},
	})
	require.NoError(t, err)

	for _, origins := range [][]string{nil, {"https://api.anthropic.com"}} {
		err = connection.Admit(ctx, store, "ops", "anthropic-main", []connection.Consumer{{Name: "http.request"}}, nil, origins)
		require.ErrorIs(t, err, connection.ErrModelConnection)
		assert.ErrorContains(t, err, `connection "anthropic-main": a model connection serves only model steps`)
	}
	err = connection.Admit(ctx, store, "ops", "anthropic-main", []connection.Consumer{{Name: "mcp.call"}}, []string{"gmail"}, nil)
	assert.ErrorIs(t, err, connection.ErrModelConnection)
	err = connection.Admit(ctx, store, "ops", "anthropic-main", nil, nil, nil)
	assert.ErrorIs(t, err, connection.ErrModelConnection)
	err = connection.Admit(ctx, store, "ops", "anthropic-main", []connection.Consumer{claudeConsumer, {Name: "secret"}}, nil, nil)
	assert.ErrorIs(t, err, connection.ErrModelConnection)

	consumers := []connection.Consumer{connection.ChatCompletion, claudeConsumer, piConsumer}
	require.NoError(t, connection.Admit(ctx, store, "ops", "anthropic-main", consumers, nil, nil))
	err = connection.Admit(ctx, store, "ops", "anthropic-main", []connection.Consumer{claudeConsumer, codexConsumer}, nil, nil)
	require.ErrorIs(t, err, connection.ErrProtocolMismatch)
	assert.EqualError(t, err, `codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses`)
}
