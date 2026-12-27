// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/collections"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSettableOutputsAPI returns an API with the ended run "run-1" of a DAG, and
// with its child run "child-1" of the same DAG. change edits the node of the first step.
func newSettableOutputsAPI(t *testing.T, yaml string, change func(*ir.Node)) *API {
	t.Helper()
	ctx := t.Context()
	dag, err := spec.LoadYAML(ctx, []byte(yaml), spec.WithName("demo"))
	require.NoError(t, err)
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef(dag.Name, "run-1")
	for _, runID := range []string{"run-1", "child-1"} {
		opts := persis.DAGRunCreateAttemptOptions{}
		if runID != root.ID {
			opts.RootDAGRun = root
		}
		attempt, err := repository.CreateAttempt(ctx, dag, time.Now().UTC(), runID, opts)
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		status := ir.InitialStatus(dag)
		status.DAGRunID, status.AttemptID, status.Status, status.Root = runID, attempt.ID(), ir.Failed, root
		status.Nodes[0].Status = ir.NodeFailed
		change(status.Nodes[0])
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
	}
	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	return &API{dagRunRepository: repository, dagRunMgr: runtimepkg.NewManager(repository, nil, cfg), config: cfg}
}

func getSettableOutputs(t *testing.T, a *API, step string) []openapiv1.StepSettableOutput {
	t.Helper()
	resp, err := a.GetDAGRunStepSettableOutputs(t.Context(), openapiv1.GetDAGRunStepSettableOutputsRequestObject{
		Name: "demo", DagRunId: "run-1", StepName: step,
	})
	require.NoError(t, err)
	body, ok := resp.(openapiv1.GetDAGRunStepSettableOutputs200JSONResponse)
	require.True(t, ok, "got %T", resp)
	return body.Outputs
}

// A step without a contract publishes any name, so the names come from the
// references of the other steps, wherever the definition holds them.
func TestSettableOutputsOfStepWithoutContract(t *testing.T) {
	t.Parallel()
	a := newSettableOutputsAPI(t, `
outputs:
  link: ${upload.outputs.url}
steps:
  - id: upload
    action: dag.run
    with:
      dag: upload-child
  - name: notify
    env:
      URL: ${steps.upload.outputs.url}
    run: echo "$URL" ${steps.upload.outputs.size}
`, func(*ir.Node) {})
	want := []openapiv1.StepSettableOutput{
		{Name: "size", ReadBy: []string{"notify"}},
		{Name: "url", ReadBy: []string{"notify"}, WorkflowOutput: true},
	}

	assert.Equal(t, want, getSettableOutputs(t, a, "upload"))
	assert.Empty(t, getSettableOutputs(t, a, "notify"))

	resp, err := a.GetSubDAGRunStepSettableOutputs(t.Context(), openapiv1.GetSubDAGRunStepSettableOutputsRequestObject{
		Name: "demo", DagRunId: "run-1", SubDAGRunId: "child-1", StepName: "upload",
	})
	require.NoError(t, err)
	assert.Equal(t, openapiv1.GetSubDAGRunStepSettableOutputs200JSONResponse{Outputs: want}, resp)
}

// A stored value is shown only as it is stored: a masked one tells that it exists.
func TestSettableOutputsOfDeclaredStep(t *testing.T) {
	t.Parallel()
	a := newSettableOutputsAPI(t, `
steps:
  - id: upload
    run: exit 1
    output: RECEIPT
    outputs:
      - name: meta
        type: json
      - name: token
      - name: url
  - name: notify
    run: echo ${RECEIPT} ${steps.upload.outputs.token} ${steps.upload.outputs.typo}
`, func(node *ir.Node) {
		node.StepOutputsValue = new(`{"meta":"{\"n\":1}","token":"id-*******"}`)
		node.MaskedOutputs = &ir.MaskedOutputs{Published: []string{"token"}}
		node.OutputVariables = &collections.SyncMap{}
		node.OutputVariables.Store("RECEIPT", "RECEIPT=r-1")
	})

	assert.Equal(t, []openapiv1.StepSettableOutput{
		{Name: "RECEIPT", Stored: true, Value: new("r-1"), ReadBy: []string{"notify"}},
		{Name: "meta", Json: true, Stored: true, Value: new(`{"n":1}`), ReadBy: []string{}},
		{Name: "token", Stored: true, ReadBy: []string{"notify"}},
		{Name: "url", ReadBy: []string{}},
	}, getSettableOutputs(t, a, "upload"))
}

// A run of an earlier version can hold only the captured payload, which
// ${<id>.outputs.<name>} reads. Setting one value must not hide the others.
func TestSettableOutputsOfCapturedPayload(t *testing.T) {
	t.Parallel()
	a := newSettableOutputsAPI(t, `
steps:
  - id: upload
    action: dag.run
    with:
      dag: upload-child
  - name: notify
    depends: [upload]
    run: echo ${upload.outputs.size} ${upload.outputs.url}
`, func(node *ir.Node) {
		node.OutputsValue = new(`{"size":7,"url":"old"}`)
	})
	want := func(url string) []openapiv1.StepSettableOutput {
		return []openapiv1.StepSettableOutput{
			{Name: "size", Stored: true, Value: new("7"), ReadBy: []string{"notify"}},
			{Name: "url", Stored: true, Value: new(url), ReadBy: []string{"notify"}},
		}
	}
	require.Equal(t, want("old"), getSettableOutputs(t, a, "upload"))

	resp, err := a.UpdateDAGRunStepStatus(t.Context(), openapiv1.UpdateDAGRunStepStatusRequestObject{
		Name: "demo", DagRunId: "run-1", StepName: "upload",
		Body: &openapiv1.UpdateStepStatusRequest{
			Status:  openapiv1.NodeStatusSuccess,
			Outputs: &map[string]string{"url": "new"},
		},
	})
	require.NoError(t, err)
	require.IsType(t, &openapiv1.UpdateDAGRunStepStatus200Response{}, resp)
	assert.Equal(t, want("new"), getSettableOutputs(t, a, "upload"))
}
