// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	taskClaimAckRetryInterval = 100 * time.Millisecond
	taskClaimAckRetryTimeout  = 30 * time.Second
)

// Poller handles polling for tasks from the coordinator
type Poller struct {
	workerID       string
	coordinatorCli coordinator.Client
	handler        TaskHandler
	index          int
	labels         map[string]string
	// removal is canceled once a coordinator refused the worker's
	// certificate as revoked; nil is never canceled.
	removal context.Context
	// namespaces is set for a worker with namespaces on: it claims the tasks
	// of every namespace, from coordinators that serve every namespace.
	namespaces bool
	// sandboxes is done once the host of the worker can start a sandbox:
	// the poller then claims the tasks with a sandboxed step too.
	sandboxes context.Context
}

// NewPoller creates a new poller instance
func NewPoller(workerID string, coordinatorCli coordinator.Client, handler TaskHandler, index int, labels map[string]string) *Poller {
	return &Poller{
		workerID:       workerID,
		coordinatorCli: coordinatorCli,
		handler:        handler,
		index:          index,
		labels:         labels,
		sandboxes:      context.Background(),
	}
}

// Run starts the polling loop
func (p *Poller) Run(ctx context.Context) {
	// Set up retry policy for poll failures only
	basePolicy := backoff.NewExponentialBackoffPolicy(time.Second)
	basePolicy.BackoffFactor = 2.0
	basePolicy.MaxInterval = time.Minute
	basePolicy.MaxRetries = 0 // Retry indefinitely

	policy := backoff.WithJitter(basePolicy, backoff.FullJitter)

	for {
		select {
		case <-ctx.Done():
			logger.Debug(ctx, "Poller stopping due to context cancellation",
				tag.WorkerID(p.workerID),
				tag.PollerIndex(p.index))
			return
		default:
			// Poll for a task
			task, err := p.pollForTask(ctx, policy)
			if err != nil {
				// Context canceled, exit gracefully
				if ctx.Err() != nil {
					return
				}
				// A removed worker stops, so the poller waits for that
				// instead of polling again.
				if p.removed() {
					<-ctx.Done()
					return
				}
				// Poll failed, but will be retried by pollForTask
				continue
			}

			// If we got a task, execute it
			if task != nil {
				// A removed worker accepts no task: the claim expires and
				// returns the task to the queue.
				ackErr := p.ackTaskClaim(ctx, task)
				if p.removed() {
					message := "Task left unaccepted: this worker was removed from the coordinator"
					if ackErr == nil {
						message = "Task execution skipped: this worker was removed from the coordinator"
					}
					logger.Info(ctx, message,
						tag.WorkerID(p.workerID),
						tag.PollerIndex(p.index),
						tag.RunID(task.DagRunId))
					<-ctx.Done()
					return
				}
				if ackErr != nil {
					logger.Error(ctx, "Failed to acknowledge claimed task",
						tag.WorkerID(p.workerID),
						tag.PollerIndex(p.index),
						tag.RunID(task.DagRunId),
						tag.Error(ackErr))
					continue
				}
				logger.Info(ctx, "Task received, starting execution",
					tag.WorkerID(p.workerID),
					tag.PollerIndex(p.index),
					tag.RunID(task.DagRunId))

				// Execute the task using the TaskHandler
				err := p.handler.Handle(ctx, task)
				if err != nil {
					if ctx.Err() != nil {
						// Context cancelled, exit gracefully
						return
					}
					if errors.Is(err, errWorkerRemoved) {
						<-ctx.Done()
						return
					}
					if errors.Is(err, errTaskClaimRejectedBeforeExecution) {
						logger.Info(ctx, "Task claim rejected before execution",
							tag.WorkerID(p.workerID),
							tag.PollerIndex(p.index),
							tag.RunID(task.DagRunId))
						continue
					}
					logger.Error(ctx, "Task execution failed",
						tag.WorkerID(p.workerID),
						tag.PollerIndex(p.index),
						tag.RunID(task.DagRunId),
						tag.Error(err))
				} else {
					logger.Info(ctx, "Task execution completed successfully",
						tag.WorkerID(p.workerID),
						tag.PollerIndex(p.index),
						tag.RunID(task.DagRunId))
				}
			}
			// Continue polling for the next task
		}
	}
}

// removed reports whether a coordinator refused the worker's certificate as
// revoked.
func (p *Poller) removed() bool {
	return p.removal != nil && p.removal.Err() != nil
}

func (p *Poller) ackTaskClaim(ctx context.Context, task *coordinatorv1.Task) error {
	if task == nil || task.ClaimToken == "" {
		return nil
	}

	owner, err := taskOwner(task)
	if err != nil {
		return err
	}
	if owner.Host == "" {
		return fmt.Errorf("claimed task is missing owner coordinator metadata")
	}

	req := &coordinatorv1.AckTaskClaimRequest{
		WorkerId:   p.workerID,
		ClaimToken: task.ClaimToken,
		AttemptKey: task.AttemptKey,
	}
	var resp *coordinatorv1.AckTaskClaimResponse
	retryCtx, cancel := context.WithTimeout(ctx, taskClaimAckRetryTimeout)
	defer cancel()
	// A removal ends ctx, and so an acknowledgment under way, and stops the
	// retries.
	err = backoff.Retry(retryCtx, func(ctx context.Context) error {
		if p.removed() {
			return errWorkerRemoved
		}
		var callErr error
		resp, callErr = p.coordinatorCli.AckTaskClaimTo(ctx, owner, req)
		return callErr
	}, backoff.NewConstantBackoffPolicy(taskClaimAckRetryInterval), isRetryableTaskClaimAckError)
	if err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("received nil ack response")
	}
	if !resp.Accepted {
		return fmt.Errorf("task claim rejected: %s", resp.Error)
	}
	return nil
}

func isRetryableTaskClaimAckError(err error) bool {
	code := status.Code(err)
	return code == codes.Unavailable || code == codes.DeadlineExceeded
}

// connectionConsumers returns the connection consumers that a worker runs,
// with sandboxed steps when sandboxes is set. The coordinator gives a worker
// no run that needs another.
func connectionConsumers(sandboxes bool) []string {
	consumers := append(spec.SupportedConnectionConsumers(), connection.ConsumerIdentity)
	if sandboxes {
		consumers = append(consumers, spec.ConnectionConsumerSandbox)
	}
	return consumers
}

// pollForTask polls the coordinator for a task with retry on failure
func (p *Poller) pollForTask(ctx context.Context, policy backoff.RetryPolicy) (*coordinatorv1.Task, error) {
	pollerID := uuid.New().String()

	// Get current coordinator client state before polling
	beforeMetrics := p.coordinatorCli.Metrics()

	sandboxes := p.sandboxes.Err() != nil
	req := &coordinatorv1.PollRequest{
		WorkerId: p.workerID,
		PollerId: pollerID,
		Labels:   p.labels,
		// The remote task handler asks the coordinator for connection
		// tokens, for each consumer the DAG loader recognizes.
		ConnectionTokens:    true,
		ConnectionConsumers: connectionConsumers(sandboxes),
		Namespaces:          p.namespaces,
	}
	pollCtx := ctx
	if !sandboxes {
		// The coordinator matches the consumers of a poll while it waits,
		// so a poll without sandboxes ends once the host can start them,
		// and the next one claims the tasks with sandboxed steps too.
		var cancel context.CancelFunc
		pollCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(p.sandboxes, cancel)()
	}

	// Use coordinator client's Poll method which handles retries and failover
	// The poll retries until it succeeds or the poller stops, so its
	// failures are logged here, and a stop, which cancels a poll under way
	// in each poller, logs nothing.
	task, err := p.coordinatorCli.Poll(backoff.WithRetryFailureLogLevel(pollCtx, slog.LevelDebug), policy, req)
	if err != nil && (ctx.Err() != nil || p.removed()) {
		return nil, err
	}
	if err != nil && pollCtx.Err() != nil {
		return nil, nil
	}
	if err != nil {
		// Get updated metrics after failure
		afterMetrics := p.coordinatorCli.Metrics()

		// Check if this was first failure after being connected
		if beforeMetrics.IsConnected && !afterMetrics.IsConnected {
			// First failure after being connected
			logger.Error(ctx, "Poll failed - lost connection to coordinator",
				tag.Error(err),
				tag.WorkerID(p.workerID),
				tag.PollerID(pollerID),
				tag.PollerIndex(p.index))
		} else {
			// Subsequent failures
			logger.Debug(ctx, "Poll still failing",
				tag.Error(err),
				tag.WorkerID(p.workerID),
				tag.PollerID(pollerID),
				tag.PollerIndex(p.index),
				slog.Int("consecutive-failures", afterMetrics.ConsecutiveFails))
		}
		return nil, err
	}

	// Success - check if we recovered from disconnection
	afterMetrics := p.coordinatorCli.Metrics()
	if !beforeMetrics.IsConnected && afterMetrics.IsConnected && beforeMetrics.ConsecutiveFails > 0 {
		// Recovered from disconnection
		logger.Info(ctx, "Poll succeeded - reconnected to coordinator",
			tag.WorkerID(p.workerID),
			tag.PollerID(pollerID),
			tag.PollerIndex(p.index),
			slog.Int("previous-consecutive-failures", beforeMetrics.ConsecutiveFails))
	}

	// Handle the received task
	if task != nil {
		logger.Info(ctx, "Task received",
			tag.WorkerID(p.workerID),
			tag.PollerID(pollerID),
			tag.PollerIndex(p.index),
			slog.String("root-dag-run-name", task.RootDagRunName),
			slog.String("root-dag-run-id", task.RootDagRunId),
			slog.String("parent-dag-run-name", task.ParentDagRunName),
			slog.String("parent-dag-run-id", task.ParentDagRunId),
			tag.RunID(task.DagRunId))
	}

	return task, nil
}

// GetState returns the current connection state (for monitoring/testing)
func (p *Poller) GetState() (isConnected bool, consecutiveFails int, lastError error) {
	metrics := p.coordinatorCli.Metrics()
	return metrics.IsConnected, metrics.ConsecutiveFails, metrics.LastError
}
