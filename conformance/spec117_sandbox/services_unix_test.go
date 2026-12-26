// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// modelKey is the key of the model connection of these tests.
const modelKey = "sk-ant-conformance-sandbox-key"

// servicesStub is a CLI of the provider claude that uses what Dagu serves its
// attempt: the relay of its model connection, or the receiver of its token
// usage and the MCP servers of its --mcp-config file.
const servicesStub = `#!/bin/sh
post() { wget -q -T 10 -O - --header "Content-Type: application/json" "$@"; }
if [ -n "$ANTHROPIC_BASE_URL" ]; then
	touch "$CLAUDE_CONFIG_DIR/state" && echo "the config folder is writable"
	echo "key: $ANTHROPIC_API_KEY"
	post --header "x-api-key: $ANTHROPIC_API_KEY" --post-data '{"model":"claude-sonnet-4-6","max_tokens":1,"messages":[]}' "$ANTHROPIC_BASE_URL/v1/messages"
	exit
fi
echo "usage: $(post --post-data '{}' "$OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")"
config=$(printf '%s\n' "$*" | sed -n 's/.*--mcp-config \([^ ]*\).*/\1/p')
url=$(sed 's/.*"url":"\([^"]*\)".*/\1/' "$config")
auth=$(sed 's/.*"Authorization":"\([^"]*\)".*/\1/' "$config")
post --header "Authorization: $auth" --header "Accept: application/json, text/event-stream" \
	--post-data '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' "$url"
`

// An agent in a sandbox whose network lists nothing reaches its model through
// its connection, whose key stays on the host, the MCP servers of its step,
// and the receiver of its token usage.
func TestSandboxServices(t *testing.T) {
	t.Parallel()

	keys := make(chan string, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("X-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(model.Close)
	mcp := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
	mcp.AddTool(&sdk.Tool{Name: "search", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
	docs := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcp }, nil))
	t.Cleanup(docs.Close)

	h := newSandboxHost(t)
	h.connectModel(t, "anthropic-main", model.URL)
	h.dagu.WriteExecutable("stubs/claude", servicesStub)
	steps := h.run(t, 0, "run_services.yaml", "STUBS="+h.dagu.ProjectPath("stubs"), "MCP_URL="+docs.URL)

	connected := steps["connection"]
	require.Contains(t, connected.Stdout, "the config folder is writable\n")
	require.Contains(t, connected.Stdout, `"text":"done"`)
	require.NotContains(t, connected.Stdout, modelKey)
	require.Equal(t, modelKey, <-keys)

	signedIn := steps["own_sign_in"]
	require.Contains(t, signedIn.Stdout, "usage: {}\n")
	require.Contains(t, signedIn.Stdout, `"name":"docs__search"`)
}

// connectModel stores the model connection name, whose provider answers at
// baseURL, in the data directory of h.
func (h sandboxHost) connectModel(t *testing.T, name, baseURL string) {
	t.Helper()
	home := strings.TrimPrefix(h.env[0], "DAGU_HOME=")
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: baseURL, Auth: connection.AuthXAPIKey},
	}
	conn, err := store.Create(t.Context(), &connection.Connection{
		Workspace: secret.GlobalWorkspace, Name: name, Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: modelKey, Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
}
