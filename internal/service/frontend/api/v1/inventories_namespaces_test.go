// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// setupNamespaceNodesServer starts a server with namespaces on, audit on, and
// the namespace weather. Both namespaces have a node web01 on the returned SSH
// server, and the default namespace also has default-only.
func setupNamespaceNodesServer(t *testing.T) (test.Server, string, *harness.SSHServer) {
	t.Helper()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	}, "weather")
	token := getAdminToken(t, server)
	require.Eventually(t, func() bool {
		return namespaceGet(t, server, token, "/api/v1/nodes?namespace=weather").Response.StatusCode() == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond)

	sshServer := harness.StartSSHServer(t, harness.SSHServerOptions{User: fleetUser, Password: fleetPassword})
	web01 := fmt.Sprintf(`{"name": "web01", "host": "127.0.0.1", "port": %s}`, sshServer.Port)
	importNamespaceInventory(t, server, token, "weather", `[{"name": "weather", "nodes": [`+web01+`]}]`)
	importNamespaceInventory(t, server, token, "default",
		`[{"name": "main", "nodes": [`+web01+`, {"name": "default-only", "host": "10.0.0.1"}]}]`)
	return server, token, sshServer
}

func importNamespaceInventory(t *testing.T, server test.Server, token, namespaceName, body string) {
	t.Helper()
	server.Client().Post("/api/v1/inventory-imports?namespace="+namespaceName, json.RawMessage(body)).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
}

// namespaceNodeNames returns the nodes that path lists, each as name@inventory;
// a worker node has no inventory.
func namespaceNodeNames(t *testing.T, server test.Server, token, path string) []string {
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

// namespaceHostKeys opens the host keys trusted in the namespace called name.
func namespaceHostKeys(t *testing.T, server test.Server, name string) inventory.HostKeyStore {
	t.Helper()
	settings, err := file.NewNamespaceSettings(server.Config, file.NewServerStores(server.Config), name)
	require.NoError(t, err)
	keys, err := settings.HostKeyStore()
	require.NoError(t, err)
	return keys
}

// The node paths serve the inventories and host keys of the namespace the
// request names (Spec 088 "Namespaces").
func TestInventoryAPI_NodesInNamespace(t *testing.T) {
	t.Parallel()
	server, token, sshServer := setupNamespaceNodesServer(t)

	assert.Equal(t, []string{"web01@weather"}, namespaceNodeNames(t, server, token, "/api/v1/nodes?namespace=weather"))
	assert.Equal(t, []string{"default-only@main", "web01@main"}, namespaceNodeNames(t, server, token, "/api/v1/nodes"))

	fingerprint := ssh.FingerprintSHA256(sshServer.HostKey)
	resp := server.Client().Post("/api/v1/node-host-keys?namespace=weather", apigen.InventoryHostKeyTrustRequest{
		Keys: []apigen.InventoryHostKeyTrustEntry{{Node: "web01", Fingerprint: fingerprint}},
	}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	trusts, summary := trustResults(t, resp.Body)
	require.Equal(t, apigen.InventoryHostKeyTrustSummary{Trusted: 1}, summary, trusts)

	trusted, err := namespaceHostKeys(t, server, "weather").Get(server.Context, "web01")
	require.NoError(t, err)
	assert.Equal(t, fingerprint, trusted.Fingerprint)
	_, err = namespaceHostKeys(t, server, "default").Get(server.Context, "web01")
	require.ErrorIs(t, err, inventory.ErrNoTrustedHostKey)
}

// A run started in a namespace is checked against that namespace's nodes.
func TestInventoryAPI_TargetNodesInNamespace(t *testing.T) {
	t.Parallel()
	server, token, _ := setupNamespaceNodesServer(t)
	out := t.TempDir()
	paths, err := server.Config.NamespacePaths("weather")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(paths.DAGsDir, 0o750))
	writeNamespaceSpec(t, server, "weather", "bound", fmt.Sprintf(
		"node: required\nsteps:\n  - action: file.write\n    with:\n      path: %q\n      content: ran\n",
		filepath.Join(out, "${node.name}")))

	start := func(node string) *test.Request {
		return server.Client().Post("/api/v1/dags/bound/start?namespace=weather",
			apigen.ExecuteDAGJSONRequestBody{TargetNodes: &apigen.TargetNodes{node}}).WithBearerToken(token)
	}
	resp := start("default-only").ExpectStatus(http.StatusBadRequest).Send(t)
	assert.Contains(t, errorMessage(t, resp), `node "default-only" is not a node of the namespace`)

	resp = start("web01").ExpectStatus(http.StatusOK).Send(t)
	var started apigen.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &started)
	waitNamespaceRun(t, server, token, "weather", "bound", started.DagRunId, func(details apigen.DAGRunDetails) bool {
		return details.Status == apigen.Status(ir.Succeeded)
	})
	assert.FileExists(t, filepath.Join(out, "web01"))
}

// Worker nodes are listed in every namespace, and forgetting one needs the
// server-wide admin role whatever namespace the request names, and is audited
// as a server-wide action. A namespace's manager manages that namespace's
// inventories alone.
func TestInventoryAPI_WorkerNodesShared(t *testing.T) {
	t.Parallel()
	server, adminToken, _ := setupNamespaceNodesServer(t)
	workers, err := file.NewServerStores(server.Config).WorkerNodeStore()
	require.NoError(t, err)
	require.NoError(t, workers.Record(server.Context, inventory.WorkerNode{Name: "gpu-1", Host: "gpu", LastSeenAt: time.Now().Add(-time.Hour)}))
	manager := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("weather-manager",
		apigen.NamespaceGrant{Namespace: "weather", Role: apigen.UserRoleManager})).Key

	assert.Equal(t, []string{"gpu-1@", "web01@weather"}, namespaceNodeNames(t, server, manager, "/api/v1/nodes?namespace=weather"))
	assert.Equal(t, []string{"default-only@main", "gpu-1@", "web01@main"}, namespaceNodeNames(t, server, adminToken, "/api/v1/nodes"))

	importNamespaceInventory(t, server, manager, "weather", `[{"name": "edge", "nodes": [{"name": "edge01", "host": "10.0.0.2"}]}]`)
	server.Client().Post("/api/v1/inventory-imports", json.RawMessage(`[]`)).
		WithBearerToken(manager).ExpectStatus(http.StatusNotFound).Send(t)

	server.Client().Delete("/api/v1/nodes/gpu-1?namespace=weather").
		WithBearerToken(manager).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/nodes/gpu-1?namespace=weather").
		WithBearerToken(adminToken).ExpectStatus(http.StatusNoContent).Send(t)
	assert.Equal(t, []string{"default-only@main", "web01@main"}, namespaceNodeNames(t, server, adminToken, "/api/v1/nodes"))

	audits, err := file.NewServerStores(server.Config).AuditStore(0)
	require.NoError(t, err)
	var forgets []*audit.Entry
	require.Eventually(t, func() bool {
		result, err := audits.Query(server.Context, audit.QueryFilter{Action: "worker_node_forget"})
		if err != nil || len(result.Entries) == 0 {
			return false
		}
		forgets = result.Entries
		return true
	}, 10*time.Second, 50*time.Millisecond)
	require.Len(t, forgets, 1)
	assert.Empty(t, forgets[0].NamespaceID)
	assert.Empty(t, forgets[0].Namespace)
}

// Each inventory, node, trust, and connection-test write takes the caller's
// role in the namespace the request names. The keys hold a role in weather
// alone, under a server-wide viewer role, so a write that checked the
// server-wide role would refuse them.
func TestInventoryAPI_WritesTakeNamespaceRole(t *testing.T) {
	t.Parallel()
	server, adminToken, sshServer := setupNamespaceNodesServer(t)
	keyFor := func(role apigen.UserRole) string {
		return createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("weather-"+string(role),
			apigen.NamespaceGrant{Namespace: "weather", Role: role})).Key
	}
	operator, developer := keyFor(apigen.UserRoleOperator), keyFor(apigen.UserRoleDeveloper)
	// inventory returns the path of weather's inventory called name, and
	// its version.
	inventory := func(name string) (string, int64) {
		resp := namespaceGet(t, server, adminToken, "/api/v1/inventories?namespace=weather")
		var list apigen.ListInventories200JSONResponse
		resp.Unmarshal(t, &list)
		for _, inv := range list.Inventories {
			if inv.Name == name {
				return "/api/v1/inventories/" + inv.Id, inv.Version
			}
		}
		require.Failf(t, "inventory not found", "weather has no inventory %q", name)
		return "", 0
	}
	versioned := func(name, suffix string) string {
		path, version := inventory(name)
		return fmt.Sprintf("%s%s?namespace=weather&version=%d", path, suffix, version)
	}
	web02 := json.RawMessage(fmt.Sprintf(`{"node": {"name": "web02", "host": "127.0.0.1", "port": %s}}`, sshServer.Port))
	trust := apigen.InventoryHostKeyTrustRequest{Keys: []apigen.InventoryHostKeyTrustEntry{
		{Node: "web01", Fingerprint: ssh.FingerprintSHA256(sshServer.HostKey)},
	}}

	// The writes run in order, each on the state the one before it left.
	for _, tc := range []struct {
		name string
		// operatorMay tells whether the operator role suffices.
		operatorMay bool
		send        func() *test.Request
		want        int
	}{
		{"CreateInventory", false, func() *test.Request {
			return server.Client().Post("/api/v1/inventories?namespace=weather", json.RawMessage(`{"name": "edge"}`))
		}, http.StatusCreated},
		{"ReplaceInventory", false, func() *test.Request {
			return server.Client().Put(versioned("edge", ""), json.RawMessage(`{"name": "edge", "description": "edge sites"}`))
		}, http.StatusOK},
		{"PutInventoryNode", false, func() *test.Request {
			return server.Client().Put(versioned("edge", "/nodes/edge01"), json.RawMessage(`{"host": "10.0.0.2"}`))
		}, http.StatusCreated},
		{"DeleteInventoryNode", false, func() *test.Request {
			return server.Client().Delete(versioned("edge", "/nodes/edge01"))
		}, http.StatusOK},
		{"DeleteInventory", false, func() *test.Request {
			return server.Client().Delete(versioned("edge", ""))
		}, http.StatusNoContent},
		{"TestNewInventoryNode", false, func() *test.Request {
			path, _ := inventory("weather")
			return server.Client().Post(path+"/node-tests?namespace=weather", web02)
		}, http.StatusOK},
		{"AddInventoryNode", false, func() *test.Request {
			return server.Client().Post(versioned("weather", "/nodes"), web02)
		}, http.StatusCreated},
		{"TrustInventoryNodeHostKeys", false, func() *test.Request {
			return server.Client().Post("/api/v1/node-host-keys?namespace=weather", trust)
		}, http.StatusOK},
		{"TestInventoryNodeConnections", true, func() *test.Request {
			return server.Client().Post("/api/v1/node-connection-tests?namespace=weather",
				apigen.InventoryNodeConnectionTestRequest{Nodes: &[]string{"web01"}})
		}, http.StatusOK},
	} {
		if !tc.operatorMay {
			tc.send().WithBearerToken(operator).ExpectStatus(http.StatusForbidden).Send(t)
		}
		token := developer
		if tc.operatorMay {
			token = operator
		}
		tc.send().WithBearerToken(token).ExpectStatus(tc.want).Send(t)
	}
}
