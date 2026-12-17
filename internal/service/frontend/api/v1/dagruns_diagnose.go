// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

const (
	// diagnosisMaxChildReads lets one walk read every child of a parallel
	// step at its item limit.
	diagnosisMaxChildReads = 1000
	// diagnosisMaxEntries bounds each list of a diagnosis.
	diagnosisMaxEntries = 20
)

// DAGRunDiagnosis reports where a DAG-run tree ended without success.
type DAGRunDiagnosis struct {
	// Root is the diagnosed root run, with the ID that latest resolved to.
	Root ir.DAGRunRef
	// RootStatus is the status of the root run.
	RootStatus ir.Status
	// Failures are the steps that failed or were rejected and whose child
	// runs do not account for it, and the runs that failed outside their
	// steps.
	Failures []DiagnosisFinding
	// Aborts are the steps that a stop or timeout ended while they ran and
	// whose child runs do not account for it, and the runs aborted outside
	// their steps.
	Aborts []DiagnosisFinding
	// Gaps are the child runs of walked steps whose status could not be read
	// or is not visible to the caller.
	Gaps []DiagnosisGap
	// Truncated reports that the walk stopped at a limit, so the lists can
	// be incomplete.
	Truncated bool
}

// DiagnosisFinding is the step, or the run, at which a branch of a DAG-run
// tree ended without success.
type DiagnosisFinding struct {
	// Path leads from a step of the root run down to the finding, which is
	// its last hop.
	Path []DiagnosisHop
	// StatusLabel is the status of the finding's step, or of its run when
	// the last hop names no step.
	StatusLabel string
	// Error is the error recorded on that step or run.
	Error string
}

// DiagnosisGap is a child run that diagnosis could not read.
type DiagnosisGap struct {
	// Path leads from a step of the root run down to the step that
	// references the child.
	Path []DiagnosisHop
	// SubRunID is the child's run ID, addressed under the root run.
	SubRunID string
}

// DiagnosisHop is a run on a diagnosis path and the step in it that the
// path goes through.
type DiagnosisHop struct {
	// Run is the run. The first hop of a path is the root run, and every
	// later hop is a child run under it.
	Run ir.DAGRunRef
	// Step is empty when the path ends at the run itself.
	Step string
}

// DiagnoseDAGRun reports where the DAG-run tree of a root run ended without
// success: the root run as GetDAGRunDetailsWithOutputsData resolves it, and
// the child runs under its failed, rejected, and aborted steps. A walk that
// reaches a limit returns what it found with Truncated set.
func (a *API) DiagnoseDAGRun(ctx context.Context, name, dagRunID string) (DAGRunDiagnosis, error) {
	readCtx, cancel := context.WithTimeout(ctx, dagRunReadTimeout)
	defer cancel()

	_, root, err := a.loadRootDAGRunDetailsAttemptAndStatus(readCtx, name, dagRunID)
	if err != nil {
		return DAGRunDiagnosis{}, err
	}
	walk := diagnosisWalk{
		api:  a,
		root: root.DAGRun(),
		seen: map[string]bool{},
		result: DAGRunDiagnosis{
			Root:       root.DAGRun(),
			RootStatus: root.Status,
		},
	}
	walk.visit(readCtx, root, nil)
	if err := ctx.Err(); err != nil {
		return DAGRunDiagnosis{}, err
	}
	return walk.result, nil
}

type diagnosisWalk struct {
	api    *API
	root   ir.DAGRunRef
	seen   map[string]bool
	reads  int
	done   bool
	result DAGRunDiagnosis
}

// visit records where run, reached through path, ended without success. It
// reports whether it recorded anything, or stopped at a limit and so cannot
// tell.
func (w *diagnosisWalk) visit(ctx context.Context, run *ir.DAGRunStatus, path []DiagnosisHop) bool {
	recorded := false
	for _, node := range run.NodesInRunOrder() {
		if w.done {
			return true
		}
		if !ranUnsuccessfully(node) {
			continue
		}
		recorded = true
		stepPath := append(slices.Clip(path), DiagnosisHop{Run: run.DAGRun(), Step: node.Step.Name})
		if !w.visitChildren(ctx, node, stepPath) {
			w.record(stepPath, node.Status == ir.NodeAborted, node.Status.String(), node.Error)
		}
	}
	if recorded || w.done {
		return true
	}
	switch run.Status {
	case ir.Failed, ir.Rejected, ir.Aborted:
		w.record(append(slices.Clip(path), DiagnosisHop{Run: run.DAGRun()}),
			run.Status == ir.Aborted, run.Status.String(), run.Error)
		return true
	default:
		return false
	}
}

// visitChildren walks the unsuccessful child runs of step and reports
// whether they account for how it ended.
func (w *diagnosisWalk) visitChildren(ctx context.Context, step *ir.Node, path []DiagnosisHop) bool {
	// A dag.enqueue step ends once its child is queued, before the child
	// runs.
	if step.Step.ExecutorConfig.Type == ir.ExecutorTypeDAGEnqueue {
		return false
	}
	accounted := false
	for _, ref := range step.SubRuns {
		// Parallel items with the same params share one child run ID.
		if w.seen[ref.DAGRunID] {
			continue
		}
		if w.reads == diagnosisMaxChildReads || ctx.Err() != nil {
			w.stop()
			return true
		}
		w.seen[ref.DAGRunID] = true
		w.reads++
		_, child, err := w.api.getReferencedDAGRunStatusWithRef(ctx, w.root, ref.DAGRunID, ref.DAGName)
		if err == nil {
			err = w.api.requireDAGRunStatusVisible(ctx, child)
		}
		switch {
		case ctx.Err() != nil:
			w.stop()
			return true
		case err != nil:
			w.gap(path, ref.DAGRunID)
		case !child.Status.IsSuccess():
			accounted = w.visit(ctx, child, path) || accounted
		}
		if w.done {
			return true
		}
	}
	return accounted
}

func (w *diagnosisWalk) record(path []DiagnosisHop, aborted bool, statusLabel, errorText string) {
	list := &w.result.Failures
	if aborted {
		list = &w.result.Aborts
	}
	if len(*list) == diagnosisMaxEntries {
		w.stop()
		return
	}
	*list = append(*list, DiagnosisFinding{Path: path, StatusLabel: statusLabel, Error: errorText})
}

func (w *diagnosisWalk) gap(path []DiagnosisHop, subRunID string) {
	if len(w.result.Gaps) == diagnosisMaxEntries {
		w.stop()
		return
	}
	w.result.Gaps = append(w.result.Gaps, DiagnosisGap{Path: path, SubRunID: subRunID})
}

func (w *diagnosisWalk) stop() {
	w.done = true
	w.result.Truncated = true
}

// ranUnsuccessfully reports whether node failed, was rejected, or was
// aborted while it ran. A step aborted because a step it depends on did not
// succeed never ran, and the walk reaches that step's cause on its own.
func ranUnsuccessfully(node *ir.Node) bool {
	if node == nil {
		return false
	}
	switch node.Status {
	case ir.NodeFailed, ir.NodeRejected:
		return true
	case ir.NodeAborted:
		switch node.Error {
		case runtime.ErrUpstreamFailed.Error(), runtime.ErrUpstreamAborted.Error(), runtime.ErrUpstreamRejected.Error():
			return false
		}
		return true
	default:
		return false
	}
}
