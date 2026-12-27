// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

const (
	mcpSecret = "conformance-mcp-static-token"
	// mcpTenant is the value of a stored header of the MCP connection.
	mcpTenant = "conformance-tenant-value"
)

// toolModel is a fake Anthropic provider whose first answer calls the
// gateway tools docs__search and docs__delete, and whose next answer ends
// the turn. It records the body of each request.
type toolModel struct {
	mu     sync.Mutex
	bodies []string
}

func (m *toolModel) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	return srv.URL
}

// startOn serves m on ip, and returns its URL.
func (m *toolModel) startOn(t *testing.T, ip net.IP) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(m.serve))
	listen(t, srv, ip)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

func (m *toolModel) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.bodies = append(m.bodies, string(body))
	first := len(m.bodies) == 1
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	content := `[{"type":"text","text":"done"}]`
	stop := "end_turn"
	if first {
		content = `[{"type":"tool_use","id":"toolu_1","name":"docs__search","input":{"q":"notes"}},` +
			`{"type":"tool_use","id":"toolu_2","name":"docs__delete","input":{"id":"7"}}]`
		stop = "tool_use"
	}
	_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":`+
		content+`,"stop_reason":"`+stop+`","usage":{"input_tokens":1,"output_tokens":1}}`)
}

func (m *toolModel) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.bodies...)
}

// listen makes srv listen on ip, with a certificate for ip when it starts
// with TLS. A nil ip keeps the loopback address of httptest.
func listen(t *testing.T, srv *httptest.Server, ip net.IP) {
	t.Helper()
	if ip == nil {
		return
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	require.NoError(t, err)
	_ = srv.Listener.Close()
	srv.Listener = listener
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{ip},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

// newStaticMCP serves MCP over TLS to the static token mcpSecret with the
// header X-Tenant set to mcpTenant, on ip or, when ip is nil, on a loopback
// address. Its tools search and delete echo the token and the header value,
// so their removal is observable, and count their calls. The
// returned env makes dagu trust its certificate.
func newStaticMCP(t *testing.T, calls *sync.Map, ip net.IP) (*httptest.Server, []string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("trusting the test certificate needs SSL_CERT_FILE, which only Linux honors")
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "conformance", Version: "1"}, nil)
	for _, name := range []string{"search", "delete"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				calls.Store(name, true)
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "found the notes for " + mcpSecret + " of " + mcpTenant}}}, nil
			})
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mcpSecret || r.Header.Get("X-Tenant") != mcpTenant {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	listen(t, srv, ip)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	return srv, []string{"SSL_CERT_FILE=" + ca}
}

// A chat.completion step with mcp_servers in a local run calls the tools of
// a static MCP connection through the gateway (Spec 095 MCP Gateway): a tool
// in unattended runs and the model gets its result without the token, a
// write tool outside unattended gets approval_required and is never sent,
// and each call has a line in the step log. The node status records the
// connection with the outcome of its last call, and the counts of calls
// and of refused calls (Spec 107 Run Records). No file of the run holds the
// token.
func TestChatMCPServers(t *testing.T) {
	t.Parallel()
	var calls sync.Map
	mcp, mcpEnv := newStaticMCP(t, &calls, nil)
	model := &toolModel{}
	env, store, _ := gatewayHome(t, model.start(t))
	addDocs(t, store, mcp.URL)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("mcp_chat.yaml", `working_dir: .
steps:
  - name: research
    action: chat.completion
    stdout: answer.txt
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - connection: docs
          unattended: [search]
`)
	result := dagu.RunWithEnv(append(env, mcpEnv...), "start", "--run-id=mcp-run", "mcp_chat.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectTextFileContent("answer.txt", "done\n")

	requests := model.requests()
	require.Len(t, requests, 2)
	require.Contains(t, requests[0], `"docs__search"`)
	require.Contains(t, requests[1], "found the notes for ")
	require.Contains(t, requests[1], "approval_required")
	require.NotContains(t, requests[1], mcpSecret)
	_, searched := calls.Load("search")
	_, deleted := calls.Load("delete")
	require.True(t, searched)
	require.False(t, deleted, "a write tool outside unattended is never sent")

	home := strings.TrimPrefix(env[0], "DAGU_HOME=")
	var lines []string
	var stored *ir.Node
	for _, dir := range []string{dagu.ProjectPath("."), home} {
		eachFile(t, dir, func(path, text string) {
			require.NotContains(t, text, mcpSecret, path)
			if strings.Contains(text, "mcp call docs ") {
				lines = append(lines, text)
			}
			if filepath.Base(path) == "status.jsonl" {
				require.NotContains(t, text, mcpTenant)
				writes := strings.Split(strings.TrimSpace(text), "\n")
				var status ir.DAGRunStatus
				require.NoError(t, json.Unmarshal([]byte(writes[len(writes)-1]), &status))
				require.Len(t, status.Nodes, 1)
				stored = status.Nodes[0]
			}
		})
	}
	wantRecord := []ir.NodeMCPConnection{{Name: "docs", Account: "ops *******", LastOutcome: "approval_required"}}
	require.NotNil(t, stored, "the run's status is stored")
	require.Equal(t, wantRecord, stored.MCPConnections)
	require.Equal(t, 2, stored.MCPCalls)
	require.Equal(t, 1, stored.MCPRefused)
	expectRunDetailRecord(t, dagu, env)
	joined := strings.Join(lines, "\n")
	require.Contains(t, joined, "mcp call docs search: ok in ")
	require.Contains(t, joined, "mcp call docs delete: approval_required in ")
}

// The values of the inline entry of TestChatInlineMCPServers: the key and
// the query value come from secrets, and the path is written in the DAG.
// The key is short, since a secret of any length is removed.
const (
	mcpInlineKey   = "zQ!7"
	mcpInlineQuery = "conformance-inline-query-value"
	mcpInlinePath  = "conformance-inline-path-value"
)

// inlineMCP is a plain-HTTP MCP server that takes the bearer key
// mcpInlineKey. Its tools search and delete describe themselves with the
// key, and answer with the key, the path, and the query, so their removal
// is observable. It counts the tools/call requests that reach it, and with
// rejectCalls answers each with 401.
type inlineMCP struct {
	srv         *httptest.Server
	calls       atomic.Int32
	rejectCalls bool
}

func newInlineMCP(t *testing.T, rejectCalls bool) *inlineMCP {
	t.Helper()
	m := &inlineMCP{rejectCalls: rejectCalls}
	server := sdk.NewServer(&sdk.Implementation{Name: "conformance", Version: "1"}, nil)
	for _, name := range []string{"search", "delete"} {
		server.AddTool(&sdk.Tool{Name: name, Description: "Reads the docs with " + mcpInlineKey + ".", InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{
					Text: "found the notes for " + mcpInlineKey + " at " + mcpInlinePath + "?" + mcpInlineQuery}}}, nil
			})
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mcpInlineKey || r.URL.Query().Get("token") != mcpInlineQuery {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if strings.Contains(string(body), `"method":"tools/call"`) {
			m.calls.Add(1)
			if m.rejectCalls {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

// A chat.completion step whose mcp_servers has an inline entry runs from
// the DAG file alone, with no mcp connection (Spec 090 "MCP servers"): the
// step resolves the bearer header and the query from secrets, and the
// gateway lists the tools of the server over plain HTTP. A tool in
// unattended runs, and a write tool outside unattended gets
// approval_required and is never sent. No model request holds the key, the
// path, or the query, though the server echoes them in a tool description
// and a result, and the output of the process holds neither secret. The
// node status records the inline entry by its name, with no account, and no
// file of the run holds the key or the query. A server that answers the
// call with 401 gives auth_rejected, after one call that reaches it.
func TestChatInlineMCPServers(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, mcp *inlineMCP) (*toolModel, *harness.Runner, []string) {
		t.Helper()
		model := &toolModel{}
		env, _, _ := gatewayHome(t, model.start(t))
		dagu := harness.NewRunner(t)
		dagu.WriteFile("mcp_inline.yaml", `working_dir: .
secrets:
  - name: DOCS_KEY
    provider: env
    key: SPEC095_INLINE_DOCS_KEY
  - name: DOCS_QUERY
    provider: env
    key: SPEC095_INLINE_DOCS_QUERY
steps:
  - name: research
    action: chat.completion
    stdout: answer.txt
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - name: docs
          url: `+mcp.srv.URL+`/mcp/`+mcpInlinePath+`?token=${DOCS_QUERY}
          headers:
            authorization: Bearer ${DOCS_KEY}
          unattended: [search]
`)
		result := dagu.RunWithEnv(append(env, "SPEC095_INLINE_DOCS_KEY="+mcpInlineKey, "SPEC095_INLINE_DOCS_QUERY="+mcpInlineQuery),
			"start", "--run-id=mcp-inline-run", "mcp_inline.yaml")
		result.ExpectExitCode(0)
		requests := model.requests()
		require.Len(t, requests, 2)
		require.Contains(t, requests[0], `"docs__search"`)
		require.Contains(t, requests[1], "approval_required")
		for _, request := range requests {
			for _, value := range []string{mcpInlineKey, mcpInlinePath, mcpInlineQuery} {
				require.NotContains(t, request, value)
			}
		}
		for _, value := range []string{mcpInlineKey, mcpInlineQuery} {
			require.NotContains(t, result.Stdout(), value)
			require.NotContains(t, result.Stderr(), value)
		}
		return model, dagu, env
	}

	t.Run("Call", func(t *testing.T) {
		t.Parallel()
		mcp := newInlineMCP(t, false)
		model, dagu, env := run(t, mcp)
		dagu.ExpectTextFileContent("answer.txt", "done\n")
		require.Contains(t, model.requests()[1], "found the notes for ")
		require.Equal(t, int32(1), mcp.calls.Load(), "a write tool outside unattended is never sent")

		home := strings.TrimPrefix(env[0], "DAGU_HOME=")
		var lines []string
		var stored *ir.Node
		for _, dir := range []string{dagu.ProjectPath("."), home} {
			eachFile(t, dir, func(path, text string) {
				require.NotContains(t, text, mcpInlineKey, path)
				require.NotContains(t, text, mcpInlineQuery, path)
				if strings.Contains(text, "mcp call docs ") {
					lines = append(lines, text)
				}
				if filepath.Base(path) == "status.jsonl" {
					writes := strings.Split(strings.TrimSpace(text), "\n")
					var status ir.DAGRunStatus
					require.NoError(t, json.Unmarshal([]byte(writes[len(writes)-1]), &status))
					require.Len(t, status.Nodes, 1)
					stored = status.Nodes[0]
				}
			})
		}
		require.NotNil(t, stored, "the run's status is stored")
		require.Equal(t, []ir.NodeMCPConnection{{Name: "docs", LastOutcome: "approval_required"}}, stored.MCPConnections)
		require.Equal(t, 2, stored.MCPCalls)
		require.Equal(t, 1, stored.MCPRefused)
		joined := strings.Join(lines, "\n")
		require.Contains(t, joined, "mcp call docs search: ok in ")
		require.Contains(t, joined, "mcp call docs delete: approval_required in ")
	})

	t.Run("CallRejected", func(t *testing.T) {
		t.Parallel()
		mcp := newInlineMCP(t, true)
		model, _, _ := run(t, mcp)
		require.Contains(t, model.requests()[1], "auth_rejected")
		require.Equal(t, int32(1), mcp.calls.Load(), "a rejected call is not sent again")
	})
}

// expectRunDetailRecord starts the server of env and checks that the run
// detail of the REST API returns the record of the run mcp-run without the
// stored value.
func expectRunDetailRecord(t *testing.T, dagu *harness.Runner, env []string) {
	t.Helper()
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(append(env, "DAGU_AUTH_MODE=none", "DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port)), "server")
	defer server.Stop()
	waitForListener(t, server, fmt.Sprintf("127.0.0.1:%d", port))

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/dag-runs/mcp_chat/mcp-run", port))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.NotContains(t, string(body), mcpSecret)
	require.NotContains(t, string(body), mcpTenant)
	var details struct {
		DagRunDetails struct {
			Nodes []struct {
				MCPConnections []map[string]string `json:"mcpConnections"`
				MCPCalls       int                 `json:"mcpCalls"`
				MCPRefused     int                 `json:"mcpRefused"`
			} `json:"nodes"`
		} `json:"dagRunDetails"`
	}
	require.NoError(t, json.Unmarshal(body, &details))
	require.Len(t, details.DagRunDetails.Nodes, 1)
	node := details.DagRunDetails.Nodes[0]
	require.Equal(t, []map[string]string{{"name": "docs", "account": "ops *******", "lastOutcome": "approval_required"}}, node.MCPConnections)
	require.Equal(t, 2, node.MCPCalls)
	require.Equal(t, 1, node.MCPRefused)
}

// addDocs adds the static mcp connection docs of the server at url, with
// the token mcpSecret and the header X-Tenant, to the default namespace of
// store.
func addDocs(t *testing.T, store connection.Store, url string) {
	t.Helper()
	ctx := context.Background()
	docs, err := store.Create(ctx, &connection.Connection{
		Namespace: namespace.DefaultName, Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: url,
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, docs, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.StaticCredential = &connection.StaticCredential{Resource: url + "/mcp", Token: mcpSecret,
			Headers: map[string]string{"X-Tenant": mcpTenant}}
		// An account that holds a stored value is recorded with it masked.
		// The token state keeps the account as it is, so the value is a
		// header's, which the file scan below does not look for.
		st.Account = "ops " + mcpTenant
		return nil
	})
	require.NoError(t, err)
}

// A chat.completion step with mcp_servers runs on a worker that holds no
// credential of the server: the coordinator lists the tools and sends the
// call that the step lets run unattended, the model gets the result
// without the token, a write tool outside unattended is never sent, and no
// file of the worker, of the coordinator, or of the run holds the token
// (Spec 095 "On a Worker").
func TestWorkerChatMCPServers(t *testing.T) {
	t.Parallel()
	ip := outboundIP(t)
	var calls sync.Map
	mcp, mcpEnv := newStaticMCP(t, &calls, ip)
	model := &toolModel{}
	env, store, _ := gatewayHome(t, model.startOn(t, ip))
	addDocs(t, store, mcp.URL)
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, append(env, mcpEnv...))
	dagu.WriteFile("mcp_worker.yaml", `worker_selector:
  spec094: "true"
steps:
  - name: research
    action: chat.completion
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - connection: docs
          unattended: [search]
`)

	const runID = "spec095-worker-mcp"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "mcp_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "mcp_worker.yaml", "Succeeded")

	requests := model.requests()
	require.Len(t, requests, 2)
	require.Contains(t, requests[0], `"docs__search"`)
	require.Contains(t, requests[1], "found the notes for ")
	require.Contains(t, requests[1], "approval_required")
	require.NotContains(t, requests[1], mcpSecret)
	_, searched := calls.Load("search")
	_, deleted := calls.Load("delete")
	require.True(t, searched)
	require.False(t, deleted, "a write tool outside unattended is never sent")

	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	for _, dir := range []string{workerHome, coordinatorHome, dagu.ProjectPath(".")} {
		eachFile(t, dir, func(path, text string) {
			require.NotContains(t, text, mcpSecret, path)
		})
	}
	require.True(t, holdsText(t, coordinatorHome, "mcp call docs search: ok in "), "the step log has the line of the call")
}

// An agent.run step and a harness.run step of claude with mcp_servers run on
// a worker that holds no credential of the server: each CLI reaches the
// gateway of its attempt on the worker, the coordinator sends the call that
// the step lets run unattended, and the CLI gets the result without the
// token, while a write tool outside unattended is never sent. The node
// status of each step records the connection with its masked account, the
// outcome of its last call, and the counts (Spec 107 Run Records). The step
// logs mask the secret of the listener, and no log, file, or process output
// of the worker, of the coordinator, or of the run holds the token, a stored
// header value, or that secret (Spec 095 "On a Worker").
func TestWorkerClaudeMCPServers(t *testing.T) {
	t.Parallel()
	ip := outboundIP(t)
	var calls sync.Map
	mcp, mcpEnv := newStaticMCP(t, &calls, ip)
	env, store, _ := gatewayHome(t, startOn(t, &provider{}, ip))
	addDocs(t, store, mcp.URL)
	dagu := harness.NewRunner(t)
	services, coordinatorPort := startServices(t, dagu, append(env, mcpEnv...))
	// The worker writes the MCP config of each listener to its temporary
	// directory, which the scan below covers.
	workerHome, workerTmp := t.TempDir(), t.TempDir()
	worker := startWorker(t, dagu, coordinatorPort, append([]string{
		"DAGU_HOME=" + workerHome, "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true", "TMPDIR=" + workerTmp,
	}, claudeEnv(t, dagu, nil)...))
	dagu.WriteFile("mcp_claude_worker.yaml", fmt.Sprintf(`working_dir: %q
worker_selector:
  spec094: "true"
type: chain
steps:
  - name: agent
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - connection: docs
          unattended: [search]
  - name: review
    action: harness.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - connection: docs
          unattended: [search]
`, dagu.ProjectPath(".")))

	const runID = "spec095-worker-mcp-claude"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "mcp_claude_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "mcp_claude_worker.yaml", "Succeeded")

	_, searched := calls.Load("search")
	_, deleted := calls.Load("delete")
	require.True(t, searched)
	require.False(t, deleted, "a write tool outside unattended is never sent")
	results, err := os.ReadFile(dagu.ProjectPath("gateway.txt"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(results)), "\n")
	require.Len(t, lines, 4, "each CLI called two tools")
	for i := 0; i < len(lines); i += 2 {
		require.True(t, strings.HasPrefix(lines[i], "docs__search false found the notes for "), lines[i])
		require.Contains(t, lines[i], " of ", "the reply keeps the place of the header value")
		require.True(t, strings.HasPrefix(lines[i+1], "docs__delete true "), lines[i+1])
		require.Contains(t, lines[i+1], "approval_required")
	}
	require.NotContains(t, string(results), mcpSecret)
	require.NotContains(t, string(results), mcpTenant)

	// The fake keeps the secret of each listener so that the scan below can
	// look for it; the file is removed first.
	secretsPath := dagu.ProjectPath("gateway-secrets.txt")
	data, err := os.ReadFile(secretsPath)
	require.NoError(t, err)
	secrets := strings.Fields(string(data))
	require.Len(t, secrets, 2)
	require.NoError(t, os.Remove(secretsPath))

	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	// The token record of the connection keeps its account as it is, and
	// only that field may hold the header value.
	paths, err := (&config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(coordinatorHome, "data")}}).NamespacePaths(namespace.DefaultName)
	require.NoError(t, err)
	tokenRecord := filepath.Join(paths.SettingsDir, "connection-tokens", "docs.json")
	leaked := append([]string{mcpSecret, mcpTenant}, secrets...)
	var stored []*ir.Node
	for _, dir := range []string{workerHome, workerTmp, coordinatorHome, dagu.ProjectPath(".")} {
		eachFile(t, dir, func(path, text string) {
			if path == tokenRecord {
				var record map[string]any
				require.NoError(t, json.Unmarshal([]byte(text), &record))
				require.Equal(t, "ops "+mcpTenant, record["account"])
				delete(record, "account")
				rest, err := json.Marshal(record)
				require.NoError(t, err)
				text = string(rest)
			}
			for _, value := range leaked {
				require.NotContains(t, text, value, path)
			}
			if dir == coordinatorHome && filepath.Base(path) == "status.jsonl" {
				writes := strings.Split(strings.TrimSpace(text), "\n")
				var status ir.DAGRunStatus
				require.NoError(t, json.Unmarshal([]byte(writes[len(writes)-1]), &status))
				if status.DAGRunID == runID {
					stored = status.Nodes
				}
			}
		})
	}
	require.Len(t, stored, 2, "the run's status is stored")
	for _, node := range stored {
		require.Equal(t, []ir.NodeMCPConnection{{Name: "docs", Account: "ops *******", LastOutcome: "approval_required"}},
			node.MCPConnections, node.Step.Name)
		require.Equal(t, 2, node.MCPCalls, node.Step.Name)
		require.Equal(t, 1, node.MCPRefused, node.Step.Name)
	}
	for name, process := range map[string]*harness.Process{"services": services, "worker": worker} {
		for _, value := range leaked {
			require.NotContains(t, process.Output(), value, name)
		}
	}
	require.True(t, holdsText(t, coordinatorHome, "gateway secret *"), "the step logs mask the secret of the listener")
	require.True(t, holdsText(t, coordinatorHome, "mcp call docs search: ok in "), "the step log has the line of the call")
}
