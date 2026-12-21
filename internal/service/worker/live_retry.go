// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type liveRetryClient interface {
	TransitionLiveRetryTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error)
}

func (w *Worker) processLiveRetries(ctx context.Context, offers []*coordinatorv1.LiveRetryOffer) {
	client, ok := w.coordinatorCli.(liveRetryClient)
	if !ok {
		return
	}
	for _, offer := range offers {
		root := ir.NewDAGRunRef(offer.GetRootName(), offer.GetRootRunId())
		owner := ir.NewDAGRunRef(offer.GetOwnerName(), offer.GetOwnerRunId())
		carrier := w.liveRetryRegistry.Carrier(root, owner, offer.GetOwnerAttemptId())
		if carrier == "" {
			continue
		}
		w.pollersMu.Lock()
		task := w.runningTasks[carrier]
		stopping := w.stopping
		w.pollersMu.Unlock()
		if task == nil || stopping {
			continue
		}
		if _, exists := w.liveRetryOffers.LoadOrStore(offer.GetId(), struct{}{}); exists {
			continue
		}
		bound := proto.CloneOf(offer)
		bound.AttemptKey = carrier
		go w.deliverLiveRetry(ctx, client, task.owner, bound, task.task.GetLiveRetryClaimToken())
	}
}

func (w *Worker) deliverLiveRetry(ctx context.Context, client liveRetryClient, owner serviceregistry.HostInfo, offer *coordinatorv1.LiveRetryOffer, claimToken string) {
	defer w.liveRetryOffers.Delete(offer.GetId())
	claimCtx, cancelClaim := context.WithTimeout(ctx, dagrun.LiveRetryDecisionWindow)
	defer cancelClaim()
	transition := func(ctx context.Context, decision coordinatorv1.LiveRetryDecision, reason string) (*coordinatorv1.TransitionLiveRetryResponse, error) {
		req := &coordinatorv1.TransitionLiveRetryRequest{WorkerId: w.id, Offer: offer, Decision: decision, Reason: reason, ClaimToken: claimToken}
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			callCtx, cancel := context.WithTimeout(ctx, time.Second)
			response, err := client.TransitionLiveRetryTo(callCtx, owner, req)
			cancel()
			if !isRetryableTaskClaimAckError(err) {
				return response, err
			}
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}

	response, err := transition(claimCtx, coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CLAIM, "")
	if err != nil {
		return
	}
	var req dagrun.LiveRetry
	if err := json.Unmarshal(response.GetRequestJson(), &req); err != nil {
		return
	}
	// The inbox enforces the authorization deadline. Allow an already
	// committed authorization to be replayed during the confirmation window.
	confirmationDeadline := req.DecisionDeadline.Add(dagrun.LiveRetryConfirmWindow)
	decisionCtx, cancel := context.WithDeadline(ctx, confirmationDeadline)
	defer cancel()
	err = w.liveRetryRegistry.Deliver(decisionCtx, dagrun.LiveRetryDelivery{
		Request: req,
		Accept: func(ctx context.Context) error {
			_, err := transition(ctx, coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_ACCEPT, "")
			return err
		},
		Confirm: func(ctx context.Context) error {
			confirmCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), confirmationDeadline)
			defer cancel()
			_, err := transition(confirmCtx, coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM, "")
			return err
		},
	})
	if err != nil {
		replyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		reason := stringutil.TruncUTF8Bytes(status.Convert(err).Message(), coordinator.MaxLiveRetryReasonBytes)
		_, _ = transition(replyCtx, coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_REJECT, reason)
	}
}
