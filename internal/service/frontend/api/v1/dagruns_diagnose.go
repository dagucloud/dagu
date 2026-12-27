// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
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
	// Failures are the steps that failed or were rejected with no failure
	// found in their child runs, and the runs that failed outside their
	// steps.
	Failures []DiagnosisFinding
	// Aborts are the steps that a stop or timeout ended while they ran with
	// no abort found in their child runs, and the runs aborted outside their
	// steps.
	Aborts []DiagnosisFinding
	// Gaps are the child runs of walked steps whose saved status could not be
	// read or is not visible to the caller. A child with no saved status never
	// started and is not a gap.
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

// visit records where run, reached through path, ended without success.
func (w *diagnosisWalk) visit(ctx context.Context, run *ir.DAGRunStatus, path []DiagnosisHop) {
	ranSteps := false
	for _, node := range run.NodesInRunOrder() {
		if w.done {
			return
		}
		if !ranUnsuccessfully(node) {
			continue
		}
		ranSteps = true
		aborted := node.Status == ir.NodeAborted
		stepPath := append(slices.Clip(path), DiagnosisHop{Run: run.DAGRun(), Step: node.Step.Name})
		// Only a finding in the step's own list accounts for the step, so a
		// step whose timeout aborted its children is still a failure.
		found := len(*w.findings(aborted))
		w.visitChildren(ctx, node, stepPath)
		if !w.done && len(*w.findings(aborted)) == found {
			w.record(stepPath, aborted, node.Status.String(), node.Error)
		}
	}
	if ranSteps || w.done {
		return
	}
	switch run.Status {
	case ir.NotStarted, ir.Queued, ir.Running, ir.Waiting, ir.Succeeded, ir.PartiallySucceeded:
		return
	case ir.Failed, ir.Rejected, ir.Aborted:
		w.record(append(slices.Clip(path), DiagnosisHop{Run: run.DAGRun()}),
			run.Status == ir.Aborted, run.Status.String(), run.Error)
	}
}

// visitChildren walks the unsuccessful child runs of step.
func (w *diagnosisWalk) visitChildren(ctx context.Context, step *ir.Node, path []DiagnosisHop) {
	// A dag.enqueue step ends once its child is queued, before the child
	// runs.
	if step.Step.ExecutorConfig.Type == ir.ExecutorTypeDAGEnqueue {
		return
	}
	// A step that a retry reset lists the child runs of an earlier attempt
	// until it starts.
	if startedAt, err := stringutil.ParseTime(step.StartedAt); err == nil && startedAt.IsZero() {
		return
	}
	for _, ref := range step.SubRuns {
		// Parallel items with the same params share one child run ID.
		if w.seen[ref.DAGRunID] {
			continue
		}
		if w.reads == diagnosisMaxChildReads || ctx.Err() != nil {
			w.stop()
			return
		}
		w.seen[ref.DAGRunID] = true
		w.reads++
		child, err := w.api.dagRunMgr.FindSubDAGRunStatus(ctx, w.root, ref.DAGRunID)
		if err == nil {
			err = w.api.requireDAGRunStatusVisible(ctx, child)
		}
		switch {
		case ctx.Err() != nil:
			w.stop()
			return
		case errors.Is(err, dagrun.ErrDAGRunIDNotFound), errors.Is(err, dagrun.ErrNoStatusData):
			// The step ended before this child started, as when a stop or
			// timeout ends a parallel step before all its items start.
		case err != nil:
			w.gap(path, ref.DAGRunID)
		case !child.Status.IsSuccess():
			w.visit(ctx, child, path)
		}
		if w.done {
			return
		}
	}
}

// findings returns the list that holds aborted findings, or failed ones.
func (w *diagnosisWalk) findings(aborted bool) *[]DiagnosisFinding {
	if aborted {
		return &w.result.Aborts
	}
	return &w.result.Failures
}

func (w *diagnosisWalk) record(path []DiagnosisHop, aborted bool, statusLabel, errorText string) {
	list := w.findings(aborted)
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
	case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeWaiting, ir.NodeOnHold,
		ir.NodeSucceeded, ir.NodeSkipped, ir.NodePartiallySucceeded:
		return false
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
