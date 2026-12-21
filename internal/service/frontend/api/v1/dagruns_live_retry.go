// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/google/uuid"
)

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
		return liveRetryConflict("the child DAG-run must have failed or partially succeeded")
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
	for i, hop := range path.Hops {
		run := runs[i]
		if run.status.Status != ir.Running || run.node.Status != ir.NodeRunning {
			return liveRetryConflict(fmt.Sprintf("step %q is no longer running; retry after the root DAG-run finishes", hop.Step))
		}
		step := run.node.Step
		if step.SubDAG == nil || !dagrun.LiveRetryableStep(step) || step.RepeatPolicy.RepeatMode != "" {
			return liveRetryConflict(fmt.Sprintf("step %q does not support live child retry", hop.Step))
		}
	}
	owner := runs[len(runs)-2]
	if owner.node.Step.Parallel == nil {
		return liveRetryConflict(fmt.Sprintf("step %q is not a parallel invocation", owner.node.Step.Name))
	}
	if owner.status.AttemptID == "" {
		return liveRetryConflict("the running DAG-run has no recorded attempt")
	}
	if err := a.checkLiveRetryWorker(ctx, leaf); err != nil {
		return err
	}
	req := dagrun.LiveRetry{
		ID: uuid.NewString(), State: dagrun.LiveRetryPending, Actor: triggerActorFromContext(ctx),
		Root: root.DAGRun(), RootAttempt: root.AttemptID,
		Owner: owner.status.DAGRun(), OwnerAttempt: owner.status.AttemptID,
		ChildAttempt: target.AttemptID, TargetAttempt: target.AttemptID,
		Path:              dagrun.RetryPath{Hops: path.Hops[len(path.Hops)-1:], Step: path.Step},
		IncludeDownstream: includeDownstream, BypassPreconditions: bypassPreconditions,
	}
	if dispatch.IsRemoteWorkerID(owner.status.WorkerID) {
		req.OwnerWorker = owner.status.WorkerID
	}
	answer, err := a.waitForLiveRetry(ctx, inbox, req)
	if err != nil {
		return err
	}
	if answer.State != dagrun.LiveRetryAccepted {
		return liveRetryConflict(answer.Reason)
	}
	return nil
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

func (a *API) checkLiveRetryWorker(ctx context.Context, run stepRetryRun) error {
	var workers []dispatch.WorkerHeartbeatRecord
	status := run.status
	// A child running inside a worker task inherits the carrier's
	// claim key instead of a lease of its own.
	if status.BoundWorker != "" || (dispatch.IsRemoteWorkerID(status.WorkerID) &&
		status.AttemptKey != "" && status.EffectiveClaimKey() == status.AttemptKey) {

		if a.workerHeartbeatStore != nil {
			var err error
			workers, err = a.workerHeartbeatStore.List(ctx)
			if err != nil {
				return err
			}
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
			return liveRetryConflict(fmt.Sprintf("no compatible worker can retry target DAG-run %s", status.DAGRun()))
		}
	}
	return nil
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
