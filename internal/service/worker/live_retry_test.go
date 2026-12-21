// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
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
)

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
