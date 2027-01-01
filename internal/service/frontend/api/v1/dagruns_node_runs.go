// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/noderuns"
	"github.com/dagucloud/dagu/v3/internal/pagination"
)

// Node runs are read from the records a step with nodes keeps beside its log
// files, never from the run status, so a step over many nodes costs a reader
// one file per step.

// GetDAGRunNodeRuns implements api.StrictServerInterface.
func (a *API) GetDAGRunNodeRuns(ctx context.Context, request api.GetDAGRunNodeRunsRequestObject) (api.GetDAGRunNodeRunsResponseObject, error) {
	dagStatus, err := a.dagRunMgr.GetSavedStatus(ctx, ir.NewDAGRunRef(request.Name, request.DagRunId))
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return api.GetDAGRunNodeRuns404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("dag-run ID %s not found for DAG %s", request.DagRunId, request.Name),
			}, nil
		}
		return nil, err
	}
	if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(dagStatus)); err != nil {
		return nil, err
	}
	params := request.Params
	filter := nodeRunFilter{
		step:       valueOf(params.Step),
		node:       valueOf(params.Node),
		search:     valueOf(params.Q),
		failedOnly: valueOf(params.FailedOnly),
	}
	list, err := listNodeRuns(dagStatus, filter, pagination.NewPaginator(valueOf(params.Page), valueOf(params.PerPage)))
	if err != nil {
		return nil, err
	}
	return api.GetDAGRunNodeRuns200JSONResponse(list), nil
}

// GetSubDAGRunNodeRuns implements api.StrictServerInterface.
func (a *API) GetSubDAGRunNodeRuns(ctx context.Context, request api.GetSubDAGRunNodeRunsRequestObject) (api.GetSubDAGRunNodeRunsResponseObject, error) {
	dagStatus, err := a.getReferencedDAGRunStatus(ctx, ir.NewDAGRunRef(request.Name, request.DagRunId), request.SubDAGRunId, "")
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return api.GetSubDAGRunNodeRuns404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name),
			}, nil
		}
		return nil, err
	}
	if err := a.requireDAGRunStatusVisible(ctx, dagStatus); err != nil {
		return nil, err
	}
	params := request.Params
	filter := nodeRunFilter{
		step:       valueOf(params.Step),
		node:       valueOf(params.Node),
		search:     valueOf(params.Q),
		failedOnly: valueOf(params.FailedOnly),
	}
	list, err := listNodeRuns(dagStatus, filter, pagination.NewPaginator(valueOf(params.Page), valueOf(params.PerPage)))
	if err != nil {
		return nil, err
	}
	return api.GetSubDAGRunNodeRuns200JSONResponse(list), nil
}

// nodeRunFilter selects the node runs of a list. An empty field selects all.
type nodeRunFilter struct {
	// step is the exact name of the step of the runs.
	step string
	// node is the exact name of the node.
	node string
	// search is a part of the name of the node, in any case.
	search string
	// failedOnly keeps the nodes with a failed, aborted, or rejected run.
	failedOnly bool
}

// listNodeRuns returns one page of the node runs that filter selects, one row
// per node. The counts of a step cover all its nodes, on any page.
func listNodeRuns(dagStatus *ir.DAGRunStatus, filter nodeRunFilter, pg pagination.Paginator) (api.NodeRunList, error) {
	steps := []api.NodeRunStep{}
	rows := map[string]*api.NodeRunRow{}
	search := strings.ToLower(strings.TrimSpace(filter.search))
	for _, node := range dagStatus.NodesInRunOrder() {
		if filter.step != "" && node.Step.Name != filter.step {
			continue
		}
		records, err := readNodeRuns(node)
		if err != nil {
			return api.NodeRunList{}, err
		}
		if records == nil {
			continue
		}
		steps = append(steps, api.NodeRunStep{Name: node.Step.Name, Counts: toNodeRunCounts(ir.CountNodeRuns(records.Runs))})
		for _, run := range records.Runs {
			if filter.node != "" && run.Node != filter.node {
				continue
			}
			if !strings.Contains(strings.ToLower(run.Node), search) {
				continue
			}
			row, ok := rows[run.Node]
			if !ok {
				row = &api.NodeRunRow{Node: run.Node, Runs: []api.NodeRun{}}
				rows[run.Node] = row
			}
			row.Runs = append(row.Runs, toNodeRun(node.Step.Name, run))
		}
	}

	items := make([]api.NodeRunRow, 0, len(rows))
	for _, row := range rows {
		if !filter.failedOnly || nodeRunRowRank(*row) == nodeRunRankFailed {
			items = append(items, *row)
		}
	}
	slices.SortFunc(items, func(x, y api.NodeRunRow) int {
		if rx, ry := nodeRunRowRank(x), nodeRunRowRank(y); rx != ry {
			return rx - ry
		}
		return strings.Compare(x.Node, y.Node)
	})
	page := pageOf(items, pg)
	return api.NodeRunList{
		Steps:      steps,
		Items:      page,
		Pagination: toPagination(pagination.NewPaginatedResult(page, len(items), pg)),
	}, nil
}

// readNodeRuns reads the records of a step with nodes, or returns nil for
// another step and for a step that recorded none. A node still recorded as
// running in a step that ended has the status endedNodeRunStatus gives.
func readNodeRuns(node *ir.Node) (*ir.NodeRuns, error) {
	dir := nodeRunsDir(node)
	if dir == "" {
		return nil, nil
	}
	records, err := noderuns.Read(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read the node runs of step %q: %w", node.Step.Name, err)
	}
	if status := endedNodeRunStatus(node); status != "" {
		for i, run := range records.Runs {
			if run.Status == ir.NodeRunRunning {
				records.Runs[i].Status = status
			}
		}
	}
	return &records, nil
}

// toNodeWithRuns converts a node with the counts of its node runs.
func toNodeWithRuns(node *ir.Node) api.Node {
	result := toNode(node)
	result.NodeRuns = nodeRunCounts(node)
	return result
}

// nodeRunCounts reads the counts of the node runs of a step with nodes, or
// returns nil for another step and for a step whose counts cannot be read.
// It counts the nodes as readNodeRuns returns them.
func nodeRunCounts(node *ir.Node) *api.NodeRunCounts {
	dir := nodeRunsDir(node)
	if dir == "" {
		return nil
	}
	counts, err := noderuns.ReadCounts(dir)
	if err != nil {
		return nil
	}
	if status := endedNodeRunStatus(node); status != "" {
		if status == ir.NodeRunAborted {
			counts.Aborted += counts.Running
		} else {
			counts.Failed += counts.Running
		}
		counts.Running = 0
	}
	result := toNodeRunCounts(counts)
	return &result
}

// endedNodeRunStatus returns the status of a node still recorded as running
// in a step that ended, or "" while the step runs. A step records its nodes
// once more as it ends, so such a node ran when its run stopped without that
// write, as when the process died. It ended as the step did: aborted with an
// aborted step and failed otherwise.
func endedNodeRunStatus(step *ir.Node) ir.NodeRunStatus {
	switch step.Status {
	case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeWaiting, ir.NodeOnHold:
		return ""
	case ir.NodeAborted:
		return ir.NodeRunAborted
	case ir.NodeFailed, ir.NodeSucceeded, ir.NodeSkipped, ir.NodePartiallySucceeded, ir.NodeRejected:
		return ir.NodeRunFailed
	default:
		return ir.NodeRunFailed
	}
}

// nodeRunsDir returns the directory of a step's node run records, or "" for
// a step without nodes or without a log file.
func nodeRunsDir(node *ir.Node) string {
	if node == nil || node.Step.Nodes == nil {
		return ""
	}
	return noderuns.Dir(node.Stdout, node.Step.Name)
}

// Ranks of the rows of node runs: rows with a failed run come first, then
// rows with a run in progress, then the rest.
const (
	nodeRunRankFailed = iota
	nodeRunRankActive
	nodeRunRankOther
)

func nodeRunRowRank(row api.NodeRunRow) int {
	rank := nodeRunRankOther
	for _, run := range row.Runs {
		switch run.Status {
		case api.NodeRunStatusFailed, api.NodeRunStatusAborted, api.NodeRunStatusRejected:
			return nodeRunRankFailed
		case api.NodeRunStatusRunning, api.NodeRunStatusWaiting:
			rank = nodeRunRankActive
		case api.NodeRunStatusNotStarted, api.NodeRunStatusSucceeded,
			api.NodeRunStatusPartiallySucceeded, api.NodeRunStatusDisabled,
			api.NodeRunStatusRemoved:
		}
	}
	return rank
}

func toNodeRun(step string, run ir.NodeRun) api.NodeRun {
	result := api.NodeRun{
		Step:       step,
		Status:     api.NodeRunStatus(run.Status),
		DagName:    ptrOf(run.DAGName),
		DagRunId:   ptrOf(run.DAGRunID),
		StartedAt:  ptrOf(run.StartedAt),
		FinishedAt: ptrOf(run.FinishedAt),
		FailedStep: ptrOf(run.FailedStep),
	}
	if run.Steps != nil {
		result.Steps = &api.StepProgress{Done: run.Steps.Done, Total: run.Steps.Total}
	}
	return result
}

func toNodeRunCounts(counts ir.NodeRunCounts) api.NodeRunCounts {
	return api.NodeRunCounts{
		Total:      counts.Total,
		NotStarted: counts.NotStarted,
		Running:    counts.Running,
		Waiting:    counts.Waiting,
		Succeeded:  counts.Succeeded,
		Failed:     counts.Failed,
		Aborted:    counts.Aborted,
		Disabled:   counts.Disabled,
		Removed:    counts.Removed,
	}
}
