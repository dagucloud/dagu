// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec089_node_targeting_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/inventory"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/stretchr/testify/require"
)

// startWithMarkerDir runs a DAG whose child runs write child-ran into the
// project directory, given to them as the param DIR.
func startWithMarkerDir(t *testing.T, dagu *harness.Runner, file string) *harness.Result {
	t.Helper()
	return dagu.RunWithEnv(nodesEnv(t), "start", file, "--", "DIR="+filepath.ToSlash(dagu.ProjectPath(".")))
}

// fleet is the inventory the runs target: three web nodes, one disabled.
var fleet = []inventory.Node{
	{Name: "web01", Host: "10.0.1.11", Labels: []string{"web"}},
	{Name: "web02", Host: "10.0.1.12", Labels: []string{"web"}, Disabled: true},
	{Name: "web03", Host: "10.0.1.13", Labels: []string{"web"}},
}

// nodesEnv stores fleet in a new data directory and returns the environment
// that points dagu at it.
func nodesEnv(t *testing.T) []string {
	t.Helper()
	return []string{"DAGU_DATA_DIR=" + nodesDataDir(t)}
}

// nodesDataDir stores fleet in a new data directory and returns it.
func nodesDataDir(t *testing.T) string {
	t.Helper()
	return nodesDataDirWith(t, fleet)
}

// nodesDataDirWith stores nodes as one inventory in a new data directory and
// returns it. It stores through the inventory store, as the command that
// imports inventories lands separately.
func nodesDataDirWith(t *testing.T, nodes []inventory.Node) string {
	t.Helper()

	dataDir := t.TempDir()
	backend := file.NewBackend(config.PathsConfig{DataDir: dataDir})
	inventories, err := store.NewInventoryStore(
		backend.Collection(persis.CollectionInventories),
		backend.Lock(persis.CollectionInventories),
		nil,
	)
	require.NoError(t, err)
	_, err = inventories.Create(context.Background(), inventory.Inventory{Name: "fleet", Nodes: nodes})
	require.NoError(t, err)
	return dataDir
}

// nodeStatuses reads the aggregate a node step wrote and returns each node's
// status, in the aggregate's order.
func nodeStatuses(t *testing.T, dagu *harness.Runner) []string {
	t.Helper()

	data, err := os.ReadFile(dagu.ProjectPath("nodes.json"))
	require.NoError(t, err)
	var aggregate struct {
		Results []struct {
			Node   string `json:"node"`
			Status string `json:"status"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal(data, &aggregate))
	var statuses []string
	for _, result := range aggregate.Results {
		statuses = append(statuses, result.Node+"="+result.Status)
	}
	return statuses
}

func TestNodeStepRuns(t *testing.T) {
	t.Parallel()

	t.Run("fanout.yaml", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		startWithMarkerDir(t, dagu, "fanout.yaml").ExpectExitCode(0)
		require.Equal(t, []string{"web01=succeeded", "web02=disabled", "web03=succeeded"}, nodeStatuses(t, dagu))
		dagu.ExpectFileContent("child-ran", "ran")
	})
	for _, tc := range []struct {
		file string
		want []string
	}{
		{"stop_at_failure.yaml", []string{"web01=failed", "web02=disabled", "web03=not_started"}},
		{"keep_going.yaml", []string{"web01=failed", "web02=disabled", "web03=failed"}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			dagu.RunWithEnv(nodesEnv(t), "start", tc.file).ExpectNonZeroExitCode()
			require.Equal(t, tc.want, nodeStatuses(t, dagu))
		})
	}
}

// A step with names runs on those nodes alone, in name order. The bastion that
// web01 connects through runs the step only when the step names it too.
func TestNamedNodeRuns(t *testing.T) {
	t.Parallel()

	env := []string{"DAGU_DATA_DIR=" + nodesDataDirWith(t, []inventory.Node{
		{Name: "jump", Host: "10.0.1.10"},
		{Name: "web01", Host: "10.0.1.11", Connection: inventory.Connection{Bastion: "jump"}},
		{Name: "web02", Host: "10.0.1.12"},
		{Name: "web03", Host: "10.0.1.13"},
	})}
	for _, tc := range []struct {
		name  string
		flags []string
		want  []string
	}{
		{"every named node", nil, []string{"web01=succeeded", "web03=succeeded"}},
		{"narrowed by the node list", []string{"--node", "web02", "--node", "web03"}, []string{"web03=succeeded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			dagu.RunWithEnv(env, append(append([]string{"start"}, tc.flags...), "names.yaml")...).ExpectExitCode(0)
			require.Equal(t, tc.want, nodeStatuses(t, dagu))
		})
	}
}

func TestNodeStepFailsBeforeAnyNode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		file      string
		wantError string
	}{
		{"no_match.yaml", "selector matched no nodes: db"},
		{"names_unknown.yaml", `unknown node "web99"`},
		{"child_not_required.yaml", `DAG "deploy-one" does not declare node: required`},
		{"node_required_unbound.yaml", "runs only bound to a node"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := startWithMarkerDir(t, dagu, tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.wantError)
			dagu.ExpectNoFile("child-ran")
		})
	}
}
