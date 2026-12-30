// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/inventory"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
)

// PreviewNodeTargets reads one inventory snapshot. Only names and availability
// leave the server. A preview never binds a node or evaluates a command.
func (a *API) PreviewNodeTargets(ctx context.Context, request api.PreviewNodeTargetsRequestObject) (api.PreviewNodeTargetsResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, ErrInvalidRequestBody
	}
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("DAG %s not found", request.FileName)}
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}
	if a.inventoryStore == nil {
		return nil, inventoryStoreUnavailable()
	}
	nodes, err := a.inventoryStore.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	workers, _, err := a.listWorkerNodes(ctx, nodes)
	if err != nil {
		return nil, err
	}
	offline := make(map[string]bool, len(workers))
	nodes = slices.Clone(nodes)
	for _, w := range workers {
		offline[w.Name] = !w.Online
		nodes = append(nodes, inventory.ResolvedNode{Name: w.Name, Labels: w.Labels})
	}
	slices.SortFunc(nodes, func(a, b inventory.ResolvedNode) int { return strings.Compare(a.Name, b.Name) })
	result := api.PreviewNodeTargets200JSONResponse{}
	dag.WalkSteps(func(step *ir.Step, parents []*ir.Step) {
		if step.Nodes == nil && step.SubDAG == nil {
			return
		}
		var path []string
		for _, parent := range parents {
			path = append(path, parent.Name)
		}
		row := previewMatches(step.Nodes, valueOf(request.Body.Params), nodes, offline)
		row.Step = strings.Join(append(path, step.Name), " / ")
		result = append(result, row)
	})
	return result, nil
}

var previewParam = regexp.MustCompile(`\$\{params\.[a-zA-Z0-9_]+\}`)

func previewMatches(targets *ir.NodeTargets, params map[string]string, nodes []inventory.ResolvedNode, offline map[string]bool) api.NodeTargetPreview {
	row := api.NodeTargetPreview{Nodes: []api.NodeTargetMatch{}}
	if targets == nil {
		// A child DAG has its own parameters and inventory selectors.
		row.Deferred = new(true)
		return row
	}
	// Only substitute literal scalar values. Never let a parameter add
	// a term, negate a selector or introduce a wildcard.
	selector := previewParam.ReplaceAllStringFunc(targets.Selector, func(ref string) string {
		value := params[ref[len("${params."):len(ref)-1]]
		if !ir.ValidLabelValuePattern.MatchString(value) || len(value) > ir.MaxLabelValueLength {
			return ref
		}
		return value
	})
	filters, err := inventory.ParseSelector(selector)
	if err != nil {
		row.Deferred = new(true)
		return row
	}
	nodes = inventory.Select(nodes, filters)
	for _, node := range nodes {
		row.Nodes = append(row.Nodes, api.NodeTargetMatch{
			Name:     node.Name,
			Disabled: ptrOf(node.Disabled),
			Offline:  ptrOf(offline[node.Name]),
		})
	}
	return row
}
