// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"testing"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/inventory"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/require"
)

// A preview matches the nodes of each step as a run would, and evaluates
// nothing that only a run may evaluate.
func TestPreviewNodeTargets(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	server.Client().Post("/api/v1/inventory-imports", []map[string]any{{
		"name": "fleet",
		"nodes": []map[string]any{
			{"name": "jump", "host": "10.0.1.1"},
			{"name": "web01", "host": "10.0.1.11", "labels": []string{"web", "rack=1"}, "bastion": "jump"},
			{"name": "web02", "host": "10.0.1.12", "labels": []string{"web", "rack=2"}, "disabled": true},
			{"name": "db01", "host": "10.0.1.21", "labels": []string{"db"}},
		},
	}}).ExpectStatus(http.StatusOK).Send(t)
	workers, err := store.NewWorkerNodeStore(server.Backend.Collection(persis.CollectionWorkerNodes), nil)
	require.NoError(t, err)
	require.NoError(t, workers.Record(server.Context, inventory.WorkerNode{
		Name: "tokyo-gw", Host: "gw.tokyo", Labels: ir.NewLabels([]string{"web"}),
	}))

	preview := func(t *testing.T, name, spec, params string) []api.NodeTargetPreview {
		t.Helper()
		server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
			ExpectStatus(http.StatusCreated).Send(t)
		var rows api.PreviewNodeTargets200JSONResponse
		server.Client().Post("/api/v1/dags/"+name+"/node-preview", api.PreviewNodeTargetsJSONRequestBody{Params: &params}).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &rows)
		return rows
	}
	matched := func(step string, nodes ...api.NodeTargetMatch) api.NodeTargetPreview {
		return api.NodeTargetPreview{Step: step, Nodes: nodes}
	}
	deferred := func(step string) api.NodeTargetPreview {
		return api.NodeTargetPreview{Step: step, Deferred: new(true), Nodes: []api.NodeTargetMatch{}}
	}
	failed := func(step, reason string) api.NodeTargetPreview {
		return api.NodeTargetPreview{Step: step, Error: &reason, Nodes: []api.NodeTargetMatch{}}
	}
	web := []api.NodeTargetMatch{
		{Name: "tokyo-gw", Offline: new(true)}, {Name: "web01"}, {Name: "web02", Disabled: new(true)},
	}

	t.Run("each step", func(t *testing.T) {
		t.Parallel()
		rows := preview(t, "every-step", `
consts:
  - tier: db
params:
  - name: role
    default: db
  - name: rack
    type: integer
    default: 2
  - name: computed
    eval: "`+"`echo web`"+`"
steps:
  - name: local
    run: whoami
  - name: param
    run: whoami
    nodes: ${params.role}
  - name: const
    run: whoami
    nodes: ${consts.tier}
  - name: integer
    run: whoami
    nodes: rack=${params.rack}
  - name: names
    run: whoami
    nodes: {names: [WEB01]}
  - name: unknown name
    run: whoami
    nodes: {names: [web01, web99]}
  - name: no match
    run: whoami
    nodes: cache
  - name: glob beside a reference
    run: whoami
    nodes: rack=${params.rack}*
  - name: computed param
    run: whoami
    nodes: ${params.computed}
  - name: run value
    run: whoami
    nodes: ${ROLE}
  - name: child
    action: dag.run
    with: {dag: other}
  - name: regions
    foreach:
      items: [eu]
      steps:
        - name: in a body
          action: dag.run
          with: {dag: other}
          nodes: db
handler_on:
  exit:
    run: whoami
    nodes: db
`, `[{"role":"web"},{"rack":"01"}]`)
		require.Equal(t, []api.NodeTargetPreview{
			matched("param", web...),
			matched("const", api.NodeTargetMatch{Name: "db01"}),
			matched("integer", api.NodeTargetMatch{Name: "web01"}),
			matched("names", api.NodeTargetMatch{Name: "web01"}),
			failed("unknown name", `failed to match nodes "web01,web99": unknown node "web99"`),
			failed("no match", "selector matched no nodes: cache"),
			failed("glob beside a reference", `nodes selector "${params.rack}*" resolved to "1*": not a label value`),
			deferred("computed param"),
			deferred("run value"),
			deferred("child"),
			matched("regions / in a body", api.NodeTargetMatch{Name: "db01"}),
			matched("onExit", api.NodeTargetMatch{Name: "db01"}),
		}, rows)
	})

	// The run dialog previews while a required param is still empty.
	t.Run("incomplete params", func(t *testing.T) {
		t.Parallel()
		rows := preview(t, "incomplete", `
params:
  - name: role
    required: true
steps:
  - name: param
    run: whoami
    nodes: ${params.role}
  - name: literal
    run: whoami
    nodes: db
`, "")
		require.Equal(t, []api.NodeTargetPreview{
			deferred("param"),
			matched("literal", api.NodeTargetMatch{Name: "db01"}),
		}, rows)
	})
}
