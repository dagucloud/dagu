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
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
)

// modelKey is the key of the model connection of these tests.
const modelKey = "sk-ant-conformance-sandbox-key"

// servicesStub is a CLI of the provider claude that uses what Dagu serves its
// attempt: the relay of its model connection, or the receiver of its token
// usage, and the MCP servers of its --mcp-config file.
const servicesStub = `#!/bin/sh
post() { wget -q -T 10 -O - --header "Content-Type: application/json" "$@"; }
if [ -n "$ANTHROPIC_BASE_URL" ]; then
	touch "$CLAUDE_CONFIG_DIR/state" && echo "the config folder is writable"
	echo "key: $ANTHROPIC_API_KEY"
	post --header "x-api-key: $ANTHROPIC_API_KEY" --post-data '{"model":"claude-sonnet-4-6","max_tokens":1,"messages":[]}' "$ANTHROPIC_BASE_URL/v1/messages"
else
	post --post-data '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"api_request","attributes":[{"key":"model","value":{"stringValue":"claude-sonnet-4-6"}},{"key":"input_tokens","value":{"intValue":"3"}},{"key":"output_tokens","value":{"intValue":"4"}}]}]}]}]}' "$OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"
fi
config=$(printf '%s\n' "$*" | sed -n 's/.*--mcp-config \([^ ]*\).*/\1/p')
url=$(sed 's/.*"url":"\([^"]*\)".*/\1/' "$config")
auth=$(sed 's/.*"Authorization":"\([^"]*\)".*/\1/' "$config")
post --header "Authorization: $auth" --header "Accept: application/json, text/event-stream" \
	--post-data '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' "$url"
`

// An agent in a sandbox whose network lists nothing reaches its model through
// its connection, whose key stays on the host, and the MCP servers of its
// step, and the run records its token usage, also on the CLI's own sign-in. The
// variables that point the CLI at Dagu win over those of the step.
func TestSandboxServices(t *testing.T) {
	t.Parallel()

	model, keys := modelServer(t)
	h := newSandboxHost(t)
	h.connectModel(t, "anthropic-main", model)
	h.dagu.WriteExecutable("stubs/claude", servicesStub)
	steps := h.run(t, 0, "run_services.yaml", "STUBS="+h.dagu.ProjectPath("stubs"), "MCP_URL="+docsServer(t))

	connected := steps["connection"]
	require.Contains(t, connected.Stdout, "the config folder is writable\n")
	require.Contains(t, connected.Stdout, `"text":"done"`)
	require.NotContains(t, connected.Stdout, modelKey)
	require.Contains(t, connected.Stdout, `"name":"docs__search"`)
	require.Equal(t, []string{modelKey}, keys())
	require.Contains(t, steps["own_sign_in"].Stdout, `"name":"docs__search"`)

	usage := h.modelUsage(t)
	require.Equal(t, []ir.ModelUsage{{Provider: "custom", Model: "claude-sonnet-4-6", Calls: 1, InputTokens: 1, OutputTokens: 2}}, usage["connection"])
	require.Equal(t, []ir.ModelUsage{{Provider: "claude", Model: "claude-sonnet-4-6", Calls: 1, InputTokens: 3, OutputTokens: 4}}, usage["own_sign_in"])
}

// modelServer serves the Messages API of Anthropic, which answers "done". It
// returns its URL, and a func that returns the key of each request so far.
func modelServer(t *testing.T) (string, func() []string) {
	t.Helper()
	var (
		mu   sync.Mutex
		keys []string
	)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("X-Api-Key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	t.Cleanup(model.Close)
	return model.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(keys)
	}
}

// docsServer serves the MCP server docs, with the tool search, and returns
// its URL. The MCP gateway names the tool docs__search.
func docsServer(t *testing.T) string {
	t.Helper()
	mcp := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
	mcp.AddTool(&sdk.Tool{Name: "search", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
	docs := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcp }, nil))
	t.Cleanup(docs.Close)
	return docs.URL
}

// modelUsage returns what each step of the one run in the data directory of h
// used of its models.
func (h sandboxHost) modelUsage(t *testing.T) map[string][]ir.ModelUsage {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(h.dataDir(), "namespaces", namespace.DefaultName, "runs", "*", "dag-runs", "*", "*", "*", "*", "*", "status.jsonl"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	status, err := filedagrun.ParseStatusFile(files[0])
	require.NoError(t, err)
	usage := map[string][]ir.ModelUsage{}
	for _, node := range status.Nodes {
		require.NotNil(t, node.ModelUsage, node.Step.Name)
		usage[node.Step.Name] = node.ModelUsage.Models
	}
	return usage
}

// dataDir returns the data directory of h.
func (h sandboxHost) dataDir() string {
	return filepath.Join(strings.TrimPrefix(h.env[0], "DAGU_HOME="), "data")
}

// connectModel stores the model connection name, whose provider answers at
// baseURL, in the data directory of h.
func (h sandboxHost) connectModel(t *testing.T, name, baseURL string) {
	t.Helper()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: h.dataDir()}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: baseURL, Auth: connection.AuthXAPIKey},
	}
	conn, err := store.Create(t.Context(), &connection.Connection{
		Namespace: namespace.DefaultName, Name: name, Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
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
