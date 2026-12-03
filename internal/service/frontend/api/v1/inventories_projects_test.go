// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// setupProjectNodesServer starts a server with projects on and the project
// weather. Both projects have a node web01 on the returned SSH server, and
// the default project also has default-only.
func setupProjectNodesServer(t *testing.T) (test.Server, string, *harness.SSHServer) {
	t.Helper()
	server := setupProjectsAuthServerWith(t, func(*config.Config) {}, "weather")
	token := getAdminToken(t, server)
	require.Eventually(t, func() bool {
		return projectGet(t, server, token, "/api/v1/nodes?project=weather").Response.StatusCode() == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond)

	sshServer := harness.StartSSHServer(t, harness.SSHServerOptions{User: fleetUser, Password: fleetPassword})
	web01 := fmt.Sprintf(`{"name": "web01", "host": "127.0.0.1", "port": %s}`, sshServer.Port)
	importProjectInventory(t, server, token, "weather", `[{"name": "weather", "nodes": [`+web01+`]}]`)
	importProjectInventory(t, server, token, "default",
		`[{"name": "main", "nodes": [`+web01+`, {"name": "default-only", "host": "10.0.0.1"}]}]`)
	return server, token, sshServer
}

func importProjectInventory(t *testing.T, server test.Server, token, projectName, body string) {
	t.Helper()
	server.Client().Post("/api/v1/inventory-imports?project="+projectName, json.RawMessage(body)).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
}

// projectNodeNames returns the nodes that path lists, each as name@inventory;
// a worker node has no inventory.
func projectNodeNames(t *testing.T, server test.Server, token, path string) []string {
	t.Helper()
	resp := server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var list apigen.ListInventoryNodes200JSONResponse
	resp.Unmarshal(t, &list)
	names := make([]string, 0, len(list.Nodes))
	for _, node := range list.Nodes {
		inventoryName := ""
		if node.Inventory != nil {
			inventoryName = node.Inventory.Name
		}
		names = append(names, node.Name+"@"+inventoryName)
	}
	return names
}

// projectHostKeys opens the host keys trusted in the project called name.
func projectHostKeys(t *testing.T, server test.Server, name string) inventory.HostKeyStore {
	t.Helper()
	settings, err := file.NewProjectSettings(server.Config, file.NewServerStores(server.Config), name)
	require.NoError(t, err)
	keys, err := settings.HostKeyStore()
	require.NoError(t, err)
	return keys
}

// The node paths serve the inventories and host keys of the project the
// request names (Spec 088 "Projects").
func TestInventoryAPI_NodesInProject(t *testing.T) {
	t.Parallel()
	server, token, sshServer := setupProjectNodesServer(t)

	assert.Equal(t, []string{"web01@weather"}, projectNodeNames(t, server, token, "/api/v1/nodes?project=weather"))
	assert.Equal(t, []string{"default-only@main", "web01@main"}, projectNodeNames(t, server, token, "/api/v1/nodes"))

	fingerprint := ssh.FingerprintSHA256(sshServer.HostKey)
	resp := server.Client().Post("/api/v1/node-host-keys?project=weather", apigen.InventoryHostKeyTrustRequest{
		Keys: []apigen.InventoryHostKeyTrustEntry{{Node: "web01", Fingerprint: fingerprint}},
	}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	trusts, summary := trustResults(t, resp.Body)
	require.Equal(t, apigen.InventoryHostKeyTrustSummary{Trusted: 1}, summary, trusts)

	trusted, err := projectHostKeys(t, server, "weather").Get(server.Context, "web01")
	require.NoError(t, err)
	assert.Equal(t, fingerprint, trusted.Fingerprint)
	_, err = projectHostKeys(t, server, "default").Get(server.Context, "web01")
	require.ErrorIs(t, err, inventory.ErrNoTrustedHostKey)
}

// A run started in a project is checked against that project's nodes.
func TestInventoryAPI_TargetNodesInProject(t *testing.T) {
	t.Parallel()
	server, token, _ := setupProjectNodesServer(t)
	out := t.TempDir()
	paths, err := server.Config.ProjectPaths("weather")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(paths.DAGsDir, 0o750))
	writeProjectSpec(t, server, "weather", "bound", fmt.Sprintf(
		"node: required\nsteps:\n  - action: file.write\n    with:\n      path: %q\n      content: ran\n",
		filepath.Join(out, "${node.name}")))

	start := func(node string) *test.Request {
		return server.Client().Post("/api/v1/dags/bound/start?project=weather",
			apigen.ExecuteDAGJSONRequestBody{TargetNodes: &apigen.TargetNodes{node}}).WithBearerToken(token)
	}
	resp := start("default-only").ExpectStatus(http.StatusBadRequest).Send(t)
	assert.Contains(t, errorMessage(t, resp), `node "default-only" is not a node of the project`)

	resp = start("web01").ExpectStatus(http.StatusOK).Send(t)
	var started apigen.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &started)
	waitProjectRun(t, server, token, "weather", "bound", started.DagRunId, func(details apigen.DAGRunDetails) bool {
		return details.Status == apigen.Status(ir.Succeeded)
	})
	assert.FileExists(t, filepath.Join(out, "web01"))
}

// Worker nodes are listed in every project, and forgetting one needs the
// server-wide admin role whatever project the request names. A project's
// manager manages that project's inventories alone.
func TestInventoryAPI_WorkerNodesShared(t *testing.T) {
	t.Parallel()
	server, adminToken, _ := setupProjectNodesServer(t)
	workers, err := file.NewServerStores(server.Config).WorkerNodeStore()
	require.NoError(t, err)
	require.NoError(t, workers.Record(server.Context, inventory.WorkerNode{Name: "gpu-1", Host: "gpu", LastSeenAt: time.Now().Add(-time.Hour)}))
	manager := createAPIKey(t, server, adminToken, newProjectAPIKeyRequest("weather-manager",
		apigen.ProjectGrant{Project: "weather", Role: apigen.UserRoleManager})).Key

	assert.Equal(t, []string{"gpu-1@", "web01@weather"}, projectNodeNames(t, server, manager, "/api/v1/nodes?project=weather"))
	assert.Equal(t, []string{"default-only@main", "gpu-1@", "web01@main"}, projectNodeNames(t, server, adminToken, "/api/v1/nodes"))

	importProjectInventory(t, server, manager, "weather", `[{"name": "edge", "nodes": [{"name": "edge01", "host": "10.0.0.2"}]}]`)
	server.Client().Post("/api/v1/inventory-imports", json.RawMessage(`[]`)).
		WithBearerToken(manager).ExpectStatus(http.StatusNotFound).Send(t)

	server.Client().Delete("/api/v1/nodes/gpu-1?project=weather").
		WithBearerToken(manager).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/nodes/gpu-1?project=weather").
		WithBearerToken(adminToken).ExpectStatus(http.StatusNoContent).Send(t)
	assert.Equal(t, []string{"default-only@main", "web01@main"}, projectNodeNames(t, server, adminToken, "/api/v1/nodes"))
}
