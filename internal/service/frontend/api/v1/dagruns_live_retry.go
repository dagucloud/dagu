// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/google/uuid"
)

var errLiveRetryRootFinished = errors.New("root DAG-run finished before retry pickup")

func (a *API) retryLiveChild(ctx context.Context, path dagrun.RetryPath, runs []stepRetryRun, includeDownstream, bypassPreconditions bool) error {
	root := runs[0].status
	leaf := runs[len(runs)-1]
	target, step := leaf.status, leaf.node
	if root.RetryDisabled {
		return retryDisabledError(queue.ErrRetryDisabled)
	}
	inbox := a.dagRunRepository.LiveRetryInbox()
	if inbox == nil {
		return liveRetryConflict("the DAG-run store cannot deliver live retries")
	}
	if !dagrun.LiveRetryableRun(target.Status) || target.FinishedAt == "" {
		return liveRetryConflict("the child DAG-run must be finished before retrying a step")
	}
	if err := queue.CheckRetryable(target); err != nil {
		return retryDisabledError(err)
	}
	if step.Status != ir.NodeFailed && step.Status != ir.NodeAborted {
		return liveRetryConflict("only failed or aborted child steps can be retried while the root runs")
	}
	if !dagrun.LiveRetryableStep(step.Step) {
		return liveRetryConflict("the child step does not support live retry")
	}

	// Admission checks ran after path resolution. Recheck the latest
	// reported target attempt before publishing the original selection.
	if err := a.checkLiveRetryTarget(ctx, root.DAGRun(), target.DAGRunID, target.AttemptID); err != nil {
		return err
	}
	var previousOwner, previousReason string
	for range 2 {
		if previousOwner != "" {
			// A different owner may have taken over. Revalidate ancestry and
			// permissions against the new snapshots before selecting it.
			fresh, resolved, err := a.resolveStepRetry(ctx, root.DAGRun(), runs[0].dag, root, path.Step, target.DAGRunID, false)
			if err != nil {
				var lookup *Error
				if errors.As(err, &lookup) && lookup.HTTPStatus == http.StatusNotFound {
					return liveRetryConflict("the child retry path is no longer available")
				}
				return err
			}
			if !slices.Equal(fresh.Hops, path.Hops) {
				return liveRetryConflict("the child retry path changed before the retry was scheduled")
			}
			runs = resolved
		}
		req, err := a.resolveLiveRetryOwner(ctx, path, runs)
		if err != nil {
			return err
		}
		if req.TargetAttempt != target.AttemptID {
			return liveRetryConflict("the child run changed before the retry was scheduled")
		}
		if req.OwnerAttempt == previousOwner {
			return liveRetryConflict(previousReason)
		}
		previousOwner = req.OwnerAttempt
		req.ID = uuid.NewString()
		req.State = dagrun.LiveRetryPending
		req.Actor = triggerActorFromContext(ctx)
		req.IncludeDownstream = includeDownstream
		req.BypassPreconditions = bypassPreconditions

		answer, err := a.waitForLiveRetry(ctx, inbox, req)
		if err != nil {
			return err
		}
		if answer.State == dagrun.LiveRetryAccepted {
			return nil
		}
		if answer.Reason != dagrun.LiveRetryOwnerGone && answer.Reason != dagrun.LiveRetryPickupTimeout {
			return liveRetryConflict(answer.Reason)
		}

		previousReason = answer.Reason
		attempt, err := a.dagRunRepository.FindAttempt(ctx, root.DAGRun())
		if err != nil {
			return err
		}
		updated, err := attempt.ReadStatus(ctx)
		if err != nil {
			return err
		}
		if updated == nil || updated.AttemptID != root.AttemptID {
			return liveRetryConflict(dagrun.LiveRetryOwnerGone)
		}
		if updated.Status.IsTerminal() && updated.FinishedAt != "" {
			stopping, err := attempt.IsAborting(ctx)
			if err != nil {
				return err
			}
			if updated.Status == ir.Aborted || stopping {
				return liveRetryConflict("the root DAG-run stopped before it answered")
			}
			return errLiveRetryRootFinished
		}
		if updated.Status != ir.Running {
			return liveRetryConflict(answer.Reason)
		}
		root = updated
	}
	return liveRetryConflict(previousReason)
}

// The coordinator can bootstrap a storage handle with a different ID from
// the worker's attempt. Compare the two reported statuses.
func (a *API) checkLiveRetryTarget(ctx context.Context, root ir.DAGRunRef, child, expected string) error {
	target, err := a.dagRunRepository.FindSubAttempt(ctx, root, child)
	if err == nil {
		status, err := target.ReadStatus(ctx)
		if err != nil {
			return err
		}
		if status != nil && status.AttemptID == expected {
			return nil
		}
	}
	return liveRetryConflict("the child run changed before the retry was scheduled")
}

// Walk the already validated path to select the nearest running ancestor and
// ensure all intervening invocations can be reused by a targeted retry.
func (a *API) resolveLiveRetryOwner(ctx context.Context, path dagrun.RetryPath, runs []stepRetryRun) (dagrun.LiveRetry, error) {
	root := runs[0].status
	req := dagrun.LiveRetry{Root: root.DAGRun(), RootAttempt: root.AttemptID}
	var workers []dispatch.WorkerHeartbeatRecord
	workersLoaded := false
	checkWorker := func(run stepRetryRun, kind string) error {
		status := run.status
		// A child running inside a worker task inherits the carrier's
		// claim key instead of a lease of its own.
		if status.BoundWorker != "" || (dispatch.IsRemoteWorkerID(status.WorkerID) &&
			status.AttemptKey != "" && status.EffectiveClaimKey() == status.AttemptKey) {
			if !workersLoaded {
				if a.workerHeartbeatStore != nil {
					var err error
					workers, err = a.workerHeartbeatStore.List(ctx)
					if err != nil {
						return err
					}
				}
				workersLoaded = true
			}
			definition, err := run.attempt.ReadDAG(ctx)
			if err != nil {
				return err
			}
			workerID := ""
			if status.BoundWorker != "" {
				workerID = status.WorkerID
			}
			if !a.hasLiveRetryWorker(workers, workerID, definition.WorkerSelector) {
				return liveRetryConflict(fmt.Sprintf("no compatible worker can retry %s DAG-run %s", kind, status.DAGRun()))
			}
		}
		return nil
	}
	for i, hop := range path.Hops {
		current, node := runs[i].status, runs[i].node
		if node.Step.SubDAG == nil || node.Step.Nodes != nil || node.Step.ExecutorConfig.Type == ir.ExecutorTypeAgent {
			return dagrun.LiveRetry{}, liveRetryConflict(fmt.Sprintf("step %q does not support live child retry", hop.Step))
		}
		switch {
		case current.Status == ir.Running:
			if i > 0 && runs[i-1].node.Status != ir.NodeRunning {
				return dagrun.LiveRetry{}, liveRetryConflict(fmt.Sprintf("parent step %q is no longer running this child", runs[i-1].node.Step.Name))
			}
			req.Owner = current.DAGRun()
			req.OwnerAttempt = current.AttemptID
			req.ChildAttempt = runs[i+1].status.AttemptID
			req.OwnerWorker = ""
			if dispatch.IsRemoteWorkerID(current.WorkerID) {
				req.OwnerWorker = current.WorkerID
			}
			req.Path = dagrun.RetryPath{Hops: path.Hops[i:], Step: path.Step}
		case dagrun.LiveRetryableRun(current.Status) && current.FinishedAt != "":
			if err := checkFinishedLiveRetryRun(current, hop.Step); err != nil {
				return dagrun.LiveRetry{}, liveRetryConflict(err.Error())
			}
			if err := checkWorker(runs[i], "intermediate"); err != nil {
				return dagrun.LiveRetry{}, err
			}
		default:
			return dagrun.LiveRetry{}, liveRetryConflict(fmt.Sprintf("DAG-run %s is %s", current.DAGRun(), current.Status))
		}
	}
	target := runs[len(runs)-1]
	req.TargetAttempt = target.status.AttemptID
	if err := checkWorker(target, "target"); err != nil {
		return dagrun.LiveRetry{}, err
	}
	if req.OwnerAttempt == "" {
		return dagrun.LiveRetry{}, liveRetryConflict("the running DAG-run has no recorded attempt")
	}
	return req, nil
}

func (a *API) hasLiveRetryWorker(workers []dispatch.WorkerHeartbeatRecord, workerID string, selector map[string]string) bool {
	name := a.dagRunMgr.Namespace()
	requiresNamespaces := a.dagRunMgr.Library() || (name != "" && name != namespace.DefaultName)
	now := time.Now()
	for _, worker := range workers {
		if worker.LiveRetryWithLeaf && (!requiresNamespaces || worker.Namespaces) &&
			dispatch.WorkerHeartbeatFresh(worker, now, dispatch.DefaultStaleWorkerHeartbeatThreshold) &&
			dispatch.WorkerHeartbeatMatches(worker, selector, workerID) {
			return true
		}
	}
	return false
}

func checkFinishedLiveRetryRun(status *ir.DAGRunStatus, invocation string) error {
	nodes := make([]*runtime.Node, 0, len(status.Nodes))
	for _, node := range status.Nodes {
		if node != nil {
			nodes = append(nodes, transform.ToNodeWithStep(node, node.Step))
		}
	}
	plan, err := runtime.NewPlanFromNodes(nodes...)
	if err != nil {
		return err
	}
	return plan.CheckLiveRetryDependents(invocation)
}

func (a *API) auditLiveRetry(ctx context.Context, req, answer dagrun.LiveRetry) {
	outcome, reason := string(answer.State), answer.Reason
	if answer.State != dagrun.LiveRetryAccepted && answer.State != dagrun.LiveRetryRejected {
		outcome = "unconfirmed"
		reason = "scheduling could not be confirmed"
	}
	a.logAudit(context.WithoutCancel(ctx), audit.CategoryDAG, "dag_retry", map[string]any{
		"dag_name": req.Root.Name, "dag_run_id": req.Root.ID, "step_name": req.Path.Step,
		"sub_dag_run_id": req.TargetRunID(), "live": true, "owner": req.Owner,
		"live_retry_id": req.ID, "target_attempt_id": req.TargetAttempt,
		"include_downstream": req.IncludeDownstream, "bypass_preconditions": req.BypassPreconditions,
		"outcome": outcome, "reason": reason,
	})
}

func (a *API) waitForLiveRetry(ctx context.Context, inbox *persis.LiveRetryInbox, req dagrun.LiveRetry) (answer dagrun.LiveRetry, resultErr error) {
	release, err := inbox.Submit(ctx, req)
	if err != nil {
		if errors.Is(err, persis.ErrLiveRetryPending) || errors.Is(err, persis.ErrLiveRetryLimit) {
			return dagrun.LiveRetry{}, liveRetryConflict(err.Error())
		}
		// A sync error can follow publication. Audit only visible requests.
		if a.isAuditLicensed() {
			if stored, readErr := inbox.Get(context.WithoutCancel(ctx), req.Root, req.ID); readErr == nil {
				a.auditLiveRetry(ctx, req, stored)
			}
		}
		return dagrun.LiveRetry{}, err
	}
	defer func() {
		if a.isAuditLicensed() {
			a.auditLiveRetry(ctx, req, answer)
		}
		if resultErr != nil {
			return
		}
		release()
		if req.OwnerWorker == "" {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = inbox.Delete(cleanup, req.Root, req.ID)
		}
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return dagrun.LiveRetry{}, ctx.Err()
		case now := <-ticker.C:
			answer, err := inbox.Get(ctx, req.Root, req.ID)
			if err != nil {
				return answer, err
			}
			var reason string
			switch answer.State {
			case dagrun.LiveRetryAccepted, dagrun.LiveRetryRejected:
				return answer, nil
			case dagrun.LiveRetryPending:
				if !now.Before(answer.PickupDeadline) {
					reason = dagrun.LiveRetryPickupTimeout
				}
			case dagrun.LiveRetryClaimed:
				if !now.Before(answer.DecisionDeadline) {
					reason = dagrun.LiveRetryOwnerGone
				}
			case dagrun.LiveRetryAuthorized:
				if !now.Before(answer.DecisionDeadline.Add(dagrun.LiveRetryConfirmWindow)) {
					return answer, &Error{
						HTTPStatus: http.StatusGatewayTimeout,
						Code:       api.ErrorCodeTimeout,
						Message:    "the owner authorized the live retry, but scheduling could not be confirmed; check the child run before retrying again",
					}
				}
			}
			if reason != "" {
				answer, err = inbox.Reject(ctx, req.Root, req.ID, req.OwnerWorker, answer.State, reason)
				if errors.Is(err, persis.ErrConflict) {
					continue
				}
				if err != nil {
					// Reject can return its proposed state even when publication failed.
					return dagrun.LiveRetry{}, err
				}
				return answer, nil
			}
		}
	}
}

func liveRetryConflict(reason string) error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: reason}
}
