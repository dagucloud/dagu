// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/inventory"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/require"
)

// fixedNodes is an inventory that holds the given nodes.
type fixedNodes []inventory.ResolvedNode

func (n fixedNodes) Select(context.Context, string) ([]inventory.ResolvedNode, error) {
	return n, nil
}

func (n fixedNodes) Named(_ context.Context, names []string) ([]inventory.ResolvedNode, error) {
	return inventory.Named(n, names), nil
}

// A retry keeps the nodes the first attempt recorded, as the inventory holds
// them now (RFC 013 §Retry).
func TestRecordedNodes(t *testing.T) {
	t.Parallel()

	records := ir.NodeRuns{Runs: []ir.NodeRun{
		{Node: "web01", Status: ir.NodeRunSucceeded, DAGRunID: "run-1"},
		{Node: "web02", Status: ir.NodeRunPartiallySucceeded, DAGRunID: "run-2"},
		{Node: "web03", Status: ir.NodeRunFailed, DAGRunID: "run-3"},
		{Node: "web04", Status: ir.NodeRunNotStarted, DAGRunID: "run-4"},
		{Node: "web05", Status: ir.NodeRunAborted, DAGRunID: "run-5"},
		{Node: "WEB06", Status: ir.NodeRunDisabled},
		{Node: "WEB-GW", Status: ir.NodeRunFailed, DAGRunID: "run-8"},
	}}
	ctx := NewContext(context.Background(), &ir.DAG{Name: "deploy"}, "run", "",
		WithNodeSelector(fixedNodes{
			// web01 left, but its run succeeded; web04 left; web05 is disabled
			// now; web06, disabled before, is enabled; web07 is new; web-gw
			// is a worker node, recorded under other case.
			{Name: "web-gw", Kind: inventory.NodeKindWorker},
			{Name: "web02", Disabled: true},
			{Name: "web03"},
			{Name: "web05", Disabled: true},
			{Name: "web06"},
			{Name: "web07"},
		}))

	runs, err := recordedNodes(ctx, records)
	require.NoError(t, err)
	require.Equal(t, []executor.NodeRun{
		{Node: "web01", Reuse: true, Run: executor.RunParams{RunID: "run-1"}},
		{Node: "web02", Reuse: true, Run: executor.RunParams{RunID: "run-2"}},
		{Node: "web03", Run: executor.RunParams{RunID: "run-3"}},
		{Node: "web04", Removed: true, Run: executor.RunParams{RunID: "run-4"}},
		{Node: "web05", Disabled: true, Run: executor.RunParams{RunID: "run-5"}},
		{Node: "WEB06"},
		{Node: "web-gw", Worker: true, Run: executor.RunParams{RunID: "run-8"}},
	}, runs)
}

// A retry whose recorded nodes can neither run nor keep a result fails.
func TestRecordedNodesNoneCanRun(t *testing.T) {
	t.Parallel()

	records := ir.NodeRuns{Runs: []ir.NodeRun{
		{Node: "web01", Status: ir.NodeRunFailed, DAGRunID: "run-1"},
		{Node: "web02", Status: ir.NodeRunNotStarted, DAGRunID: "run-2"},
	}}
	ctx := NewContext(context.Background(), &ir.DAG{Name: "deploy"}, "run", "",
		WithNodeSelector(fixedNodes{{Name: "web02", Disabled: true}}))

	_, err := recordedNodes(ctx, records)
	require.ErrorContains(t, err, "none of the 2 nodes the step ran on before can run")
}

func TestNamedStepNodes(t *testing.T) {
	t.Parallel()
	nodes := fixedNodes{
		{Name: "jump"},
		{Name: "web01", Bastion: "jump"},
		{Name: "web02", Kind: inventory.NodeKindWorker},
		{Name: "web03", Disabled: true},
	}
	ctx := NewContext(t.Context(), &ir.DAG{Name: "deploy"}, "run", "", WithNodeSelector(nodes))
	targets := &ir.NodeTargets{Names: []string{"web02", "WEB01"}}
	got, err := matchStepNodes(ctx, targets)
	require.NoError(t, err)
	require.Equal(t, []inventory.ResolvedNode{nodes[1], nodes[2]}, got)
	_, err = matchStepNodes(ctx, &ir.NodeTargets{Names: []string{"web01", "typo"}})
	require.ErrorContains(t, err, "unknown node")
	_, err = matchStepNodes(ctx, &ir.NodeTargets{Names: []string{"web03"}})
	require.ErrorContains(t, err, "all matched nodes are disabled: web03")
	narrow := NewContext(t.Context(), &ir.DAG{Name: "deploy"}, "run", "", WithNodeSelector(nodes), WithTargetNodes([]string{"web02"}, nil))
	got, err = matchStepNodes(narrow, targets)
	require.NoError(t, err)
	require.Equal(t, []inventory.ResolvedNode{nodes[2]}, got)
	_, err = matchStepNodes(narrow, &ir.NodeTargets{Names: []string{"web01"}})
	require.ErrorIs(t, err, errStepNotListed)
}
