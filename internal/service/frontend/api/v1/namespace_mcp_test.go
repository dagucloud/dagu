// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// connectMCP opens an MCP session to server as the holder of token.
func connectMCP(t *testing.T, server test.Server, token string) *mcpsdk.ClientSession {
	t.Helper()
	return connectMCPOn(t, server, token, "")
}

// connectMCPOn is connectMCP on protocol revision version, or on the
// client's latest when version is empty.
func connectMCPOn(t *testing.T, server test.Server, token, version string) *mcpsdk.ClientSession {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "namespace-test", Version: "v0.0.0"}, nil)
	transport := &mcpsdk.StreamableClientTransport{
		Endpoint:             fmt.Sprintf("http://%s:%d/mcp", server.Config.Server.Host, server.Config.Server.Port),
		DisableStandaloneSSE: true,
		HTTPClient:           &http.Client{Transport: bearer{token: token}},
	}
	session, err := client.Connect(t.Context(), transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: version})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

type bearer struct{ token string }

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	if b.token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// callMCP calls tool with arguments and returns its structured output and
// whether the call failed.
func callMCP(t *testing.T, session *mcpsdk.ClientSession, tool string, arguments map[string]any) (map[string]any, bool) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: arguments})
	require.NoError(t, err)
	data, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	var output map[string]any
	require.NoError(t, json.Unmarshal(data, &output))
	return output, result.IsError
}

// readMCP calls dagu_read and requires it to succeed.
func readMCP(t *testing.T, session *mcpsdk.ClientSession, arguments map[string]any) map[string]any {
	t.Helper()
	output, failed := callMCP(t, session, "dagu_read", arguments)
	require.False(t, failed, output)
	return output
}

// mcpDAGNames returns the names of the DAGs a dags read lists.
func mcpDAGNames(t *testing.T, output map[string]any) []string {
	t.Helper()
	data, ok := output["data"].(map[string]any)
	require.True(t, ok, output)
	items, _ := data["items"].([]any)
	var names []string
	for _, item := range items {
		entry, ok := item.(map[string]any)
		require.True(t, ok)
		names = append(names, fmt.Sprint(entry["name"]))
	}
	return names
}

// MCP reads address the namespace they name, the default namespace without
// one, and every URI they return reads back the same namespace (Spec 102
// "Choosing a Namespace", MCP).
func TestNamespaceParam_MCPReads(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	session := connectMCP(t, server, token)

	assert.ElementsMatch(t, []string{"cleanup"}, mcpDAGNames(t, readMCP(t, session, map[string]any{"target": "dags"})))
	assert.ElementsMatch(t, []string{"etl", "report"}, mcpDAGNames(t, readMCP(t, session, map[string]any{"target": "dags", "namespace": "Infra"})))
	// Clients made for releases with projects name the namespace project.
	assert.ElementsMatch(t, []string{"etl", "report"}, mcpDAGNames(t, readMCP(t, session, map[string]any{"target": "dags", "project": "infra"})))
	output, failed := callMCP(t, session, "dagu_read", map[string]any{"target": "dags", "project": "infra", "namespace": "payments"})
	require.True(t, failed)
	assert.Equal(t, "invalid_tool_input", output["code"])

	spec := readMCP(t, session, map[string]any{"target": "dag_spec", "name": "report", "namespace": "infra"})
	uri := fmt.Sprint(spec["uri"])
	assert.Equal(t, "dagu://dags/report/spec?namespace=infra", uri)
	again := readMCP(t, session, map[string]any{"uri": uri})
	assert.Equal(t, spec["data"], again["data"])
	resource, err := session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: uri})
	require.NoError(t, err)
	require.Len(t, resource.Contents, 1)
	assert.Contains(t, resource.Contents[0].Text, "echo hello")
	// A query whose namespace cannot be read is refused, not read in the
	// default namespace.
	_, err = session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: "dagu://dags/report/spec?namespace=infra&x=%zz"})
	require.Error(t, err)
	// A query key is read decoded, as a URL query is, and project stands for
	// namespace.
	resource, err = session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: "dagu://dags/report/spec?%70roject=infra"})
	require.NoError(t, err)
	assert.Contains(t, resource.Contents[0].Text, "echo hello")

	output, failed = callMCP(t, session, "dagu_read", map[string]any{"target": "dag", "name": "report"})
	require.True(t, failed)
	assert.Equal(t, "resource_not_found", output["code"])
	assert.Equal(t, "DAG report not found in namespace default; namespaces with a DAG of that name: infra", output["message"])

	output, failed = callMCP(t, session, "dagu_read", map[string]any{"target": "dags", "namespace": "nowhere"})
	require.True(t, failed)
	assert.Equal(t, `namespace "nowhere" not found`, output["message"])

	output, failed = callMCP(t, session, "dagu_read", map[string]any{"target": "references", "namespace": "infra"})
	require.True(t, failed)
	assert.Equal(t, "invalid_tool_input", output["code"])
	assert.Equal(t, "namespace", output["field"])

	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	limited := connectMCP(t, server, viewer.Key)
	assert.ElementsMatch(t, []string{"etl"}, mcpDAGNames(t, readMCP(t, limited, map[string]any{"target": "dags", "namespace": "payments"})))
	output, failed = callMCP(t, limited, "dagu_read", map[string]any{"target": "dags", "namespace": "infra"})
	require.True(t, failed)
	assert.Equal(t, `namespace "infra" not found`, output["message"])
	// A subscription to a run of a namespace the caller cannot see is refused,
	// since its watcher notifies every subscriber of the URI. Clients
	// subscribe on the revisions that keep a session.
	limited = connectMCPOn(t, server, viewer.Key, "2025-11-25")
	session = connectMCPOn(t, server, token, "2025-11-25")
	err = limited.Subscribe(t.Context(), &mcpsdk.SubscribeParams{URI: "dagu://runs/report/r1?namespace=infra"})
	require.Error(t, err)
	require.NoError(t, session.Subscribe(t.Context(), &mcpsdk.SubscribeParams{URI: "dagu://runs/report/r1?namespace=infra"}))
}

func TestMCPWebhookFilter(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	for _, ns := range []string{"infra", "payments"} {
		server.Client().Post("/api/v1/dags/etl/webhook?namespace="+ns, nil).
			WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	}
	admin := connectMCP(t, server, token)
	key := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("filters",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper},
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	session := connectMCP(t, server, key.Key)
	read := map[string]any{"target": "webhook_filter", "name": "etl", "namespace": "infra"}
	change := map[string]any{"type": "set_webhook_filter", "name": "etl", "namespace": "infra", "jqFilter": ".ok"}
	check := func(want string) {
		t.Helper()
		data := readMCP(t, session, read)["data"].(map[string]any)
		require.Equal(t, want, data["jqFilter"])
		require.NotContains(t, data, "tokenPrefix")
	}
	out, failed := callMCP(t, session, "dagu_change", change)
	require.False(t, failed, out)
	require.Equal(t, false, out["applied"])
	check("")
	change["mode"] = "apply"
	const command = `.comment | test("^/deploy(\\s|$)"; "i")`
	for _, filter := range []string{".ok", ".event.active", command} {
		change["jqFilter"] = filter
		out, failed = callMCP(t, session, "dagu_change", change)
		require.False(t, failed, out)
		check(filter)
	}
	delete(change, "jqFilter")
	_, failed = callMCP(t, session, "dagu_change", change)
	require.True(t, failed)
	for _, invalid := range []any{nil, "env", "true, false", `.comment | test("[")`, `.comment | contains(.text)`} {
		change["jqFilter"] = invalid
		out, failed = callMCP(t, session, "dagu_change", change)
		require.True(t, failed)
		require.Equal(t, "invalid_tool_input", out["code"])
	}
	check(command)
	change["jqFilter"] = ""
	out, failed = callMCP(t, session, "dagu_change", change)
	require.False(t, failed, out)
	check("")

	read["namespace"], change["namespace"], change["jqFilter"] = "payments", "payments", "false"
	_, failed = callMCP(t, session, "dagu_read", read)
	require.True(t, failed)
	_, failed = callMCP(t, session, "dagu_change", change)
	require.True(t, failed)
	require.Equal(t, "", readMCP(t, admin, read)["data"].(map[string]any)["jqFilter"])
}

// A DAG search that names no namespace covers every namespace the caller can
// see, and each result links to its namespace's DAG (Spec 102 "Search").
func TestNamespaceParam_MCPSearchAcrossNamespaces(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	session := connectMCP(t, server, token)

	hits := func(arguments map[string]any) []string {
		output := readMCP(t, session, arguments)
		data, ok := output["data"].(map[string]any)
		require.True(t, ok, output)
		results, _ := data["results"].([]any)
		var uris []string
		for _, result := range results {
			entry, ok := result.(map[string]any)
			require.True(t, ok)
			uris = append(uris, fmt.Sprint(entry["uri"]))
		}
		return uris
	}
	assert.Equal(t, []string{
		"dagu://dags/cleanup/spec?namespace=default",
		"dagu://dags/etl/spec?namespace=infra",
		"dagu://dags/report/spec?namespace=infra",
		"dagu://dags/etl/spec?namespace=payments",
	}, hits(map[string]any{"target": "dag_search", "search": "hello"}))
	assert.Equal(t, []string{
		"dagu://dags/etl/spec?namespace=infra",
		"dagu://dags/report/spec?namespace=infra",
	}, hits(map[string]any{"target": "dag_search", "search": "hello", "namespace": "infra"}))

	output, failed := callMCP(t, session, "dagu_read", map[string]any{"target": "dag_search", "search": "hello", "workspace": "ops"})
	require.True(t, failed)
	assert.Equal(t, "workspace", output["field"])
}

// Wiki changes and reads address a namespace's wiki, and its pages have the
// URIs dagu://wiki/{namespace}/{path} (Spec 102 "Choosing a Namespace", MCP).
func TestNamespaceParam_MCPWiki(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	session := connectMCP(t, server, token)

	output, failed := callMCP(t, session, "dagu_change", map[string]any{
		"mode": "apply", "type": "upsert_wiki_page", "namespace": "infra", "path": "runbook", "content": "# Runbook\nrestart steps\n",
	})
	require.False(t, failed, output)
	assert.Equal(t, "dagu://wiki/infra/runbook", output["wikiPageUri"])
	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(paths.DAGsDir, "wiki", "runbook.md"))

	resource, err := session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: "dagu://wiki/infra/runbook"})
	require.NoError(t, err)
	assert.Contains(t, resource.Contents[0].Text, "restart steps")
	resource, err = session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: "dagu://wiki/infra?flat=true"})
	require.NoError(t, err)
	assert.Contains(t, resource.Contents[0].Text, "dagu://wiki/infra/runbook")
	output, failed = callMCP(t, session, "dagu_read", map[string]any{"target": "wiki_page", "path": "runbook"})
	require.True(t, failed)
	assert.Equal(t, "resource_not_found", output["code"])

	search := readMCP(t, session, map[string]any{"target": "wiki_search", "search": "restart"})
	data, ok := search["data"].(map[string]any)
	require.True(t, ok)
	results, _ := data["results"].([]any)
	require.Len(t, results, 1)
	assert.Equal(t, "dagu://wiki/infra/runbook", results[0].(map[string]any)["uri"])

	output, failed = callMCP(t, session, "dagu_change", map[string]any{
		"type": "delete_wiki_page", "workspace": "ops", "path": "runbook",
	})
	require.True(t, failed)
	assert.Equal(t, "workspace", output["field"])
}

// Skill changes and reads address the skills of a namespace's DAG directory.
func TestNamespaceParam_MCPSkills(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	session := connectMCP(t, server, token)

	output, failed := callMCP(t, session, "dagu_change", map[string]any{
		"mode": "apply", "type": "upsert_skill", "namespace": "infra", "name": "restart",
		"content": "---\nname: restart\ndescription: Restart a service safely.\n---\nDrain first.\n",
	})
	require.False(t, failed, output)
	assert.Equal(t, "infra", output["namespace"])
	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(paths.DAGsDir, "skills", "restart", "SKILL.md"))

	read := readMCP(t, session, map[string]any{"target": "skill", "namespace": "infra", "name": "restart"})
	assert.Contains(t, read["data"].(map[string]any)["content"], "Drain first.")
	output, failed = callMCP(t, session, "dagu_read", map[string]any{"target": "skill", "name": "restart"})
	require.True(t, failed)
	assert.Equal(t, "resource_not_found", output["code"])
}

// A page of a v2 workspace in the default namespace is written and read by
// its path, as the default namespace's Wiki lists it.
func TestNamespaceParam_MCPWorkspaceWikiPage(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{Name: "ops"}).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	session := connectMCP(t, server, token)

	output, failed := callMCP(t, session, "dagu_change", map[string]any{
		"mode": "apply", "type": "upsert_wiki_page", "path": "ops/runbook", "content": "# Ops runbook\n",
	})
	require.False(t, failed, output)
	page := readMCP(t, session, map[string]any{"target": "wiki_page", "path": "ops/runbook"})
	assert.Equal(t, "dagu://wiki/default/ops%2Frunbook", page["data"].(map[string]any)["uri"])
	resource, err := session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: "dagu://wiki/default/ops%2Frunbook"})
	require.NoError(t, err)
	assert.Contains(t, resource.Contents[0].Text, "Ops runbook")
}

// A run started through MCP in a namespace runs there, and the run URI the
// call returns reads it back (Spec 102 "Choosing a Namespace", MCP).
func TestNamespaceParam_MCPStartsRunInNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	session := connectMCP(t, server, token)

	output, failed := callMCP(t, session, "dagu_execute", map[string]any{
		"action": "start", "name": "report", "namespace": "infra", "wait": true, "waitTimeoutSeconds": 60,
	})
	require.False(t, failed, output)
	assert.Equal(t, true, output["completed"], output)
	runURI := fmt.Sprint(output["runUri"])
	assert.True(t, strings.HasSuffix(runURI, "?namespace=infra"), runURI)

	run := readMCP(t, session, map[string]any{"uri": runURI})
	assert.Equal(t, "report", run["data"].(map[string]any)["name"])
	output, failed = callMCP(t, session, "dagu_read", map[string]any{
		"target": "run", "name": "report", "dagRunId": fmt.Sprint(output["dagRunId"]),
	})
	require.True(t, failed)
	assert.Equal(t, "resource_not_found", output["code"])

	output, failed = callMCP(t, session, "dagu_execute", map[string]any{
		"action": "enqueue", "name": "report", "namespace": "infra", "library": true,
	})
	require.True(t, failed)
	assert.Equal(t, "library", output["field"])
}

// A library DAG starts in a namespace with library, and the run URI the call
// returns reads the library run back.
func TestNamespaceParam_MCPStartsLibraryRun(t *testing.T) {
	t.Parallel()
	server, token := setupLibraryServer(t)
	// A file whose DAG names itself starts runs under that name.
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.AltDAGsDir, "renamed.yaml"),
		[]byte("name: nightly\n"+libraryTestDAG), 0o600))
	session := connectMCP(t, server, token)

	output, failed := callMCP(t, session, "dagu_execute", map[string]any{
		"action": "start", "name": "renamed", "library": true, "wait": true, "waitTimeoutSeconds": 60,
	})
	require.False(t, failed, output)
	assert.Equal(t, true, output["completed"], output)
	runURI := fmt.Sprint(output["runUri"])
	assert.True(t, strings.HasPrefix(runURI, "dagu://runs/nightly/"), runURI)
	assert.True(t, strings.HasSuffix(runURI, "?library=true"), runURI)
	run := readMCP(t, session, map[string]any{"uri": runURI})
	assert.Equal(t, "nightly", run["data"].(map[string]any)["name"])

	// The library list links the file's latest run under the run's name.
	list := readMCP(t, session, map[string]any{"target": "dags", "library": true})
	var latest string
	for _, item := range list["data"].(map[string]any)["items"].([]any) {
		entry := item.(map[string]any)
		if entry["name"] == "renamed" {
			latest = fmt.Sprint(entry["latestRun"].(map[string]any)["uri"])
		}
	}
	assert.Equal(t, runURI, latest)
	// A backfill queues its runs, so a library DAG has none.
	output, failed = callMCP(t, session, "dagu_execute", map[string]any{
		"action": "backfill", "name": "renamed", "from": "2026-01-01",
	})
	require.True(t, failed, output)
	assert.Equal(t, "invalid_tool_input", output["code"], output)
	assert.Contains(t, output["message"], "renamed is a library DAG")

	// The DAG's spec link names its file.
	details := readMCP(t, session, map[string]any{"target": "dag", "name": "renamed", "library": true})
	assert.Equal(t, "dagu://dags/renamed/spec?library=true", details["data"].(map[string]any)["specUri"])
}

// A library DAG is shared by every namespace, so a developer of one namespace
// cannot change or delete it through that namespace (Spec 102 "Library
// Definitions").
func TestNamespaceParam_MCPLibraryWriteNeedsAdmin(t *testing.T) {
	t.Parallel()
	server, token := setupLibraryServer(t)
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.AltDAGsDir, "shared.yaml"),
		[]byte(libraryTestDAG), 0o600))
	developer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper}))
	session := connectMCP(t, server, developer.Key)

	for _, arguments := range []map[string]any{
		{"mode": "apply", "name": "shared", "namespace": "infra", "spec": namespaceTestDAG},
		{"mode": "apply", "type": "delete_dag", "name": "shared", "namespace": "infra"},
	} {
		output, failed := callMCP(t, session, "dagu_change", arguments)
		require.True(t, failed, output)
		assert.Equal(t, "unauthorized", output["code"], output)
		assert.Contains(t, output["message"], "shared is a library DAG")
	}
	data, err := os.ReadFile(filepath.Join(server.Config.Paths.AltDAGsDir, "shared.yaml"))
	require.NoError(t, err)
	assert.Equal(t, libraryTestDAG, string(data))
}

// An upsert warns about a schedule on a library DAG, as dagu validate does,
// and not on a namespace's own DAG.
func TestNamespaceParam_MCPLibraryScheduleWarning(t *testing.T) {
	t.Parallel()
	server, token := setupLibraryServer(t)
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.AltDAGsDir, "shared.yaml"),
		[]byte(libraryTestDAG), 0o600))
	session := connectMCP(t, server, token)

	for name, want := range map[string]any{
		"shared": []any{map[string]any{"code": "warning", "message": spec.LibraryScheduleWarning}},
		"report": nil,
	} {
		output, failed := callMCP(t, session, "dagu_change", map[string]any{
			"name": name, "namespace": "infra", "spec": "schedule: \"0 1 * * *\"\n" + namespaceTestDAG,
		})
		require.False(t, failed, output)
		assert.Equal(t, true, output["valid"], output)
		assert.Equal(t, want, output["warnings"], name)
	}
}

// While namespaces are off, namespace is not a field of the tools.
func TestNamespaceParam_MCPIgnoredWhileNamespacesOff(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dags := server.Config.Paths.DAGsDir
	require.NoError(t, os.WriteFile(filepath.Join(dags, "cleanup.yaml"), []byte(namespaceTestDAG), 0o600))
	session := connectMCP(t, server, "")

	output, failed := callMCP(t, session, "dagu_read", map[string]any{"target": "dags", "namespace": "infra"})
	require.True(t, failed)
	assert.Equal(t, "Unknown field namespace.", output["message"])
}
