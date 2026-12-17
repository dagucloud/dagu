// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

const (
	diagnosisMaxDepth     = 12
	diagnosisMaxChildRefs = 64
	diagnosisMaxSteps     = 4096
	diagnosisMaxFindings  = 16
	diagnosisMaxAttempts  = 8
	diagnosisStderrBytes  = 4096
	diagnosisStallAge     = 30 * time.Minute
)

// DiagnoseDAGRun reads saved status directly. The ordinary run details read
// can reconcile stale worker state, which a diagnosis must leave alone.
func (a *API) DiagnoseDAGRun(ctx context.Context, name, runID string) (map[string]any, error) {
	return withDAGRunReadTimeout(ctx, dagRunReadRequestInfo{
		endpoint: "dagu_read diagnose",
		dagName:  name,
		dagRunID: runID,
	}, func(ctx context.Context) (map[string]any, error) {
		ctx = persis.WithRecentAttemptsOnly(ctx)
		var attempt dagrun.Attempt
		var err error
		if runID == "latest" {
			attempt, err = a.dagRunRepository.LatestAttempt(ctx, name, persis.DAGRunLatestAttemptOptions{ReadOnly: true})
		} else {
			attempt, err = a.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(name, runID))
		}
		if isDAGRunLookupNotFound(err) {
			return nil, dagRunLookupError(err, "dag-run %s not found for DAG %s", runID, name)
		}
		if err != nil {
			return nil, diagnosisUnavailable()
		}
		root, err := readDiagnosisStatus(ctx, attempt)
		if err != nil {
			return nil, diagnosisUnavailable()
		}
		if err := a.requireDAGRunStatusVisible(ctx, root); err != nil {
			return nil, err
		}

		reader, _ := persis.RootRunReaderFor(attempt)
		d := runDiagnosis{
			api:     a,
			reader:  reader,
			root:    root.DAGRun(),
			now:     time.Now(),
			seen:    map[string]bool{root.DAGRunID: true},
			failed:  []map[string]any{},
			aborted: []map[string]any{},
			stalls:  []map[string]any{},
			gaps:    []map[string]any{},
		}
		pending := d.visit(ctx, root, nil).pending
		return map[string]any{
			"root":           diagnosisRun(root, pending),
			"failures":       d.failed,
			"aborts":         d.aborted,
			"possibleStalls": d.stalls,
			"gaps":           d.gaps,
			"truncated":      d.truncated,
			"examined":       map[string]int{"childReferences": d.childRefs, "steps": d.steps},
			"rootAttempts":   a.diagnosisAttempts(ctx, reader, root, pending),
			"operations":     a.diagnosisOperations(ctx, attempt, root, pending),
		}, nil
	})
}

type runDiagnosis struct {
	api       *API
	reader    persis.RootRunReader
	root      ir.DAGRunRef
	now       time.Time
	seen      map[string]bool
	steps     int
	childRefs int
	truncated bool
	failed    []map[string]any
	aborted   []map[string]any
	stalls    []map[string]any
	gaps      []map[string]any
}

func diagnosisRun(run *ir.DAGRunStatus, pending *bool) map[string]any {
	info := map[string]any{
		"name":           run.Name,
		"dagRunId":       run.DAGRunID,
		"attemptId":      run.AttemptID,
		"status":         run.Status.String(),
		"triggerType":    run.TriggerType.String(),
		"autoRetryCount": run.AutoRetryCount,
		"autoRetryLimit": run.AutoRetryLimit,
	}
	setDiagnosisTimestamp(info, "startedAt", run.StartedAt)
	setDiagnosisTimestamp(info, "finishedAt", run.FinishedAt)
	if pending != nil {
		info["awaitsAutoRetry"] = *pending
	}
	return info
}

func setDiagnosisTimestamp(info map[string]any, key, value string) {
	if timestamp, err := stringutil.ParseTime(value); err == nil && !timestamp.IsZero() {
		info[key] = stringutil.FormatTime(timestamp)
	}
}

// diagnosisAutoRetry returns nil when the available steps cannot establish
// whether an unsettled failure blocks an otherwise pending auto-retry.
func diagnosisAutoRetry(run *ir.DAGRunStatus, complete, unsettled bool) *bool {
	if run.RetryDisabled || run.Status != ir.Failed || run.AutoRetryCount >= run.AutoRetryLimit || unsettled {
		return new(false)
	}
	if complete {
		return new(true)
	}
	return nil
}

func diagnosisUnavailable() error {
	return &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    "Saved DAG-run status is unavailable",
	}
}

func readDiagnosisStatus(ctx context.Context, attempt dagrun.Attempt) (*ir.DAGRunStatus, error) {
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status == nil || status.Name == "" || status.DAGRunID == "" {
		return nil, dagrun.ErrNoStatusData
	}
	return status, nil
}

type diagnosisScan struct {
	pending    *bool
	incomplete bool
}

// visit records findings and reports whether this run's failures were fully examined.
func (d *runDiagnosis) visit(ctx context.Context, run *ir.DAGRunStatus, path []map[string]any) diagnosisScan {
	if run.Status == ir.Succeeded {
		return diagnosisScan{pending: new(false)}
	}
	if run.Status == ir.Queued {
		queuedAt, _ := stringutil.ParseTime(run.QueuedAt)
		d.stall(path, run, queuedAt, "long_queued_run")
	}
	lastProgress, _ := stringutil.ParseTime(run.StartedAt)
	legacyInterruption := diagnosisLegacyInterruption(run)
	var failureRecorded, abortRecorded, unsettled, unresolvedFailure bool
	stepsComplete := true
	for node := range run.RunOrderNodes() {
		if ctx.Err() != nil || d.steps == diagnosisMaxSteps {
			d.truncated = true
			stepsComplete = false
			break
		}
		d.steps++
		if node == nil {
			continue
		}
		unsettled = unsettled || node.IsUnsettledFailure()
		var stepProgress time.Time
		if run.Status == ir.Running {
			for _, timestamp := range []string{node.StartedAt, node.FinishedAt, node.RetriedAt} {
				if parsed, err := stringutil.ParseTime(timestamp); err == nil && parsed.After(stepProgress) {
					stepProgress = parsed
				}
			}
			if stepProgress.After(lastProgress) {
				lastProgress = stepProgress
			}
		}
		// A successful step's children cannot explain a failure, so reading
		// them would only spend the child budget.
		if node.Status == ir.NodeSucceeded || (len(node.SubRuns) == 0 && node.Status != ir.NodeFailed &&
			node.Status != ir.NodeRejected && node.Status != ir.NodeAborted && node.Status != ir.NodeRunning) {
			continue
		}
		hop := map[string]any{
			"name":           run.Name,
			"dagRunId":       run.DAGRunID,
			"attemptId":      run.AttemptID,
			"status":         run.Status.String(),
			"step":           node.Step.Name,
			"stepStatus":     node.Status.String(),
			"retryCount":     node.RetryCount,
			"autoRetryCount": run.AutoRetryCount,
			"autoRetryLimit": run.AutoRetryLimit,
		}
		setDiagnosisTimestamp(hop, "lastRetriedAt", node.RetriedAt)
		if len(node.SubRunsRepeated) != 0 {
			hop["previousChildRuns"] = len(node.SubRunsRepeated)
		}
		stepPath := append(path, hop)
		if node.Status == ir.NodeFailed && (node.RunInterrupted ||
			(legacyInterruption && node.Error == run.Error && node.FinishedAt == run.FinishedAt)) {
			d.failure(stepPath, node, "run_interrupted")
			failureRecorded = true
			continue
		}
		childFailed, childUnresolved := d.visitChildren(ctx, run, node, stepPath)
		switch {
		case node.Status == ir.NodeFailed || node.Status == ir.NodeRejected:
			switch {
			case childUnresolved:
				unresolvedFailure = true
				d.failure(stepPath, node, "child_unresolved")
			case !childFailed:
				d.failure(stepPath, node, node.Status.String())
			}
			failureRecorded = true
		case node.Status == ir.NodeAborted:
			reason := diagnosisAbortReason(node)
			d.add(&d.aborted, stepPath, reason)
			abortRecorded = abortRecorded || reason == "aborted"
		case node.Status == ir.NodeRunning && run.Status == ir.Running:
			d.stall(stepPath, run, stepProgress, "long_running_step")
		}
	}

	pending := diagnosisAutoRetry(run, stepsComplete, unsettled)
	switch {
	case !stepsComplete:
		if entry := d.add(&d.gaps, path, "step_limit"); entry != nil {
			entry["run"] = diagnosisRun(run, pending)
		}
	case run.Status == ir.Running:
		d.stall(path, run, lastProgress, "no_recent_saved_progress")
	case (run.Status == ir.Failed || run.Status == ir.Rejected) && !failureRecorded:
		if entry := d.add(&d.failed, path, "run_"+run.Status.String()); entry != nil {
			entry["run"] = diagnosisRun(run, pending)
		}
	case run.Status == ir.Aborted && !abortRecorded:
		if entry := d.add(&d.aborted, path, "run_aborted"); entry != nil {
			entry["run"] = diagnosisRun(run, pending)
		}
	}
	return diagnosisScan{pending: pending, incomplete: !stepsComplete || unresolvedFailure}
}

func (d *runDiagnosis) visitChildren(ctx context.Context, parent *ir.DAGRunStatus, node *ir.Node, path []map[string]any) (failed, unresolved bool) {
	actionSource := node.ActionFailureSource
	if actionSource == ir.ActionFailureChild && len(node.SubRuns) == 0 &&
		(node.Status == ir.NodeFailed || node.Status == ir.NodeRejected) {
		d.add(&d.gaps, path, "child_unavailable")
		return false, true
	}
	executor := node.Step.ExecutorConfig.Type
	if executor == ir.ExecutorTypeDAGEnqueue {
		// An enqueue step returns before the detached workflow runs.
		return false, false
	}
	// Older records can have child references without an executor type.
	isAction := executor == ir.ExecutorTypeAction
	childCanExplainFailure := executor == "" || executor == ir.ExecutorTypeDAG ||
		executor == ir.ExecutorTypeSubworkflow || executor == ir.ExecutorTypeParallel ||
		(isAction && actionSource != ir.ActionFailureOutput)
	for _, ref := range node.SubRuns {
		if d.childRefs == diagnosisMaxChildRefs || d.steps == diagnosisMaxSteps || len(path) >= diagnosisMaxDepth || ctx.Err() != nil {
			d.truncated = true
			d.add(&d.gaps, path, "child_limit")
			return failed, childCanExplainFailure
		}
		d.childRefs++
		child, reason := d.child(ctx, parent, ref)
		if reason != "" {
			d.add(&d.gaps, path, reason)
			unresolved = unresolved || childCanExplainFailure
			continue
		}
		result := d.visit(ctx, child, path)
		if !childCanExplainFailure || (!isAction && child.Status.IsSuccess()) {
			continue
		}
		switch {
		case result.incomplete || !child.Status.IsTerminal():
			unresolved = true
		case node.Status == ir.NodeRejected && child.Status != ir.Rejected:
		case isAction && (actionSource != ir.ActionFailureChild || len(node.SubRuns) != 1 || child.Status.IsSuccess()):
			unresolved = true
			if node.Status == ir.NodeFailed || node.Status == ir.NodeRejected {
				d.add(&d.gaps, path, "action_failure_source_unknown")
			}
		default:
			failed = true
		}
	}
	return failed, unresolved
}

// Older repair paths recorded the same infrastructure error and finish time
// on the run and on each interrupted step.
func diagnosisLegacyInterruption(run *ir.DAGRunStatus) bool {
	if run.Status != ir.Failed || run.FinishedAt == "" || run.FinishedAt == "-" || run.Error == "" {
		return false
	}
	if run.WorkerID == "" {
		// A lease could name a worker before the queued attempt recorded it.
		_, distributed := dispatch.DistributedLeaseExpiredWorkerID(run.Error)
		return run.Error == runtime.StaleLocalRunError || distributed
	}
	if run.WorkerID == "local" {
		return run.Error == runtime.StaleLocalRunError
	}
	return run.Error == dispatch.DistributedLeaseExpiredReason(run.WorkerID) ||
		run.Error == fmt.Sprintf("lease expired: worker %s stopped reporting status", run.WorkerID) ||
		run.Error == fmt.Sprintf("worker %s became unresponsive", run.WorkerID)
}

func (d *runDiagnosis) child(ctx context.Context, parent *ir.DAGRunStatus, ref ir.SubDAGRun) (*ir.DAGRunStatus, string) {
	if ref.DAGRunID == "" || d.reader == nil {
		return nil, "child_unavailable"
	}
	if d.seen[ref.DAGRunID] {
		return nil, "duplicate_or_cyclic_child"
	}
	d.seen[ref.DAGRunID] = true
	attempt, err := d.reader.FindChildAttempt(ctx, ref.DAGRunID)
	if err != nil {
		return nil, "child_unavailable"
	}
	status, err := readDiagnosisStatus(ctx, attempt)
	if err != nil || status.DAGRunID != ref.DAGRunID ||
		(!status.Root.Zero() && status.Root != d.root) ||
		(!status.Parent.Zero() && status.Parent != parent.DAGRun()) {
		return nil, "child_unavailable"
	}
	if d.api.requireDAGRunStatusVisible(ctx, status) != nil {
		return nil, "child_unavailable"
	}
	return status, ""
}

func diagnosisAbortReason(node *ir.Node) string {
	switch node.Error {
	case runtime.ErrUpstreamFailed.Error(), runtime.ErrUpstreamAborted.Error(), runtime.ErrUpstreamRejected.Error():
		return node.Error
	}
	return "aborted"
}

func (d *runDiagnosis) add(findings *[]map[string]any, path []map[string]any, reason string) map[string]any {
	if len(*findings) == diagnosisMaxFindings {
		d.truncated = true
		return nil
	}
	entry := map[string]any{"path": append([]map[string]any{}, path...), "reason": reason}
	*findings = append(*findings, entry)
	return entry
}

func (d *runDiagnosis) failure(path []map[string]any, node *ir.Node, reason string) {
	entry := d.add(&d.failed, path, reason)
	if entry == nil {
		return
	}
	if node.Unsettled {
		entry["unsettled"] = true
	}
	if reason == "run_interrupted" {
		entry["stderr"] = map[string]any{"available": false}
		return
	}
	if reason != "child_unresolved" {
		if exitCode, ok := runtime.ParseExitCodeFromError(diagnosisExecutionError(node.Error)); ok {
			entry["exitCode"] = exitCode
		}
	}
	if node.Stderr == node.Stdout {
		entry["stderr"] = map[string]any{"available": false}
		return
	}
	entry["stderr"] = summarizeDiagnosisStderr(node.Stderr)
}

func diagnosisExecutionError(saved string) string {
	executionError, _, _ := strings.Cut(saved, "\nrecent stderr (tail):")
	return executionError
}

func (d *runDiagnosis) stall(path []map[string]any, run *ir.DAGRunStatus, since time.Time, reason string) {
	if since.IsZero() || d.now.Sub(since) < diagnosisStallAge {
		return
	}
	if entry := d.add(&d.stalls, path, reason); entry != nil {
		entry["run"] = diagnosisRun(run, new(false))
		entry["since"] = stringutil.FormatTime(since)
		entry["elapsedSeconds"] = int64(d.now.Sub(since) / time.Second)
	}
}

func (a *API) diagnosisAttempts(ctx context.Context, reader persis.RootRunReader, root *ir.DAGRunStatus, pending *bool) map[string]any {
	if reader == nil {
		return map[string]any{"unavailable": true, "partial": true}
	}
	attempts, selected, err := reader.RecentAttempts(ctx, diagnosisMaxAttempts+1)
	if err != nil {
		return map[string]any{"unavailable": true, "partial": true}
	}
	entries := make([]map[string]any, 0, min(len(attempts), diagnosisMaxAttempts))
	for i, attempt := range attempts[:min(len(attempts), diagnosisMaxAttempts)] {
		status := root
		retry := pending
		if i != selected {
			var err error
			status, err = readDiagnosisStatus(ctx, attempt)
			if err != nil || status.DAGRun() != root.DAGRun() || a.requireDAGRunStatusVisible(ctx, status) != nil {
				continue
			}
			retry = diagnosisAutoRetry(status, false, false)
		}
		entries = append(entries, diagnosisRun(status, retry))
	}
	return map[string]any{
		"items":     entries,
		"truncated": len(attempts) > diagnosisMaxAttempts,
		"partial":   len(entries) < min(len(attempts), diagnosisMaxAttempts),
	}
}

func (a *API) diagnosisOperations(ctx context.Context, attempt dagrun.Attempt, run *ir.DAGRunStatus, pending *bool) map[string]any {
	var stop, retry string
	switch {
	case a.isAllowed(config.PermissionRunDAGs) != nil || a.requireDAGRunStatusExecute(ctx, run) != nil:
		stop, retry = "execution_not_permitted", "execution_not_permitted"
	default:
		switch {
		case run.Ephemeral:
			retry = "ephemeral_run"
		case run.Status.IsActive():
			retry = "active_run"
		case queue.CheckRetryable(run) != nil:
			retry = "retry_disabled"
		case a.requireAdmission() != nil:
			retry = "admission_unavailable"
		}
		switch {
		case run.Status == ir.Running || run.Status == ir.Waiting:
		case run.Status == ir.Queued:
			stop = a.diagnosisQueuedStop(ctx, attempt, run)
		case run.Status == ir.Failed && run.Parent.Zero() && pending == nil:
			stop = "auto_retry_status_unknown"
		case run.Status == ir.Failed && run.Parent.Zero() && pending != nil && *pending:
		default:
			stop = "run_not_active"
		}
	}
	return map[string]any{
		"stop":    map[string]any{"candidate": stop == "", "blockedBy": stop},
		"retry":   map[string]any{"candidate": retry == "", "blockedBy": retry},
		"waiting": run.Status == ir.Waiting,
	}
}

func (a *API) diagnosisQueuedStop(ctx context.Context, attempt dagrun.Attempt, run *ir.DAGRunStatus) string {
	if a.coordinatorCli == nil {
		return "queued_use_dequeue"
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return "run_definition_unavailable"
	}
	if !dispatch.ShouldDispatchToCoordinator(dag, true, a.defaultExecMode) {
		return "queued_use_dequeue"
	}
	if !queuedForWorker(run) {
		return "queued_worker_assigned"
	}
	return ""
}

// Emit fixed diagnostic phrases so even an unmasked log from an old attempt
// cannot return arbitrary text, paths, or embedded credentials.
func summarizeDiagnosisStderr(path string) map[string]any {
	known, err := os.Lstat(path)
	if err != nil || !known.Mode().IsRegular() {
		return map[string]any{"available": false}
	}
	file, err := fileutil.Open(path)
	if err != nil {
		return map[string]any{"available": false}
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return map[string]any{"available": false}
	}
	size := info.Size()
	start := max(0, size-diagnosisStderrBytes)
	buf := make([]byte, size-start)
	n, err := file.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return map[string]any{"available": false}
	}
	tail := strings.ToLower(string(buf[:n]))
	phrases := []string{}
	for _, phrase := range []string{
		"permission denied", "access denied", "no such file or directory", "command not found",
		"connection refused", "connection reset", "network is unreachable", "no such host",
		"context deadline exceeded", "timed out", "out of memory", "no space left on device",
		"authentication failed", "certificate has expired", "syntax error",
	} {
		if strings.Contains(tail, phrase) {
			phrases = append(phrases, phrase)
		}
	}
	return map[string]any{"available": true, "bytesInspected": n, "truncated": start > 0, "matched": phrases}
}
