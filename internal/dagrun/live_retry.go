// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

type LiveRetryState string

const (
	LiveRetryPending    LiveRetryState = "pending"
	LiveRetryClaimed    LiveRetryState = "claimed"
	LiveRetryAuthorized LiveRetryState = "authorized"
	LiveRetryAccepted   LiveRetryState = "accepted"
	LiveRetryRejected   LiveRetryState = "rejected"

	LiveRetryOwnerGone      = "the DAG-run stopped before it answered"
	LiveRetryPickupTimeout  = "the DAG-run did not pick up the retry; it may run an older version"
	LiveRetryPickupWindow   = 10 * time.Second
	LiveRetryDecisionWindow = 5 * time.Second
	LiveRetryConfirmWindow  = 5 * time.Second
)

// LiveRetry identifies the owner and the exact attempts observed at admission.
type LiveRetry struct {
	ID                  string         `json:"id"`
	Root                ir.DAGRunRef   `json:"root"`
	Owner               ir.DAGRunRef   `json:"owner"`
	RootAttempt         string         `json:"rootAttempt"`
	OwnerAttempt        string         `json:"ownerAttempt"`
	OwnerWorker         string         `json:"ownerWorker,omitempty"`
	ChildAttempt        string         `json:"childAttempt,omitempty"` // Direct child of the owner, possibly above the target.
	TargetAttempt       string         `json:"targetAttempt"`
	Path                RetryPath      `json:"path"`
	Actor               string         `json:"actor,omitempty"`
	IncludeDownstream   bool           `json:"includeDownstream,omitempty"`
	BypassPreconditions bool           `json:"bypassPreconditions,omitempty"`
	CreatedAt           time.Time      `json:"createdAt"`
	PickupDeadline      time.Time      `json:"pickupDeadline"`
	DecisionDeadline    time.Time      `json:"decisionDeadline"`
	CarrierAttemptKey   string         `json:"carrierAttemptKey,omitempty"`
	State               LiveRetryState `json:"state"`
	Reason              string         `json:"reason,omitempty"`
}

func (r LiveRetry) TargetRunID() string {
	if len(r.Path.Hops) == 0 {
		return ""
	}
	return r.Path.Hops[len(r.Path.Hops)-1].RunID
}

// LiveRetryDelivery lets the graph or parallel executor commit the decision
// immediately before it schedules work. A failed commit must leave it intact.
type LiveRetryDelivery struct {
	Request LiveRetry
	Accept  func(context.Context) error
	Confirm func(context.Context) error
}

type LiveRetryReceiver func(context.Context, LiveRetryDelivery) error

type liveRetryRegistryKey struct{}
type liveRetryCarrierKey struct{}

type liveRetryRegistration struct {
	carrier string
	receive LiveRetryReceiver
}

func WithLiveRetryCarrier(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, liveRetryCarrierKey{}, key)
}

// LiveRetryRegistry locates the owner among agents sharing one process. The
// attempt ID prevents delivery to a replacement for the requested run.
type LiveRetryRegistry struct {
	mu        sync.RWMutex
	receivers map[liveRetryOwner]liveRetryRegistration
}

type liveRetryOwner struct {
	root, owner ir.DAGRunRef
	attempt     string
}

func WithLiveRetryRegistry(ctx context.Context, registry *LiveRetryRegistry) context.Context {
	return context.WithValue(ctx, liveRetryRegistryKey{}, registry)
}

func LiveRetryRegistryFrom(ctx context.Context) *LiveRetryRegistry {
	registry, _ := ctx.Value(liveRetryRegistryKey{}).(*LiveRetryRegistry)
	return registry
}

func (r *LiveRetryRegistry) Register(ctx context.Context, root, owner ir.DAGRunRef, attempt string, receive LiveRetryReceiver) func() {
	key := liveRetryOwner{root, owner, attempt}
	r.mu.Lock()
	if r.receivers == nil {
		r.receivers = make(map[liveRetryOwner]liveRetryRegistration)
	}
	carrier, _ := ctx.Value(liveRetryCarrierKey{}).(string)
	r.receivers[key] = liveRetryRegistration{carrier, receive}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.receivers, key)
		r.mu.Unlock()
	}
}

func (r *LiveRetryRegistry) Carrier(root, owner ir.DAGRunRef, attempt string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.receivers[liveRetryOwner{root, owner, attempt}].carrier
}

func (r *LiveRetryRegistry) Deliver(ctx context.Context, delivery LiveRetryDelivery) error {
	req := delivery.Request
	r.mu.RLock()
	registration := r.receivers[liveRetryOwner{req.Root, req.Owner, req.OwnerAttempt}]
	r.mu.RUnlock()
	if registration.receive == nil || registration.carrier != req.CarrierAttemptKey {
		return errors.New(LiveRetryOwnerGone)
	}
	if err := registration.receive(ctx, delivery); err != nil {
		return err
	}
	// The receiver has queued the attempt. Keep confirmation and any RPC
	// retries on the delivery goroutine, outside both scheduling loops.
	if delivery.Confirm != nil {
		return delivery.Confirm(ctx)
	}
	return nil
}

func LiveRetryableRun(status ir.Status) bool {
	switch status {
	case ir.Succeeded, ir.PartiallySucceeded, ir.Failed, ir.Aborted:
		return true
	case ir.NotStarted, ir.Running, ir.Queued, ir.Waiting, ir.Rejected:
		fallthrough
	default:
		return false
	}
}

// LiveRetryableStep reports whether the executor supports live child step retries.
func LiveRetryableStep(step ir.Step) bool {
	return step.Nodes == nil && step.AgentRun == nil && step.ExecutorConfig.Type != ir.ExecutorTypeAgent
}
