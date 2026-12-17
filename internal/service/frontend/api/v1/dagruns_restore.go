// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
)

func (a *API) RestoreDAGRunStep(ctx context.Context, req api.RestoreDAGRunStepRequestObject) (api.RestoreDAGRunStepResponseObject, error) {
	result, err := a.restoreStep(ctx, ir.NewDAGRunRef(req.Name, req.DagRunId), "", req.StepName, req.Body)
	if err != nil {
		return nil, err
	}
	return api.RestoreDAGRunStep200JSONResponse(result), nil
}

func (a *API) RestoreSubDAGRunStep(ctx context.Context, req api.RestoreSubDAGRunStepRequestObject) (api.RestoreSubDAGRunStepResponseObject, error) {
	result, err := a.restoreStep(ctx, ir.NewDAGRunRef(req.Name, req.DagRunId), req.SubDAGRunId, req.StepName, req.Body)
	if err != nil {
		return nil, err
	}
	return api.RestoreSubDAGRunStep200JSONResponse(result), nil
}

func (a *API) restoreStep(ctx context.Context, root ir.DAGRunRef, childID, stepName string, body *api.RestoreStepRequest) (api.RestoreStepResponse, error) {
	var result api.RestoreStepResponse
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return result, err
	}
	if body == nil || strings.TrimSpace(body.AttemptId) == "" {
		return result, restoreInputError("attemptId is required")
	}
	rootAttemptID := body.AttemptId
	if childID != "" {
		if body.RootAttemptId == nil || strings.TrimSpace(*body.RootAttemptId) == "" {
			return result, restoreInputError("rootAttemptId is required for a child run")
		}
		rootAttemptID = *body.RootAttemptId
	} else if body.RootAttemptId != nil {
		return result, restoreInputError("rootAttemptId applies to child runs")
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > 2048 || strings.ContainsRune(reason, 0) {
		return result, restoreInputError("reason must contain between 1 and 2048 characters and cannot contain NUL")
	}

	resume := body.Resume != nil && *body.Resume
	if resume {
		// Leave 10s for rollback (or recording an uncertain dispatch), 5s for
		// the status probe and 5s to write the response before the 60s limit.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
	}
	replacesOutputs := body.Stdout != nil || (body.Outputs != nil && len(*body.Outputs) != 0)
	allowAdmittedResume := resume
	rootAttempt, err := a.findRunAttempt(ctx, root.Name, root.ID)
	if err != nil {
		return result, dagRunLookupError(err, "DAG-run %s not found", root.ID)
	}
	rootStatus, err := rootAttempt.ReadStatus(ctx)
	if err != nil {
		return result, err
	}
	if err := a.requireDAGRunStatusExecute(ctx, rootStatus); err != nil {
		return result, err
	}
	// Resolve the alias once, before checking the attempt and walking children.
	if root.ID == "latest" {
		root.ID = rootStatus.DAGRunID
	}
	// MCP calls this handler directly, without REST's strict middleware.
	if subject, ok := a.externalSubject(ctx); ok {
		resource := externalWorkflow(ctx, root.Name, root.ID)
		if err := a.externalAuthz.Check(ctx, subject, extauthz.ActionRunsUpdate, resource); err != nil {
			return result, externalCheckError(err)
		}
		if resume {
			if err := a.externalAuthz.Check(ctx, subject, extauthz.ActionRunsRetry, resource); err != nil {
				return result, externalCheckError(err)
			}
		}
	}
	if resume && (rootStatus.Status != ir.Queued || rootStatus.ResumeAdmission == nil) {
		if err := a.requireAdmission(); err != nil {
			return result, err
		}
	}
	if err := validateRestoreCheckpoint(rootStatus, rootAttemptID, allowAdmittedResume); err != nil {
		return result, err
	}

	targetAttempt, target := rootAttempt, rootStatus
	var path dagrun.RetryPath
	if childID != "" {
		targetAttempt, err = a.dagRunRepository.FindSubAttempt(ctx, root, childID)
		if err != nil {
			return result, dagRunLookupError(err, "Child DAG-run %s not found", childID)
		}
		target, err = targetAttempt.ReadStatus(ctx)
		if err != nil {
			return result, err
		}
		if err := a.requireDAGRunStatusExecute(ctx, target); err != nil {
			return result, err
		}
		if err := validateRestoreCheckpoint(target, body.AttemptId, false); err != nil {
			return result, err
		}
		var resolved *ir.DAGRunStatus
		path, resolved, err = a.dagRunRepository.ResolveRetryPath(ctx, root, childID, stepName)
		if err != nil {
			return result, retryPathRequestError(err)
		}
		if resolved.AttemptID != target.AttemptID {
			return result, restoreConflict("Child DAG-run attempt changed during restoration")
		}
		if err := a.validateRestoreAncestors(ctx, rootStatus, path, resume, replacesOutputs); err != nil {
			return result, err
		}
	}

	if rootStatus.Status == ir.Queued && rootStatus.RestorationReplay == nil &&
		(childID != "" || rootStatus.ResumeAdmission == nil) {
		return result, unconfirmedRestoreResume()
	}

	rootDAG, err := rootAttempt.ReadDAG(ctx)
	if err != nil {
		return result, err
	}
	targetDAG := rootDAG
	if childID != "" {
		if replacesOutputs && restorationUsesSecretMasking(rootDAG, rootStatus) {
			return result, restoreInputError("replacement outputs cannot be verified against inherited secret masking rules")
		}
		targetDAG, err = targetAttempt.ReadDAG(ctx)
		if err != nil {
			return result, err
		}
	}
	if resume {
		if err := queue.CheckRetryable(rootStatus); err != nil {
			return result, retryDisabledError(err)
		}
		if err := queue.CheckRetryable(target); err != nil {
			return result, retryDisabledError(err)
		}
		if err := a.checkServiceRunOfDefinition(ctx, rootDAG, root.ID); err != nil {
			return result, err
		}
	}

	// A terminal status can be visible before the execution's last write.
	if err := queue.WaitForAttemptRelease(ctx, a.procRepository, rootDAG, rootStatus); err != nil {
		return result, err
	}
	if childID != "" {
		if err := queue.WaitForAttemptRelease(ctx, a.procRepository, targetDAG, target); err != nil {
			return result, err
		}
	}
	opts := persis.DAGRunCompareAndSwapOptions{ExpectedAttemptKey: target.AttemptKey}
	if childID != "" {
		opts.RootDAGRun = root
		opts.RootCheckpoint = rootStatus
		opts.RootGuard = func(latest *ir.DAGRunStatus) error {
			if !rootStatus.SameExecutionCheckpoint(latest) {
				return restoreConflict("Root DAG-run execution changed before the step could be restored")
			}
			if replacesOutputs && restorationUsesSecretMasking(rootDAG, latest) {
				return restoreInputError("replacement outputs cannot be verified against inherited secret masking rules")
			}
			return a.validateRestoreAncestors(ctx, latest, path, resume, replacesOutputs)
		}
	}
	username, userID := manualActionSubject(ctx)
	fresh := false
	var restored *ir.Node
	updated, swapped, err := a.dagRunRepository.CompareAndSwapLatestAttemptStatus(
		a.withEventContext(ctx), target.DAGRun(), target.AttemptID, target.Status,
		func(latest *ir.DAGRunStatus) error {
			if err := validateRestoreCheckpoint(latest, body.AttemptId, allowAdmittedResume && childID == ""); err != nil {
				return err
			}
			if !target.SameExecutionCheckpoint(latest) {
				return restoreConflict("DAG-run execution changed before the step could be restored")
			}
			if replacesOutputs && restorationUsesSecretMasking(targetDAG, latest) {
				return restoreInputError("replacement outputs cannot be verified against this run's secret masking rules")
			}
			index := findStepByName(latest.Nodes, stepName)
			if index < 0 {
				return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: "DAG-run step not found"}
			}
			node := latest.Nodes[index]
			fresh = node.Restoration == nil
			if !fresh && (!latest.RestorationPending || !latest.MatchesStepRestoration(node.Restoration)) {
				return restoreConflict("This restoration has already been consumed")
			}
			if rootStatus.Status == ir.Queued && (fresh || node.Status != ir.NodeSucceeded) {
				return restoreConflict("Only an existing restoration can be resumed while queued")
			}
			if err := applyStepRestoration(ctx, targetDAG, node, body, latest.RestorationCheckpoint(), reason, username, userID); err != nil {
				return err
			}
			restored = node
			latest.RestorationPending = true
			return nil
		}, opts)
	if err != nil {
		return result, err
	}
	if !swapped {
		return result, restoreConflict("DAG-run state changed before the step could be restored")
	}

	details := map[string]any{"dag_name": root.Name, "dag_run_id": root.ID, "attempt_id": target.AttemptID, "step_name": stepName, "reason": reason}
	if childID != "" {
		details["sub_dag_run_id"] = childID
		details["root_attempt_id"] = rootAttemptID
	}
	if fresh {
		a.logAudit(ctx, audit.CategoryDAG, "dag_step_restore", details)
	}
	result = api.RestoreStepResponse{DagRunId: target.DAGRunID, StepName: stepName}
	if resume {
		checkpoint := updated
		if childID != "" {
			checkpoint = rootStatus
			path.Step = ""
			path.Leaf = dagrun.RetryLeafRestore
		}
		admitted, err := a.resumeRestoration(ctx, rootDAG, checkpoint, updated, path, restored)
		if err != nil {
			if errors.Is(err, queue.ErrRetryStaleLatest) {
				conflict := unconfirmedRestoreResume()
				conflict.Details["restorationStored"] = true
				return result, conflict
			}
			logger.Error(ctx, "Failed to resume restored DAG-run", tag.Error(err), tag.RunID(root.ID))
			if a.restoreRootStillStopped(ctx, checkpoint) {
				return result, &Error{HTTPStatus: http.StatusServiceUnavailable, Code: api.ErrorCodeInternalError,
					Message: "Step restoration was saved. Repeat the request to retry resume admission.",
					Details: map[string]any{"restorationStored": true, "resumePending": true}}
			}
			return result, &Error{HTTPStatus: http.StatusServiceUnavailable, Code: api.ErrorCodeInternalError,
				Message: "Step restoration was saved. Inspect the root run before retrying because dispatch or rollback could not be confirmed.",
				Details: map[string]any{"restorationStored": true, "resumeUnconfirmed": true}}
		}
		result.Resumed = true
		if admitted {
			a.logAudit(ctx, audit.CategoryDAG, "dag_step_restore_resume", details)
		}
	}
	return result, nil
}

func applyStepRestoration(ctx context.Context, dag *ir.DAG, node *ir.Node, body *api.RestoreStepRequest, checkpoint ir.RestorationCheckpoint, reason, username, userID string) error {
	if node.Status != ir.NodeFailed && (node.Status != ir.NodeSucceeded || node.Restoration == nil) {
		return restoreConflict("Only a failed step can be restored")
	}
	if node.Step.HumanTask != nil || node.Step.Approval != nil {
		return restoreConflict("This step requires the human-task or approval API")
	}
	replacement := *node
	var outputs map[string]string
	if body.Outputs != nil {
		outputs = *body.Outputs
	}
	if err := runtime.RestoreStepOutputs(ctx, dag, &replacement, outputs, body.Stdout); err != nil {
		return restoreInputError(err.Error())
	}
	if node.Restoration != nil {
		if node.Status == ir.NodeSucceeded && node.Restoration.AttemptID == body.AttemptId &&
			node.Restoration.Reason == reason &&
			reflect.DeepEqual(node.OutputValue, replacement.OutputValue) &&
			reflect.DeepEqual(node.OutputsValue, replacement.OutputsValue) &&
			reflect.DeepEqual(node.StepOutputsValue, replacement.StepOutputsValue) &&
			maps.Equal(restoredOutputVariables(node), restoredOutputVariables(&replacement)) {
			return nil
		}
		return restoreConflict("This step already has a different restoration")
	}
	replacement.Status = ir.NodeSucceeded
	replacement.Error = ""
	replacement.Unsettled = false
	replacement.ConnectionCause = nil
	replacement.Restoration = &ir.StepRestoration{
		AttemptID: body.AttemptId, Checkpoint: &checkpoint, Reason: reason, At: time.Now().UTC().Format(time.RFC3339Nano), By: username, ByID: userID,
	}
	*node = replacement
	return nil
}

func restoredOutputVariables(node *ir.Node) map[string]string {
	if node.OutputVariables == nil {
		return nil
	}
	values := make(map[string]string)
	node.OutputVariables.Range(func(_, value any) bool {
		if entry, ok := value.(string); ok {
			if name, field, found := strings.Cut(entry, "="); found {
				values[name] = field
			}
		}
		return true
	})
	return values
}

func validateRestoreCheckpoint(status *ir.DAGRunStatus, attemptID string, allowAdmittedResume bool) error {
	if status == nil || status.AttemptID == "" || status.AttemptID != attemptID {
		return restoreConflict("DAG-run attempt changed. Read the run and use its current attemptId.")
	}
	if err := rejectEphemeralRun(status, "restored"); err != nil {
		return err
	}
	if allowAdmittedResume && status.Status == ir.Queued && status.Resume && status.RestorationPending {
		return nil
	}
	if !status.Status.IsTerminal() || status.FinishedAt == "" || status.AwaitsAutoRetry() {
		return restoreConflict("DAG-run must be stopped with no automatic retry pending")
	}
	return nil
}

func (a *API) validateRestoreAncestors(ctx context.Context, root *ir.DAGRunStatus, path dagrun.RetryPath, resume, replacesOutputs bool) error {
	parent := root
	for i, hop := range path.Hops {
		node, err := parent.NodeByName(hop.Step)
		if err != nil || node.Step.SubDAG == nil || !slices.ContainsFunc(node.SubRuns, func(run ir.SubDAGRun) bool {
			return run.DAGRunID == hop.RunID
		}) {
			return restoreConflict("Ancestor call no longer references the child DAG-run")
		}
		if resume && node.Status != ir.NodeFailed && node.Status != ir.NodeAborted && node.Status != ir.NodePartiallySucceeded {
			return restoreConflict("Ancestor call step must have stopped unsuccessfully")
		}
		if i+1 == len(path.Hops) {
			break
		}
		attempt, err := a.dagRunRepository.FindSubAttempt(ctx, root.DAGRun(), hop.RunID)
		if err != nil {
			return dagRunLookupError(err, "Ancestor DAG-run %s not found", hop.RunID)
		}
		parent, err = attempt.ReadStatusUncached(ctx)
		if err != nil {
			return err
		}
		if err := a.requireDAGRunStatusExecute(ctx, parent); err != nil {
			return err
		}
		if err := validateRestoreCheckpoint(parent, parent.AttemptID, false); err != nil {
			return err
		}
		if err := queue.CheckRetryable(parent); resume && err != nil {
			return retryDisabledError(err)
		}
		if replacesOutputs {
			dag, err := attempt.ReadDAG(ctx)
			if err != nil {
				return err
			}
			if restorationUsesSecretMasking(dag, parent) {
				return restoreInputError("replacement outputs cannot be verified against inherited secret masking rules")
			}
		}
	}
	return nil
}

func restorationUsesSecretMasking(dag *ir.DAG, status *ir.DAGRunStatus) bool {
	// Effective entries omit defaults shadowed by the selected profile.
	// The runtime masker still includes secrets from both layers.
	if status.ProfileName != "" && status.ProfileResolvedAt != "" {
		return true
	}
	for _, entry := range status.ProfileEntries {
		if profile.EntryKind(entry.Kind) == profile.EntryKindSecret {
			return true
		}
	}
	return runtime.RestorationUsesSecretMasking(dag)
}

func (a *API) restoreRootStillStopped(ctx context.Context, checkpoint *ir.DAGRunStatus) bool {
	if !checkpoint.Status.IsTerminal() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	attempt, err := a.dagRunRepository.FindAttempt(ctx, checkpoint.DAGRun())
	if err != nil || attempt.ID() != checkpoint.AttemptID {
		return false
	}
	status, err := attempt.ReadStatusUncached(ctx)
	return err == nil && checkpoint.SameExecutionCheckpoint(status) && status.Status.IsTerminal() &&
		status.RestorationPending == checkpoint.RestorationPending
}

// resumeRestoration admits only the root. The restored child's checkpoint
// remains terminal until the targeted call consumes it.
func (a *API) resumeRestoration(ctx context.Context, dag *ir.DAG, root, target *ir.DAGRunStatus, path dagrun.RetryPath, restored *ir.Node) (bool, error) {
	// Detach from a client disconnect, not from the remaining response budget.
	deadline := time.Now().Add(manualResumeTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(a.withEventContext(context.WithoutCancel(ctx)), deadline)
	defer cancel()
	group := root.ProcGroup
	if group == "" {
		group = dag.ProcGroup()
	}
	if root.Status != ir.Queued || root.ResumeAdmission == nil {
		if err := a.requireAdmission(); err != nil {
			return false, err
		}
	}
	opts := queue.EnqueueRetryOptions{Processes: a.procRepository, Resume: true, Restore: true, BeforePublish: a.requireAdmission}
	if len(path.Hops) != 0 {
		// A save-only restoration can complete a call after the child save.
		// Check the entire path again in the CAS that admits the root.
		opts.AdmissionGuard = func(ctx context.Context, latest *ir.DAGRunStatus) error {
			err := a.validateRestoreAncestors(ctx, latest, path, true, false)
			var conflict *Error
			if errors.As(err, &conflict) && conflict.HTTPStatus == http.StatusConflict {
				return queue.ErrRetryStaleLatest
			}
			return err
		}
	}
	if actor := triggerActorFromContext(ctx); actor != "" {
		opts.TriggerActor = &actor
	}
	directReplay := root.Status == ir.Queued && root.RestorationReplay != nil
	if len(path.Hops) == 0 && !directReplay && (a.config.FindQueueConfig(group) != nil || root.ResumeAdmission != nil) {
		created, err := queue.EnqueueRetry(ctx, a.dagRunRepository, a.queueStore, dag, root, opts)
		if err != nil || created {
			return created, err
		}
		attempt, err := a.dagRunRepository.FindAttempt(ctx, root.DAGRun())
		if err != nil {
			return false, err
		}
		if attempt.ID() != root.AttemptID {
			return false, queue.ErrRetryStaleLatest
		}
		current, err := attempt.ReadStatusUncached(ctx)
		if err != nil {
			return false, err
		}
		if current == nil || current.AttemptID != root.AttemptID || current.Status != ir.Queued ||
			!current.Resume || !current.RestorationPending || current.ResumeAdmission == nil ||
			current.ResumeAdmission.ID == "" || (root.ResumeAdmission != nil && current.ResumeAdmission.ID != root.ResumeAdmission.ID) {
			return false, queue.ErrRetryStaleLatest
		}
		unpublished, err := queue.ResumeAdmissionUnpublished(ctx, a.queueStore, dag, current)
		if err != nil {
			return false, err
		}
		if unpublished {
			return false, queue.ErrRetryStaleLatest
		}
		return false, nil
	}
	var owner string
	if len(path.Hops) != 0 {
		owner = ir.RetryPathAgentOwnerWorkerID(root, path.RootStep(), target, "", false)
	}
	worker, err := a.boundWorker(ctx, dag, root.TargetNodes, root.BoundWorker, false)
	if err != nil {
		return false, err
	}
	replay := ir.RestorationReplay{
		AttemptID: target.AttemptID, Step: restored.Step.Name,
		RestoredAt: restored.Restoration.At, RetryPath: path.Encode(),
	}
	if directReplay {
		replay.QueuedAt = root.QueuedAt
		replay.OwnerUntil = root.RestorationReplay.OwnerUntil
		if *root.RestorationReplay != replay || replay.OwnerUntil > time.Now().UnixNano() {
			return false, queue.ErrRetryStaleLatest
		}
		// Keep the durable intent. Only the bounded RPC owns this handoff;
		// another frontend can reclaim it after the RPC deadline.
		replay.OwnerUntil = deadline.UnixNano()
		root, err = a.swapRestorationReplay(ctx, root, &replay, opts.AdmissionGuard)
		if err != nil {
			return false, err
		}
		// Even a definitive refusal here cannot disprove the first admission.
		err = a.launchManagedResume(ctx, dag, root, root.DAGRunID, nil, path, owner, worker)
	} else {
		if worker != "" || dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
			replay.OwnerUntil = deadline.UnixNano()
			opts.RestorationReplay = &replay
		}
		admission, prepareErr := queue.PrepareRetry(ctx, a.dagRunRepository, dag, root, opts)
		if prepareErr != nil {
			return false, prepareErr
		}
		if admission == nil {
			return false, queue.ErrRetryStaleLatest
		}
		root = admission.Status
		err = a.launchManagedResume(ctx, dag, root, root.DAGRunID, admission, path, owner, worker)
		if err != nil && !errors.Is(err, errRestoreDispatchUnknown) {
			return false, fmt.Errorf("admit restoration resume: %w", rollbackFailedResume(ctx, admission, err))
		}
	}
	if err == nil {
		if followErr := a.dagRunRepository.FollowRestoration(ctx, root); followErr != nil {
			return false, followErr
		}
	}
	if root.RestorationReplay == nil {
		return err == nil, err
	}
	// A lost acknowledgement or failed release still leaves the original
	// identity on disk. The coordinator deduplicates it by attempt and QueuedAt.
	var next *ir.RestorationReplay
	if err != nil {
		released := *root.RestorationReplay
		released.OwnerUntil = 0
		next = &released
	}
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, saveErr := a.swapRestorationReplay(recovery, root, next, nil)
	if saveErr != nil && !errors.Is(saveErr, queue.ErrRetryStaleLatest) {
		logger.Warn(ctx, "Failed to release restoration handoff", tag.RunID(root.DAGRunID), tag.Error(saveErr))
	}
	return err == nil, err
}

// swapRestorationReplay never changes QueuedAt: the coordinator uses it with
// the attempt key to recognize a dispatch whose response was lost.
func (a *API) swapRestorationReplay(ctx context.Context, root *ir.DAGRunStatus, next *ir.RestorationReplay, guard func(context.Context, *ir.DAGRunStatus) error) (*ir.DAGRunStatus, error) {
	updated, swapped, err := a.dagRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx, root.DAGRun(), root.AttemptID, ir.Queued, func(latest *ir.DAGRunStatus) error {
			if !root.SameExecutionCheckpoint(latest) || !latest.RestorationPending || !latest.Resume ||
				latest.ResumeAdmission != nil || latest.QueuedAt == "" || latest.WorkerID != "" ||
				!reflect.DeepEqual(latest.RestorationReplay, root.RestorationReplay) {
				return queue.ErrRetryStaleLatest
			}
			if guard != nil {
				if err := guard(ctx, latest); err != nil {
					return err
				}
			}
			latest.RestorationReplay = next
			return nil
		}, persis.DAGRunCompareAndSwapOptions{ExpectedAttemptKey: root.AttemptKey})
	if err != nil {
		return nil, err
	}
	if !swapped {
		return nil, queue.ErrRetryStaleLatest
	}
	return updated, nil
}

func unconfirmedRestoreResume() *Error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict,
		Message: "Resume admission could not be confirmed. Check the root run before retrying.",
		Details: map[string]any{"resumeUnconfirmed": true}}
}

func restoreInputError(message string) *Error {
	return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: message}
}

func restoreConflict(message string) *Error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: message}
}
