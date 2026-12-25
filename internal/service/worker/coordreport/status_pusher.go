// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

const (
	finalDeliveryRetryInitialInterval = 100 * time.Millisecond
	finalDeliveryRetryMaxInterval     = 2 * time.Second
	// finalDeliveryRetryTimeout is how long the final status and log of a
	// run are retried. A run outlives an outage of its coordinator that is
	// shorter than the stale lease threshold, so its outcome waits as long.
	finalDeliveryRetryTimeout = dagrun.DefaultStaleLeaseThreshold
)

func finalDeliveryRetryPolicy() backoff.RetryPolicy {
	policy := backoff.NewExponentialBackoffPolicy(finalDeliveryRetryInitialInterval)
	policy.MaxInterval = finalDeliveryRetryMaxInterval
	return backoff.WithJitter(policy, backoff.Jitter)
}

var _ runtime.RetryStatusPusher = (*StatusPusher)(nil)

// StatusPusher sends status updates to coordinator via gRPC
type StatusPusher struct {
	client     coordinator.Client
	workerID   string
	owner      serviceregistry.HostInfo
	claimKey   string
	sourceFile string
	labels     string
	// retries is the attempt that the reported one follows (ForRetry).
	retries string
	// storesRetries tells whether the coordinator that accepted the latest
	// status stores such an attempt. The pushers of ForRetry share it.
	storesRetries *atomic.Bool
}

// NewTaskStatusPusher creates a StatusPusher bound to a dispatched task.
func NewTaskStatusPusher(client coordinator.Client, workerID string, task *coordinatorv1.Task, owner ...serviceregistry.HostInfo) *StatusPusher {
	if task == nil {
		return NewStatusPusher(client, workerID, "", owner...)
	}
	pusher := NewStatusPusher(client, workerID, task.AttemptKey, owner...)
	pusher.sourceFile = task.SourceFile
	pusher.labels = task.Labels
	return pusher
}

// AttemptRejectedError indicates the coordinator explicitly rejected a status
// update because the worker's claimed attempt is no longer authoritative.
type AttemptRejectedError struct {
	Reason string
}

func (e *AttemptRejectedError) Error() string {
	if e == nil || e.Reason == "" {
		return "status rejected"
	}
	return fmt.Sprintf("status rejected: %s", e.Reason)
}

// AttemptRejectedReason returns the coordinator rejection reason.
func (e *AttemptRejectedError) AttemptRejectedReason() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// NewStatusPusher creates a StatusPusher bound to a worker claim.
func NewStatusPusher(client coordinator.Client, workerID, claimKey string, owner ...serviceregistry.HostInfo) *StatusPusher {
	var target serviceregistry.HostInfo
	if len(owner) > 0 {
		target = owner[0]
	}
	return &StatusPusher{
		client:   client,
		workerID: workerID,
		owner:    target,
		claimKey: claimKey,

		storesRetries: new(atomic.Bool),
	}
}

// ForRetry implements runtime.RetryStatusPusher.
func (p *StatusPusher) ForRetry(attemptID string) (runtime.StatusPusher, bool) {
	if attemptID == "" || !p.storesRetries.Load() {
		return nil, false
	}
	retry := *p
	retry.retries = attemptID
	return &retry, true
}

// Push sends a status update to the coordinator
func (p *StatusPusher) Push(ctx context.Context, status ir.DAGRunStatus) error {
	_, err := p.PushAcknowledged(ctx, status)
	return err
}

// PushAcknowledged sends a status update to the coordinator and returns the
// attempt ID of the status the coordinator saved, or "" from a coordinator
// that does not name it. The coordinator saves no last status of a run while commands
// wait for an answer. No step of the run can start anymore, so the answers go into the
// status, as persis.ParkAttempt does for a run on the server's host.
func (p *StatusPusher) PushAcknowledged(ctx context.Context, status ir.DAGRunStatus) (string, error) {
	for {
		resp, err := p.report(ctx, status)
		if err != nil {
			return "", err
		}
		if resp.Accepted {
			p.storesRetries.Store(resp.StoresRetries)
			return resp.SavedAttemptId, nil
		}
		if len(resp.Commands) == 0 {
			return "", &AttemptRejectedError{Reason: resp.Error}
		}
		commands := make([]dagrun.Command, len(resp.Commands))
		for i, sent := range resp.Commands {
			if commands[i], err = convert.ProtoToCommand(sent); err != nil {
				return "", err
			}
		}
		dagrun.AnswerCommands(&status, commands, time.Now())
	}
}

func (p *StatusPusher) report(ctx context.Context, status ir.DAGRunStatus) (*coordinatorv1.ReportStatusResponse, error) {
	if p.claimKey != "" {
		status.ClaimKey = p.claimKey
	}
	protoStatus, err := convert.DAGRunStatusToProto(&status)
	if err != nil {
		return nil, fmt.Errorf("failed to convert status to proto: %w", err)
	}
	req := &coordinatorv1.ReportStatusRequest{
		WorkerId:           p.workerID,
		Status:             protoStatus,
		OwnerCoordinatorId: p.owner.ID,
		SourceFile:         p.sourceFile,
		Labels:             p.labels,
		ContinuesSubRuns:   true,
		AnswersCommands:    true,
		RetriesAttemptId:   p.retries,
	}

	var resp *coordinatorv1.ReportStatusResponse
	report := func(ctx context.Context) error {
		if p.owner.Host != "" {
			resp, err = p.client.ReportStatusTo(ctx, p.owner, req)
		} else {
			resp, err = p.client.ReportStatus(ctx, req)
		}
		return err
	}
	if status.Status.IsTerminal() {
		retryCtx, cancel := context.WithTimeout(ctx, finalDeliveryRetryTimeout)
		defer cancel()
		err = backoff.Retry(retryCtx, report, finalDeliveryRetryPolicy(), isRetryableRPCError)
	} else {
		err = report(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to report status: %w", err)
	}
	if resp == nil {
		return nil, fmt.Errorf("received nil response from coordinator")
	}
	return resp, nil
}

func isRetryableRPCError(err error) bool {
	code := grpcstatus.Code(err)
	return code == codes.Unavailable || code == codes.DeadlineExceeded
}

func isRetryableStreamError(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isRetryableRPCError(err)
}
