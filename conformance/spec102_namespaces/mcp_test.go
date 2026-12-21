// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// TestMCPChoosesNamespace proves Spec 102 "Choosing a Namespace", MCP: a tool
// call addresses the namespace its namespace field names, else the default
// namespace; a run it starts runs in that namespace; the URIs it returns name
// the namespace; a DAG the namespace lacks is not found and the error names the
// namespaces that have it; and a Wiki page is dagu://wiki/{namespace}/{path}.
// A call that names it project, as clients of releases with projects do,
// addresses the same namespace.
func TestMCPChoosesNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(in.env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	waitForHealth(t, server, base+"/api/v1", func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	require.Eventually(t, func() bool {
		code, _ := get(t, base+"/api/v1/dags?namespace=intraday")
		return code == http.StatusOK
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "spec102", Version: "v0.0.0"}, nil)
	session, err := client.Connect(t.Context(), &mcpsdk.StreamableClientTransport{
		Endpoint:             base + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	call := func(tool string, arguments map[string]any) (map[string]any, bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: arguments})
		require.NoError(t, err)
		data, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		var output map[string]any
		require.NoError(t, json.Unmarshal(data, &output))
		return output, result.IsError
	}

	output, failed := call("dagu_read", map[string]any{"target": "dag_spec", "name": "forecast", "project": "Intraday"})
	require.False(t, failed, output)
	require.Equal(t, "dagu://dags/forecast/spec?namespace=Intraday", output["uri"])

	output, failed = call("dagu_read", map[string]any{"target": "dag_spec", "name": "forecast"})
	require.True(t, failed)
	require.Contains(t, output["message"], "namespaces with a DAG of that name: intraday")

	output, failed = call("dagu_execute", map[string]any{
		"action": "start", "name": "forecast", "namespace": "intraday", "wait": true, "waitTimeoutSeconds": 120,
	})
	require.False(t, failed, output)
	require.Equal(t, true, output["completed"], output)
	require.True(t, strings.HasSuffix(fmt.Sprint(output["runUri"]), "?namespace=intraday"), output["runUri"])
	require.Equal(t, "intraday", in.namespaceOf(t, "forecast"))
	_, failed = call("dagu_read", map[string]any{"uri": output["runUri"]})
	require.False(t, failed)

	output, failed = call("dagu_change", map[string]any{
		"mode": "apply", "type": "upsert_wiki_page", "namespace": "intraday", "path": "runbook", "content": "# Runbook\n",
	})
	require.False(t, failed, output)
	require.Equal(t, "dagu://wiki/intraday/runbook", output["wikiPageUri"])
	resource, err := session.ReadResource(t.Context(), &mcpsdk.ReadResourceParams{URI: "dagu://wiki/intraday/runbook"})
	require.NoError(t, err)
	require.Contains(t, resource.Contents[0].Text, "# Runbook")
}
