// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type delayedConfirmation struct {
	request []byte
	calls   int
	recover bool
	last    coordinatorv1.LiveRetryDecision
}

func (c *delayedConfirmation) TransitionLiveRetryTo(ctx context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error) {
	c.last = req.Decision
	if req.Decision == coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM {
		c.calls++
		if !c.recover || c.calls == 1 {
			<-ctx.Done()
			return nil, status.Error(codes.DeadlineExceeded, "lost confirmation reply")
		}
	}
	return &coordinatorv1.TransitionLiveRetryResponse{RequestJson: c.request}, nil
}

func TestLiveRetryConfirmationDeadline(t *testing.T) {
	t.Parallel()
	for _, recoverReply := range []bool{false, true} {
		t.Run(fmt.Sprintf("recover=%t", recoverReply), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := dagrun.WithLiveRetryCarrier(t.Context(), "lease")
				w := &Worker{id: "worker"}
				root := ir.NewDAGRunRef("root", "run")
				req := dagrun.LiveRetry{ID: "retry", Root: root, Owner: root, OwnerAttempt: "owner",
					CarrierAttemptKey: "lease", DecisionDeadline: time.Now()}
				data, err := json.Marshal(req)
				require.NoError(t, err)
				client := &delayedConfirmation{request: data, recover: recoverReply}
				scheduled := 0
				defer w.liveRetryRegistry.Register(ctx, root, root, "owner", func(ctx context.Context, delivery dagrun.LiveRetryDelivery) error {
					if err := delivery.Accept(ctx); err != nil {
						return err
					}
					scheduled++
					return nil
				})()
				w.deliverLiveRetry(ctx, client, serviceregistry.HostInfo{}, &coordinatorv1.LiveRetryOffer{Id: req.ID, AttemptKey: "lease"}, "proof")
				require.Equal(t, 1, scheduled)
				require.Greater(t, client.calls, 1)
				require.Equal(t, coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM, client.last)
				elapsed := time.Since(req.DecisionDeadline)
				if recoverReply {
					require.Less(t, elapsed, dagrun.LiveRetryConfirmWindow)
				} else {
					require.Equal(t, dagrun.LiveRetryConfirmWindow, elapsed)
				}
			})
		})
	}
}

type localRetryClient struct{ handler *coordinator.Handler }

func (c localRetryClient) TransitionLiveRetryTo(ctx context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error) {
	return c.handler.TransitionLiveRetry(ctx, req)
}

func TestLiveRetryRejection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := &Worker{id: "worker"}
	root := ir.NewDAGRunRef("root", "run")
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LiveRetries: file.NewCollection(t.TempDir())})
	attempt, err := repo.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, AttemptID: attempt.ID(), WorkerID: w.id, Status: ir.Running}))
	require.NoError(t, attempt.Close(ctx))
	leases := store.NewDAGRunLeaseStore(file.NewCollection(t.TempDir()))
	now := time.Now().UnixMilli()
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		DAGRun: root, AttemptKey: "lease", AttemptID: attempt.ID(), WorkerID: w.id, ClaimToken: "task-claim", ClaimedAt: now, LastHeartbeatAt: now,
	}))
	h := coordinator.NewHandler(coordinator.HandlerConfig{DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})
	defer h.Close(ctx)

	name := strings.Repeat("\t", 240)
	for _, tc := range []struct{ name, reason, want string }{
		{"Dependent", fmt.Sprintf("step %q already used the result of %q; retry after the root DAG-run finishes", name, name), "already used the result of"},
		{"Multibyte", strings.Repeat("界", 342), "界"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbox := repo.LiveRetryInbox()
			req := dagrun.LiveRetry{ID: uuid.NewString(), Root: root, Owner: root, OwnerAttempt: attempt.ID(), OwnerWorker: w.id, State: dagrun.LiveRetryPending}
			require.NoError(t, inbox.Create(ctx, req))
			unregister := w.liveRetryRegistry.Register(dagrun.WithLiveRetryCarrier(ctx, "lease"), root, root, attempt.ID(), func(context.Context, dagrun.LiveRetryDelivery) error {
				return errors.New(tc.reason)
			})
			defer unregister()
			w.deliverLiveRetry(ctx, localRetryClient{h}, serviceregistry.HostInfo{}, &coordinatorv1.LiveRetryOffer{Id: req.ID, AttemptKey: "lease"}, "task-claim")
			answer, err := inbox.Get(ctx, root, req.ID)
			require.NoError(t, err)
			require.Equal(t, dagrun.LiveRetryRejected, answer.State)
			require.Contains(t, answer.Reason, tc.want)
			require.True(t, strings.HasPrefix(tc.reason, answer.Reason))
		})
	}
}
