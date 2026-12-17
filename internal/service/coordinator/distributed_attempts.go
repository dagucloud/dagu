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
	// Inline calls on the restoration path resume from terminal checkpoints.
	if !latest.Status.IsTerminal() || opts.InlineRestoration {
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
	InlineRestoration        bool
	ClaimKey                 string
}

// ReportClaimMetadataKey carries the claim token on a worker status RPC.
const ReportClaimMetadataKey = "dagu-report-claim-token"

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

type restorationReportClaim struct {
	digest string
	replay bool
	root   *ir.DAGRunStatus
}

// Only the leaf has restored nodes. The intermediate calls must also be
// allowed to move from a terminal status, but never a sibling of that path.
func inlineRestoration(current *ir.DAGRunStatus, lease *dispatch.DAGRunLease) bool {
	if !current.Status.IsTerminal() || !isSubDAGStatus(current) || lease == nil ||
		lease.DAGRun != current.Root || lease.RestorationQueuedAt == "" {
		return false
	}
	if lease.RestorationPath == "" {
		return current.RestorationPending
	}
	path, err := dagrun.ParseRetryPath(lease.RestorationPath)
	if err != nil || path.Leaf != dagrun.RetryLeafRestore {
		return false
	}
	for i, hop := range path.Hops {
		if hop.RunID == current.DAGRunID {
			return i < len(path.Hops)-1 || current.RestorationPending
		}
	}
	return false
}

func (h *Handler) reportRestorationClaim(ctx context.Context, current, incoming *ir.DAGRunStatus, lease *dispatch.DAGRunLease) (restorationReportClaim, error) {
	inline := inlineRestoration(current, lease)
	if !current.RestorationPending && current.RestorationClaimDigest == "" && !inline {
		return restorationReportClaim{}, nil
	}
	// An operator may have saved a step after the worker committed its
	// result. Only repair publication from the stored nodes, never from
	// the resend. A resumed execution must also match its claim below.
	replayOutputs := current.RestorationPending && current.Status.IsTerminal() &&
		current.WorkerHasOutputs != nil && *current.WorkerHasOutputs &&
		current.DAGRun() == incoming.DAGRun() && current.Status == incoming.Status &&
		current.AttemptID == incoming.AttemptID && current.AttemptKey == incoming.AttemptKey &&
		current.WorkerID == incoming.WorkerID && current.FinishedAt != "" &&
		current.FinishedAt == incoming.FinishedAt && current.Error == incoming.Error
	if replayOutputs && current.RestorationClaimDigest == "" && current.QueuedAt == incoming.QueuedAt && !inline {
		return restorationReportClaim{replay: true}, nil
	}
	tokens := metadata.ValueFromIncomingContext(ctx, ReportClaimMetadataKey)
	if len(tokens) != 1 || tokens[0] == "" ||
		(inline && subtle.ConstantTimeCompare([]byte(tokens[0]), []byte(lease.ClaimToken)) != 1) {
		return restorationReportClaim{}, errManualActionCheckpointChange
	}
	sum := sha256.Sum256([]byte(tokens[0]))
	claim := restorationReportClaim{digest: hex.EncodeToString(sum[:])}
	if subtle.ConstantTimeCompare([]byte(claim.digest), []byte(current.RestorationClaimDigest)) == 1 {
		if protectedQueuedClaim(current) {
			return restorationReportClaim{}, errManualActionCheckpointChange
		}
		if replayOutputs {
			claim.replay = true
		} else if current.RestorationPending {
			// A lost reply to a pre-plan failure is an acknowledgement only.
			// Its empty report must never replace the carried nodes.
			if current.Status != ir.Failed || incoming.Status != ir.Failed || len(incoming.Nodes) != 0 ||
				current.FinishedAt != incoming.FinishedAt || current.Error != incoming.Error || !sameAttemptStatus(current, incoming) {
				return restorationReportClaim{}, errManualActionCheckpointChange
			}
			claim.replay = true
		}
		return claim, nil
	}
	if protectedQueuedClaim(current) && lease != nil && current.QueuedAt != "" &&
		current.QueuedAt == lease.RestorationQueuedAt && subtle.ConstantTimeCompare([]byte(tokens[0]), []byte(lease.ClaimToken)) == 1 {
		return claim, nil
	}

	// Only the root was queued for an inline restoration. Check its current
	// execution as well as the lease, and fence that root in the child CAS.
	if !inline || current.Root != incoming.Root || current.DAGRun() != incoming.DAGRun() {
		return restorationReportClaim{}, errManualActionCheckpointChange
	}
	attempt, root, err := h.resolveLatestAttempt(ctx, current.Root.Name, current.Root.ID, current.Root)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return restorationReportClaim{}, errManualActionCheckpointChange
	}
	if err != nil {
		return restorationReportClaim{}, err
	}
	if !dispatch.LeaseMatchesStatus(lease, root, attempt.ID(), h.clock(), h.staleLeaseThreshold) ||
		root.Status.IsTerminal() || root.QueuedAt != lease.RestorationQueuedAt ||
		(!protectedQueuedClaim(root) && root.RestorationClaimDigest != claim.digest) {
		return restorationReportClaim{}, errManualActionCheckpointChange
	}
	claim.root = root
	return claim, nil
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
	if status == nil {
		return
	}
	if status.Status.IsTerminal() || status.Status == ir.Waiting {
		o.deleteTracking(ctx, ctx, status.DAGRun(), dispatch.AttemptKeyForStatus(status, fallbackAttemptID), status.QueuedAt,
			"Failed to delete distributed run lease", "Failed to delete active distributed run")
		return
	}
	o.restoreConfirmedFromStatus(ctx, workerID, status, fallbackAttemptID)
}

func restorationQueuedAt(status *ir.DAGRunStatus) string {
	if status.RestorationPending || status.RestorationClaimDigest != "" {
		return status.QueuedAt
	}
	return ""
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
		Root:                status.Root,
		AttemptID:           attemptID,
		ProfileName:         status.ProfileName,
		QueueName:           queueName,
		WorkerID:            workerID,
		Owner:               o.owner,
		ClaimedAt:           now.UnixMilli(),
		LastHeartbeatAt:     now.UnixMilli(),
		RestorationQueuedAt: restorationQueuedAt(status),
		Project:             scopeOf(ctx),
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
		AttemptKey:          attemptKey,
		DAGRun:              runStatus.DAGRun(),
		Root:                runStatus.Root,
		AttemptID:           attemptID,
		WorkerID:            workerID,
		Status:              runStatus.Status,
		UpdatedAt:           o.now().UnixMilli(),
		RestorationQueuedAt: restorationQueuedAt(runStatus),
		Project:             scopeOf(ctx),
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
		lease.RestorationPath = task.RetryPath
	}
	if err := o.leaseStore.Upsert(ctx, lease); err != nil {
		return err
	}
	if o.activeRunStore == nil || !dispatch.IsRemoteWorkerID(workerID) {
		return nil
	}
	record := dispatch.ActiveDistributedRun{
		AttemptKey:          lease.AttemptKey,
		DAGRun:              lease.DAGRun,
		Root:                lease.Root,
		AttemptID:           lease.AttemptID,
		WorkerID:            workerID,
		Status:              ir.Queued,
		UpdatedAt:           lease.ClaimedAt,
		RestorationQueuedAt: lease.RestorationQueuedAt,
		Project:             lease.Project,
	}
	if err := o.activeRunStore.Upsert(ctx, record); err != nil {
		logger.Warn(ctx, "Failed to upsert active distributed run from task claim",
			tag.RunID(task.DagRunId),
			tag.AttemptKey(task.AttemptKey),
			tag.Error(err),
		)
	}
	return nil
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
	attemptKey, queuedAt string,
	leaseMessage string,
	activeRunMessage string,
) {
	if attemptKey == "" {
		return
	}
	// Removing the lease wakes the scheduler, and the active-run record
	// keeps the attempt's admission slot, so the record goes first.
	if o.activeRunStore != nil {
		if err := o.activeRunStore.DeleteForExecution(storeCtx, attemptKey, queuedAt); err != nil &&
			!errors.Is(err, dispatch.ErrActiveRunNotFound) {
			logger.Warn(ctx, activeRunMessage, tag.RunID(dagRun.ID), tag.AttemptKey(attemptKey), tag.Error(err))
		}
	}
	if o.leaseStore == nil {
		return
	}
	var err error
	if store, ok := o.leaseStore.(interface {
		DeleteForExecution(context.Context, string, string) error
	}); ok {
		err = store.DeleteForExecution(storeCtx, attemptKey, queuedAt)
	} else {
		err = o.leaseStore.Delete(storeCtx, attemptKey)
	}
	if err != nil && !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		logger.Warn(ctx, leaseMessage, tag.RunID(dagRun.ID), tag.Error(err))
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
