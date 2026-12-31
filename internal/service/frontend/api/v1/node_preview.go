// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/inventory"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// PreviewNodeTargets implements api.StrictServerInterface. It matches the
// nodes of each step as a run would, and starts nothing. Of a node, only its
// name and availability leave the server.
func (a *API) PreviewNodeTargets(ctx context.Context, request api.PreviewNodeTargetsRequestObject) (api.PreviewNodeTargetsResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, ErrInvalidRequestBody
	}
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true, WithoutSchemaFetch: true})
	if err != nil {
		return nil, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("DAG %s not found", request.FileName)}
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}
	nodes, err := a.readPreviewNodes(ctx)
	if err != nil {
		return nil, err
	}
	values := a.resolvePreviewValues(ctx, dag, valueOf(request.Body.Params))

	rows := api.PreviewNodeTargets200JSONResponse{}
	dag.WalkSteps(func(step *ir.Step, foreach []*ir.Step) {
		if step.Nodes == nil && step.SubDAG == nil {
			return
		}
		names := make([]string, 0, len(foreach)+1)
		for _, parent := range foreach {
			names = append(names, parent.Name)
		}
		row := api.NodeTargetPreview{
			Step:  strings.Join(append(names, step.Name), " / "),
			Nodes: []api.NodeTargetMatch{},
		}
		// A step without nodes starts a child DAG, which has targets of its own.
		if step.Nodes == nil || !values.settle(step.Nodes.Selector) {
			row.Deferred = new(true)
		} else if matched, _, err := runtime.SelectNodes(ctx, nodes, step.Nodes, values.resolver); err != nil {
			row.Error = new(err.Error())
		} else {
			for _, node := range matched {
				row.Nodes = append(row.Nodes, api.NodeTargetMatch{
					Name:     node.Name,
					Disabled: ptrOf(node.Disabled),
					Offline:  ptrOf(nodes.offline[node.Name]),
				})
			}
		}
		rows = append(rows, row)
	})
	return rows, nil
}

// nodeSnapshot lists the nodes that one read of the inventories and the
// worker nodes found, in name order.
type nodeSnapshot []inventory.ResolvedNode

func (s nodeSnapshot) Nodes(context.Context) ([]inventory.ResolvedNode, error) { return s, nil }

// previewNodes finds nodes in a snapshot, so every step of a preview matches
// the same nodes.
type previewNodes struct {
	inventory.NamespaceNodes
	// offline has the names of the worker nodes that are offline.
	offline map[string]bool
}

func (a *API) readPreviewNodes(ctx context.Context) (previewNodes, error) {
	if a.inventoryStore == nil {
		return previewNodes{}, inventoryStoreUnavailable()
	}
	listed, err := a.inventoryStore.Nodes(ctx)
	if err != nil {
		return previewNodes{}, fmt.Errorf("failed to read inventory nodes: %w", err)
	}
	workers, _, err := a.listWorkerNodes(ctx, listed)
	if err != nil {
		return previewNodes{}, err
	}
	nodes := slices.Clone(listed)
	offline := make(map[string]bool)
	for _, worker := range workers {
		nodes = append(nodes, inventory.ResolvedNode{Name: worker.Name, Kind: inventory.NodeKindWorker, Labels: worker.Labels})
		if !worker.Online {
			offline[worker.Name] = true
		}
	}
	slices.SortFunc(nodes, func(a, b inventory.ResolvedNode) int { return strings.Compare(a.Name, b.Name) })
	return previewNodes{NamespaceNodes: inventory.NewNamespaceNodes(nodeSnapshot(nodes), nil), offline: offline}, nil
}

// previewValues holds the values that a selector can read before a run
// starts: the constants, and the params that need no eval.
type previewValues struct {
	resolver cmnvalue.Resolver
	// paramsKnown is false while the params are incomplete or invalid.
	paramsKnown bool
	// computed names the params whose eval waits for the run.
	computed []string
}

// resolvePreviewValues resolves params as a start of dag would, but runs no
// eval. It resolves them only for a selector that reads one, since that can
// fetch a params schema.
func (a *API) resolvePreviewValues(ctx context.Context, dag *ir.DAG, params string) previewValues {
	readsParams := false
	dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
		if step.Nodes != nil && cmnvalue.HasReferenceToNamespace(step.Nodes.Selector, "params") {
			readsParams = true
		}
	})

	var values previewValues
	scope := cmnvalue.RuntimeScope{Consts: dag.Consts}
	if readsParams {
		started, err := spec.ReloadRuntimeSnapshot(ctx, dag, params, spec.ResolveRuntimeParamsOptions{
			BaseConfig: a.config.Paths.BaseConfig,
		}, spec.DeferAllParamEvals(), spec.SkipSkillRead())
		// The run dialog previews while a required param is still empty.
		if err == nil {
			scope.Params, scope.ParamsJSON = started.ParamValues(), started.ParamsJSON
			values.paramsKnown = true
			values.computed = started.DeferredParams
		}
	}
	values.resolver = cmnvalue.NewResolver(cmnvalue.StaticScope{}, scope)
	return values
}

// settle reports whether v holds every value that selector reads.
func (v previewValues) settle(selector string) bool {
	if cmnvalue.HasReferenceBesides(selector, "consts", "params") {
		return false
	}
	if !v.paramsKnown {
		return !cmnvalue.HasReferenceToNamespace(selector, "params")
	}
	return !slices.ContainsFunc(cmnvalue.ParamReferenceNames(selector), func(name string) bool {
		return slices.Contains(v.computed, name)
	})
}
