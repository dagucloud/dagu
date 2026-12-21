// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// MaxLiveRetryReasonBytes is the wire limit for a worker's rejection reason.
const MaxLiveRetryReasonBytes = 1024

func liveRetryRoutingLabels(labels map[string]string, supports bool) map[string]string {
	if !supports && labels[dispatch.LiveRetryWorkerLabel] == "" {
		return labels
	}
	result := make(map[string]string, len(labels)+1)
	maps.Copy(result, labels)
	delete(result, dispatch.LiveRetryWorkerLabel)
	if supports {
		result[dispatch.LiveRetryWorkerLabel] = "true"
	}
	return result
}

type liveRetryCache struct {
	mu      sync.Mutex
	expires time.Time
	scopes  map[dispatch.NamespaceScope]func() liveRetrySnapshot
}

type liveRetrySnapshot map[liveRetryRecipient][]dagrun.LiveRetry

type liveRetryRecipient struct {
	worker string
	root   ir.DAGRunRef
}

func (h *Handler) liveRetryOffers(ctx context.Context, worker string, supportsRetry bool, tasks []*coordinatorv1.RunningTask, claimTokens []string) []*coordinatorv1.LiveRetryOffer {
	if h.dagRunLeaseStore == nil {
		return nil
	}
	var offers []*coordinatorv1.LiveRetryOffer
	seen := make(map[string]bool)
	for i, task := range tasks {
		identity, err := runningTaskIdentity(worker, task)
		if err != nil {
			continue
		}
		taskCtx, err := h.runningTaskContext(ctx, task)
		if err != nil {
			continue
		}
		repo := h.stores(taskCtx).DAGRunRepository
		inbox := repo.LiveRetryInbox()
		if inbox == nil {
			continue
		}
		pending := h.liveRetries.pending(taskCtx, inbox, liveRetryRecipient{worker, identity.root})
		if len(pending) == 0 {
			continue
		}
		// Heartbeats include cancelled tasks. Check ownership after the scan
		// and before either disclosing an offer or rejecting it for a legacy worker.
		var token string
		if i < len(claimTokens) {
			token = claimTokens[i]
		}
		lease, err := h.attemptLease(taskCtx, identity)
		if err != nil || !lease.IsFresh(time.Now(), h.staleLeaseThreshold) ||
			!h.dispatchedToCaller(taskCtx, lease, token) {
			continue
		}
		for _, req := range pending {
			if seen[req.ID] || !time.Now().Before(req.PickupDeadline) || checkLiveRetryCarrier(taskCtx, repo, req, lease) != nil {
				continue
			}
			seen[req.ID] = true
			if supportsRetry {
				offers = append(offers, &coordinatorv1.LiveRetryOffer{
					Id: req.ID, RootName: req.Root.Name, RootRunId: req.Root.ID,
					OwnerName: req.Owner.Name, OwnerRunId: req.Owner.ID, OwnerAttemptId: req.OwnerAttempt,
				})
			} else {
				_, _ = inbox.Reject(taskCtx, req.Root, req.ID, worker, dagrun.LiveRetryPending, "the worker running this DAG-run does not support live retries")
			}
		}
	}
	return offers
}

func (c *liveRetryCache) pending(ctx context.Context, inbox *persis.LiveRetryInbox, recipient liveRetryRecipient) []dagrun.LiveRetry {
	scope := scopeOf(ctx)
	c.mu.Lock()
	now := time.Now()
	if !now.Before(c.expires) {
		c.expires = now.Add(time.Second)
		c.scopes = make(map[dispatch.NamespaceScope]func() liveRetrySnapshot)
	}
	snapshot := c.scopes[scope]
	if snapshot == nil {
		// Share a single scan per namespace without blocking unrelated namespaces.
		snapshot = sync.OnceValue(func() liveRetrySnapshot {
			pending, err := inbox.Pending(ctx, ir.DAGRunRef{})
			if err != nil {
				logger.Warn(ctx, "Failed to list live child retries", tag.Error(err))
			}
			grouped := make(liveRetrySnapshot)
			for _, req := range pending {
				if req.OwnerWorker != "" {
					key := liveRetryRecipient{req.OwnerWorker, req.Root}
					grouped[key] = append(grouped[key], req)
				}
			}
			return grouped
		})
		c.scopes[scope] = snapshot
	}
	c.mu.Unlock()
	return snapshot()[recipient]
}

// TransitionLiveRetry checks the lease held by the worker and uses the lease's
// namespace and root to address the inbox.
func (h *Handler) TransitionLiveRetry(ctx context.Context, req *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error) {
	offer := req.GetOffer()
	if h.dagRunLeaseStore == nil || req.GetWorkerId() == "" || offer.GetAttemptKey() == "" {
		return nil, status.Error(codes.FailedPrecondition, "a worker task lease is required")
	}
	if id, err := uuid.Parse(offer.GetId()); err != nil || id.String() != offer.GetId() {
		return nil, status.Error(codes.InvalidArgument, "invalid live retry ID")
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, offer.GetAttemptKey())
	if err != nil && !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return nil, status.Error(codes.Unavailable, "failed to read live retry task lease")
	}
	if err != nil || !lease.MatchesClaim(offer.GetAttemptKey(), req.GetWorkerId()) ||
		!h.heldByCaller(ctx, lease) || !h.dispatchedToCaller(ctx, lease, req.GetClaimToken()) ||
		!lease.IsFresh(time.Now().UTC(), h.staleLeaseThreshold) {
		return nil, status.Error(codes.PermissionDenied, "the caller does not hold the live retry task lease")
	}
	ctx, err = h.inNamespace(ctx, lease.Namespace)
	if err != nil {
		return nil, err
	}
	repo := h.stores(ctx).DAGRunRepository
	inbox := repo.LiveRetryInbox()
	if inbox == nil {
		return nil, status.Error(codes.FailedPrecondition, "live retries are unavailable")
	}
	root := lease.Root
	if root.Zero() {
		root = lease.DAGRun
	}

	id, worker, carrier := offer.GetId(), req.GetWorkerId(), offer.GetAttemptKey()
	resp := &coordinatorv1.TransitionLiveRetryResponse{}
	switch req.GetDecision() {
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CLAIM:
		var request dagrun.LiveRetry
		request, err = inbox.Get(ctx, root, id)
		if err == nil && request.OwnerWorker != worker {
			err = persis.ErrConflict
		}
		if err == nil {
			err = checkLiveRetryCarrier(ctx, repo, request, lease)
		}
		if err == nil {
			request, err = inbox.Claim(ctx, root, id, worker, carrier)
			if err != nil && !errors.Is(err, persis.ErrConflict) && !errors.Is(err, persis.ErrNotFound) &&
				!errors.Is(err, persis.ErrLiveRetryPickupExpired) {
				return nil, status.Error(codes.Unavailable, "failed to claim live retry")
			}
		}
		if err == nil {
			resp.RequestJson, err = json.Marshal(request)
		}
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_ACCEPT:
		err = inbox.Accept(ctx, root, id, worker, carrier, h.liveRetryCarrier(ctx, repo, root, lease))
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM:
		err = inbox.Confirm(ctx, root, id, worker, carrier)
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_REJECT:
		reason := req.GetReason()
		if len(reason) > MaxLiveRetryReasonBytes {
			return nil, status.Errorf(codes.InvalidArgument, "live retry reason exceeds %d bytes", MaxLiveRetryReasonBytes)
		}
		_, err = inbox.RejectClaim(ctx, root, id, worker, carrier, reason)
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_UNSPECIFIED:
		fallthrough
	default:
		return nil, status.Error(codes.InvalidArgument, "invalid live retry decision")
	}
	if errors.Is(err, persis.ErrConflict) || errors.Is(err, persis.ErrNotFound) {
		return nil, status.Error(codes.FailedPrecondition, "the live retry request changed or expired")
	}
	if err != nil {
		if req.GetDecision() == coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM {
			// The retry is already queued; the worker can replay just the confirmation.
			return nil, status.Error(codes.Unavailable, "failed to confirm live retry")
		}
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return resp, nil
}

func (h *Handler) liveRetryCarrier(ctx context.Context, repo *persis.DAGRunRepository, root ir.DAGRunRef, lease *dispatch.DAGRunLease) persis.LiveRetryCarrier {
	rootLease := func() (string, string, error) {
		attempt, err := repo.FindAttempt(ctx, root)
		if err != nil {
			return "", "", err
		}
		run, err := attempt.ReadStatus(ctx)
		if err != nil || run == nil {
			return "", "", errors.New(dagrun.LiveRetryOwnerGone)
		}
		if !dispatch.IsRemoteWorkerID(run.WorkerID) {
			return "", "", nil
		}
		key := run.EffectiveClaimKey()
		if key == "" {
			return "", "", errors.New(dagrun.LiveRetryOwnerGone)
		}
		return key, run.WorkerID, nil
	}
	carrier := lease.AttemptKey
	var lockedRootKey string
	return persis.LiveRetryCarrier{
		Run: lease.DAGRun,
		Check: func() error {
			current, err := h.dagRunLeaseStore.Get(ctx, carrier)
			if err != nil || !current.MatchesClaim(carrier, lease.WorkerID) || current.ClaimToken != lease.ClaimToken ||
				!current.IsFresh(time.Now(), h.staleLeaseThreshold) {
				return errors.New(dagrun.LiveRetryOwnerGone)
			}
			if current.StopRequested {
				return errors.New("the DAG-run is stopping")
			}
			key, worker, err := rootLease()
			if err != nil || key != lockedRootKey {
				return errors.New(dagrun.LiveRetryOwnerGone)
			}
			if key != "" && key != carrier {
				parent, err := h.dagRunLeaseStore.Get(ctx, key)
				if err != nil || !parent.MatchesClaim(key, worker) ||
					!parent.IsFresh(time.Now(), h.staleLeaseThreshold) {
					return errors.New(dagrun.LiveRetryOwnerGone)
				}
				if parent.StopRequested {
					return errors.New("the root DAG-run is stopping")
				}
			}
			return nil
		},
		Lock: func() (func() error, func(), error) {
			locker, ok := h.dagRunLeaseStore.(interface {
				LockLeases(context.Context, ...string) (func() error, func(), error)
			})
			if !ok {
				return nil, nil, errors.New("lease store cannot lock live retry authorization")
			}
			key, _, err := rootLease()
			if err != nil {
				return nil, nil, err
			}
			lockedRootKey = key
			return locker.LockLeases(ctx, carrier, key)
		},
	}
}

// The owner either holds the lease itself or runs inside the leased agent.
// In-process children can report the same claim key as their carrier.
func checkLiveRetryCarrier(ctx context.Context, repo *persis.DAGRunRepository, req dagrun.LiveRetry, lease *dispatch.DAGRunLease) error {
	ref, expected := req.Owner, req.OwnerAttempt
	seen := make(map[ir.DAGRunRef]bool)
	for !ref.Zero() && !seen[ref] {
		seen[ref] = true
		var attempt dagrun.Attempt
		var err error
		if ref == req.Root {
			attempt, err = repo.FindAttempt(ctx, ref)
		} else {
			attempt, err = repo.FindSubAttempt(ctx, req.Root, ref.ID)
		}
		if err != nil {
			break
		}
		run, err := attempt.ReadStatus(ctx)
		if err != nil || run == nil || run.DAGRun() != ref ||
			(expected != "" && run.AttemptID != expected) {
			break
		}
		if ref == lease.DAGRun && run.AttemptID == lease.AttemptID {
			// A stopping carrier can still claim so that it can return a
			// specific terminal rejection to the API.
			return nil
		}
		if run.ClaimKey != "" && run.ClaimKey != lease.AttemptKey {
			break
		}
		ref, expected = run.Parent, ""
	}
	return errors.New("the task lease does not carry the live retry owner")
}

func (cli *clientImpl) TransitionLiveRetryTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error) {
	var resp *coordinatorv1.TransitionLiveRetryResponse
	err := cli.callOwner(ctx, owner, false, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var err error
		resp, err = client.client.TransitionLiveRetry(ctx, req)
		return err
	})
	return resp, err
}
