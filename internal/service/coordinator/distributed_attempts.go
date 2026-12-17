// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/metadata"
)

type attemptOwnershipConfig struct {
	Owner               dispatch.CoordinatorEndpoint
	LeaseStore          dispatch.DAGRunLeaseStore
	ActiveRunStore      dispatch.ActiveDistributedRunStore
	StaleLeaseThreshold time.Duration
	Now                 func() time.Time
	// CallerCertificateID returns the worker certificate a call carries, or
	// "" for none.
	CallerCertificateID func(context.Context) string
}

type attemptOwnership struct {
	owner               dispatch.CoordinatorEndpoint
	leaseStore          dispatch.DAGRunLeaseStore
	activeRunStore      dispatch.ActiveDistributedRunStore
	staleLeaseThreshold time.Duration
	now                 func() time.Time
	callerCertificateID func(context.Context) string
}

var errProfileMismatch = errors.New("runtime profile does not match the active attempt")

func newAttemptOwnership(cfg attemptOwnershipConfig) *attemptOwnership {
	now := cfg.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &attemptOwnership{
		owner:               cfg.Owner,
		leaseStore:          cfg.LeaseStore,
		activeRunStore:      cfg.ActiveRunStore,
		staleLeaseThreshold: cfg.StaleLeaseThreshold,
		now:                 now,
		callerCertificateID: cfg.CallerCertificateID,
	}
}

func (h *Handler) attemptOwnership() *attemptOwnership {
	return newAttemptOwnership(attemptOwnershipConfig{
		Owner:               h.owner,
		LeaseStore:          h.dagRunLeaseStore,
		ActiveRunStore:      h.activeDistributedRunStore,
		StaleLeaseThreshold: h.staleLeaseThreshold,
		Now:                 func() time.Time { return h.clock().UTC() },
		CallerCertificateID: h.callerCertificateID,
	})
}

func (o *attemptOwnership) statusDecision(
	ctx context.Context,
	latest *ir.DAGRunStatus,
	incoming *ir.DAGRunStatus,
	opts statusDecisionOptions,
) (accepted bool, rejectionReason string) {
	if latest == nil || incoming == nil {
		return false, remoteAttemptRejectedLeaseInactive
	}
	if !sameAttemptStatus(latest, incoming) {
		return false, remoteAttemptRejectedSuperseded
	}
	if latest.RestorationPending && !opts.RestorationClaimVerified {
		return false, remoteAttemptRejectedManualAction
	}
	if !latest.Status.IsTerminal() {
		return true, ""
	}
	claimKey := opts.ClaimKey
	if claimKey == "" {
		claimKey = latest.EffectiveClaimKey()
	}
	if o.leaseInactive(ctx, claimKey) && (incoming.Status.IsActive() || incoming.Status == ir.NotStarted) {
		return false, remoteAttemptRejectedLeaseInactive
	}
	if latest.Status == incoming.Status {
		return true, ""
	}
	if opts.CancellationRequested && latest.Status == ir.Failed && incoming.Status == ir.Aborted {
		return true, ""
	}
	return false, remoteAttemptRejectedTerminal
}

func (h *Handler) reconcileStatusProfile(
	ctx context.Context,
	lease *dispatch.DAGRunLease,
	current *ir.DAGRunStatus,
	incoming *ir.DAGRunStatus,
) error {
	if incoming == nil {
		return errProfileMismatch
	}
	profileName, err := h.leaseProfileName(ctx, lease, current, incoming.Root)
	if err != nil {
		return err
	}
	if incoming.ProfileName != "" && incoming.ProfileName != profileName {
		return errProfileMismatch
	}
	incoming.ProfileName = profileName
	return h.pinLeaseProfile(ctx, lease, profileName)
}

func (h *Handler) leaseProfileName(
	ctx context.Context,
	lease *dispatch.DAGRunLease,
	current *ir.DAGRunStatus,
	root ir.DAGRunRef,
) (string, error) {
	profileName := ""
	if lease != nil {
		profileName = lease.ProfileName
	}
	if current != nil && current.ProfileName != "" {
		if profileName != "" && profileName != current.ProfileName {
			return "", errProfileMismatch
		}
		profileName = current.ProfileName
	}
	if profileName != "" {
		return profileName, nil
	}

	if current != nil && !current.Root.Zero() {
		root = current.Root
	} else if root.Zero() && lease != nil {
		root = lease.Root
	}
	if root.Zero() || current != nil && root == current.DAGRun() {
		return "", nil
	}
	return h.rootProfileName(ctx, root)
}

func (h *Handler) rootProfileName(ctx context.Context, root ir.DAGRunRef) (string, error) {
	if h.stores(ctx).DAGRunRepository == nil {
		return "", nil
	}
	attempt, err := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, root)
	if err != nil {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
			return "", nil
		}
		return "", err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		if errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
			return "", nil
		}
		return "", err
	}
	if status == nil {
		return "", nil
	}
	return status.ProfileName, nil
}

func (h *Handler) pinLeaseProfile(ctx context.Context, lease *dispatch.DAGRunLease, profileName string) error {
	if lease == nil || profileName == "" || lease.ProfileName == profileName {
		return nil
	}
	if lease.ProfileName != "" {
		return errProfileMismatch
	}
	updated := *lease
	updated.ProfileName = profileName
	if err := h.dagRunLeaseStore.Upsert(ctx, updated); err != nil {
		if errors.Is(err, dispatch.ErrDAGRunLeaseConflict) {
			return errProfileMismatch
		}
		return err
	}
	lease.ProfileName = profileName
	return nil
}

type statusDecisionOptions struct {
	CancellationRequested    bool
	RestorationClaimVerified bool
	ClaimKey                 string
}

// ReportClaimTokenMetadata carries the claim token on a worker status RPC.
const ReportClaimTokenMetadata = "dagu-report-claim-token"

// A later retry of a restored attempt still needs a fresh claim because
// the coordinator can reuse the same attempt ID again.
func protectedQueuedClaim(status *ir.DAGRunStatus) bool {
	return status != nil && status.Status == ir.Queued &&
		(status.RestorationPending || status.RestorationClaimDigest != "")
}

// preserveUnstartedRestoration carries the saved checkpoint through a worker
// failure before plan construction, including the masking rules for its nodes.
func preserveUnstartedRestoration(failed, queued *ir.DAGRunStatus) {
	failed.ProfileResolvedAt = queued.ProfileResolvedAt
	failed.ProfileEntries = queued.ProfileEntries
	failed.RestorationPending = true
	failed.Nodes = append([]*ir.Node(nil), queued.Nodes...)
	checkpoint := failed.RestorationCheckpoint()
	for i, node := range failed.Nodes {
		if node == nil || !queued.MatchesStepRestoration(node.Restoration) {
			continue
		}
		carriedNode := *node
		carried := *node.Restoration
		carried.Checkpoint = &checkpoint
		carriedNode.Restoration = &carried
		failed.Nodes[i] = &carriedNode
	}
}

func reportRestorationClaim(ctx context.Context, current *ir.DAGRunStatus, lease *dispatch.DAGRunLease) (string, bool) {
	if !current.RestorationPending && current.RestorationClaimDigest == "" {
		return "", true
	}
	tokens := metadata.ValueFromIncomingContext(ctx, ReportClaimTokenMetadata)
	if len(tokens) != 1 || tokens[0] == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(tokens[0]))
	digest := hex.EncodeToString(sum[:])
	if protectedQueuedClaim(current) {
		if current.QueuedAt != "" && lease != nil && lease.RestorationQueuedAt == current.QueuedAt &&
			subtle.ConstantTimeCompare([]byte(tokens[0]), []byte(lease.ClaimToken)) == 1 &&
			digest != current.RestorationClaimDigest {
			return digest, true
		}
		return "", false
	}
	if current.RestorationPending || subtle.ConstantTimeCompare([]byte(digest), []byte(current.RestorationClaimDigest)) != 1 {
		return "", false
	}
	return digest, true
}

func (o *attemptOwnership) leaseInactive(ctx context.Context, attemptKey string) bool {
	if o.leaseStore == nil || attemptKey == "" {
		return false
	}
	lease, err := o.leaseStore.Get(ctx, attemptKey)
	switch {
	case err == nil:
		return !lease.IsFresh(o.now(), o.staleLeaseThreshold)
	case errors.Is(err, dispatch.ErrDAGRunLeaseNotFound):
		return true
	default:
		logger.Warn(ctx, "Failed to read distributed lease for status validation",
			tag.AttemptKey(attemptKey),
			tag.Error(err),
		)
		return false
	}
}

func (o *attemptOwnership) syncFromStatus(
	ctx context.Context,
	workerID string,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) {
	o.syncLeaseFromStatus(ctx, workerID, status, fallbackAttemptID)
	o.syncActiveRunFromStatus(ctx, workerID, status, fallbackAttemptID)
}

func (o *attemptOwnership) syncLeaseFromStatus(
	ctx context.Context,
	workerID string,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) {
	if o.leaseStore == nil || status == nil {
		return
	}

	switch status.Status {
	case ir.Running, ir.NotStarted, ir.Queued:
		o.upsertLeaseFromStatus(ctx, workerID, status, fallbackAttemptID)
	case ir.Failed, ir.Aborted, ir.Succeeded,
		ir.PartiallySucceeded, ir.Waiting, ir.Rejected:
		attemptKey := dispatch.AttemptKeyForStatus(status, fallbackAttemptID)
		if attemptKey == "" {
			return
		}
		var err error
		if store, ok := o.leaseStore.(interface {
			DeleteForExecution(context.Context, string, string) error
		}); ok {
			err = store.DeleteForExecution(ctx, attemptKey, status.QueuedAt)
		} else {
			err = o.leaseStore.Delete(ctx, attemptKey)
		}
		if err != nil {
			logger.Warn(ctx, "Failed to delete distributed run lease",
				tag.RunID(status.DAGRunID),
				tag.Error(err),
			)
		}
	}
}

func (o *attemptOwnership) upsertLeaseFromStatus(
	ctx context.Context,
	workerID string,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) {
	if o.leaseStore == nil || status == nil {
		return
	}

	attemptKey := dispatch.AttemptKeyForStatus(status, fallbackAttemptID)
	if attemptKey == "" {
		return
	}
	claimKey := status.EffectiveClaimKey()
	if claimKey == "" {
		claimKey = attemptKey
	}
	if claimKey != attemptKey {
		return
	}

	attemptID := status.AttemptID
	if attemptID == "" {
		attemptID = fallbackAttemptID
	}
	if attemptID == "" {
		return
	}

	if workerID == "" {
		workerID = status.WorkerID
	}
	if !dispatch.IsRemoteWorkerID(workerID) {
		return
	}

	queueName := queueNameForStatus(status)
	now := o.now()
	lease := dispatch.DAGRunLease{
		AttemptKey: attemptKey,
		DAGRun: ir.DAGRunRef{
			Name: status.Name,
			ID:   status.DAGRunID,
		},
		Root:            status.Root,
		AttemptID:       attemptID,
		ProfileName:     status.ProfileName,
		QueueName:       queueName,
		WorkerID:        workerID,
		Owner:           o.owner,
		ClaimedAt:       now.UnixMilli(),
		LastHeartbeatAt: now.UnixMilli(),
		Project:         scopeOf(ctx),
	}
	// A lease written again names the certificate that accepted the run, so
	// the worker's later calls for the run pass: the reporting worker's, or
	// else the one the run's status records.
	lease.CertificateID = status.CertificateID
	if o.callerCertificateID != nil {
		if id := o.callerCertificateID(ctx); id != "" {
			lease.CertificateID = id
		}
	}
	if existing, err := o.leaseStore.Get(ctx, attemptKey); err == nil && existing != nil {
		lease.ClaimedAt = existing.ClaimedAt
		lease.WorkspaceBundleDigest = existing.WorkspaceBundleDigest
		if lease.ProfileName == "" {
			lease.ProfileName = existing.ProfileName
		}
		if existing.Owner != (dispatch.CoordinatorEndpoint{}) {
			lease.Owner = existing.Owner
		}
		if status.ProcGroup == "" && existing.QueueName != "" {
			lease.QueueName = existing.QueueName
		}
	}
	if err := o.leaseStore.Upsert(ctx, lease); err != nil {
		logger.Warn(ctx, "Failed to upsert distributed run lease",
			tag.RunID(status.DAGRunID),
			tag.Error(err),
		)
	}
}

func (o *attemptOwnership) restoreConfirmedFromStatus(
	ctx context.Context,
	workerID string,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) {
	if status == nil {
		return
	}

	switch status.Status {
	case ir.Running, ir.NotStarted, ir.Queued:
		o.upsertLeaseFromStatus(ctx, workerID, status, fallbackAttemptID)
		o.upsertActiveFromStatus(ctx, status, workerID, fallbackAttemptID)
	case ir.Failed, ir.Aborted, ir.Succeeded,
		ir.PartiallySucceeded, ir.Waiting, ir.Rejected:
	}
}

func (o *attemptOwnership) syncActiveRunFromStatus(
	ctx context.Context,
	workerID string,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) {
	if o.activeRunStore == nil || status == nil {
		return
	}

	attemptKey := dispatch.AttemptKeyForStatus(status, fallbackAttemptID)
	if attemptKey == "" {
		return
	}

	switch status.Status {
	case ir.Running, ir.NotStarted, ir.Queued:
		o.upsertActiveFromStatus(ctx, status, workerID, fallbackAttemptID)
	case ir.Failed, ir.Aborted, ir.Succeeded,
		ir.PartiallySucceeded, ir.Waiting, ir.Rejected:
		if err := o.activeRunStore.Delete(ctx, attemptKey); err != nil {
			logger.Warn(ctx, "Failed to delete active distributed run",
				tag.RunID(status.DAGRunID),
				tag.AttemptKey(attemptKey),
				tag.Error(err),
			)
		}
	}
}

func (o *attemptOwnership) upsertActiveFromStatus(
	ctx context.Context,
	runStatus *ir.DAGRunStatus,
	workerID string,
	fallbackAttemptID string,
) {
	if o.activeRunStore == nil || runStatus == nil {
		return
	}

	attemptKey := dispatch.AttemptKeyForStatus(runStatus, fallbackAttemptID)
	if attemptKey == "" {
		return
	}

	attemptID := runStatus.AttemptID
	if attemptID == "" {
		attemptID = fallbackAttemptID
	}
	if workerID == "" {
		workerID = runStatus.WorkerID
	}
	if !dispatch.IsRemoteWorkerID(workerID) {
		return
	}

	record := dispatch.ActiveDistributedRun{
		AttemptKey: attemptKey,
		DAGRun:     runStatus.DAGRun(),
		Root:       runStatus.Root,
		AttemptID:  attemptID,
		WorkerID:   workerID,
		Status:     runStatus.Status,
		UpdatedAt:  o.now().UnixMilli(),
		Project:    scopeOf(ctx),
	}
	if err := o.activeRunStore.Upsert(ctx, record); err != nil {
		logger.Warn(ctx, "Failed to upsert active distributed run",
			tag.RunID(runStatus.DAGRunID),
			tag.AttemptKey(attemptKey),
			tag.Error(err),
		)
	}
}

func (o *attemptOwnership) recordTaskClaim(
	ctx context.Context,
	task *coordinatorv1.Task,
	workerID string,
	certificateID string,
) error {
	now := o.now()
	lease := o.leaseFromTask(task, workerID, now)
	lease.CertificateID = certificateID
	if previous, err := queueDispatchStatusForTask(task); err == nil && protectedQueuedClaim(previous) {
		lease.RestorationQueuedAt = previous.QueuedAt
	}
	if err := o.leaseStore.Upsert(ctx, lease); err != nil {
		return err
	}
	o.upsertActiveFromTask(ctx, task, workerID, now)
	return nil
}

func (o *attemptOwnership) upsertActiveFromTask(
	ctx context.Context,
	task *coordinatorv1.Task,
	workerID string,
	now time.Time,
) {
	if o.activeRunStore == nil || task == nil || task.AttemptKey == "" {
		return
	}
	if !dispatch.IsRemoteWorkerID(workerID) {
		return
	}

	root := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	if root.Zero() {
		root = ir.DAGRunRef{Name: task.Target, ID: task.DagRunId}
	}

	record := dispatch.ActiveDistributedRun{
		AttemptKey: task.AttemptKey,
		DAGRun: ir.DAGRunRef{
			Name: task.Target,
			ID:   task.DagRunId,
		},
		Root:      root,
		AttemptID: task.AttemptId,
		WorkerID:  workerID,
		Status:    ir.Queued,
		UpdatedAt: now.UnixMilli(),
		Project:   convert.ProtoToProjectScope(task.GetProject()),
	}
	if err := o.activeRunStore.Upsert(ctx, record); err != nil {
		logger.Warn(ctx, "Failed to upsert active distributed run from task claim",
			tag.RunID(task.DagRunId),
			tag.AttemptKey(task.AttemptKey),
			tag.Error(err),
		)
	}
}

func (o *attemptOwnership) leaseFromTask(
	task *coordinatorv1.Task,
	workerID string,
	now time.Time,
) dispatch.DAGRunLease {
	owner := dispatch.CoordinatorEndpoint{
		ID:   task.OwnerCoordinatorId,
		Host: task.OwnerCoordinatorHost,
		Port: int(task.OwnerCoordinatorPort),
	}
	if owner.ID == "" || owner.Host == "" || owner.Port <= 0 {
		owner = o.owner
	}
	root := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	if root.Zero() {
		root = ir.DAGRunRef{Name: task.Target, ID: task.DagRunId}
	}
	queueName := task.QueueName
	if queueName == "" {
		queueName = task.Target
	}
	return dispatch.DAGRunLease{
		AttemptKey: task.AttemptKey,
		DAGRun: ir.DAGRunRef{
			Name: task.Target,
			ID:   task.DagRunId,
		},
		Root:                  root,
		AttemptID:             task.AttemptId,
		ProfileName:           task.ProfileName,
		QueueName:             queueName,
		WorkerID:              workerID,
		Owner:                 owner,
		ClaimToken:            task.ClaimToken,
		WorkspaceBundleDigest: task.WorkspaceBundleDigest,
		ClaimedAt:             now.UnixMilli(),
		LastHeartbeatAt:       now.UnixMilli(),
		Project:               convert.ProtoToProjectScope(task.GetProject()),
	}
}

func (o *attemptOwnership) deleteTracking(
	ctx context.Context,
	storeCtx context.Context,
	dagRun ir.DAGRunRef,
	attemptKey string,
	leaseMessage string,
	activeRunMessage string,
) {
	// Removing the lease wakes the scheduler, and the active-run record
	// keeps the attempt's admission slot, so the record goes first.
	o.deleteActiveRun(ctx, storeCtx, dagRun, attemptKey, activeRunMessage)
	o.deleteLease(ctx, storeCtx, dagRun, attemptKey, leaseMessage)
}

func (o *attemptOwnership) deleteLease(
	ctx context.Context,
	storeCtx context.Context,
	dagRun ir.DAGRunRef,
	attemptKey string,
	message string,
) {
	if o.leaseStore == nil || attemptKey == "" {
		return
	}
	if err := o.leaseStore.Delete(storeCtx, attemptKey); err != nil &&
		!errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		logger.Warn(ctx, message,
			tag.RunID(dagRun.ID),
			tag.Error(err),
		)
	}
}

func (o *attemptOwnership) deleteActiveRun(
	ctx context.Context,
	storeCtx context.Context,
	dagRun ir.DAGRunRef,
	attemptKey string,
	message string,
) {
	if o.activeRunStore == nil || attemptKey == "" {
		return
	}
	if err := o.activeRunStore.Delete(storeCtx, attemptKey); err != nil &&
		!errors.Is(err, dispatch.ErrActiveRunNotFound) {
		logger.Warn(ctx, message,
			tag.RunID(dagRun.ID),
			tag.AttemptKey(attemptKey),
			tag.Error(err),
		)
	}
}

func (o *attemptOwnership) indexedRunMatchesStatus(
	record dispatch.ActiveDistributedRun,
	runStatus *ir.DAGRunStatus,
) bool {
	if _, ok := remoteWorkerID(runStatus, record.WorkerID); !ok {
		return false
	}
	if runStatus.Status != ir.Running &&
		runStatus.Status != ir.NotStarted &&
		runStatus.Status != ir.Queued {
		return false
	}

	attemptKey := dispatch.AttemptKeyForStatus(runStatus, record.AttemptID)
	if attemptKey == "" || attemptKey != record.AttemptKey {
		return false
	}
	if record.AttemptID != "" {
		attemptID := runStatus.AttemptID
		if attemptID == "" {
			attemptID = record.AttemptID
		}
		if attemptID != record.AttemptID {
			return false
		}
	}
	return true
}

func isCancellableTerminalRunStatus(status ir.Status) bool {
	return status.IsTerminal() && !status.IsSuccess()
}

func sameAttemptStatus(current, incoming *ir.DAGRunStatus) bool {
	if current == nil || incoming == nil {
		return false
	}
	if current.AttemptID == "" && current.AttemptKey == "" {
		return true
	}
	if current.AttemptID != "" && incoming.AttemptID != "" && current.AttemptID != incoming.AttemptID {
		return false
	}
	if current.AttemptKey != "" && incoming.AttemptKey != "" && current.AttemptKey != incoming.AttemptKey {
		return false
	}
	if current.AttemptID != "" && incoming.AttemptID != "" {
		return true
	}
	return current.AttemptKey != "" && current.AttemptKey == incoming.AttemptKey
}

func remoteWorkerID(status *ir.DAGRunStatus, fallbackWorkerID string) (string, bool) {
	if status == nil {
		return "", false
	}
	if dispatch.IsRemoteWorkerID(status.WorkerID) {
		return status.WorkerID, true
	}
	if status.WorkerID != "" {
		return "", false
	}
	if status.Status != ir.Queued && status.Status != ir.NotStarted {
		return "", false
	}
	if !dispatch.IsRemoteWorkerID(fallbackWorkerID) {
		return "", false
	}
	return fallbackWorkerID, true
}

func queueNameForStatus(status *ir.DAGRunStatus) string {
	if status == nil || status.ProcGroup == "" {
		if status == nil {
			return ""
		}
		return status.Name
	}
	return status.ProcGroup
}

func logRejectedRemoteStatusUpdate(
	ctx context.Context,
	workerID string,
	incoming *ir.DAGRunStatus,
	latest *ir.DAGRunStatus,
	reason string,
) {
	attrs := []slog.Attr{
		tag.WorkerID(workerID),
		slog.String("reason", reason),
	}
	if incoming != nil {
		attrs = append(attrs,
			tag.RunID(incoming.DAGRunID),
			tag.AttemptID(incoming.AttemptID),
			tag.AttemptKey(incoming.AttemptKey),
			slog.String("reported-status", incoming.Status.String()),
		)
	}
	if latest != nil {
		attrs = append(attrs,
			slog.String("latest-attempt-id", latest.AttemptID),
			slog.String("latest-attempt-key", latest.AttemptKey),
			slog.String("latest-status", latest.Status.String()),
		)
	}
	logger.Warn(ctx, "Rejected remote status update", attrs...)
}
